package store

import (
	"cmp"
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
	"sync"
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
// ExpiredRoleClaimRetained a claim left standing, either for the restart grace of a listener
// that has just opened (sessionTTL) or by a delete that failed, which the error beside it names.
type ExpiredRoleClaimRelease uint8

const (
	ExpiredRoleClaimReleased ExpiredRoleClaimRelease = iota
	ExpiredRoleClaimMissing
	ExpiredRoleClaimSuperseded
	ExpiredRoleClaimRetained
)

// roleRevisions reads the revision of every role claim kv holds, for the grace a restored claim's
// holder gets to register again: one run of the role claim scan Open makes (scanRoleClaims). It
// takes them from one scan over the bucket's existing keys (kvwatch.ScanExistingKeys), the way the
// interest, session and CI caches read theirs, so readiness costs one pass over the bucket rather
// than a round trip per stored claim. Each run starts from an empty result, so a claim an earlier
// run read reaches the start only if this run reads it too. A claim whose key this build cannot
// read gets a revision here where the scan's watch delivers it; it still gets no grace, because the
// grace is read by releaseReadExpiredRoleClaim, the only reader of these revisions, over a claim its
// caller has read from the bucket, and no caller can read that one. Where the watch left such a key
// out, the scan cannot read it from the stream's leader, and the run fails.
//
// A snapshot short of the bucket is missing claims that are in it, and each one it misses is a
// restored holder that loses its grace and is released a session TTL early, so an incomplete run
// returns an error and no revisions. A run that delivers nothing for idle is one, and so is one
// whose ctx ended, which is how scanRoleClaims ends a run, and one whose watch could not be made.
// Every error it returns names the role claim scan (roleClaimScanName): kvwatch.ScanExistingKeys
// puts that name at the head of each error of its reads of the bucket's stream and of a watch it
// made, and returns the error of a watch it could not make as nats.go gave it, which this names.
// Beside the revisions it returns what the scan delivered (kvwatch.KeyScan), whose count of delete
// markers the log line of the run Open keeps carries. The run's idle bound runs on idleClock, the
// scan's (roleScanSeams.clock). handed, which only this package's tests set (roleScanSeams), is
// called after each claim the run is handed with how many it has been handed so far.
func roleRevisions(ctx context.Context, kv bus.KeyValue, idle time.Duration, idleClock clock.Clock, log *slog.Logger, handed func(claims int)) (map[string]uint64, kvwatch.KeyScan, error) {
	revisions := map[string]uint64{}
	claims := 0
	scan, err := kvwatch.ScanExistingKeysOn(ctx, kv, jetstream.AllKeys, roleClaimScanName, idle, idleClock, log, func(entry kvwatch.Entry) error {
		revisions[entry.Key] = entry.Revision
		claims++
		if handed != nil {
			handed(claims)
		}
		return nil
	}, kvwatch.ScanMetaOnly())
	if err != nil {
		if !strings.HasPrefix(err.Error(), roleClaimScanName+": ") {
			err = fmt.Errorf("%s: the bucket's watch could not be made: %w", roleClaimScanName, err)
		}
		return nil, kvwatch.KeyScan{}, err
	}
	return revisions, scan, nil
}

// roleClaimScanName is the name every error of the role claim scan begins with, so the listener's
// exit on a failed start says which read of the start failed.
const roleClaimScanName = "role claim scan"

// roleScanSeams are the role claim scan's test seams (scanRoleClaims), each nil, and so off,
// unless this package's tests set them through Open's options (withRoleScanSeams, in
// role_claim_scan_test.go). The listener and every other caller of Open set none.
type roleScanSeams struct {
	// clock is the clock the scan's three timers run on and its readings of the time are taken
	// from: its deadline (roleClaimScanDeadline), its poll of the connection (roleClaimScanPoll,
	// readConn) and the idle bound of each run (roleRevisions). nil is clock.Real(). A test hands a
	// clocktest fake and moves it past each timer once the scan has armed it, so it reads the
	// scan's bounds on the fake rather than wait them out.
	clock clock.Clock
	// watch wraps the role claim bucket's handle every run reads, so a test paces or stalls the
	// runs' watches.
	watch func(bus.KeyValue) bus.KeyValue
	// run is called as each run starts, with the run's number, the first run's 1, and the scan's
	// start (roleClaimScan.started), the one clock read its deadline is roleClaimScanDeadline
	// after, so a test measures the scan's bounds from that read rather than from a read of its
	// own, which comes later.
	run func(n int, started time.Time)
	// handed is called on a run's own goroutine after each claim the run is handed, with the run's
	// number and how many claims it has been handed, so a test acts at a point of a run. A run the
	// scan ended can still call it until that run's own scan returns (roleClaimScan.run).
	handed func(run, claims int)
	// noticed is called on the scan's goroutine when the scan first takes run n, while it is in
	// progress, for one the connection left its server or reconnected during.
	noticed func(run int)
}

// The role claim scan's bounds (scanRoleClaims). roleClaimScanRuns is the most runs it makes.
// roleClaimScanDeadline, counted from the first run's start, bounds the path a reconnect takes: a
// wait for the connection, and a run during which the connection left its server or reconnected.
// It is 37 times the slowest whole scan of the deployment's bucket measured on 2026-11-22 (1,863 ms
// for 17,454 entries), so it holds four such runs and the waits between them. roleClaimScanPoll is
// how often the scan reads the connection (readConn), well inside the second in which it must
// notice a reconnect while nothing holds the connection's lock; the connection's own notices
// (followConn) are what it notices one by while a handshake holds it.
const (
	roleClaimScanRuns     = 4
	roleClaimScanDeadline = 70 * time.Second
	roleClaimScanPoll     = 250 * time.Millisecond
)

// errRoleClaimScanDeadline is what a start fails with when the role claim scan's deadline
// (roleClaimScanDeadline) ends it: a wait for the connection still under way there, or a run that
// the connection left its server or reconnected during and that no run read the whole bucket after
// by then.
var errRoleClaimScanDeadline = errors.New("the scan's deadline passed")

// errRoleClaimScanLateReconnect is what a start fails with when the connection left its server or
// reconnected during a run of the role claim scan after its deadline: the scan ends that run at
// once and makes no other.
var errRoleClaimScanLateReconnect = errors.New("the NATS connection reconnected, or began to, after the scan's deadline")

// scanRoleClaims is the role claim scan Open makes once it has opened the buckets: the revision of
// each role claim, read by runs of roleRevisions over kv through conn, the connection Open was
// given. The scan that failed the webhook listener's start on 2026-11-22 met a reconnect: the
// Service in front of the hub switched the connection to another server a second in, and no further
// entry came before the idle bound. A run that spans a reconnect is not shown to have read the
// whole bucket, complete or not: either the idle bound fires first, or nats.go's activity check
// makes the watch's ordered consumer again at the next stream sequence on whatever server the
// connection now reaches (nats.go v1.55.0 js.go, activityCheck), where that sequence need not name
// the same entry. So such a run is made again, rather than trusted or failed.
//
// A reconnect is a rise in the connection's own count of reconnects (nats.Conn.Stats), which the
// scan reads with the connection's status before each run, after it, and every roleClaimScanPoll
// while it is in progress (readConn). Each of those readings waits on the connection's lock, and
// nats.go holds that lock through a reconnect attempt's dial and handshake (nats.go v1.55.0
// doReconnect), so behind a server that does not answer the handshake no reading comes for as long
// as the connection's Timeout, 5 s for a bus client. So the scan also takes the connection's own
// notices of its status (nats.Conn.StatusChanged, followConn), which nats.go sends without
// waiting, and which reach the scan whatever holds the lock: a notice that the connection has left
// its server (RECONNECTING or DISCONNECTED) during a run counts as a reconnect of that run, since
// the run either ends while the connection is not connected or spans the reconnect that follows,
// and either makes it again. So the scan notices a reconnect during a run within a second, before
// nats.go even raises the count. nats.go raises the count once a reconnect's TCP connection
// succeeds, before its handshake, so a rise is judged together with the status. What ends a run
// decides what follows, in this order:
//
//   - On a closed connection the start fails: a closed connection never reconnects, and the bus
//     client's replacement of one (bus.Client) is a new *nats.Conn, not a reconnect of this one.
//   - A run that ended, complete or not, while the connection was not connected makes the scan
//     wait for it to be connected again (awaitConnected), and then run again.
//   - A run during which the connection left its server or reconnected, or that began while it
//     was not connected, is made again.
//   - A run that ended incomplete, with no reconnect and the connection connected, fails the start
//     with its own error, as the scan did when it made one run only.
//   - A run that ended complete, with no reconnect and the connection connected, gives the start
//     its revisions, and its size is what the restore's log line gives.
//
// Each run starts from an empty result (roleRevisions), and the scan makes at most
// roleClaimScanRuns: a last run it does not keep fails the start. The path a reconnect takes ends
// roleClaimScanDeadline after the first run started: a wait for the connection ends there, and so
// does a run in progress during which the connection has already left its server or reconnected,
// each failing the start (errRoleClaimScanDeadline). A run with no reconnect so far goes on with
// the idle bound alone, as the scan's one run did before; if the connection leaves its server or
// reconnects during it after the deadline, the scan ends it at once and the start fails
// (errRoleClaimScanLateReconnect). So a run that meets no reconnect, on a connection that stays
// connected, keeps the idle bound and no other however long it lasts, and the reconnect path ends
// within roleClaimScanDeadline of the first run's start, or within a second of a reconnect after
// it. Every error it returns names the role claim scan.
func scanRoleClaims(conn *nats.Conn, kv bus.KeyValue, idle time.Duration, log *slog.Logger, seams roleScanSeams) (map[string]uint64, error) {
	if seams.watch != nil {
		kv = seams.watch(kv)
	}
	c := cmp.Or[clock.Clock](seams.clock, clock.Real())
	// The notices are followed before the first reading, so no change between the two is missed.
	changes, unfollow := followConn(conn)
	defer unfollow()
	stop := make(chan struct{})
	defer close(stop)
	scan := &roleClaimScan{kv: kv, idle: idle, clock: c, log: log, seams: seams, readings: readConn(conn, c, stop), changes: changes}
	before := <-scan.readings
	scan.started = c.Now()
	scan.deadline = scan.started.Add(roleClaimScanDeadline)
	for n := 1; ; n++ {
		run, err := scan.run(n, before)
		if err != nil {
			return nil, err
		}
		var again string
		switch {
		case run.after.status == nats.CLOSED:
			return nil, roleClaimScanClosed(n, run.err)
		case run.after.status != nats.CONNECTED:
			again = "the run ended while the NATS connection was not connected"
		case !run.reconnected.IsZero():
			again = "the NATS connection left its server or reconnected while the run was in progress"
		case run.err != nil:
			return nil, run.err
		default:
			log.Info("restored role claims", slog.Int("restored", len(run.revisions)), slog.Int("delete_markers", run.scan.Markers))
			return run.revisions, nil
		}
		if n == roleClaimScanRuns {
			if run.err != nil {
				return nil, fmt.Errorf("role claim scan: none of its %d runs ended complete with no reconnect of the NATS connection; in the last, %s: %w", roleClaimScanRuns, again, run.err)
			}
			return nil, fmt.Errorf("role claim scan: none of its %d runs ended complete with no reconnect of the NATS connection; in the last, %s", roleClaimScanRuns, again)
		}
		if !run.reconnected.IsZero() && !run.reconnected.Before(scan.deadline) {
			return nil, scan.lateReconnect(n)
		}
		before = run.after
		if run.after.status != nats.CONNECTED {
			if before, err = scan.awaitConnected(n); err != nil {
				return nil, err
			}
		} else if !c.Now().Before(scan.deadline) {
			return nil, scan.spannedPastDeadline(n)
		}
		attrs := []any{slog.Int("run", n), slog.String("reason", again)}
		if run.err != nil {
			attrs = append(attrs, slog.String("error", run.err.Error()))
		}
		log.Warn("the role claim scan runs again", attrs...)
	}
}

// roleClaimScan is one role claim scan across its runs (scanRoleClaims).
type roleClaimScan struct {
	kv   bus.KeyValue
	idle time.Duration
	// clock is what the scan's timers run on and its readings of the time are taken from
	// (roleScanSeams.clock): clock.Real() unless a test hands it a fake.
	clock clock.Clock
	log   *slog.Logger
	seams roleScanSeams
	// readings carries the readings of the connection readConn takes, one every roleClaimScanPoll.
	readings <-chan connReading
	// changes is what the connection's own notices of its status have said (followConn).
	changes *connChanges
	// started is the first run's start: the scan's one clock read for its bounds.
	started time.Time
	// deadline is roleClaimScanDeadline after started.
	deadline time.Time
}

// roleClaimRun is how one run of the scan ended: the run's own result, the first reading of the
// connection begun after the run ended, and when the scan first saw the connection leave its server
// or reconnect while the run was in progress, zero when it saw neither.
type roleClaimRun struct {
	revisions   map[string]uint64
	scan        kvwatch.KeyScan
	err         error
	after       connReading
	reconnected time.Time
}

// run makes run n of the scan, starting from before, the reading of the connection the run starts
// from, and returns how it ended (roleClaimRun). The scan ends a run itself in three cases only, and
// returns the start's error for it: a closed connection, which no run can read through; the
// deadline, when the connection has already left its server or reconnected during the run; and
// either of those after the deadline, as soon as a notice or a reading shows it. A run the scan ends
// returns at once: the run's own goroutine ends once its scan has returned, and the scan's
// retirement stops the run's watch on a goroutine of its own (end). A run that begins while the
// connection is not connected is taken for one a reconnect spans, since the reconnect that ends
// that state can raise the count before the run starts.
func (s *roleClaimScan) run(n int, before connReading) (roleClaimRun, error) {
	if s.seams.run != nil {
		s.seams.run(n, s.started)
	}
	var handed func(int)
	if s.seams.handed != nil {
		handed = func(claims int) { s.seams.handed(n, claims) }
	}
	left, _ := s.changes.read()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan roleClaimRun, 1)
	go func() {
		revisions, scan, err := roleRevisions(ctx, s.kv, s.idle, s.clock, s.log, handed)
		ended <- roleClaimRun{revisions: revisions, scan: scan, err: err}
	}()
	// end ends the run in progress with err, the start's error, and returns at once. Cancelling ctx
	// ends the run's scan, which returns without waiting for its watch's stop: the scan's
	// retirement stops and drains the watch on a goroutine of its own (kvwatch.ScanExistingKeys),
	// and that stop unsubscribes through the connection, so it waits on the connection's lock,
	// which nats.go holds through a reconnect's dial and handshake, each up to the connection's
	// Timeout. The run's goroutine ends once its scan has returned, handing its result to ended,
	// which holds one and which nothing reads any more, so the start fails when the scan says it
	// does, not when a handshake lets the lock go.
	end := func(err error) (roleClaimRun, error) {
		cancel()
		return roleClaimRun{}, err
	}
	var reconnected time.Time
	// spanned records that the connection left its server or reconnected during the run, and
	// reports whether that came after the deadline.
	spanned := func() bool {
		reconnected = s.clock.Now()
		if s.seams.noticed != nil {
			s.seams.noticed(n)
		}
		return !reconnected.Before(s.deadline)
	}
	if before.status != nats.CONNECTED {
		spanned()
	}
	deadline := s.clock.NewTimer(s.deadline.Sub(s.clock.Now()))
	defer deadline.Stop()
	for {
		select {
		case run := <-ended:
			run.reconnected = reconnected
			return s.after(n, before, run)
		case <-s.changes.changed:
			now, closed := s.changes.read()
			if closed {
				return end(roleClaimScanClosed(n, nil))
			}
			if !reconnected.IsZero() || now == left {
				continue
			}
			if spanned() {
				return end(s.lateReconnect(n))
			}
		case reading := <-s.readings:
			if reading.status == nats.CLOSED {
				return end(roleClaimScanClosed(n, nil))
			}
			if !reconnected.IsZero() || reading.reconnects <= before.reconnects {
				continue
			}
			if spanned() {
				return end(s.lateReconnect(n))
			}
		case <-deadline.C():
			if !reconnected.IsZero() {
				return end(s.spannedPastDeadline(n))
			}
		}
	}
}

// after completes run, which has just ended: it waits for the first reading of the connection
// begun after the run ended, which decides what follows, and records a reconnect that reading or
// any before it shows. A run the connection left its server or reconnected during is held to the
// deadline while it waits, since a reading waits on the connection's lock, which nats.go holds
// through a dial and a handshake; a notice that the connection closed ends the wait at once.
func (s *roleClaimScan) after(n int, before connReading, run roleClaimRun) (roleClaimRun, error) {
	endedAt := s.clock.Now()
	var deadline <-chan time.Time
	if !run.reconnected.IsZero() {
		timer := s.clock.NewTimer(s.deadline.Sub(s.clock.Now()))
		defer timer.Stop()
		deadline = timer.C()
	}
	for {
		select {
		case reading := <-s.readings:
			if run.reconnected.IsZero() && reading.reconnects > before.reconnects {
				run.reconnected = s.clock.Now()
			}
			if reading.at.Before(endedAt) {
				continue
			}
			run.after = reading
			return run, nil
		case <-s.changes.changed:
			if _, closed := s.changes.read(); closed {
				return roleClaimRun{}, roleClaimScanClosed(n, run.err)
			}
		case <-deadline:
			return roleClaimRun{}, s.spannedPastDeadline(n)
		}
	}
}

// awaitConnected waits, after run n ended while the connection was not connected, for a reading
// that shows it connected again, which the next run starts from, until the deadline. A notice that
// the connection closed ends the wait at once.
func (s *roleClaimScan) awaitConnected(n int) (connReading, error) {
	notConnected := fmt.Errorf("role claim scan: run %d ended while the NATS connection was not connected, and it was not connected again %s after the first run started: %w", n, roleClaimScanDeadline, errRoleClaimScanDeadline)
	deadline := s.clock.NewTimer(s.deadline.Sub(s.clock.Now()))
	defer deadline.Stop()
	for {
		select {
		case reading := <-s.readings:
			switch {
			case reading.status == nats.CLOSED:
				return connReading{}, roleClaimScanClosed(n, nil)
			case !s.clock.Now().Before(s.deadline):
				return connReading{}, notConnected
			case reading.status == nats.CONNECTED:
				return reading, nil
			}
		case <-s.changes.changed:
			if _, closed := s.changes.read(); closed {
				return connReading{}, roleClaimScanClosed(n, nil)
			}
		case <-deadline.C():
			return connReading{}, notConnected
		}
	}
}

// spannedPastDeadline is the error of a start whose run n the connection left its server or
// reconnected during, and whose deadline came before any run read the whole bucket.
func (s *roleClaimScan) spannedPastDeadline(n int) error {
	return fmt.Errorf("role claim scan: the NATS connection left its server or reconnected during run %d, and no run had read the whole bucket %s after the first run started: %w", n, roleClaimScanDeadline, errRoleClaimScanDeadline)
}

// lateReconnect is the error of a start whose connection left its server or reconnected during run
// n after the deadline: the scan ends that run at once if it is still in progress, and makes no run
// after it.
func (s *roleClaimScan) lateReconnect(n int) error {
	return fmt.Errorf("role claim scan: the NATS connection left its server or reconnected during run %d, more than %s after the first run started, and no run may follow a reconnect past the deadline: %w", n, roleClaimScanDeadline, errRoleClaimScanLateReconnect)
}

// roleClaimScanClosed is the error of a start whose connection closed during run n. runErr is the
// run's own error, when the run ended before the scan saw the close.
func roleClaimScanClosed(n int, runErr error) error {
	if runErr != nil {
		return fmt.Errorf("role claim scan: run %d ended on a closed NATS connection, which never reconnects (the run: %v): %w", n, runErr, nats.ErrConnectionClosed)
	}
	return fmt.Errorf("role claim scan: run %d ended on a closed NATS connection, which never reconnects: %w", n, nats.ErrConnectionClosed)
}

// connReading is one reading of the connection the role claim scan reads through: its status, then
// its count of reconnects (nats.Conn.Stats), read in that order, and the time the reading began,
// read on the scan's clock. nats.go raises the count before it marks a reconnected connection
// connected, so a reading that shows the connection connected shows every reconnect that completed
// before it.
type connReading struct {
	status     nats.Status
	reconnects uint64
	at         time.Time
}

// readConn reads conn every roleClaimScanPoll on c, the scan's clock, and hands each reading on,
// until stop closes. It reads on a goroutine of its own because a reading waits on the
// connection's lock, which nats.go holds through a reconnect's dial and handshake, each up to the
// connection's Timeout (5 s for a bus client): read inline, a reading could hold the scan past its
// deadline. For the same reason no reading comes while a handshake holds the lock, and the
// connection's own notices (followConn) are what the scan notices a reconnect by then. The wait
// for the next reading is a timer stopped when stop closes, so none is left armed on c after the
// scan.
func readConn(conn *nats.Conn, c clock.Clock, stop <-chan struct{}) <-chan connReading {
	readings := make(chan connReading)
	go func() {
		for {
			at := c.Now()
			status := conn.Status()
			reading := connReading{status: status, reconnects: conn.Stats().Reconnects, at: at}
			select {
			case readings <- reading:
			case <-stop:
				return
			}
			poll := c.NewTimer(roleClaimScanPoll)
			select {
			case <-poll.C():
			case <-stop:
				poll.Stop()
				return
			}
		}
	}()
	return readings
}

// connChanges is what the connection's own notices of its status have said since the role claim
// scan began to follow them (followConn): how many times it has left its server, and whether it
// has closed. changed carries a signal after each notice, so a waiter reads the two again.
type connChanges struct {
	mu      sync.Mutex
	left    int
	closed  bool
	changed chan struct{}
}

// read returns how many times the connection has left its server, and whether it has closed.
func (c *connChanges) read() (left int, closed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.left, c.closed
}

// followConn follows conn's own notices of its status for the role claim scan
// (nats.Conn.StatusChanged): that it has left its server (RECONNECTING, DISCONNECTED) and that it
// has closed (CLOSED), until the func it returns is called. nats.go sends each notice under the
// connection's lock without waiting, into a channel of ten from which a notice is dropped when it
// is full, so a notice reaches the scan while a reconnect's handshake holds that lock, which no
// reading of the connection does (readConn); a goroutine of its own takes each at once, so none
// is dropped. The listener is the scan's own: the connection's handlers (nats.Options'
// DisconnectedErrCB and the rest) are the bus client's. Registering it takes the connection's
// lock, as a reading does. Removing it does too, so that is left to a goroutine of its own: a scan
// that ends while a handshake holds the lock, as one ended by a reconnect after the deadline can,
// does not wait for that handshake.
func followConn(conn *nats.Conn) (*connChanges, func()) {
	notices := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	c := &connChanges{changed: make(chan struct{}, 1)}
	go func() {
		for status := range notices {
			c.mu.Lock()
			if status == nats.CLOSED {
				c.closed = true
			} else {
				c.left++
			}
			c.mu.Unlock()
			select {
			case c.changed <- struct{}{}:
			default:
			}
		}
	}()
	return c, func() { go conn.RemoveStatusListener(notices) }
}

// scannedRoleClaim is one role claim record as a scan of the role bucket delivered it: the key it
// is stored under, the claim decoded from its value with the entry's revision stamped on it, and
// the error DecodeRoleClaim answered, nil when the record decoded. A sweep reading from the scan
// has of each record exactly what a Get of its key gave it before - the value and the revision -
// so the decode failure travels with the record rather than failing the scan: a stored record this
// build cannot read costs its own role and no more, as it did when each key was read on its own.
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
// claim's two strings and its two numbers - which at the fleet's ~5,000 claims is under about 1 MB.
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
		claim.Revision = entry.Revision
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
// (RoleReleaseAuthority.Stated). An effect on a role named here is refused where the claim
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

// RoleRule is a caller's rule over the roles a request may hold, keyed by the role's claim key
// (RoleClaimKeyOf), and asked once for each role where that role's claim is weighed, so each answer
// is read when the effect it decides acts: holds false is a role the request may not hold, and an
// error is a rule that could not be read then, which decides nothing. A nil rule holds every role.
type RoleRule func(roleKey string) (holds bool, err error)

// refuses reports whether rule refuses the role keyed roleKey. A rule that could not be read
// refuses nothing, so an outage of it frees no claim.
func (rule RoleRule) refuses(roleKey string) bool {
	if rule == nil {
		return false
	}
	holds, err := rule(roleKey)
	return err == nil && !holds
}

// HolderStatement is a request's stated holder epochs together with the holder test they are
// weighed under, one value so that no route can state the epochs and leave the test behind. It
// holds the epochs as the caller stated them and no rule over which roles the request may hold,
// which is asked where each claim is weighed (RoleRule). The zero value states nothing.
type HolderStatement struct {
	epochs HolderEpochs
	shown  HolderShown
	// floors and refused are what a renewal earlier in the same request left (JudgedBy): floors,
	// for each role it renewed that epochs names, the holder epoch of the claim its write left;
	// refused, for each role it refused as superseded, the epoch of the claim that refused it.
	floors  map[string]uint64
	refused map[string]uint64
}

// NewHolderStatement is the statement of epochs, weighed against the claims whose holder shown
// shows; a nil shown shows every holder.
func NewHolderStatement(epochs HolderEpochs, shown HolderShown) HolderStatement {
	return HolderStatement{epochs: epochs, shown: shown}
}

// Epoch is the holder epoch s states for the role keyed roleKey, as its caller stated it, 0 for
// none.
func (s HolderStatement) Epoch(roleKey string) uint64 {
	return s.epochs[roleKey]
}

// JudgedBy is s as the request's next renewal weighs it once renewal, a renewal under s
// (Registry.RenewRoleClaims), has weighed the epochs s states. Each role renewal refused is refused
// again with the epoch renewal answered for it, and its claim is neither read nor written. Each
// role renewal renewed that s names an epoch for is weighed against the later of the stated epoch
// and the epoch of the claim renewal's write left: an adoption raises the claim's epoch past the
// one stated, so the request's own write refuses nothing it stated, while a claim granted after
// that write carries a later epoch still and is refused as superseded. Every other role s names -
// one whose renewal failed or was dropped, and one outside renewal's set - is weighed against the
// stated epoch, as under s.
func (s HolderStatement) JudgedBy(renewal RoleRenewal) HolderStatement {
	judged := HolderStatement{epochs: s.epochs, shown: s.shown}
	for role, landed := range renewal.landed {
		if s.epochs[role] == 0 {
			continue
		}
		if judged.floors == nil {
			judged.floors = make(map[string]uint64, len(renewal.landed))
		}
		judged.floors[role] = landed
	}
	if len(renewal.Superseded) > 0 {
		judged.refused = make(map[string]uint64, len(renewal.Superseded))
		for _, superseded := range renewal.Superseded {
			judged.refused[superseded.Role] = superseded.HolderEpoch
		}
	}
	return judged
}

// Refused reports whether the renewal s was judged by (JudgedBy) refused the role keyed roleKey
// as superseded: s answers that refusal again, which that renewal answered first.
func (s HolderStatement) Refused(roleKey string) bool {
	_, refused := s.refused[roleKey]
	return refused
}

// of is the statement s makes for the role keyed roleKey: the epoch it states, or the epoch a
// renewal earlier in the request left the claim at where that is later (JudgedBy), and the zero
// statement where s names none for the role or maps it to 0, which states no epoch since a holder
// epoch is never 0.
func (s HolderStatement) of(roleKey string) roleEpochStatement {
	epoch := max(s.epochs[roleKey], s.floors[roleKey])
	return roleEpochStatement{epoch: epoch, named: epoch != 0, shown: s.shown}
}

func (s HolderStatement) namedRoles() []string {
	var roles []string
	for role := range s.epochs {
		if s.of(role).named {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return roles
}

// roleEpochStatement is the holder epoch one effect weighs the claim of the one role it acts on
// against (HolderStatement.of). named is whether it states one at all: an effect that states none
// decides on a direct read of the claim and is never refused as superseded. shown travels with
// the epoch because a stated epoch is weighed only where an answer could name the claim's holder,
// so no refusal tells a session an epoch it may not see.
type roleEpochStatement struct {
	epoch uint64
	named bool
	shown HolderShown
}

// supersededBy reports whether claim carries a later holder epoch than the one this statement
// weighs it against, which makes the effect a former holder's. An epoch equal to the claim's or
// above it, one stated over a claim that carries none (RoleClaim.HolderEpoch 0, granted by the
// build before the holder epoch), and no statement at all are not superseded, and get the
// effect's own checks. Neither is a claim whose holder the statement's shown does not show: it
// gets the effect's own checks too, as with no statement, so the answer says nothing of its epoch.
// shown is asked of every claim that names a holder before the epochs are compared, so a stated
// epoch below the claim's and one above it cost the same test, and a holder test whose read
// stalls costs neither of them more than the other.
func (s roleEpochStatement) supersededBy(ctx context.Context, claim RoleClaim) bool {
	if !s.named || claim.HolderSessionID == "" {
		return false
	}
	if s.shown != nil && !s.shown(ctx, claim.HolderSessionID) {
		return false
	}
	return s.epoch < claim.HolderEpoch()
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
// claim compares against and what GET /v1/roles/<role> reports as claim_revision; a role
// with no claim record returns a zero claim without an error, so a zero revision names a role no
// record claims, and a JSON record that is not a claim returns ErrMalformedRoleClaim. A value
// that is not JSON is read as an earlier build's bare holder id (DecodeRoleClaim), not as
// malformed, unless it is empty or blank, which names no holder and returns ErrMalformedRoleClaim.
//
// That revision is the whole of what the entry the read answered says beyond the claim itself,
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

// decodeReadRoleClaim is the claim entry holds, stamped with the entry's revision
// (RoleClaim.Revision).
func decodeReadRoleClaim(entry nats.KeyValueEntry) (RoleClaim, error) {
	claim, err := DecodeRoleClaim(entry.Value())
	if err != nil {
		return RoleClaim{}, err
	}
	claim.Revision = entry.Revision()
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
