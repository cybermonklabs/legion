package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// RoleClaim is the durable ownership record for a role lane. Role claims are
// independent of interest records: a listener restart can temporarily age an
// interest out before its still-running holder re-registers.
type RoleClaim struct {
	HolderSessionID   string `json:"holder_session_id"`
	ClaimedAt         int64  `json:"claimed_at"`
	PreviousSessionID string `json:"previous_session_id"`
	// GrantID names the grant that wrote this claim. A grant of this build writes it as
	// `<epoch>-<random id>` (SetRoleWithPrevious, formatEpochGrantID): the claim's holder epoch
	// (HolderEpoch), then an id the grant draws at random for the record it writes. Each part is
	// kept by its own writers. The random part is kept by the holder's renewals, the adoption of
	// a claim that names no process, the hand-back's mark and the raise after a restore
	// (Registry.RaiseHolderEpochs). The epoch prefix is kept by the renewals and the mark alone:
	// the adoption and the raise write a raised epoch into it (applyRaisedEpoch). A grant id the
	// previous build drew carries no prefix, and every one of those writers keeps it whole, since
	// a raise over it goes to BoundEpoch and BoundGrantID instead. The random part is what tells a
	// claim granted again from the claim a release read before its write lost - the delete that
	// frees the claim and the hand-back's mark alike (RoleClaim.sameGrant, Registry.releaseReadRoleClaim,
	// Registry.markRoleClaimHandedBack) - which ClaimedAt cannot: a grant stamped in the
	// millisecond of the claim before it carries that claim's moment.
	// Empty on a claim an earlier build wrote: that build draws no grant id, and its renewal and
	// its mark write back a claim decoded without the field, so a record it rewrites loses the
	// id. Such a claim renews, is adopted, released and marked as it was.
	GrantID string `json:"grant_id,omitempty"`
	// BoundEpoch is the holder epoch bound to a claim whose grant_id carries none (a claim
	// granted by an earlier build and renewed or raised by this build). It counts as the
	// claim's epoch only while BoundGrantID equals GrantID, so a build that keeps fields it
	// does not know cannot carry one grant's bound epoch onto a later grant. This build never
	// sets BoundEpoch or BoundGrantID when GrantID carries an epoch prefix.
	BoundEpoch uint64 `json:"holder_epoch,omitempty"`
	// BoundGrantID is the GrantID that BoundEpoch was bound to. A build that keeps JSON fields
	// it does not know copies holder_epoch onto a new grant it writes over a bound claim; this
	// field travels with holder_epoch and names the earlier grant, so HolderEpoch ignores the
	// copied pair once grant_id changes, while epochFloor still counts holder_epoch as a floor.
	BoundGrantID string `json:"holder_epoch_grant_id,omitempty"`
	// ClientInstanceID is the client instance of the process that holds the claim, which the
	// claimant named when it took the role. A session id alone does not name that process: a
	// second process can resume a live session's id, and it carries a client instance of its
	// own, so this field is what tells the two apart and keeps the second from taking,
	// releasing or reaping the first's role. Empty where the claimant named none - a claim an
	// earlier build wrote, or one whose caller has no instance - and an empty instance is
	// never evidence that two claims come from the same process.
	ClientInstanceID string `json:"client_instance_id,omitempty"`
	// RenewedAt is the wall clock in milliseconds at which the holder's process last answered
	// for this claim: the registration time the request that renewed or wrote it stamped on the
	// holder's session record, where that request wrote one (Registry.RenewRoleClaims,
	// RoleClaimRequest.RegisteredAt); a claim write stamps it with that write's own ClaimedAt.
	// Zero means the record carries no renewal, which a claim an earlier build wrote does not,
	// and such a claim is read at the time it was claimed rather than at the epoch: every
	// reader of a renewal reads it through LastAnsweredAt, which says so.
	RenewedAt int64 `json:"renewed_at,omitempty"`
	// RenewedWithoutProcess is the note a registration that states no process leaves on a
	// claim that names none when it renews it (Registry.renewRoleClaim): the claim's holder
	// answers for it without saying which process it is, so from then on no registration that
	// states a process adopts it. It is absent on every other claim. Every grant writes a fresh
	// record without it (SetRoleWithPrevious), and a claim an earlier build stored has none
	// either, so the first registration of its session that states a process adopts it: the
	// one heartbeat in which a claim that names no process is open to any process of its
	// session. A note rather than a comparison of RenewedAt with ClaimedAt, because a clock
	// that does not move, and two listeners whose clocks differ, make those two equal or
	// reversed for a claim that was renewed.
	RenewedWithoutProcess bool `json:"renewed_without_process,omitempty"`
	// HandedBack is the mark a hand-back left on this claim: the release named this role's own
	// lane topic and stated no process, so it was not authorised to free the claim
	// (RoleReleaseAuthority.frees) and marked it instead (Registry.markRoleClaimHandedBack),
	// whether the claim names a process or none. It is written by that release alone - never by
	// the administrator's force, which frees the claim outright, and never by the empty-topics
	// deregistration. Its readers are the renewal, which renews and adopts no marked claim
	// whoever registers (Registry.renewRoleClaim), so the role claim reaper frees the role once
	// that renewal has lapsed, a live window and up to one reap interval later, and GET
	// /v1/roles/<role>, which reports it as handed_back. Absent means no hand-back of that shape
	// has reached this claim: a claim granted since clears the mark, because every grant writes
	// a fresh record (SetRoleWithPrevious).
	HandedBack bool `json:"handed_back,omitempty"`
	// Revision is the role bucket revision the claim was read at, which RoleClaim stamps on
	// every claim it decodes and nothing stores: it belongs to the entry, not to the record,
	// so it is never marshalled back into the bucket. Zero means no claim record was read -
	// an unclaimed role, or a claim built to be written. It is what a conditional
	// claim names as its precondition (SetRoleWithPrevious's ifClaimRevision) and what GET
	// /v1/roles/<role> reports as claim_revision, so a caller can read a role and then claim
	// it only while no other claim has landed.
	Revision uint64 `json:"-"`

	// Created is when the claim's record was stored, on the server's clock, and nothing stores it:
	// it belongs to the entry, not to the record, so it is never marshalled back into the bucket.
	// It is what a role claim's grace is weighed by: a claim stored before the machine's service
	// start keeps its grace, one stored since gets none (releaseReadExpiredRoleClaim).
	Created time.Time `json:"-"`

	// unknown holds the JSON of every key a stored claim carries that RoleClaim does not name: a
	// field a newer build writes, which a role claim through this build writes back. It is never
	// modified once decoded, so copies of a claim may share it.
	unknown map[string]json.RawMessage
}

// roleClaimKeys are RoleClaim's JSON keys; any other key of a stored claim is kept in its unknown
// map, and written back by every rewrite of the claim, so pods of two builds taking turns at one
// record during a roll do not drop each other's fields.
var roleClaimKeys = JSONKeys(reflect.TypeFor[RoleClaim]())

// LastAnsweredAt is the wall clock in milliseconds at which this claim's holder last answered for
// it: RenewedAt where the record carries one, and ClaimedAt, the moment the claim was written,
// where it does not. It is the one reading of a claim's renewal, so a claim stored before this
// build, which carries no RenewedAt, is read at the time it was claimed rather than at the epoch,
// where every window would already have passed. A claim carrying neither is zero, which is older
// than any window.
func (c RoleClaim) LastAnsweredAt() int64 {
	if c.RenewedAt > 0 {
		return c.RenewedAt
	}
	return c.ClaimedAt
}

// HeldByProcess reports whether instance names the very process this claim records as the
// holder's. It is the one strict test of a claim against a process, which every decision that
// weighs the two reads through: the release (RoleReleaseAuthority.frees), a claim of a role held
// under the claimant's own session id (POST /v1/roles/set), and the renewal
// (Registry.renewRoleClaim, which also adopts a claim that names no process at its first
// heartbeat).
//
// An absent id on either side names no process, so it matches nothing: a claim whose claimant
// stated none names none, and a caller that states none says nothing about which process it is.
// That is the opposite of session.InstanceMatches, the loose test the predecessor rule reads,
// where an absent id on either side is a client predating the field and the claim goes through.
func (c RoleClaim) HeldByProcess(instance string) bool {
	return instance != "" && c.ClientInstanceID == instance
}

// HolderEpoch returns the claim's holder epoch: the numeric prefix of a
// grant_id of the exact form `<epoch>-<32 lower-case hex>`, else BoundEpoch
// while BoundGrantID equals GrantID (binding holder_epoch to the grant it
// was set on), else 0.
func (c RoleClaim) HolderEpoch() uint64 {
	if ep, _, ok := parseEpochGrantID(c.GrantID); ok {
		return ep
	}
	if c.BoundGrantID == c.GrantID {
		return c.BoundEpoch
	}
	return 0
}

// epochFloor returns the highest holder epoch recorded on the claim: the greater
// of HolderEpoch() and BoundEpoch. Every floor this build raises from, and every
// epoch it carries onto a delete marker, reads it, because a new bound epoch or
// grant must rise above an epoch a former holder's claim carried even when a
// build that keeps unknown fields copied holder_epoch onto a newer grant whose
// grant_id no longer matches holder_epoch_grant_id.
func (c RoleClaim) epochFloor() uint64 {
	return max(c.HolderEpoch(), c.BoundEpoch)
}

// sameGrant reports whether c is the grant read is, as the holder's renewals and the adoption
// leave it: the question a release asks of the claim it reads again after a write of its own lost
// its compare-and-swap, the delete that frees the claim (Registry.releaseReadRoleClaim) and the
// mark a hand-back leaves on it (Registry.markRoleClaimHandedBack) alike. Where c carries a grant
// id, that id decides, so a grant made since read, which drew an id of its own, is never read's,
// whatever millisecond it was stamped in. Where c carries none, an earlier build wrote it - its
// grant draws no id, and its renewal drops the one it read - so ClaimedAt decides, as it did in
// that build. Two grants in read's own millisecond therefore read as read while such a build
// writes the bucket: one that build wrote, and one this build wrote that such a build renewed
// before this read, which has lost its id. No code here can tell either apart; both end when no
// such build writes the bucket.
func (c RoleClaim) sameGrant(read RoleClaim) bool {
	if c.GrantID != "" {
		if _, cID, ok := parseEpochGrantID(c.GrantID); ok {
			if _, readID, ok := parseEpochGrantID(read.GrantID); ok {
				return cID == readID
			}
		}
		return c.GrantID == read.GrantID
	}
	return c.ClaimedAt == read.ClaimedAt
}

// ExpiredRoleClaimRelease reports what releaseReadExpiredRoleClaim's conditional delete did to
// an expired role claim: ExpiredRoleClaimReleased is the delete that landed, the one outcome the
// sweep counts as reaped (ReapRoleClaims); ExpiredRoleClaimMissing a role whose record was gone
// before the delete, or that never had one; ExpiredRoleClaimSuperseded a claim written again
// between the caller's read and the delete, which the delete's own revision kept; and
// ExpiredRoleClaimRetained a claim left standing, either for the grace a claim stored before the
// machine's service start keeps (sessionTTL) or by a delete that failed, which the error beside
// it names.
type ExpiredRoleClaimRelease uint8

const (
	ExpiredRoleClaimReleased ExpiredRoleClaimRelease = iota
	ExpiredRoleClaimMissing
	ExpiredRoleClaimSuperseded
	ExpiredRoleClaimRetained
)

// scannedRoleClaim is one role claim record as a scan of the role bucket delivered it: the key it
// is stored under, the claim decoded from its value with the entry's revision and stored time
// stamped on it, and the error DecodeRoleClaim answered, nil when the record decoded. A sweep
// reading from the scan has of each record exactly what a Get of its key gives - the value, the
// revision and the stored time - so the decode failure travels with the record rather than
// failing the scan: a stored record this build cannot read costs its own role and no more.
type scannedRoleClaim struct {
	Role  string
	Claim RoleClaim
	Err   error
}

// roleClaimsUntil lists every role claim the role bucket holds, sorted by role, from one scan of
// its existing keys (kvwatch.ScanExistingKeysOn), which hands over no delete marker: nats.go's Keys
// runs its legacy watcher (bus.KeyValue says why none may run). An empty bucket lists no claim. A
// scan short of the bucket fails the caller rather than list part of it, where nats.go's Keys would
// hand over what had arrived when its watcher gave up, so a sweep never takes a partial list for
// every claim.
//
// The scan carries each record's value, and not its metadata alone, because its callers want the
// claim: a listing of keys costs every caller a Get of its own per key, which is a round trip per
// stored claim per pass against the bucket whose read load is what this reads one pass of instead.
//
// It refuses at the first key it is handed once ctx has ended, so a listing its caller walked
// away from ends there. The scan must end on its own account, because its context does not end
// with ctx: it runs under context.WithoutCancel(ctx), which keeps ctx's values, a caller's
// kvwatch.ScanStops among them, and drops its cancellation and its deadline. One left running goes
// on holding an ordered consumer and appending to a map nobody reads until the bucket's last key
// arrives or its idle bound elapses (kvwatch.ScanIdleTimeout, 10 s, on the registry's timer clock,
// timerClock, which is clock.Real() in production), while the client's retry starts a second scan
// of the whole bucket - against the bucket already too far behind to serve the claim view, which
// is the only reason the deregistration's listing runs at all. The error a visit returns ends the
// scan, which returns while its retirement stops and drains its watcher on a goroutine of its own
// (kvwatch.scanFirstDelivery, through drainScan). No claim is processed after the scan returns.
// Retirement still discards updates while Stop runs and through the bounded tail after it.
// A caller that must outlast that stop owns it through ctx (kvwatch.ScanStops), as the role claim
// reaper's pass does (ReapRoleClaims). The request fallbacks, which answer under bus.Bounded, own
// none and do not wait for it.
//
// The claims are collected into a map keyed by the stored key, the higher revision winning, and
// only then sorted into a slice. The map is what makes a key delivered twice one claim: an ordered
// consumer delivers a key's last-per-subject entry and then any update to it that lands while the
// scan runs, and a sweep handed that key twice would act on the role twice, the second time at the
// older of the two revisions. The slice is sorted by role because that is the order a listing of
// the bucket's keys returned, which the sweeps' callers read their logs and their fixtures in.
//
// Nothing an entry's value aliases is retained: kvwatch.Entry.Value shares the read entry's bytes
// (kvwatch/entry.go), while RoleClaim holds only strings encoding/json allocated out of them. What
// is held to the end of the scan is one scannedRoleClaim per stored claim - a role string, the
// claim's two strings, its two numbers and its stored time - which at the fleet's ~5,000 claims is
// under about 1 MB.
func (r *Registry) roleClaimsUntil(ctx context.Context) ([]scannedRoleClaim, error) {
	claims := map[string]scannedRoleClaim{}
	_, err := kvwatch.ScanExistingKeysOn(context.WithoutCancel(ctx), r.roles(), jetstream.AllKeys, "role claims", kvwatch.ScanIdleTimeout, r.timerClock(), r.logger(), func(entry kvwatch.Entry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if scanned, ok := claims[entry.Key]; ok && scanned.Claim.Revision >= entry.Revision {
			return nil
		}
		claim, decodeErr := DecodeRoleClaim(entry.Value)
		claim.Revision, claim.Created = entry.Revision, entry.Created
		claims[entry.Key] = scannedRoleClaim{Role: entry.Key, Claim: claim, Err: decodeErr}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return slices.SortedFunc(maps.Values(claims), func(a, b scannedRoleClaim) int { return strings.Compare(a.Role, b.Role) }), nil
}

// ErrMalformedRoleClaim is a role claim record the bucket holds and this build cannot read: one
// that names no holder, or JSON that is not a claim. The bus answered it, so it is not a read that
// failed, and reading it again returns the same record; each error wrapping it names which.
var ErrMalformedRoleClaim = errors.New("malformed role claim")

// DecodeRoleClaim reads a stored role claim record: the fields RoleClaim names, every other key
// into its unknown map, or a bare session id an earlier build stored. Any other record is
// ErrMalformedRoleClaim. Dispatch's outbox reads the role bucket through it too (roles.Buckets),
// so the two readers cannot drift.
//
// A record that carries no client instance id, no renewal, or neither is read, not refused: a
// claim an earlier build wrote names no process and no renewal, and both fields are left zero, as
// they are for the bare session id. A missing field is never ErrMalformedRoleClaim, which is a
// record this build cannot read at all.
func DecodeRoleClaim(value []byte) (RoleClaim, error) {
	var claim RoleClaim
	unknown, err := DecodeKeeping(value, &claim, roleClaimKeys)
	if err == nil {
		if strings.TrimSpace(claim.HolderSessionID) == "" {
			return RoleClaim{}, fmt.Errorf("%w: it names no holder", ErrMalformedRoleClaim)
		}
		claim.unknown = unknown
		return claim, nil
	}
	if json.Valid(value) {
		return RoleClaim{}, fmt.Errorf("%w: %w", ErrMalformedRoleClaim, err)
	}
	// Accept bare session-ID records so persisted claims remain routable;
	// a later claim normalizes the row to the structured format.
	holder := strings.TrimSpace(string(value))
	if holder == "" {
		return RoleClaim{}, fmt.Errorf("%w: a legacy record with an empty holder", ErrMalformedRoleClaim)
	}
	return RoleClaim{HolderSessionID: holder}, nil
}

// encodeRoleClaim writes claim for the bucket: its known fields, and the unknown keys it was
// decoded with (DecodeRoleClaim).
func encodeRoleClaim(claim RoleClaim) ([]byte, error) {
	return EncodeKeeping(claim, claim.unknown)
}

// newRoleHolderCopy is an empty copy of the role claim bucket, which keeps the session each claim
// it can read names. A claim this build cannot read (ErrMalformedRoleClaim) gives its role to
// nobody, so the copy keeps no entry for it, as a delete marker leaves none. Each entry the copy
// removes for the bucket's sake (kvwatch.Rows) is handed to r's repair (roleClaimRepair.swept),
// which counts the ones a repairing read's sweep took out.
func newRoleHolderCopy(r *Registry) kvwatch.Copy[string] {
	return kvwatch.NewCopy(kvwatch.Rows[string]{Decode: func(entry kvwatch.Entry) (string, bool, error) {
		claim, err := DecodeRoleClaim(entry.Value)
		if err != nil {
			return "", false, err
		}
		return claim.HolderSessionID, true, nil
	}, Removed: r.roleRepair.swept})
}

// roleCache is the registry as the role claim cache its watcher feeds (kvwatch.Cache). The hooks
// are its own type's, not the registry's methods, so nothing but the watcher calls them. Beside the
// copy they count what each whole read of the bucket repaired in it (roleClaimRepair), which
// RoleClaimRepair reports.
type roleCache struct{ r *Registry }

// BeginRead starts a read of the role claim bucket (kvwatch.Copy.BeginRead). Every holder stays.
// Whether the read repairs the copy, and so counts what it repairs, is the repair's to say
// (roleClaimRepair.begin).
func (c roleCache) BeginRead(read kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleHolders.BeginRead(read)
	r.roleRepair.begin(read)
}

// EndScan says the read's scan has delivered the bucket's whole snapshot (kvwatch.ScanEnd): a
// record delivered after it, while the read waits for its consumer to deliver the newest record of
// the bucket, is a claim written during the read, not drift the read repairs, so it is counted
// as nothing (roleClaimRepair.endScan).
func (c roleCache) EndScan(kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleRepair.endScan()
}

// Apply takes one record the read delivered (kvwatch.Copy.Delivered), and logs a claim it could
// not read, which gave its role to nobody, as the interest watcher logs a value it cannot decode.
// What the record did to the role's entry is handed to the repair while a read that repairs is
// scanning (roleClaimRepair.counting); a record delivered while the copy follows its bucket, or
// after the read's scan ended, costs no look at the entry beside its own write.
func (c roleCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	var malformed error
	if r.roleRepair.counting() {
		before, held := r.roleHolders.Get(entry.Key)
		malformed = r.roleHolders.Delivered(entry)
		after, holds := r.roleHolders.Get(entry.Key)
		r.roleRepair.delivered(entry.Key, before, held, after, holds)
	} else {
		malformed = r.roleHolders.Delivered(entry)
	}
	r.holdersMu.Unlock()
	if malformed != nil {
		r.logger().Warn("role claim watcher found a claim it cannot read; it names no holder",
			slog.String("role", entry.Key),
			slog.Uint64("revision", entry.Revision),
			slog.String("error", malformed.Error()),
		)
	}
}

// CompleteRead removes every holder and fence entry the read found no evidence of: the bucket no
// longer holds that role's claim. The repair runs that sweep (roleClaimRepair.sweep), so a read
// that repairs counts each holder the sweep removes as taken out (roleClaimRepair.swept), and no
// removal outside the sweep is counted so. Every completed read, whether it repaired or filled the
// copy, is recorded as the last on the registry's clock, with what it repaired
// (roleClaimRepair.complete); a read that repaired anything logs it at INFO, with the counts and
// the first roleClaimRepairLoggedRoles of the roles it repaired.
func (c roleCache) CompleteRead(read kvwatch.Read) {
	r := c.r
	r.holdersMu.Lock()
	r.roleRepair.sweep(&r.roleHolders)
	found := r.roleRepair.complete(read, r.now())
	r.holdersMu.Unlock()
	if found.putBack > 0 || found.tookOut > 0 {
		r.logger().Info(fmt.Sprintf("role claim repair put back %d claims and took out %d", found.putBack, found.tookOut),
			slog.Int("put_back", found.putBack),
			slog.Int("took_out", found.tookOut),
			slog.Any("put_back_roles", found.putBackRoles),
			slog.Any("took_out_roles", found.tookOutRoles),
		)
	}
}

// setOwnRoleHolder records a claim write this registry made through a handle of epoch
// (kvwatch.Copy.Put): a write through a handle on a bucket since recreated is dropped rather than
// fencing out the new bucket's lower revisions, and so is one the fence finds older than the
// holder the copy already took.
func (r *Registry) setOwnRoleHolder(role, holder string, revision, epoch uint64) {
	if r.roleWatcher == nil {
		return
	}
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleHolders.Put(r.roleWatcher, epoch, role, holder, revision)
}

// forgetRoleHolder records that the claim of role at revision was deleted through a handle of
// epoch. A delete does not return its marker's revision, so the view is fenced one past the
// revision deleted, as deleteInterest fences the interest cache: a claim written since is later
// still, and applies.
func (r *Registry) forgetRoleHolder(role string, revision, epoch uint64) {
	if r.roleWatcher == nil {
		return
	}
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleHolders.Evict(r.roleWatcher, epoch, role, revision+1)
}

// roleViewEpoch is the epoch a claim write through the role handle carries, and 0 when no watcher
// follows the claims, which only a registry a unit test built leaves: such a write reaches no
// view (setOwnRoleHolder, forgetRoleHolder).
func (r *Registry) roleViewEpoch() uint64 {
	if r.roleWatcher == nil {
		return 0
	}
	_, epoch := r.roleWatcher.Handle()
	return epoch
}

// HolderEpochs is the holder epoch a holder's request states for each role it acts on, keyed by
// the role's claim key (RoleClaimKeyOf): the epoch of the claim its holder was granted
// (RoleClaim.HolderEpoch). POST /v1/interests/subscribe states it for the renewal
// (RenewRoleClaims) and POST /v1/interests/unsubscribe for the release and the hand-back
// (RoleReleaseAuthority.HolderEpochs). An effect on a role named here is refused where the claim
// its conditional write would be made over carries a later epoch (roleClaimWrite.stated), and a
// role not named here gets the effect's own checks alone. An epoch of 0 is none, since a holder
// epoch is never 0: a role mapped to 0 is a role not named here. Nil names none.
type HolderEpochs map[string]uint64

// HolderShown reports whether the request that states holder epochs may learn of the claim
// holderSessionID holds: an edge listener shows a request only the holders its scope shows, and
// any other listener shows a broker token only the holders its private rule does not hide. A
// stated epoch is weighed only against a claim whose holder it shows, since a refusal as
// superseded, or none, tells the request whether that claim's epoch is later than the one it
// stated. A holder it cannot tell it may show, a read that did not answer among them, is one it
// does not show: the effect then gets its own checks alone, which over another session's claim
// write nothing and fail nothing. Nil shows every holder.
type HolderShown func(ctx context.Context, holderSessionID string) bool

// of is the statement e makes for role, weighed against the claims whose holder shown shows: the
// zero statement where e names none for role or maps it to 0, which states no epoch since a holder
// epoch is never 0.
func (e HolderEpochs) of(role string, shown HolderShown) roleEpochStatement {
	epoch := e[role]
	return roleEpochStatement{epoch: epoch, named: epoch != 0, shown: shown}
}

// roleEpochStatement is the holder epoch one effect states for the one role it acts on
// (HolderEpochs.of). named is whether it states one at all: an effect that states none decides
// on a direct read of the claim and is never refused as superseded. shown is whose claims the
// statement is weighed against (HolderShown).
type roleEpochStatement struct {
	epoch uint64
	named bool
	shown HolderShown
}

// supersededBy reports whether claim carries a later holder epoch than the one this statement
// states, which makes the effect a former holder's: only a change of holder raises the epoch. A
// stated epoch equal to the claim's or above it, one stated over a claim that carries none
// (RoleClaim.HolderEpoch 0, granted by the build before the holder epoch), and no statement at
// all are not superseded, and get the effect's own checks. Neither is a claim whose holder the
// statement's shown does not show: it gets the effect's own checks too, as with no statement, so
// the answer says nothing of its epoch. shown is asked only of a claim that would otherwise
// supersede the statement.
func (s roleEpochStatement) supersededBy(ctx context.Context, claim RoleClaim) bool {
	return s.named && s.epoch < claim.HolderEpoch() && (s.shown == nil || s.shown(ctx, claim.HolderSessionID))
}

// readClaim reads role's claim as an effect making this statement decides on it: from the role
// bucket stream's leader where the effect states an epoch (RoleClaimFromLeader), since a direct
// get can answer a copy that still holds a delete marker or the former holder's claim, and a
// direct get (RoleClaim) where it states none.
func (s roleEpochStatement) readClaim(ctx context.Context, r *Registry, role string) (RoleClaim, error) {
	if s.named {
		return r.RoleClaimFromLeader(ctx, role)
	}
	return r.RoleClaim(ctx, role)
}

// roleClaimWrite is one conditional write of one role's claim, as its caller means it: which
// records the write may be made over, the write itself, and what the view owes a write that
// landed. Three callers make such a write - the release's delete (releaseReadRoleClaim), the
// hand-back's mark (markRoleClaimHandedBack) and the renewal (renewRoleClaim) - and what they
// share is the protocol, not the meaning: the bounded call, the bucket's answers read one way,
// the bounded re-read, and the bound on attempts. writeRoleClaim runs that, each caller states
// the rest here, and nothing is flattened: a lost race means something different to each of
// them, which each says by what it does with the outcome.
type roleClaimWrite struct {
	// role is the claim's key: what the write is sent against and what a re-read reads.
	role string
	// attempts is how many conditional writes may be sent in all, counting the first. One is a
	// write that is never retried, which is what a lost race means to the renewal: the record
	// is another claimant's now, and a renewal written into it would stamp this process's
	// heartbeat on a claim it does not hold.
	attempts int
	// stated is the holder epoch the effect's request states for role (HolderEpochs), the
	// first half of the test writeRoleClaim asks before every attempt: a record whose epoch is
	// later than the stated one is refused as superseded (roleClaimWriteSuperseded) before
	// writes is asked, and a statement makes every re-read the effect decides on a read of the
	// role bucket stream's leader (roleEpochStatement.readClaim). The zero statement refuses
	// nothing and re-reads with a direct get.
	stated roleEpochStatement
	// writes reports whether this write may be made over claim, the record as it was last
	// read. It is asked before every attempt, so a retry is made only over a record its caller
	// still means to write, and a caller comparing the re-read against the claim it first read
	// closes over that one.
	writes func(claim RoleClaim) bool
	// send sends the write itself, conditional on the revision claim was read at, and answers
	// the revision the record stands at after it, as the bucket's writes do; a delete answers
	// none and its caller reads the revision it deleted off claim. ctx is the context the write's
	// caller gives up at (writeRoleClaim's), which the write is sent under through the bucket
	// handle's method of its kind (bus.KeyValue.UpdateWithin, DeleteWithHeader).
	send func(ctx context.Context, claim RoleClaim) (uint64, error)
	// landed moves this registry's own copy of the role's holder to what the write left
	// (setOwnRoleHolder, forgetRoleHolder), over the claim the write was made at, the revision
	// it answered and the epoch of the handle it was sent through, read before the write.
	landed func(claim RoleClaim, revision, epoch uint64)
}

// roleClaimWriteOutcome is what one run of writeRoleClaim did to the role's record, for the
// callers that answer for each of them differently. A failure is the zero value and comes with
// the error that caused it; every other outcome carries none.
type roleClaimWriteOutcome uint8

const (
	// roleClaimWriteFailed is a bucket call that did not answer, a re-read that failed, or an
	// answer that is neither a landed write nor a lost race. Nothing was written.
	roleClaimWriteFailed roleClaimWriteOutcome = iota
	// roleClaimWriteLanded is the conditional write the bucket took; landed has been called.
	roleClaimWriteLanded
	// roleClaimWriteStood is a record this write may not be made over: the caller's own test
	// refused it, or no record claims the role at all (a zero revision), which no conditional
	// write can be made over either. The claim writeRoleClaim answers beside it is the record
	// it stopped at, which is the caller's to read.
	roleClaimWriteStood
	// roleClaimWriteMissing is a write the bucket answered nats.ErrKeyNotFound: the record was
	// gone when it arrived.
	roleClaimWriteMissing
	// roleClaimWriteRaced is every attempt lost to a write that landed since the read it was
	// conditional on (bus.IsCASConflict), the last of them at the attempt bound.
	roleClaimWriteRaced
	// roleClaimWriteSuperseded is a record whose holder epoch is later than the one the effect
	// states (roleClaimWrite.stated): before an attempt, or in the read from the bucket stream's
	// leader made once more after the last write was refused. Nothing was written, and the claim
	// writeRoleClaim answers beside it is that record.
	roleClaimWriteSuperseded
)

// writeRoleClaim sends w over claim, the record its caller read, conditional on the revision
// that read returned, and sends it again over a re-read of the record while the write loses
// that condition and w allows another attempt. Each bucket call waits no longer than ctx
// (bus.BoundedOn), and w's write is sent under it (roleClaimWrite.send), so no part of it is sent
// once ctx has ended, while the lag of a deadline's timer stays under 100 ms; a call ctx abandoned
// once sent may still land after this answer, and it is conditional on the revision it was sent
// at, so it touches no record written since - each caller says what that costs it.
//
// It answers what became of the record (roleClaimWriteOutcome), the claim it stopped at, and the
// error of a call that failed. The claim is the caller's own when nothing was re-read, and the
// re-read's record otherwise, so a caller that must weigh the record it left reads it here
// rather than reading the bucket again.
//
// An effect that states an epoch (roleClaimWrite.stated) is refused before any attempt over a
// record that carries a later one, and every re-read is the leader's. Where its last write is
// refused - the attempt bound reached on a lost compare-and-swap, or the record gone - it reads
// the claim once more from the bucket stream's leader and writes nothing: a record with a later
// epoch than the stated one is roleClaimWriteSuperseded, and any other is the outcome the write
// met, as without a statement.
func (r *Registry) writeRoleClaim(ctx context.Context, claim RoleClaim, w roleClaimWrite) (roleClaimWriteOutcome, RoleClaim, error) {
	for attempt := 1; ; attempt++ {
		if claim.Revision == 0 {
			return roleClaimWriteStood, claim, nil
		}
		if w.stated.supersededBy(ctx, claim) {
			return roleClaimWriteSuperseded, claim, nil
		}
		if !w.writes(claim) {
			return roleClaimWriteStood, claim, nil
		}
		at := claim
		epoch := r.roleViewEpoch()
		revision, answered, err := bus.BoundedOn(ctx, r.roles(), func() (uint64, error) { return w.send(ctx, at) })
		switch {
		case !answered:
			return roleClaimWriteFailed, claim, err
		case err == nil:
			w.landed(at, revision, epoch)
			return roleClaimWriteLanded, at, nil
		case errors.Is(err, nats.ErrKeyNotFound):
			return r.refusedRoleClaimWrite(ctx, w, claim, roleClaimWriteMissing)
		case !bus.IsCASConflict(err):
			return roleClaimWriteFailed, claim, err
		case attempt == w.attempts:
			return r.refusedRoleClaimWrite(ctx, w, claim, roleClaimWriteRaced)
		}
		if claim, err = w.stated.readClaim(ctx, r, w.role); err != nil {
			return roleClaimWriteFailed, claim, err
		}
	}
}

// refusedRoleClaimWrite is what writeRoleClaim answers for w's last write, refused with outcome
// over claim. An effect that states no epoch answers outcome as it stands. One that states an
// epoch reads the claim once more from the bucket stream's leader, since a direct get can still
// answer the former claim, and writes nothing: the record it reads is roleClaimWriteSuperseded
// where its epoch is later than the stated one, and outcome otherwise. A read that does not
// answer or fails fails the write, since the effect cannot tell which record refused it.
func (r *Registry) refusedRoleClaimWrite(ctx context.Context, w roleClaimWrite, claim RoleClaim, outcome roleClaimWriteOutcome) (roleClaimWriteOutcome, RoleClaim, error) {
	if !w.stated.named {
		return outcome, claim, nil
	}
	standing, err := r.RoleClaimFromLeader(ctx, w.role)
	if err != nil {
		return roleClaimWriteFailed, claim, err
	}
	if w.stated.supersededBy(ctx, standing) {
		return roleClaimWriteSuperseded, standing, nil
	}
	return outcome, claim, nil
}

// ErrRoleViewNotReady is RolesHeldBy's answer when its view of the role claims cannot be served,
// so it cannot say which roles a session holds: the watcher has not completed a read of the bucket,
// its copy has not followed the bucket for longer than the stale bound
// (kvwatch.Watcher.Servable), the watcher has ended and not been replaced, or no watcher follows
// the claims. It is a read that did not answer, never the answer that a session holds no roles.
var ErrRoleViewNotReady = errors.New("the role claim view cannot be served")

// RolesHeldBy returns the roles whose claims name sessionID, sorted, from the role claim
// watcher's copy of the bucket, so it makes no bucket call. A session holds a role exactly when
// the role's claim names it; its interest record's topics say nothing about that. It answers only
// while that copy can be served (kvwatch.Watcher.Servable): a read of the bucket has completed and
// the copy follows it, or stopped following it no longer ago than the stale bound. Otherwise it
// returns ErrRoleViewNotReady, wrapped, with the reason RoleViewErr gives, the one test of the
// view's state, which /healthz makes too. A read whose scan timed out is read again by the
// watcher itself, so a view it refuses becomes servable without a Rewatch.
//
// The copy keeps every holder through a read and removes the ones the read found no evidence of
// only once it completes (roleCache), so a read of it during a refill answers the copy it had, not
// a part of the bucket, and no answer is ever a session's roles stripped by a read in flight.
func (r *Registry) RolesHeldBy(sessionID string) ([]string, error) {
	if err := r.RoleViewErr(); err != nil {
		return nil, err
	}
	roles := []string{}
	r.holdersMu.RLock()
	for role, holder := range r.roleHolders.All() {
		if holder == sessionID {
			roles = append(roles, role)
		}
	}
	r.holdersMu.RUnlock()
	sort.Strings(roles)
	return roles, nil
}

// RolesBySession is RolesHeldBy for every session at once: each holder's roles, sorted, read in
// one pass over the claim copy under one lock, for a caller that would otherwise ask per row
// (GET /v1/sessions, whose answer carries every listed session's roles). It refuses on the same
// terms, and a session no claim names is simply absent from the map, which a caller reads as no
// roles.
func (r *Registry) RolesBySession() (map[string][]string, error) {
	return r.rolesBySession(nil)
}

// RolesOf returns the same cached claims as RolesBySession, grouped and sorted for the named
// holders alone. It refuses on the same terms and omits sessions with no claims.
func (r *Registry) RolesOf(ids []string) (map[string][]string, error) {
	only := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		only[id] = struct{}{}
	}
	return r.rolesBySession(only)
}

// rolesBySession reads the claim copy once, collecting roles only for holders in only, or all
// holders when only is nil.
func (r *Registry) rolesBySession(only map[string]struct{}) (map[string][]string, error) {
	if err := r.RoleViewErr(); err != nil {
		return nil, err
	}
	held := map[string][]string{}
	r.holdersMu.RLock()
	for role, holder := range r.roleHolders.All() {
		if only != nil {
			if _, named := only[holder]; !named {
				continue
			}
		}
		held[holder] = append(held[holder], role)
	}
	r.holdersMu.RUnlock()
	for _, roles := range held {
		sort.Strings(roles)
	}
	return held, nil
}

// RoleViewErr is nil while the role claim view would answer a read, and otherwise the wrapped
// ErrRoleViewNotReady that RolesHeldBy refuses that read with, naming the same reason: it is the
// one test of the view's state, so a report that the view answers and a read it refuses can never
// disagree. It makes no bucket call, so a caller reports the view without waiting on the bus.
//
// /healthz reports it as a degraded dependency, and it is deliberately not part of Ping or
// WatchErr: those feed the listener's self-health monitor, which restarts the listener over a
// terminal failure that survives its recovery attempts, and no rebuild completes a read the
// bucket keeps timing out on. What does complete it is the role claim watcher's own re-read,
// which needs nothing from the listener.
func (r *Registry) RoleViewErr() error {
	if r.roleWatcher == nil {
		return fmt.Errorf("%w: no watcher follows the role claims", ErrRoleViewNotReady)
	}
	if err := r.roleWatcher.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrRoleViewNotReady, err)
	}
	if err := r.roleWatcher.Servable(); err != nil {
		return fmt.Errorf("%w: %w", ErrRoleViewNotReady, err)
	}
	return nil
}

// ErrRoleHeld reports a soft claim that found the role held by another session.
// The holder is carried on the error so callers can report who has it.
type ErrRoleHeld struct {
	Role        string
	Holder      string
	HolderEpoch uint64
}

func (e *ErrRoleHeld) Error() string {
	return fmt.Sprintf("role %s is held by %s", e.Role, e.Holder)
}

// ErrRoleClaimRevisionMismatch reports a conditional claim the role bucket did not hold the
// revision for: the caller named the revision it had read the role's claim at
// (SetRoleWithPrevious's ifClaimRevision) and the bucket holds another one, either when the claim
// was read or by the time its conditional write reached the bucket. Expected is the revision the
// caller named, Actual the revision the bucket holds as this call last read it - zero on either
// side names no claim record at all - and Holder the session the stored claim names, empty when
// there is none. No claim record was written: the role is left exactly as the claim that stands
// left it, and a claim that lost the write's compare-and-swap rolled its own topic back unless
// the winning claim names the claimant itself.
//
// The two revisions are equal only for a claim whose write lost its compare-and-swap and whose
// read after that, from the role bucket stream's leader once it holds a record past the one the
// write was conditional on (readRoleRecordPastFromLeader), found the revision the claim required:
// 0, when a claim landed after this claim's read and was released before the read after it, so
// the role has no claim record again but its key a newer entry than the one the write was
// conditional on (readRoleRecordFromLeader). Error then says the write lost, rather than naming
// one revision twice as the one held and the one required.
type ErrRoleClaimRevisionMismatch struct {
	Role        string
	Expected    uint64
	Actual      uint64
	Holder      string
	HolderEpoch uint64
}

func (e *ErrRoleClaimRevisionMismatch) Error() string {
	if e.Actual == e.Expected {
		return fmt.Sprintf("role %s's claim changed after this claim read it at revision %d: its conditional write lost to a write that landed since", e.Role, e.Expected)
	}
	return fmt.Sprintf("role %s's claim is at revision %d, not the %d this claim required", e.Role, e.Actual, e.Expected)
}

// RoleClaim reads role's claim from the bucket, waiting no longer than ctx (bus.BoundedOn). The
// claim it returns carries the entry's revision (RoleClaim.Revision), which is what a conditional
// claim compares against and what GET /v1/roles/<role> reports as claim_revision, and the time
// the entry was stored (RoleClaim.Created), which is what a claim's grace is weighed by; a role
// with no claim record returns a zero claim without an error, so a zero revision names a role no
// record claims, and a JSON record that is not a claim returns ErrMalformedRoleClaim. A value
// that is not JSON is read as an earlier build's bare holder id (DecodeRoleClaim), not as
// malformed, unless it is empty or blank, which names no holder and returns ErrMalformedRoleClaim.
//
// Those two are the whole of what the entry the read answered says beyond the claim itself,
// which is why this hands back no entry: a caller testing whether the bucket holds a record for
// the role reads claim.Revision == 0, and one writing conditionally over the record it read names
// claim.Revision, as releaseReadRoleClaim already does.
func (r *Registry) RoleClaim(ctx context.Context, role string) (RoleClaim, error) {
	roles := r.roles()
	entry, answered, err := bus.BoundedOn(ctx, roles, func() (nats.KeyValueEntry, error) { return roles.Get(role) })
	if !answered {
		return RoleClaim{}, fmt.Errorf("read role %s's claim: %w", role, err)
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		return RoleClaim{}, nil
	}
	if err != nil {
		return RoleClaim{}, err
	}
	return decodeReadRoleClaim(entry)
}

// decodeReadRoleClaim is the claim entry holds, stamped with the entry's revision and the time it
// was stored (RoleClaim.Revision, RoleClaim.Created).
func decodeReadRoleClaim(entry nats.KeyValueEntry) (RoleClaim, error) {
	claim, err := DecodeRoleClaim(entry.Value())
	if err != nil {
		return RoleClaim{}, err
	}
	claim.Revision, claim.Created = entry.Revision(), entry.Created()
	return claim, nil
}

// RoleClaimFromLeader reads role's claim as RoleClaim does, from the role bucket stream's leader
// (bus.KeyValue.ReadFromLeader) rather than by a direct get, which on a replicated bucket any copy
// near enough to current answers: a copy that has not applied a takeover answers the previous
// holder's claim. It is the read for a decision a stale claim would get wrong for good, such as the
// session relay's judgement of whether a role message still belongs to the session it was stored
// for. A role with no claim, or a delete or purge marker, is the zero claim without an error; a
// message the server wrote under the role's key is ErrMalformedRoleClaim, as a value no claim
// decodes from is.
//
// The read is bounded by its connection as RoleClaim's direct get is (bus.BoundedOn): one whose
// connection is lost before the leader answers fails at the drop with
// bus.ErrRequestLostWithConnection rather than waiting out ctx, since nats.go fails no request its
// connection drops. A read that did not answer is an error, never the zero claim of a role no
// record claims.
func (r *Registry) RoleClaimFromLeader(ctx context.Context, role string) (RoleClaim, error) {
	claim, _, _, err := r.readRoleRecordFromLeader(ctx, role)
	return claim, err
}

// readRoleRecordFromLeader reads role's newest message from the role bucket
// stream's leader and returns the standing claim (zero when absent or a delete
// or purge marker), the revision the next conditional Update must name (0 when
// absent, the marker's revision for a marker, or the claim's revision for a
// put), and floorEpoch (the claim's epochFloor, or Envoy-Holder-Epoch from a
// marker, else 0). It is the read SetRoleWithPrevious writes a claim over, its
// first try and each try after a conflict alike, so that write lands only over
// the very message read. The claim keeps every key this build does not know
// (DecodeRoleClaim), which the claim written over it carries on, and hides the
// marker: its zero Revision is what a caller reading the role compares
// (IfClaimRevision).
//
// The leader read waits within ctx itself, so when ctx ends it can answer ctx's end at the very
// moment BoundedOn gives the read up. Either way the read was abandoned at ctx's end, and either
// way its error is "read role <role>'s claim: " and ctx's error, the leader read's own naming of
// that end dropped; a read BoundedOn gave up keeps BoundedOn's error, which names a reconnect or a
// lost connection where one ended it, and a read that answered anything else keeps that answer.
func (r *Registry) readRoleRecordFromLeader(ctx context.Context, role string) (claim RoleClaim, writeRev uint64, floorEpoch uint64, err error) {
	roles := r.roles()
	leader, answered, err := bus.BoundedOn(ctx, roles, func() (bus.LeaderEntry, error) { return roles.ReadFromLeader(ctx, role) })
	switch {
	case answered && ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", role, ctx.Err())
	case !answered, err != nil:
		return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", role, err)
	case leader.Kind == bus.LeaderAbsent:
		return RoleClaim{}, 0, 0, nil
	case leader.Kind == bus.LeaderMarker:
		return RoleClaim{}, leader.Revision, parseHeaderEpoch(leader.Header), nil
	case leader.Kind == bus.LeaderServerWritten:
		return RoleClaim{}, 0, 0, fmt.Errorf("%w: role %s's key holds a message the server wrote", ErrMalformedRoleClaim, role)
	}
	claim, err = DecodeRoleClaim(leader.Value)
	if err != nil {
		return RoleClaim{}, 0, 0, err
	}
	claim.Revision = leader.Revision
	return claim, leader.Revision, claim.epochFloor(), nil
}

// readRoleRecordPastFromLeader is readRoleRecordFromLeader for a claim whose conditional write at
// writeRev lost its compare-and-swap (bus.IsCASConflict): it reads role's newest message from the
// role bucket stream's leader until that message is another than the one at writeRev, so the
// record it answers is the write that won or one written after it. The leader of a bucket of more
// than one copy refuses a conditional write while another write of the same key is still being
// replicated (JetStream's wrong last sequence, 10164), and stores that other write only once a
// quorum holds it, so a read made at once after such a refusal can still answer the very record
// the refused write was conditional on: a claim that lost to another claimant would then name the
// holder both had read, which no longer stands. A refusal over a record already replaced (10071)
// comes after the leader stored the write that won, and its first read answers that write. Between
// two reads that answer the record at writeRev it pauses a millisecond on the real clock, so it does
// not spin on the leader while the winning write is replicated. Each read and each pause waits no
// longer than ctx, and the first read that fails, or ctx's end in a pause, ends the wait with its
// error.
func (r *Registry) readRoleRecordPastFromLeader(ctx context.Context, role string, writeRev uint64) (RoleClaim, uint64, uint64, error) {
	for {
		claim, revision, floorEpoch, err := r.readRoleRecordFromLeader(ctx, role)
		if err != nil || revision != writeRev {
			return claim, revision, floorEpoch, err
		}
		if err := clock.Real().Sleep(ctx, roleEpochWaitMin); err != nil {
			return RoleClaim{}, 0, 0, fmt.Errorf("read role %s's claim: %w", role, err)
		}
	}
}

// RoleHolder returns the authoritative session ID for role, read with no deadline of its own. Only
// tests call it, to read what a claim left behind; the listener reads RoleClaim within a deadline,
// its routes and its role lane through the one resolution (roles.ResolveHolder, internal/roles)
// and its kept lane directly. An unclaimed role returns an empty holder without an error.
func (r *Registry) RoleHolder(role string) (string, error) {
	claim, err := r.RoleClaim(context.Background(), role)
	if err != nil {
		return "", err
	}
	return claim.HolderSessionID, nil
}
