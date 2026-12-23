// The release of a session's role claims: who a release is authorised by
// (RoleReleaseAuthority), which claims it may free, the conditional delete that frees one, the
// mark it leaves on a claim it may not free (RoleClaim.HandedBack), and the two sweeps a
// deregistration releases through. It is a concern of its own, split from roles.go the way
// role_renewal.go, interest_writes.go and reaper.go are: nothing here takes a role or grants
// one, and every decision here is read off one claim record and the authority the caller
// stated - never off the session bucket, because a session id names no process and a release
// that cannot say which process it is must free nothing the live holder's process holds.

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// RoleReleaseAuthority is how a release of a session's role claims is authorised: the process
// that asked for it, or an administrator's force. Registry.Remove takes one, stated by its
// caller rather than inferred from the rest of the request, because the two routes that reach
// Remove are authorised differently and nothing in the shape of a request says which: POST
// /v1/interests/unsubscribe is a client handing back the roles its own process holds, and DELETE
// /v1/interests/<session_id> is an operator removing a session's interests whoever holds them.
//
// The zero value frees nothing, and that is the point of the type: a session id names no
// process, so a release that cannot say which process it is looks exactly like the release a
// second process that resumed a live session's id would send, and the live holder's claim is
// what that release would take.
type RoleReleaseAuthority struct {
	// ClientInstanceID is the client instance of the process asking for the release: it frees
	// the claims naming that same process (RoleClaim.ClientInstanceID), and no claim another
	// process holds - an absent instance is no match on either side, where
	// session.InstanceMatches, written for a soft claim's predecessor, admits one.
	ClientInstanceID string
	// Force frees each claim the session holds, whoever holds it, as the release read it: the
	// claim it read, through the holder's renewals and an adoption, and not a grant made after
	// its read, which it leaves standing (Registry.releaseReadRoleClaim). It is the
	// administrator's release, and DELETE /v1/interests/<session_id> is its one route: an
	// operator clearing a session's interests states no process and must still be able to free
	// the roles that session took. The release of a role an edge registration refuses
	// (ReleaseRefusedRoleClaims) uses it too: that registration is the session's own, so no
	// process of that session keeps it.
	Force bool
	// Stated is what the release's request states of the roles it acts on (HolderStatement),
	// which only POST /v1/interests/unsubscribe states. A role it states an epoch for, and Rule
	// holds, is read from the role bucket stream's leader for every decision of its release, and
	// its claim is neither freed nor marked where that claim carries a later epoch and names a
	// holder the statement's holder test shows: the release is a former holder's, refused as
	// superseded (errRoleEffectSuperseded), and the role's lane topic stays. Any other role gets
	// the release's own checks alone.
	Stated HolderStatement
	// Rule is the caller's rule over the roles the request may hold (RoleRule), nil for one that
	// holds every role, asked once for each role Stated names an epoch for, where the release
	// weighs that role's claim (statementOf).
	Rule RoleRule
	// handsBack is this release's statement that it is its caller's own hand-back of the roles
	// whose lane topics it names, so a claim it may not free is marked handed back rather than
	// left as it stands (RoleClaim.HandedBack, Registry.markRoleClaimHandedBack). It is
	// unexported because exactly one caller may decide it, Registry.Remove, which is the only
	// code that can tell a caller's own hand-back of named roles from the expansion of a
	// record a deregistration read: a release reaching this package from outside it hands
	// nothing back, whatever it carries.
	handsBack bool
}

// errRoleEffectSuperseded is the answer of an effect refused on one role because the claim its
// conditional write would be made over carries a later holder epoch than the one the request
// stated (roleClaimWriteSuperseded): a release, its hand-back's mark, or a renewal, whose answer
// carries the epoch of that claim (renewalSuperseded). Nothing of that role was written. The
// release of many roles (releaseRoleClaims, releaseAllRoleClaims) and the renewal
// (RenewRoleClaims) each read it as that role's refusal and go on to the next role, and the
// release keeps the role's lane topic. It never leaves this package, since only an effect that
// states epochs can meet it.
var errRoleEffectSuperseded = errors.New("the role's claim carries a later holder epoch than the request states")

// frees reports whether this release may delete claim, the stored claim of a role the release
// names, from the session sessionID. The claim must be that session's, and then the release must
// force it or name the very process the claim names (RoleClaim.HeldByProcess).
//
// An absent process matches nothing, on either side. A release that states no process frees no
// claim but by force, and a claim that names no process - one whose claimant stated none: a
// client of an older build, or a session pod's claim of its launch role - is freed by no release
// but the administrator's, whatever process the release states. Such a claim names no process
// a release could be weighed against, so a release from a second process that resumed its
// session's id would read exactly like its holder's own. What a hand-back that states no process
// leaves on it is the mark, as on a claim that names one (releaseReadRoleClaim), and the role
// claim reaper frees a marked claim once its renewal has lapsed; a claim nobody hands back is
// freed by that reaper once its holder's session is gone.
func (a RoleReleaseAuthority) frees(claim RoleClaim, sessionID string) bool {
	if claim.HolderSessionID != sessionID {
		return false
	}
	return a.Force || claim.HeldByProcess(a.ClientInstanceID)
}

// statementOf is the statement this release weighs role's claim under, decided once, from one ask
// of Rule: a role Stated names an epoch for is weighed as stated where Rule holds it, and with no
// statement where Rule refuses it, as a role the request may not learn the claim of. Where Rule
// could not be read the release cannot tell which of the two applies, so the role is neither freed
// nor marked, and the error wraps Rule's. A role Stated names no epoch for asks nothing.
func (a RoleReleaseAuthority) statementOf(role string) (roleEpochStatement, error) {
	stated := a.Stated.of(role)
	if !stated.named || a.Rule == nil {
		return stated, nil
	}
	holds, err := a.Rule(role)
	switch {
	case err != nil:
		return roleEpochStatement{}, fmt.Errorf("weigh the holder epoch stated for role %s: %w", DiagnosticName(role), err)
	case !holds:
		return roleEpochStatement{}, nil
	}
	return stated, nil
}

// releaseRoleClaims releases the claim of each role topic in topics, the topics a caller of
// Registry.Remove named, that release authorises (RoleReleaseAuthority.frees), and leaves every
// other topic alone (roleOfTopic): a topic that is not a role lane's, and a role name a
// subscription wildcard reaches, which names no one role to free. A deregistration names no topic
// and does not come here: the roles it releases are those its interest record and the role claim
// view name together (releaseAllRoleClaims).
// Repeated spellings of one claim use its first result, because a later rule judgement could
// otherwise release a claim this request already refused as superseded.
//
// It answers the lane topics it left standing: the ones whose claim still names sessionID and
// which this release did not free. Those are the topics Registry.Remove keeps in the session's
// interest record, because one record serves every process running under one session id and
// that topic is the interest half of a claim that still stands, written there by the grant
// (SetRoleWithPrevious): a release from a process that does not hold the claim must not take
// away the half it may not free. Every other topic named is the caller's to remove - one that
// is not a role lane's, a wildcard, a role no record claims, a role another session holds, and
// a role this release did free.
//
// It answers too the roles it refused as superseded (errRoleEffectSuperseded), sorted and
// without repeats: a role the release states an epoch for whose claim carries a later one. Each
// such role's lane topic is among the ones left standing, whoever the claim names now, since
// nothing of the role was this release's to touch.
//
// A release that is its caller's hand-back (RoleReleaseAuthority.handsBack) marks a claim it may
// not free rather than leaving it as it stands (releaseReadRoleClaim). Nothing here infers that:
// whether a list of topics is the caller's own hand-back is something only Registry.Remove knows,
// and only it may say so.
func (r *Registry) releaseRoleClaims(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority) ([]string, []string, error) {
	var kept, superseded []string
	results := make(map[string]bool)
	for _, topic := range topics {
		role, ok := roleOfTopic(topic)
		if !ok {
			continue
		}
		stands, weighed := results[role]
		if !weighed {
			var err error
			stands, err = r.releaseRoleClaim(ctx, sessionID, role, release)
			if errors.Is(err, errRoleEffectSuperseded) {
				superseded = append(superseded, role)
			} else if err != nil {
				return nil, nil, err
			}
			results[role] = stands
		}
		if stands {
			kept = append(kept, topic)
		}
	}
	slices.Sort(superseded)
	return kept, superseded, nil
}

// releaseRoleClaim reads role's claim and, when release authorises freeing it from sessionID
// (RoleReleaseAuthority.frees), deletes it (releaseReadRoleClaim), the read and the delete each
// waiting no longer than ctx (bus.BoundedOn). A claim the release does not authorise is not
// freed and is not an error: the session is removing its interests either way,
// and a release from another process of that session id, or one that names no process at all,
// says nothing about the claim the holder's own process still holds. Such a claim is marked
// handed back where the release is its caller's hand-back of this very role
// (RoleReleaseAuthority.handsBack, releaseReadRoleClaim), which is the one thing it leaves on a
// claim it may not free.
//
// It answers whether the claim stands as sessionID's, which releaseReadRoleClaim decides. The
// statement the release weighs the claim under is decided here, once (statementOf), and a rule
// that could not decide it fails the release of this role before its claim is read.
//
// A claim stored under a key NATS refuses (bus.ErrRefused: too long, or outside its key
// alphabet) has a holder nothing can tell, so it is left to the role reaper, which deletes it,
// or skips one no KV call can delete. Nothing can say whose that claim is either, so it stands
// for no topic, and the one the caller named is removed from the record like any other.
func (r *Registry) releaseRoleClaim(ctx context.Context, sessionID, role string, release RoleReleaseAuthority) (bool, error) {
	stated, err := release.statementOf(role)
	if err != nil {
		return false, err
	}
	claim, err := stated.readClaim(ctx, r, role)
	if errors.Is(err, bus.ErrRefused) {
		r.logger().Warn("role registry left a stored claim it cannot read to the role reaper", slog.Int("key_bytes", len(role)), slog.String("error", err.Error()))
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return r.releaseReadRoleClaim(ctx, sessionID, role, claim, release, stated)
}

// roleClaimReleaseAttempts is how many conditional writes one release of one claim sends before
// it leaves the claim as it stands: the first, and two more over a claim its own holder renewed
// under the one before. It bounds the release's deletes (releaseReadRoleClaim) and the writes of
// the hand-back mark (markRoleClaimHandedBack) alike, since each meets the same race against the
// holder's own renewal. Two further attempts are chosen because each renewal that costs an
// attempt is one registration of the holder, which a client sends once a heartbeat interval, so
// three writes cover a hand-back racing far more registrations than one request's budget can
// ever meet; and the attempts must be bounded at all because the loop runs inside an HTTP
// handler, so a process registering in a tight loop would otherwise hold the release - and the
// deregistration behind it - for as long as it kept writing.
const roleClaimReleaseAttempts = 3

// releaseReadRoleClaim deletes the claim a read of role has just returned, as RoleClaim decoded
// it, when release authorises freeing it from sessionID (RoleReleaseAuthority.frees), so a
// caller that has read the claim already releases it without reading it again. A zero revision
// is a role no record claims: RoleClaim stamps on every claim the revision it was read at, and
// the bucket's revisions start at one, so only the zero claim it returns for a key the bucket
// does not hold carries none. Such a role, a claim naming another holder, and a claim this
// release does not authorise are none of them freed here, and none of the three is an error:
// the claim left standing is not this release's to delete.
//
// It answers whether the claim stands as sessionID's: the role's claim still names that session
// and this release did not free it. That is what keeps the role's lane topic in the session's
// interest record (releaseRoleClaims, Registry.Remove), the interest half of a claim this
// release left standing. A role this release freed, a role no record claims and a claim another
// session holds each answer false, and so does every failure.
//
// A claim this release may not free is marked handed back instead, where the release is its
// caller's own hand-back of this very role (RoleReleaseAuthority.handsBack,
// markRoleClaimHandedBack, which states the claims it marks). Nothing else of the record
// changes, and a release that is not a hand-back of this role leaves the claim untouched.
//
// The delete is conditional on the revision read and waits no longer than ctx (bus.BoundedOn). A
// delete ctx abandoned may still land after this answer, and that is safe: it deletes only the
// revision it read, the claim this release authorised, and a claim written since is kept.
//
// A delete that lost that condition (bus.IsCASConflict) met a record written since the read, and
// the writers it could have met are told apart by reading the claim again rather than by
// answering success to all of them: the release goes on while the record the re-read returned is
// still the grant it read (RoleClaim.sameGrant) and it may still free that record
// (RoleReleaseAuthority.frees), sending its delete again at the revision that write left, up to
// roleClaimReleaseAttempts deletes in all. That loop, and the bucket's answers it reads, are
// writeRoleClaim's, which the hand-back's mark and the renewal send their own writes through;
// what the release states is which claims it may delete and what each outcome means to it. The
// writer that loop is for is the holder's own renewal, which moves RenewedAt and nothing a
// release weighs (Registry.renewRoleClaim); that is the race a client hands a role back in,
// since pi-envoy registers outside its task queue while a queued task unsubscribes the role's
// topic, so the registration's renewal and the hand-back's delete overlap, and a lost delete
// answered as success left the role with the process that gave it up. The administrator's force
// meets the same race, and over a claim that names no process it meets the adoption too, which
// carries the grant over and which the force may free as it could free the claim first read.
//
// A claim granted again since the read is not the claim this release read, whichever process
// it names - the very process the release states included - so it is left standing, as the mark
// leaves one (markRoleClaimHandedBack): a grant writes a fresh record under a grant id of its
// own (RoleClaim.GrantID), which no release has read, also in the millisecond of the claim read,
// and deleting it would take back a role its claimant has just been granted. A grant that
// lands after this release's read is therefore kept whether it lands before this release's
// delete or after it, where a release that freed whatever its process held when its delete went
// out would free a grant landing between the two and keep one landing a moment later. A re-read
// this release may not free - a claim another session or another process holds - is left
// standing too. Neither is an error, as a claim another session holds is none. A re-read that
// finds no record is a role already free and is no error: the bucket answered
// nats.ErrKeyNotFound, which RoleClaim reads as a claim at a zero revision.
//
// A hand-back (RoleReleaseAuthority.handsBack) states no process and does not force, so it frees
// no claim at all and sends no delete here: the claim it marks is the claim it read, whether
// that claim names a process or none. The races the mark meets - the holder's own renewal, the
// adoption of a claim that names no process by its session's first heartbeat, and a fresh grant
// - are markRoleClaimHandedBack's, which reads the claim again after a write of its own lost.
//
// A claim renewed under every attempt is left standing and fails the release, naming the role:
// the caller asked to free a claim this release authorises and it is still held, and a release
// that could not free it must not report that it did. A read of the claim that did not answer
// fails it the same way, since the release cannot tell which record it met.
//
// A release whose statement for role (stated, which its caller decided from
// RoleReleaseAuthority.Stated and .Rule, statementOf) names an epoch re-reads the claim from the
// role bucket stream's leader, and over a record that carries a later epoch it neither deletes nor
// marks: it answers errRoleEffectSuperseded, with the claim standing as this session's, so its lane
// topic stays (writeRoleClaim, roleClaimWriteSuperseded).
func (r *Registry) releaseReadRoleClaim(ctx context.Context, sessionID, role string, read RoleClaim, release RoleReleaseAuthority, stated roleEpochStatement) (bool, error) {
	outcome, stood, err := r.writeRoleClaim(ctx, read, roleClaimWrite{
		role:     role,
		attempts: roleClaimReleaseAttempts,
		stated:   stated,
		// The grant this release read, through the holder's renewals and an adoption, and no
		// fresh grant, while this release may free it.
		writes: func(claim RoleClaim) bool { return release.frees(claim, sessionID) && claim.sameGrant(read) },
		send: func(ctx context.Context, claim RoleClaim) (uint64, error) {
			return 0, r.roles().DeleteWithHeader(ctx, role, claim.Revision, epochDeleteHeader(claim.epochFloor()))
		},
		landed: func(claim RoleClaim, _, epoch uint64) { r.forgetRoleHolder(role, claim.Revision, epoch) },
	})
	switch {
	case err != nil:
		return false, fmt.Errorf("release role %s's claim held by %s: %w", role, sessionID, err)
	case outcome == roleClaimWriteSuperseded:
		return true, errRoleEffectSuperseded
	case outcome == roleClaimWriteRaced:
		return false, fmt.Errorf("release role %s's claim held by %s: the claim was renewed under each of this release's %d conditional deletes and is left standing", role, sessionID, roleClaimReleaseAttempts)
	case outcome != roleClaimWriteStood:
		// The claim this release authorised is gone: this delete took it, or a delete that
		// beat this one did (roleClaimWriteMissing). Either way the role is free, and free is
		// not standing as this session's.
		return false, nil
	}
	// The claim that stands is one this release may not free, or a grant made since its read, so
	// the role is still its holder's, and a hand-back leaves its mark on it.
	stands := stood.HolderSessionID == sessionID
	if !release.handsBack {
		return stands, nil
	}
	return stands, r.markRoleClaimHandedBack(ctx, sessionID, role, stood, stated)
}

// markRoleClaimHandedBack writes read back with RoleClaim.HandedBack set, the mark a hand-back
// leaves on the claim it was not authorised to free, so that no registration renews or adopts
// it (Registry.renewRoleClaim) and the role claim reaper frees the role once its renewal has
// lapsed, one live window and up to one reap interval later. Its one caller is
// releaseReadRoleClaim, over a release its caller stated to be a hand-back of this very role;
// read is that release's own read of the record.
//
// It marks a claim of sessionID that is not marked already, whether the claim names a process
// or none: a hand-back states no process, so it frees neither (RoleReleaseAuthority.frees), and
// the mark is the one thing it leaves on either. A claim of another session is no business of
// this release, and a claim already marked stands as it is. Neither is an error, and neither is
// a role no record claims.
//
// The write is conditional on the revision the claim was read at, and a lost compare-and-swap
// (bus.IsCASConflict) is read the way the release's delete reads one, through the same loop
// (writeRoleClaim): the claim is read again and the mark written at the revision that record
// stands at, up to roleClaimReleaseAttempts writes in all, while the record is still the claim
// this hand-back read - the same session and the same grant (RoleClaim.sameGrant), still
// unmarked, and naming the same process, or, where the claim read named none, the process whose
// first heartbeat has adopted it since. Two writers leave it so: the holder's own renewal, which
// moves RenewedAt (and, by a registration that states no process, notes that renewal,
// RoleClaim.RenewedWithoutProcess) and nothing weighed here, and the adoption, which writes the
// process in, raises the holder epoch and carries the rest over (Registry.renewRoleClaim). The mark follows either, so a
// hand-back whose write lost to one still has its effect. A claim that moved to another session,
// or to a process other than the one read named, is another claim and is left alone, and so is
// a claim granted again between this release's read and its write: a grant writes a fresh
// record, which no hand-back has released, and marking it would take back a role the holder has
// just been given, through a mark the holder's own registration can no longer clear. A grant is
// told from a renewal and an adoption by the random part of the grant id it draws
// (RoleClaim.GrantID), which the other two carry over, and not by its ClaimedAt: a grant stamped in the millisecond
// of the claim this hand-back read carries that claim's moment, its session and, where the claim
// named none, any process at all. Only a record an earlier build wrote, which carries no grant
// id, is told by ClaimedAt, as that build tells it. The release's delete tells a grant the same
// way (RoleClaim.sameGrant). A record gone (nats.ErrKeyNotFound, or a re-read at a zero
// revision) is a role already free; none of these is an error.
//
// A mark that could not be written under any attempt, and a read or write that did not answer,
// fail the release naming the role, exactly as an exhausted delete does: the caller asked for a
// hand-back, and a release that left no mark must not report that it made one. A hand-back that
// states an epoch for role (stated) reads again from the role bucket stream's leader and marks no
// claim that carries a later one: it answers errRoleEffectSuperseded.
func (r *Registry) markRoleClaimHandedBack(ctx context.Context, sessionID, role string, read RoleClaim, stated roleEpochStatement) error {
	outcome, _, err := r.writeRoleClaim(ctx, read, roleClaimWrite{
		role:     role,
		attempts: roleClaimReleaseAttempts,
		stated:   stated,
		// The claim this hand-back read, through a renewal or an adoption, and no fresh grant.
		writes: func(claim RoleClaim) bool {
			return claim.HolderSessionID == sessionID && !claim.HandedBack && claim.sameGrant(read) &&
				(read.ClientInstanceID == "" || claim.ClientInstanceID == read.ClientInstanceID)
		},
		send: func(ctx context.Context, claim RoleClaim) (uint64, error) {
			marked := claim
			marked.HandedBack = true
			data, err := encodeRoleClaim(marked)
			if err != nil {
				return 0, err
			}
			return r.roles().UpdateWithin(ctx, role, data, claim.Revision)
		},
		landed: func(_ RoleClaim, revision, epoch uint64) { r.setOwnRoleHolder(role, sessionID, revision, epoch) },
	})
	switch {
	case err != nil:
		return fmt.Errorf("mark role %s's claim held by %s handed back: %w", role, sessionID, err)
	case outcome == roleClaimWriteSuperseded:
		return errRoleEffectSuperseded
	case outcome == roleClaimWriteRaced:
		return fmt.Errorf("mark role %s's claim held by %s handed back: the claim was written again under each of this release's %d conditional writes and is left unmarked", role, sessionID, roleClaimReleaseAttempts)
	}
	return nil
}

// releaseReadExpiredRoleClaim drops role, over a claim the caller has read already and found
// expired, once a restored claim has exhausted sessionTTL. A listener restart therefore gives an
// existing holder one sessionTTL to register again, while an already-expired holder cannot block
// a new claimant forever. A claim its own holder handed back (RoleClaim.HandedBack) takes no
// such grace: the first pass past its own renewal drops it.
//
// The claim's own renewal is weighed by the caller and not here: the one caller
// (ReapRoleClaims) skips a claim its holder still answers for before it reaches this call, over
// this very claim value, so a claim that gets here is one no renewal keeps and no later instant
// can make renewed again. sessionTTL is the other grant, and it is this call's own: the restart
// grace, measured from this registry's own start and given only to a claim this registry
// restored at that start. A sessionTTL of zero grants no restart grace, and neither does a
// claim carrying the hand-back mark: the grace exists for a holder to register again after a
// listener restart, and no registration renews a marked claim (Registry.renewRoleClaim), so
// over such a claim the grace can do nothing but hold the role past the bound the reaper's own
// rule states - one live window after the claim's last renewal and up to one reap interval.
// That live window is untouched here, because it is the window a holder an older client's
// hand-back marked wrongly claims the role again inside (ReapRoleClaims).
//
// The holder it releases from is the one the claim names, and it is the caller that decided the
// claim may be taken from that holder (ReapRoleClaims): either the holder's session is gone, or
// the claim carries the hand-back mark its own holder's release wrote, which is freed though
// that session answers. A holder named beside the claim could only be that same session.
//
// Its result distinguishes a confirmed deletion from a concurrent removal or replacement, so
// callers never report that a lost conditional delete released a claim. A failure is reported
// retained, its error naming the release. A zero revision is a role no record claims, as it is
// for releaseReadRoleClaim, and reports the claim missing.
//
// It makes no read of its own, so the reaper's pass, which weighed the holder in the claim its
// scan carried, spends one bucket call on an expired claim, the conditional delete
// (ReapRoleClaims). That delete waits no longer than ctx (bus.BoundedOn), the pass's loop context
// there.
//
// The delete is conditional on the revision the caller's read returned, so a holder that claimed
// the role again between that read and this delete keeps the role and is reported
// ExpiredRoleClaimSuperseded. A delete ctx abandoned may still land after this answer. That is
// safe to leave running: it deletes the claim only if the bucket still holds the very revision
// that read returned, naming the holder the caller has just judged to have lost the claim, so
// at worst a lapsed holder's claim is released a moment after the caller was told the
// bus did not answer, and a fresh claim that landed meanwhile is never touched.
func (r *Registry) releaseReadExpiredRoleClaim(ctx context.Context, role string, claim RoleClaim, sessionTTL time.Duration) (ExpiredRoleClaimRelease, error) {
	if claim.Revision == 0 {
		return ExpiredRoleClaimMissing, nil
	}
	r.mu.RLock()
	restoredRevision, restored := r.restoredRoleRevisions[role]
	r.mu.RUnlock()
	if restored && restoredRevision == claim.Revision && !claim.HandedBack && sessionTTL > 0 && r.now().Sub(r.openedAt) < sessionTTL {
		return ExpiredRoleClaimRetained, nil
	}
	epoch := r.roleViewEpoch()
	roles := r.roles()
	_, _, err := bus.BoundedOn(ctx, roles, func() (struct{}, error) {
		return struct{}{}, roles.DeleteWithHeader(ctx, role, claim.Revision, epochDeleteHeader(claim.epochFloor()))
	})
	switch {
	case err == nil:
		r.forgetRoleHolder(role, claim.Revision, epoch)
		return ExpiredRoleClaimReleased, nil
	case errors.Is(err, nats.ErrKeyNotFound):
		return ExpiredRoleClaimMissing, nil
	case bus.IsCASConflict(err):
		return ExpiredRoleClaimSuperseded, nil
	default:
		return ExpiredRoleClaimRetained, fmt.Errorf("release role %s's expired claim held by %s: %w", role, claim.HolderSessionID, err)
	}
}

// releaseAllRoleClaims is a deregistration's release of sessionID's role claims: it releases
// every claim that release authorises freeing (RoleReleaseAuthority.frees) among the roles the
// deregistration weighs, and leaves a claim the release does not authorise exactly as it stands,
// so a release that authorises none still reads each of those claims and frees none of them. The
// roles weighed are the role topics of topics (rolesOfTopics), which are the topics of the
// session's interest record as Registry.Remove read it from the bucket for this deregistration,
// together with the roles the role claim view names sessionID the holder of (RolesHeldBy), as
// weighedRoles reads them. They are sorted and without repeats, so each claim is read once and
// released once (releaseRoleClaim), on what its own claim record says.
//
// Neither source decides a release; each only names a claim to read. The record names a claim
// the view has lost, because a grant writes the role's lane topic into its holder's record beside
// the claim (SetRoleWithPrevious). The view names a claim whose lane topic the record does not
// carry: a record this build could not decode, which a registration's write replaced with its
// own topics, or one an earlier build stored without the lane topic. A role either source names
// whose claim record gives it to another session, or to nobody, is left as the store holds it.
// Neither source costs a scan: the record is one read, which the caller made, and the view
// answers from the watcher's copy and makes no bucket call. A deregistration therefore costs one
// claim read per role weighed and not the bucket's size; reading the roles from a list of every
// key of the bucket instead is one scan of the whole bucket per deregistration, which is what
// answered the route 503. It marks no claim handed back: a deregistration names no role's lane
// topic and so hands no one role back, it is the whole of the session's interests, and a session
// that goes on running after it holds its unfreed claims exactly as it did before.
//
// A claim in neither source - one whose lane topic the record does not carry, while the view has
// not been delivered it or has lost it - is left to the role claim reaper (ReapRoleClaims), which
// releases it once its holder is gone; a session that deregisters and goes on heartbeating (an
// unsubscribe-all) never becomes a gone holder, so a claim missed here stands for the rest of
// that session's life.
//
// A claim read that does not answer or fails ends the release there and fails it: the roles after
// it are not released, since the caller's retry finds them again with the interest record this
// failure leaves in place, and a release that cannot tell which record it met must not report the
// claim freed. A key the bus refuses is no failure (releaseRoleClaim).
//
// A view that cannot be served (ErrRoleViewNotReady) names no roles at all, which is not the
// answer that the session holds none. A deregistration it refuses releases the record's roles,
// each read as every role weighed is, and then falls back to releaseAllRoleClaimsByScan, the scan
// of the bucket itself, for the claims whose lane topic the record does not carry. A role the
// record named was read once already, so the scan leaves it alone, whatever that release did: a
// grant made since that read is left standing, as it is where the view names the role, and a
// release that failed has already ended this one. That scan releases each claim from the record
// it delivered rather than reading it again, and says there what that costs.
//
// It answers the roles it refused as superseded, sorted: each role the release states an epoch
// for (RoleReleaseAuthority.Stated) whose claim carries a later one, which it neither
// freed nor touched, and whose lane topic Registry.Remove keeps in the session's record.
func (r *Registry) releaseAllRoleClaims(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority) ([]string, error) {
	weighed, viewErr := r.weighedRoles(sessionID, topics)
	var superseded []string
	for _, role := range weighed {
		_, err := r.releaseRoleClaim(ctx, sessionID, role, release)
		if errors.Is(err, errRoleEffectSuperseded) {
			superseded = append(superseded, role)
		} else if err != nil {
			return nil, err
		}
	}
	// weighedRoles returns only RolesHeldBy's refusal, which is only ErrRoleViewNotReady -
	// RoleViewErr's error is the one error it has - and the scan is the answer to any refusal, so
	// no refusal leaves a claim the view would have named unreleased silently. A release that
	// failed returned above, so the loop weighed every role of weighed, and the scan leaves them
	// all alone.
	if viewErr != nil {
		scanned, err := r.releaseAllRoleClaimsByScan(ctx, sessionID, weighed, viewErr, release)
		if err != nil {
			return nil, err
		}
		superseded = append(superseded, scanned...)
		slices.Sort(superseded)
	}
	return superseded, nil
}

// releaseAllRoleClaimsByScan releases every claim sessionID holds that the role bucket holds a
// record for, read from one scan of the bucket, but those of weighed. It is releaseAllRoleClaims'
// fallback, so it runs only while the role claim view cannot say which roles the session holds,
// and it logs one INFO line naming the session and carrying viewErr, the refusal RolesHeldBy
// answered that caller with, each time it does: a listener whose view is not serving then says so
// on every deregistration that pays for the scan, rather than only in /healthz. The refusal is
// carried in rather than read from the view again here, because a view that became servable in
// between would leave the line with no reason at all for a scan this deregistration is paying
// for.
//
// The scan itself runs under bus.Bounded over roleClaimsUntil, so the fallback waits no longer
// than the caller's context and the listing it walks away from ends there too: an unbounded scan
// inside an HTTP handler is what holds a deregistration past the route's budget, and one left
// running past it reads the bucket for a caller that is gone.
//
// A role of weighed, which the caller's release of the record's roles read already, is left
// alone before anything else is asked of its record: reading it again here would take a grant
// made since that read for the claim the release read, and free it - a second delete in one
// deregistration, of a role its claimant had just been granted. Whatever that release did - freed
// the claim, left a grant made since its read standing, or left a key it cannot read to the role
// reaper with a line of its own - is that role's answer, so the scan neither releases nor counts
// it.
//
// A missing private claim must reach the rule at the same point as an occupied one: deferring
// absent keys could reveal occupancy through the request's status or its earlier releases.
//
// Every claim comes from that one scan, which carries each record's value and revision, so the
// sweep sends nothing per key but the deletes it owes. A claim stored under a key NATS refuses
// (bus.KeyValue.RefusesRead, the refusal a read of it would answer before sending) has a holder
// nothing can tell, so it is left to the role reaper and the sweep goes on, as releaseRoleClaim
// leaves it; so is a record this build cannot decode. A claim the scan did read and the release
// authorises freeing (RoleReleaseAuthority.frees) is the session's to free, and a delete that
// fails leaves a claim the session holds unreleased with nothing else in this deregistration to
// release it, so that error fails the sweep; a claim the release does not authorise is left
// standing, unmarked and no error, as the deregistration this runs for marks nothing
// (releaseAllRoleClaims). Those two - a listing that did not answer or failed, and a delete of
// a claim the session holds - are what the sweep fails on, so a spent budget reaches the route
// as the listing's wording or the delete's.
//
// What it leaves behind it counts rather than logs per claim (claimsLeft). This runs only while
// the role claim view cannot be served, which is itself the outage, and it runs once per
// deregistration: a bucket holding thousands of such claims, met by a fleet deregistering under
// that same outage, would write thousands of WARNs per deregistration and amplify what they
// report. Each class is counted inside the loop and written after it in one line, logged only
// when its own count is not zero, which carries what an operator needs of it - which
// deregistration met these claims (session_id), how many it left (claims), which one it met first
// and the error that left it. The lines are written however the sweep ends, a failed delete
// included, which is why they are deferred: the claims left behind are the ones the sweep met,
// whether or not a release behind them failed.
//
// The two classes keep a line each rather than sharing one line with both counts, because they
// are different facts with different remedies: a key no call of any build can read
// (bus.ErrRefused), which the role reaper deletes, or an operator purges by hand when no call can
// delete it either, and a record no build can decode (ErrMalformedRoleClaim), which stays in the
// bucket until something rewrites it and which the role reaper does no more than count skipped. A
// line each also means neither is written for a deregistration that met none of its class, where
// one shared line would be written for either and read as both. The refused key is named by its
// size (key_bytes), as the per-claim line it replaces named it: a key is refused for being longer
// than the bucket allows or for being outside its alphabet, and its size tells those apart. The
// error carries the key's text when the key was refused for its characters rather than its
// length, as the per-claim line's did. releaseRoleClaim writes that same
// refusal over the release of one named role, and an operator must tell the two lines apart: this
// one names no role, and carries the session whose deregistration met these claims and how many
// of them there were.
//
// Reading from the scan departs from the per-key reads in one way, and only one: a claim
// sessionID wins after the scan has delivered that key is seen at the value the scan carries and
// left standing, where a read after the listing would have found it and released it. That moves
// the exposure earlier rather than narrowing it: a per-key read fixed the key's value at its own
// Get, which came after the whole listing had finished, so every claim won while the listing ran
// was still caught, and the scan fixes it at that key's delivery instead, so the interval runs
// from there to the end of the sweep and is logically the wider of the two. In wall clock it is
// about twenty times shorter, since the whole operation fell from a 503 at 3.5 s to a 204 in
// 188 ms over 20,002 claims. Nothing closes it. What stands behind leaving it open: Remove reads
// the session's interest record before this sweep (interest_writes.go), so a role the session
// held then is released from that record; a claim left here is left to the role claim reaper,
// which releases it once its holder is gone, which a session that deregisters and goes on
// heartbeating never becomes. The other direction stays safe either way, because the delete
// releaseReadRoleClaim sends is conditional on the revision the scan read: a claim another
// session wins after the scan is kept, not deleted.
func (r *Registry) releaseAllRoleClaimsByScan(ctx context.Context, sessionID string, weighed []string, viewErr error, release RoleReleaseAuthority) ([]string, error) {
	r.logger().Info("role registry fell back to a scan of the role bucket to release a session's claims; its claim view cannot be served",
		slog.String("session_id", sessionID),
		slog.String("reason", viewErr.Error()),
	)
	// report is a method value, so each line is written from what its counter holds when the
	// defer runs rather than from what it holds here; the defers run in reverse, which leaves the
	// refused key's line written first, as the one defer that wrote both left it.
	refusedKeys := claimsLeft{
		message: "role registry left stored claims it cannot read to the role reaper while releasing a session's claims; key_bytes and error are the first claim's",
		example: func(key string) slog.Attr { return slog.Int("key_bytes", len(key)) },
	}
	undecodable := claimsLeft{
		message: "role registry could not read stored claims while releasing a session's claims; they stay in the bucket, unreleased by this deregistration, and role and error are the first claim's",
		example: func(role string) slog.Attr { return slog.String("role", role) },
	}
	defer undecodable.report(r.logger(), sessionID)
	defer refusedKeys.report(r.logger(), sessionID)
	claims, answered, err := bus.Bounded(ctx, r.roles().Conn(), func() ([]scannedRoleClaim, error) { return r.roleClaimsUntil(ctx) })
	if !answered || err != nil {
		return nil, fmt.Errorf("list the role bucket's keys to release %s's claims: %w", sessionID, err)
	}
	var superseded []string
	named := release.Stated.namedRoles()
	for scannedIndex, namedIndex := 0, 0; scannedIndex < len(claims) || namedIndex < len(named); {
		var role string
		var scanned *scannedRoleClaim
		if scannedIndex < len(claims) && (namedIndex == len(named) || claims[scannedIndex].Role <= named[namedIndex]) {
			scanned = &claims[scannedIndex]
			role = scanned.Role
			scannedIndex++
		} else {
			role = named[namedIndex]
		}
		if namedIndex < len(named) && named[namedIndex] == role {
			namedIndex++
		}
		if slices.Contains(weighed, role) {
			continue
		}
		stated, err := release.statementOf(role)
		if err != nil {
			return nil, err
		}
		if scanned == nil {
			continue
		}
		if err := r.roles().RefusesRead(role); err != nil {
			refusedKeys.met(role, err)
			continue
		}
		if scanned.Err != nil {
			undecodable.met(role, scanned.Err)
			continue
		}
		// A role weighed under a stated epoch is decided on the leader's record and not on the
		// scan's copy, which can still hold a delete marker or a former holder's claim; every
		// other role on the record the scan delivered.
		claim := scanned.Claim
		if stated.named {
			if claim, err = r.RoleClaimFromLeader(ctx, role); err != nil {
				return nil, err
			}
		}
		_, err = r.releaseReadRoleClaim(ctx, sessionID, role, claim, release, stated)
		if errors.Is(err, errRoleEffectSuperseded) {
			superseded = append(superseded, role)
		} else if err != nil {
			return nil, err
		}
	}
	return superseded, nil
}

// claimsLeft counts the claims one run of releaseAllRoleClaimsByScan left in the bucket for one
// reason, keeps the first of them - the role it is stored under and the error that left it - and
// writes that reason's summary line (report), so a bucket of thousands of such claims costs one
// line and not one per claim - which matters because the sweep runs only while the bus is
// degraded, once per deregistration. message is the line it writes and example names the first
// claim met in it; the two reasons differ in those two fields and in nothing else.
type claimsLeft struct {
	message string
	example func(role string) slog.Attr

	count int
	role  string
	err   error
}

// met counts role's claim, left by err, keeping the first role and error met.
func (c *claimsLeft) met(role string, err error) {
	c.count++
	if c.count == 1 {
		c.role, c.err = role, err
	}
}

// report writes the one line for the claims counted, naming the deregistration that met them
// (sessionID), and writes nothing at all for a reason this run met none of.
func (c *claimsLeft) report(log *slog.Logger, sessionID string) {
	if c.count == 0 {
		return
	}
	log.Warn(c.message,
		slog.String("session_id", sessionID),
		slog.Int("claims", c.count),
		c.example(c.role),
		slog.String("error", c.err.Error()),
	)
}
