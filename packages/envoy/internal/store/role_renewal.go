package store

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/rolelease"
)

type RoleRenewal struct {
	Set        []string
	Renewed    []string
	Superseded []SupersededRenewal
	Dropped    []DroppedRenewal
	Unjudged   []string
	RuleErr    error
	sent       map[string]RoleClaim
}

// SupersededRoles is the roles of r.Superseded, in its order.
func (r RoleRenewal) SupersededRoles() []string {
	var roles []string
	for _, refused := range r.Superseded {
		roles = append(roles, refused.Role)
	}
	return roles
}

// SupersededRenewal is one renewal of a role's claim refused as superseded (renewRoleClaim): Role,
// and HolderEpoch, the epoch of the claim that refused it, later than the one the registration
// stated.
type SupersededRenewal struct {
	Role        string
	HolderEpoch uint64
}

type DroppedRenewal struct {
	Role         string
	ReadRevision uint64
}

type claimRenewal struct {
	sent       *RoleClaim
	read       uint64
	dropped    *DroppedRenewal
	superseded *SupersededRenewal
	unadopted  bool
}

// RenewRoleClaims stamps the moment clientInstanceID's process last answered on every claim
// sessionID holds that names that process (RoleClaim.RenewedAt), which is what makes a claim's
// renewal its holder's heartbeat rather than the instant the role was taken: the listener calls
// it from POST /v1/interests/subscribe, the registration every client repeats while it runs. A
// claim of sessionID that names no process is adopted by the first such registration that
// states a process, and by no registration after its holder has renewed it stating none
// (renewRoleClaim).
//
// The moment it stamps is registeredAt, the registration time (session.SessionEntry.UpdatedAt,
// Unix milliseconds) the registration's own entry write stamped (session.SessionRegistry.PutWithin),
// which is the time a role lookup judges the holder by. So a holder the lookup reads as lapsed is
// one whose claim POST /v1/roles/set reads as no longer renewed (RoleClaimRequest.RegisteredAt says
// why that matters). A registeredAt of zero, for a caller that wrote no registration, stamps this
// registry's clock. The renewal is registeredAt as it stands, never the later of it and the stored
// renewal: a later stored stamp can be one a listener whose clock runs ahead wrote before this
// registration's write through a listener whose clock runs behind, and keeping it would keep the
// claim renewed past the registration the lookup reads, which is the 409 this stamp exists to end.
// So a renewal, or a claim, of an earlier request of the same process that lands after a later
// one's leaves the earlier request's time. Where both requests stamped one clock, that time is no
// later than the newest registration's, and the claim reads as no longer renewed at most that
// request's own duration before the holder's newest registration lapses: the side that never
// refuses a claimant the lookup has told the holder is gone, and the holder's next heartbeat
// (contracts.SessionHeartbeat, 90 s, against contracts.SessionLiveWindow, 300 s) stamps it again.
// Where they crossed on two listeners whose clocks differ - the earlier request's registration
// written through the one ahead, then the later request's registration and renewal through the one
// behind, then the earlier request's renewal - the renewal stands up to the clocks' difference
// past the newest registration. No time read off a clock avoids that while writes from two clocks
// interleave; taking the later of the two stamps would make it so for every later registration
// through the listener behind, not only for a crossing.
//
// The roles it weighs (RoleRenewal.Set) are the role topics of record and the roles the role
// claim copy names for sessionID (RolesHeldBy), sorted and without repeats, and each is renewed
// only as its own claim record, read here, says (renewRoleClaim). A registration that an outage
// refuses before its write renews twice: with record the roles of the listener's own copies, and
// then with the roles the copies may lack (cmd/listener's registrationInOutage). For any other, record
// is the interest row the registration's own write returned (UpsertPlanned), which that write read from
// the bucket and merged with the registration's plan, so this call makes no interest-record read
// of its own and its set does not wait on a cache that has not yet followed the bucket. The
// record is what renews a claim the copy lost, since a grant writes the role's lane topic into
// its holder's record beside the claim (SetRoleWithPrevious). The copy is what renews a claim the
// record does not name: a record this build could not decode, which the registration's write
// replaced with its own topics, or one an earlier build stored without the lane topic. While the
// copy cannot be served (ErrRoleViewNotReady) the set is the record's roles alone, and that is
// no error and no failure: every role there is still decided on its claim record.
//
// A registration that states no process (an empty clientInstanceID) renews the claims of its own
// session that name no process, and adopts none: an absent instance names no process, so it
// matches no claim that names one. Such a renewal also notes on the claim that it was renewed
// by a registration that states no process (RoleClaim.RenewedWithoutProcess), and from then on
// no registration that states a process adopts it: the claim's holder is answering for it, and
// a process that states its instance under the same session id may be a second process that
// resumed that id. A claim nothing has renewed so is adopted by the first registration of its
// session that states a process: a claim standing at a deploy, whose holder's next heartbeat
// adopts it, and a session pod's claim of its launch role, which the pod's role claimer writes
// naming no process for the session the pod's agent registered. That is the one heartbeat in
// which such a claim is open to any process of its session. The renewal that states no process
// is what keeps a claim of an older client renewed while that client runs: without it that renewal
// would age out while the holder is still registering, and POST /v1/roles/set would hand the
// role to a second process claiming it under the same session id, since that route decides a
// claim held under the claimant's own session id on the renewal alone and reads no session
// record (roleOwnSessionVerdict, through Registry.ClaimRenewedWithin).
//
// A hand-back is read off the claim and not out of this registration. A release that hands one
// role back and may not free it marks the claim instead (RoleClaim.HandedBack, written by
// Registry.Remove's release path), and renewRoleClaim renews no marked claim, so that claim's
// renewal lapses and the role claim reaper frees the role at its first pass past the live
// window: one live window plus up to one reap interval, about ten minutes with the shipped
// defaults. The mark is what says the hand-back happened, so the record's topics say only which
// claims to read: a lane topic the hand-back left on the record renews nothing, a registration
// carrying no topic list is no case of its own, and a holder the copy names is renewed whatever
// topics it registers.
//
// Every failure is returned, not raised: a claim read or write that did not answer or failed, a
// record this build cannot read, a key the bus refuses. Each role is attempted whatever the roles
// before it did, and the errors are joined, one per role and each naming its role, so one
// unreadable claim does not cost the session its other renewals. The caller is a heartbeat and must
// not fail over any of them (subscribeHandler logs and goes on).
//
// Each bucket call waits no longer than ctx (bus.BoundedOn): the route passes its request's own
// context. A write ctx abandoned may still land after this answer, which is safe - it is
// conditional on the revision it read and renews that claim alone.
//
// holds is the caller's rule over the roles the registration may hold (RoleRule), nil for none:
// cmd/listener's edge listener holds a session to the projects of the broker token that registered
// it, and any other listener holds a broker token to the private projects it names. It is asked
// once for each role, before the renewal writes any claim. A role it refuses is not renewed; freeing
// such a claim is ReleaseRefusedRoleClaims', which the listener asks before it registers the
// session. A role whose rule could not be read is renewed as the paragraphs above say, so an outage
// of the rule costs no session its claim. Where stated names an epoch for that role, it is also
// answered in RoleRenewal.Unjudged: the renewal weighed the epoch, and cannot tell whether the
// request may learn what came of it. The caller then answers the whole request an outage, which
// names no role, so the renewal of every role runs under a statement that adopts no claim: an
// adoption raises the claim's epoch, and the process, not told, would be refused as superseded when
// it next states the one it knows. The failure to read the rule is recorded in two cases, since the
// process is told of neither: against each role whose claim names no process and which this renewal
// would else have written, to adopt it or, for a registration that states no process, to renew it
// for the first time; and against each role in Unjudged that this renewal refuses as superseded,
// whichever process the claim names. No other role gets the record, one that an earlier renewal of
// the same request refused included. A claim of another process that is not refused so, or no claim,
// is not this registration's to renew, and no renewal of its own would clear the record.
//
// stated is what the registration states of the roles it renews (HolderStatement); the zero
// statement states nothing. A role it states an epoch for is read from the role bucket stream's
// leader for every decision of its renewal, and is not renewed where its claim carries a later
// epoch than the stated one, before the write or in the leader's read made once more after a
// write that lost its compare-and-swap (writeRoleClaim): such a role is answered in
// RoleRenewal.Superseded with the epoch of that claim, and is no failure, nor recorded as one
// unless its rule could not be read, as above. A role it states no epoch for, or maps to 0, and a
// claim whose holder its holder test does not show, are renewed as the paragraphs above say and are
// never refused as superseded (HolderStatement.of, renewRoleClaim). Under a statement a renewal earlier in the same request
// judged (HolderStatement.JudgedBy), each role that renewal refused is answered as it refused it,
// whether or not it is in this renewal's set, once holds is asked of it, with no read or write of
// its claim; and every other role is weighed against the stated epoch, as above, except that the
// claim that renewal's own write of the role sent, answered or not, is not refused. Under a
// statement that adopts no claim (HolderStatement.AdoptingNone) a claim that names no process is
// renewed only by a registration that states none, and only where such a registration renewed it
// before.
func (r *Registry) RenewRoleClaims(ctx context.Context, sessionID, clientInstanceID string, record Interest, registeredAt int64, holds RoleRule, stated HolderStatement) (RoleRenewal, error) {
	set, _ := r.weighedRoles(sessionID, record.Topics)
	refusedBefore := slices.DeleteFunc(slices.Sorted(maps.Keys(stated.refused)), func(role string) bool {
		_, inSet := slices.BinarySearch(set, role)
		return inSet
	})
	var renewal RoleRenewal
	renewal.Set = renewal.weighed(set, holds, stated)
	refusedBefore = renewal.weighed(refusedBefore, holds, stated)
	if len(renewal.Unjudged) > 0 {
		stated = stated.AdoptingNone()
	}
	run := &renewalRun{RoleRenewal: &renewal, sessionID: sessionID, clientInstanceID: clientInstanceID, registeredAt: registeredAt, stated: stated}
	roles := slices.DeleteFunc(slices.Clone(renewal.Set), func(role string) bool {
		epoch, refused := stated.refused[role]
		if refused {
			renewal.Superseded = append(renewal.Superseded, SupersededRenewal{Role: role, HolderEpoch: epoch})
		}
		return refused
	})
	for round := 1; len(roles) > 0; round++ {
		moved := r.renewInTurn(ctx, run, roles)
		if round == roleRenewalRounds {
			for _, role := range moved {
				run.failed(r, role, fmt.Errorf("renew role %s's claim held by %s: %w", DiagnosticName(role), sessionID, ErrRoleMoved))
			}
			break
		}
		roles, run.stated = moved, stated.JudgedBy(renewal)
	}
	slices.Sort(renewal.Renewed)
	slices.SortFunc(renewal.Superseded, func(a, b SupersededRenewal) int { return strings.Compare(a.Role, b.Role) })
	for _, role := range refusedBefore {
		renewal.Superseded = append(renewal.Superseded, SupersededRenewal{Role: role, HolderEpoch: stated.refused[role]})
	}
	return renewal, errors.Join(run.failures...)
}

const roleRenewalRounds = 3

type renewalRun struct {
	*RoleRenewal
	sessionID, clientInstanceID string
	registeredAt                int64
	stated                      HolderStatement
	failures                    []error
	newest                      uint64
}

func (run *renewalRun) failed(r *Registry, role string, err error) {
	r.recordRenewalFailure(role, run.sessionID, run.stated.of(role), err)
	run.failures = append(run.failures, err)
}

// renewInTurn renews each role once, and answers those whose group has moved meanwhile: their renewal does not count.
// A heartbeat can hold many roles, so their records and the cutoffs are read in one request before the writes and in
// one after them.
func (r *Registry) renewInTurn(ctx context.Context, run *renewalRun, roles []string) (moved []string) {
	moves := r.moves()
	var read rolesRead
	if moves != nil {
		roles = slices.DeleteFunc(roles, func(role string) bool { return errors.Is(r.refusal(role), ErrServedElsewhere) })
		if len(roles) == 0 {
			return nil
		}
		read = r.readRoles(ctx, moves, roles, run.newest)
	}
	type written struct {
		role   string
		before RoleSight
		claimRenewal
	}
	var writes []written
	for _, role := range roles {
		var before RoleSight
		var refusal error
		if moves == nil {
			refusal = r.refusal(role)
		} else {
			before, refusal = moves.MayGoOn(ctx, rolelease.ActRenewal, role, read.cutoff)
		}
		if refusal != nil {
			r.recordRenewalFailure(role, run.sessionID, run.stated.of(role), fmt.Errorf("renew role %s's claim held by %s: %w", DiagnosticName(role), run.sessionID, refusal))
			continue
		}
		renewed, err := r.renewRoleClaim(ctx, role, run.sessionID, run.clientInstanceID, run.registeredAt, run.stated.of(role), read.of(role))
		run.noteSent(role, renewed)
		if moves != nil {
			switch {
			case err == nil && renewed.sent != nil:
				writes, run.newest = append(writes, written{role, before, renewed}), max(run.newest, renewed.sent.Revision)
				continue
			case err == nil && renewed.superseded != nil:
				if err = r.stillServes(ctx, role); err != nil {
					renewed = claimRenewal{}
				}
			}
			if errors.Is(err, ErrRoleMoved) {
				moved = append(moved, role)
				continue
			}
		}
		run.take(r, role, renewed, err)
	}
	if len(writes) == 0 {
		return moved
	}
	stand := make([]string, 0, len(writes))
	for _, write := range writes {
		stand = append(stand, write.role)
	}
	after, notes := r.readRoles(ctx, moves, stand, run.newest), sync.OnceValue(func() RoleNotes { return moves.Notes(ctx) })
	for _, write := range writes {
		standing, record := after.claims[write.role], rolelease.WrittenUnknown
		if standing.err == nil {
			record = writtenClaim(*write.sent)(standing.claim)
		}
		looked, err := judgeRole(ctx, rolelease.ActRenewal, write.role, write.before, record, after.cutoff, notes)
		switch looked {
		case rolelease.LookedDone:
			run.take(r, write.role, write.claimRenewal, nil)
		case rolelease.LookedReplaced:
			lost := claimRenewal{dropped: &DroppedRenewal{Role: write.role, ReadRevision: write.read}}
			if run.stated.of(write.role).supersededBy(ctx, standing.claim) {
				lost = claimRenewal{superseded: &SupersededRenewal{Role: write.role, HolderEpoch: standing.claim.HolderEpoch()}}
			}
			run.take(r, write.role, lost, nil)
		case rolelease.LookedAgain:
			moved = append(moved, write.role)
		default:
			run.failed(r, write.role, fmt.Errorf("renew role %s's claim held by %s: nobody can say whether the renewal counts: %w",
				DiagnosticName(write.role), run.sessionID, errors.Join(standing.err, err)))
		}
	}
	return moved
}

func (run *renewalRun) noteSent(role string, renewed claimRenewal) {
	if renewed.sent == nil || run.stated.Epoch(role) == 0 {
		return
	}
	if run.sent == nil {
		run.sent = make(map[string]RoleClaim, len(run.stated.epochs))
	}
	run.sent[role] = *renewed.sent
}

func (run *renewalRun) take(r *Registry, role string, renewed claimRenewal, err error) {
	unjudged := slices.Contains(run.Unjudged, role)
	if len(run.Unjudged) > 0 && renewed.unadopted || unjudged && renewed.superseded != nil {
		r.recordRenewalFailure(role, run.sessionID, run.stated.of(role),
			fmt.Errorf("renew role %s's claim held by %s: a rule of the request could not be read: %w", DiagnosticName(role), run.sessionID, run.RuleErr))
	}
	switch {
	case err != nil:
		run.failures = append(run.failures, err)
	case renewed.superseded != nil:
		run.Superseded = append(run.Superseded, *renewed.superseded)
	case renewed.dropped != nil:
		run.Dropped = append(run.Dropped, *renewed.dropped)
	case renewed.sent != nil:
		run.Renewed = append(run.Renewed, role)
	}
}

func (renewal *RoleRenewal) weighed(roles []string, holds RoleRule, stated HolderStatement) []string {
	if holds == nil {
		return roles
	}
	var weighed []string
	for _, role := range roles {
		held, err := holds(role)
		if err == nil && !held {
			continue
		}
		if err != nil && stated.Epoch(role) != 0 {
			renewal.Unjudged = append(renewal.Unjudged, role)
			renewal.RuleErr = err
		}
		weighed = append(weighed, role)
	}
	return weighed
}

// ReleaseRefusedRoleClaims frees each claim sessionID holds of a role holds refuses, whatever
// process the claim names (releaseHeldRoleClaim), and answers the roles it freed, sorted; a nil
// holds refuses none, as a nil holds renews every role (RenewRoleClaims), and so does a rule that
// could not be read, so an outage of the rule frees no session's role. The roles it weighs are
// the role topics of the session's interest row as this registry's copy holds it (Cached) and the
// roles the role claim copy names for the session (weighedRoles), as a renewal's are, so the
// caller hands it nothing of the registry's own. cmd/listener's edge listener asks it at each
// registration, before it registers the session, for the roles of no project of the session's
// token: a role another listener granted the session, or one it held under a token that listed
// more, ends with the registration that may not keep it. Each release is forced and frees the
// claim it read (releaseReadRoleClaim): a claim granted to the session again after that read is
// left standing, as one granted a moment after the delete is, and the next registration's release,
// which reads it, frees it.
//
// A role claim copy that cannot be served (ErrRoleViewNotReady) names no roles, which is not the
// answer that the session holds none, and a claim whose lane topic the row does not carry is then
// in neither source. So a refusal of the copy is answered as a deregistration answers it
// (releaseAllRoleClaims): the roles of the row are released, and then the role bucket itself is
// read (releaseRefusedRoleClaimsByScan) for the roles the row does not name. A role the row named
// was read once already, so the scan leaves it alone, whatever that release did: a grant made
// since that read is the next registration's, as it is where the copy names the role, and a
// release that failed is already the error.
//
// Every release that failed is the error, joined and each naming its role: a claim that could
// not be read or deleted stands, and nothing else frees it while its holder is live (the role
// claim reaper keeps an unmarked claim of a live holder), so the caller refuses the
// registration rather than serve a session that still holds another project's role. A claim of
// another session and a role no record claims are none of its business, and neither is an error.
// Each bucket call waits no longer than ctx (bus.BoundedOn; bus.Bounded for the fallback scan).
//
// Its answer is the roles it freed (RefusedRoleRelease.Released) and, where the role claim copy
// could not be served, the refusal that sent the release to a scan of the role bucket
// (RefusedRoleRelease.ScanCause), for the caller to log at its chosen path's level.
func (r *Registry) ReleaseRefusedRoleClaims(ctx context.Context, sessionID string, holds RoleRule) (RefusedRoleRelease, error) {
	if holds == nil {
		return RefusedRoleRelease{}, nil
	}
	var topics []string
	if row, ok := r.Cached(sessionID); ok {
		topics = row.Topics
	}
	set, viewErr := r.weighedRoles(sessionID, topics)
	var weighed, released []string
	var failures []error
	for _, role := range set {
		if !holds.refuses(role) || !r.Serves(role) {
			continue
		}
		weighed = append(weighed, role)
		freed, err := r.releaseHeldRoleClaim(ctx, sessionID, role)
		if err != nil && !r.Serves(role) {
			continue
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if freed {
			released = append(released, role)
		}
	}
	if viewErr != nil {
		scanned, err := r.releaseRefusedRoleClaimsByScan(ctx, sessionID, holds, weighed)
		released = append(released, scanned...)
		failures = append(failures, err)
		slices.Sort(released)
		released = slices.Compact(released)
	}
	return RefusedRoleRelease{Released: released, ScanCause: viewErr}, errors.Join(failures...)
}

type RefusedRoleRelease struct {
	Released  []string
	ScanCause error
}

func (r *Registry) scanRefusedRoleClaims(ctx context.Context, sessionID string, holds RoleRule) ([]scannedRoleClaim, error) {
	claims, answered, err := bus.Bounded(ctx, r.roles().Conn(), func() ([]scannedRoleClaim, error) { return r.roleClaimsUntil(ctx) })
	if !answered || err != nil {
		return nil, fmt.Errorf("list the role bucket's keys to release %s's claims of roles it may not hold: %w", sessionID, err)
	}
	return slices.DeleteFunc(claims, func(scanned scannedRoleClaim) bool {
		return scanned.Err != nil || scanned.Claim.HolderSessionID != sessionID || !holds.refuses(scanned.Role) || !r.Serves(scanned.Role) || r.roles().RefusesRead(scanned.Role) != nil
	}), nil
}

func (r *Registry) releaseRefusedRoleClaimsByScan(ctx context.Context, sessionID string, holds RoleRule, weighed []string) ([]string, error) {
	claims, err := r.scanRefusedRoleClaims(ctx, sessionID, holds)
	if err != nil {
		return nil, err
	}
	var released []string
	var failures []error
	for _, scanned := range claims {
		if slices.Contains(weighed, scanned.Role) {
			continue
		}
		stands, err := r.releaseReadRoleClaim(ctx, sessionID, scanned.Role, scanned.Claim, RoleReleaseAuthority{Force: true}, roleEpochStatement{})
		if err != nil && !r.Serves(scanned.Role) {
			continue
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !stands {
			released = append(released, scanned.Role)
		}
	}
	return released, errors.Join(failures...)
}

// RefusedRoleClaims reads from the bucket's stream leader the claims that ReleaseRefusedRoleClaims
// would free, by role, and frees none. cmd/listener reads them as it judges a registration, and frees
// them once it refused that registration (ReleaseUnrenewedRoleClaims). The row it takes the roles
// from is the leader's too, since a claim that another listener stored a moment ago can be in neither
// of this registry's copies, and one it leaves out is not released. A row that is missing there, or
// that this build cannot decode, it takes from its copy. It answers those it read beside an error,
// and a role whose rule could not be read is an error too, since the caller could otherwise take its
// claim for one that the session may keep.
func (r *Registry) RefusedRoleClaims(ctx context.Context, sessionID string, holds RoleRule) (map[string]RoleClaim, error) {
	if holds == nil {
		return nil, nil
	}
	var failures []error
	rule := RoleRule(func(role string) (bool, error) {
		held, err := holds(role)
		if err != nil {
			failures = append(failures, fmt.Errorf("judge whether session %s may hold role %s: %w", sessionID, DiagnosticName(role), err))
		}
		return held, err
	})
	row, _, err := r.FromLeader(ctx, sessionID)
	if err != nil {
		row, _ = r.Cached(sessionID)
		if !errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, ErrMalformedInterest) {
			failures = append(failures, fmt.Errorf("read the interests of session %s from the bucket's stream leader: %w", sessionID, err))
		}
	}
	roles, viewErr := r.weighedRoles(sessionID, row.Topics)
	claims := map[string]RoleClaim{}
	for _, role := range roles {
		if !rule.refuses(role) || !r.Serves(role) {
			continue
		}
		claim, err := r.RoleClaimFromLeader(ctx, role)
		if err != nil {
			failures = append(failures, err)
		} else if claim.HolderSessionID == sessionID {
			claims[role] = claim
		}
	}
	if viewErr != nil {
		scanned, err := r.scanRefusedRoleClaims(ctx, sessionID, rule)
		failures = append(failures, err)
		for _, found := range scanned {
			claims[found.Role] = found.Claim
		}
	}
	return claims, errors.Join(failures...)
}

// ReleaseUnrenewedRoleClaims frees each of claims that still stands at the revision it was read at,
// and answers the roles it freed, sorted. A claim written since, by a renewal or by another claim of
// the role, is left standing: that write is of a newer registration or role claim.
func (r *Registry) ReleaseUnrenewedRoleClaims(ctx context.Context, claims map[string]RoleClaim) (released []string, err error) {
	var failures []error
	for _, role := range slices.Sorted(maps.Keys(claims)) {
		read := claims[role]
		freed := false
		_, err := r.inTurn(ctx, rolelease.ActRelease, role, func() (roleWritten, error) {
			outcome, _, err := r.deleteRoleClaim(ctx, role, read, roleEpochStatement{}, func(claim RoleClaim) bool { return claim.Revision == read.Revision })
			if freed = err == nil && outcome == roleClaimWriteLanded; !freed {
				return nil, err
			}
			return writtenRelease(read), nil
		})
		if err != nil {
			failures = append(failures, fmt.Errorf("release role %s's claim held by %s: %w", role, read.HolderSessionID, err))
		} else if freed {
			released = append(released, role)
		}
	}
	return released, errors.Join(failures...)
}

// RestoreRoleClaim writes claim, which ReleaseUnrenewedRoleClaims freed, back as it stood, with its
// grant and holder epoch, and answers the claim that then stands: the zero one where the role has
// been claimed since, by a session that holds it or has released it again.
func (r *Registry) RestoreRoleClaim(ctx context.Context, role string, claim RoleClaim) (RoleClaim, error) {
	restored := RoleClaim{}
	standing, err := r.inTurn(ctx, rolelease.ActClaim, role, func() (roleWritten, error) {
		var err error
		if restored, err = r.writeClaimBack(ctx, role, claim); err != nil || restored.Revision == 0 {
			return nil, err
		}
		return writtenClaim(restored), nil
	})
	switch {
	case err != nil:
		return RoleClaim{}, fmt.Errorf("give role %s's claim back to %s: %w", role, claim.HolderSessionID, err)
	case standing.replaced:
		return RoleClaim{}, nil
	case standing.looked:
		return standing.claim, nil
	}
	return restored, nil
}

func (r *Registry) writeClaimBack(ctx context.Context, role string, claim RoleClaim) (RoleClaim, error) {
	standing, revision, epoch, err := r.readRoleRecordFromLeader(ctx, role)
	if err != nil {
		return RoleClaim{}, err
	}
	if standing.Revision != 0 || epoch > claim.epochFloor() {
		return RoleClaim{}, nil
	}
	data, err := encodeRoleClaim(claim)
	if err != nil {
		return RoleClaim{}, err
	}
	view := r.roleViewEpoch()
	written, answered, err := bus.BoundedOn(ctx, r.roles(), func() (uint64, error) { return r.roles().UpdateWithin(ctx, role, data, revision) })
	switch {
	case answered && bus.IsCASConflict(err):
		return RoleClaim{}, nil
	case err != nil:
		return RoleClaim{}, err
	}
	r.setOwnRoleHolder(role, claim.HolderSessionID, written, view)
	claim.Revision = written
	return claim, nil
}

func (r *Registry) releaseHeldRoleClaim(ctx context.Context, sessionID, role string) (bool, error) {
	claim, err := r.RoleClaim(ctx, role)
	if err != nil {
		return false, fmt.Errorf("read role %s's claim to release it from %s: %w", role, sessionID, err)
	}
	if claim.Revision == 0 || claim.HolderSessionID != sessionID {
		return false, nil
	}
	stands, err := r.releaseReadRoleClaim(ctx, sessionID, role, claim, RoleReleaseAuthority{Force: true}, roleEpochStatement{})
	if err != nil {
		return false, err
	}
	return !stands, nil
}

// CopiedRoles are the roles that this registry's own copies name for sessionID, sorted and without
// repeats: the role topics of its interest row, and the claims that name it (RolesHeldBy) where that
// copy can be served.
func (r *Registry) CopiedRoles(sessionID string) []string {
	row, _ := r.Cached(sessionID)
	roles, _ := r.weighedRoles(sessionID, row.Topics)
	return roles
}

// Roles are the roles that i's topics name, sorted and without repeats.
func (i Interest) Roles() []string { return rolesOfTopics(i.Topics) }

func (r *Registry) weighedRoles(sessionID string, topics []string) ([]string, error) {
	roles := rolesOfTopics(topics)
	held, err := r.RolesHeldBy(sessionID)
	if err != nil {
		return roles, err
	}
	roles = append(roles, held...)
	slices.Sort(roles)
	return slices.Compact(roles), nil
}

func rolesOfTopics(topics []string) []string {
	var roles []string
	for _, topic := range topics {
		if role, ok := roleOfTopic(topic); ok {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return slices.Compact(roles)
}

// TopicOfRole reports whether topic is one role's lane, whose removal hands back the session's claim
// of that role (Remove).
func TopicOfRole(topic string) bool {
	_, ok := roleOfTopic(topic)
	return ok
}

func roleOfTopic(topic string) (string, bool) {
	if lane, found := strings.CutPrefix(topic, contracts.RoleTopicPrefix); found && !strings.ContainsAny(lane, "*>") {
		if _, _, legacy := contracts.CanonicalRole(lane); !legacy {
			return RoleClaimKeyOf(lane), true
		}
	}
	if twin, ok := contracts.LegacyTwin(topic); ok {
		topic = twin
	}
	role, ok := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
	if !ok || role == "" || strings.ContainsAny(role, "*>") {
		return "", false
	}
	return role, true
}

// renewRoleClaim writes role's claim back with its renewal moved to registeredAt, or to now where
// registeredAt is zero (RenewRoleClaims says why), conditional on the very
// revision this call read it at, and only while the stored claim still names sessionID as its
// holder and the process it names answers to clientInstanceID. It answers the claim its write
// sent: with no error that write landed, and with one it is unknown whether it did. It answers none
// where it wrote nothing. Which roles it is asked about is RenewRoleClaims'
// set, from the registration's interest record and the role claim copy; whether one is renewed
// is this read of its record alone. A registration
// that states a process renews the claim naming that very process (RoleClaim.HeldByProcess), and
// adopts one naming none by writing its instance in, unless stated adopts none, while no
// registration that states no process has renewed it (RoleClaim.RenewedWithoutProcess): the first
// registration of its
// session after it was written, after which every renewal takes the first arm. A registration
// that states no process renews the claims of its session that name none, leaving them naming
// none and noting that renewal, and matches no claim that names one - an absent instance names
// no process, so it can neither be a holder's heartbeat nor adopt what another process holds.
// Once its holder has renewed a claim that names no process so, a registration that states a
// process is no longer the claim's first heartbeat: it may be a second process that resumed the
// session's id while the holder still answers, and it leaves the claim as it stands.
//
// A claim marked handed back (RoleClaim.HandedBack) is renewed by nobody, its own process
// included: the mark is the release's word that the holder gave the role up, so the claim ages
// out and the role claim reaper frees the role one live window and up to one reap interval
// later. A claim naming another session or another process is left exactly as it stands - the
// renewal is the holder's own heartbeat, and no other process's heartbeat may move it - and so
// is a role with no claim record at all, which the read answers as a zero claim and so a zero
// revision (RoleClaim).
//
// A renewal writes RenewedAt, on adoption ClientInstanceID, and on a renewal that states no
// process RenewedWithoutProcess. An adoption, and a renewal of a claim that carries no epoch
// (RoleClaim.HolderEpoch 0, granted by a build before the holder epoch), which binds one to it,
// also write a raised epoch (raiseHolderEpoch, applyRaisedEpoch): into the grant id's prefix
// where the grant id carries one, else into BoundEpoch (holder_epoch) paired with BoundGrantID
// (holder_epoch_grant_id), raising from claim.epochFloor(), with RenewedAt registeredAt as for
// any renewal, or where registeredAt is zero the registry's clock. A raise whose clock wait
// outlasts ctx writes nothing and is a failure
// of the renewal (ErrRoleEpochAheadOfClock). HolderSessionID, ClaimedAt, PreviousSessionID and
// the grant id's random part are the claim's own provenance and are carried over untouched, so a
// renewal never re-dates a claim, rewrites who took it from whom, or reads as a grant of its own
// to a hand-back that read the claim before it (Registry.markRoleClaimHandedBack,
// RoleClaim.sameGrant). A claim with no grant id, which an earlier build wrote, keeps none.
//
// A lost compare-and-swap (bus.IsCASConflict for the wrong last sequence, nats.ErrKeyNotFound for
// a claim deleted in between) means another claim landed after this call read the record. The
// renewal is dropped and reported, never retried over a fresh read: the record is now another
// claimant's, and a renewal retried into it would stamp this process's heartbeat on a claim it
// does not hold. The next registration renews the claim that stands, if it is still this
// session's. That is what this write says by allowing one attempt of writeRoleClaim, the loop
// the release's delete and the hand-back's mark send their writes through, where each of those
// reads a lost race as a record to weigh again. The drop is answered too, with the role and the
// revision of the claim it read (DroppedRenewal); every other renewal answers none there.
//
// stated is the holder epoch the registration states for role (HolderStatement.of). A statement
// reads the claim from the role bucket stream's leader, refuses a claim that carries a later
// epoch before the write, and after a write that lost its compare-and-swap reads the claim once
// more from the leader rather than only reporting the lost write (writeRoleClaim): either refusal
// writes nothing and is answered with the epoch of the claim that refused it (SupersededRenewal),
// which is no renewal failure and is not recorded as one here (RenewRoleClaims). A claim that only a
// statement that adopts none kept from being adopted is answered in claimRenewal.unadopted. The zero
// statement states none: its claim is never refused as superseded, and it is read with a direct get
// unless a group of roles can move between two programs (RoleMoves).
//
// A read of the claim that did not answer or failed - ErrMalformedRoleClaim and a key the bus
// refuses included - and a write that did not answer or failed are this renewal's failures: each
// is returned naming role, since such a claim may be sessionID's and is then not renewed. A lost
// compare-and-swap, a claim of another session or process, a handed-back claim and a role with no
// claim record are none: the record said what stands, and nothing of sessionID's went unrenewed. A
// write that landed clears the record of role for sessionID (renewalFailures.clear).
//
// read is the record of role where the caller has read it, nil else. It is then no read of the leader, so a statement
// reads the claim once more where that record leads to no write.
func (r *Registry) renewRoleClaim(ctx context.Context, role, sessionID, clientInstanceID string, registeredAt int64, stated roleEpochStatement, read *claimRead) (claimRenewal, error) {
	key := renewalFailureKey{role: role, sessionID: sessionID}
	var sent *RoleClaim
	unadopted := false
	renews := func(claim RoleClaim) bool {
		unadopted = false
		if claim.HolderSessionID != sessionID || claim.HandedBack {
			return false
		}
		if claim.ClientInstanceID == "" && !claim.RenewedWithoutProcess {
			unadopted = stated.adoptsNone
			return !unadopted
		}
		return claim.ClientInstanceID == clientInstanceID
	}
	var claim RoleClaim
	var err error
	if read != nil {
		claim, err = read.claim, read.err
	}
	if read == nil || stated.named && (err != nil || claim.Revision == 0 || stated.supersededBy(ctx, claim) || !renews(claim)) {
		claim, err = stated.readClaim(ctx, r, role)
	}
	if err != nil {
		err = fmt.Errorf("renew role %s's claim held by %s: %w", DiagnosticName(role), sessionID, err)
		r.recordRenewalFailure(role, sessionID, stated, err)
		return claimRenewal{}, err
	}
	outcome, standing, err := r.writeRoleClaim(ctx, claim, roleClaimWrite{
		role:     role,
		attempts: 1,
		stated:   stated,
		writes:   renews,
		prepare: func(ctx context.Context, claim RoleClaim) (func() (uint64, error), error) {
			renewed := claim
			adopting := claim.ClientInstanceID == "" && clientInstanceID != ""
			renewed.ClientInstanceID = clientInstanceID
			renewed.RenewedWithoutProcess = clientInstanceID == ""
			renewed.RenewedAt = registeredAt
			if adopting || claim.HolderEpoch() == 0 {
				newEpoch, _, raiseErr := r.raiseHolderEpoch(ctx, claim.epochFloor())
				if raiseErr != nil {
					return nil, fmt.Errorf("%w: %w", ErrRoleEpochAheadOfClock, raiseErr)
				}
				applyRaisedEpoch(&renewed, newEpoch)
			}
			if registeredAt == 0 {
				renewed.RenewedAt = r.now().UnixMilli()
			}
			data, err := encodeRoleClaim(renewed)
			if err != nil {
				return nil, err
			}
			sent = &renewed
			return func() (uint64, error) { return r.roles().UpdateWithin(ctx, role, data, claim.Revision) }, nil
		},
		landed: func(_ RoleClaim, revision, epoch uint64) {
			sent.Revision = revision
			r.setOwnRoleHolder(role, sessionID, revision, epoch)
		},
	})
	switch {
	case err != nil:
		err = fmt.Errorf("renew role %s's claim held by %s: %w", DiagnosticName(role), sessionID, err)
		r.recordRenewalFailure(role, sessionID, stated, err)
		return claimRenewal{sent: sent}, err
	case outcome == roleClaimWriteLanded:
		r.renewalFailures.clear(key)
		return claimRenewal{sent: sent, read: claim.Revision}, nil
	case outcome == roleClaimWriteSuperseded:
		return claimRenewal{superseded: &SupersededRenewal{Role: role, HolderEpoch: standing.HolderEpoch()}}, nil
	case outcome == roleClaimWriteRaced, outcome == roleClaimWriteMissing:
		return claimRenewal{dropped: &DroppedRenewal{Role: role, ReadRevision: claim.Revision}}, nil
	}
	return claimRenewal{unadopted: unadopted}, nil
}

func (r *Registry) ClaimRenewedWithin(claim RoleClaim, liveWindow time.Duration) bool {
	return liveWindow > 0 && r.now().Sub(time.UnixMilli(claim.LastAnsweredAt())) < liveWindow
}

type RenewalFailure struct {
	At  time.Time
	Err error
}

type renewalFailureKey struct {
	role      string
	sessionID string
}

const (
	statedFailuresOfARequest = 64
	statedFailuresKept       = 4096
)

type renewalFailures struct {
	mu          sync.Mutex
	entries     map[renewalFailureKey]RenewalFailure
	stated      map[renewalFailureKey]*list.Element
	statedByAge list.List
}

type statedFailure struct {
	key renewalFailureKey
	RenewalFailure
}

func (f *renewalFailures) record(now time.Time, key renewalFailureKey, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.entries == nil {
		f.entries = map[renewalFailureKey]RenewalFailure{}
	}
	f.entries[key] = RenewalFailure{At: now, Err: err}
	f.dropStated(key)
}

func (f *renewalFailures) recordStated(now time.Time, key renewalFailureKey, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropStated(key)
	if f.statedByAge.Len() == statedFailuresKept {
		f.dropStated(f.statedByAge.Front().Value.(statedFailure).key)
	}
	if f.stated == nil {
		f.stated = map[renewalFailureKey]*list.Element{}
	}
	f.stated[key] = f.statedByAge.PushBack(statedFailure{key, RenewalFailure{At: now, Err: err}})
}

func (f *renewalFailures) dropStated(key renewalFailureKey) {
	if place := f.stated[key]; place != nil {
		f.statedByAge.Remove(place)
		delete(f.stated, key)
	}
}

func (f *renewalFailures) clear(key renewalFailureKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.entries, key)
	f.dropStated(key)
}

func (f *renewalFailures) get(key renewalFailureKey) (RenewalFailure, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	failure, ok := f.entries[key]
	if place := f.stated[key]; place != nil {
		if stated := place.Value.(statedFailure).RenewalFailure; !ok || stated.At.After(failure.At) {
			return stated, true
		}
	}
	return failure, ok
}

func (f *renewalFailures) prune(now time.Time, window time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	maps.DeleteFunc(f.entries, func(_ renewalFailureKey, failure RenewalFailure) bool {
		return now.Sub(failure.At) >= window
	})
	for key, place := range f.stated {
		if now.Sub(place.Value.(statedFailure).At) >= window {
			f.dropStated(key)
		}
	}
}

// RecordRenewalFailures records cause against each role of known, for a registration of sessionID that
// failed before its own renewal (RenewalFailedWithin). Those are the roles of this registry's own
// copies (CopiedRoles) and any that the caller found beside them. This call reads no copy: one that
// took a role in since the caller chose would have it recorded, and the caller's renewal may not
// weigh it. A renewal records its own failures (RenewRoleClaims). When the failure is an outage of a
// read the registration needs, the listener still renews the roles after this record. A role renewed
// then loses the record, and any other keeps it, one refused as superseded included: the 503 does not
// tell the process of that refusal.
//
// It records cause against the roles of stated too, and answers those that known does not name, for
// the caller to renew (HolderStatement.OnRecord). A request can state any name, so these are 64 at
// most, only names that a claim can be read under, and none where no interest record can be read under
// sessionID, which no caller limits either. RefusesWrite would leave out more: its limit falls with a
// longer inbox prefix, so an edge listener refuses the longest roles that a shared one stores. The
// registry keeps 4,096 of their records in all: a further one replaces the oldest. Such a record stands
// beside one that known or a renewal left, and does not prolong it, since the session may have lost the
// role.
func (r *Registry) RecordRenewalFailures(sessionID string, cause error, known []string, stated HolderEpochs) []string {
	named := make(map[string]bool, len(known))
	for _, role := range known {
		named[role] = true
		key := renewalFailureKey{role: role, sessionID: sessionID}
		r.renewalFailures.record(r.now(), key, registrationRenewalFailure{role: role, sessionID: sessionID, cause: cause})
		r.sharedFailures.share(key)
	}
	if kvchunk.IsChunkKey(sessionID) || r.interests().RefusesRead(sessionID) != nil {
		return nil
	}
	var onlyStated []string
	bucket := r.roles()
	for _, role := range slices.Sorted(maps.Keys(stated)) {
		if len(onlyStated) == statedFailuresOfARequest {
			break
		}
		if bucket.RefusesRead(role) != nil || named[role] {
			continue
		}
		role = strings.Clone(role)
		key := renewalFailureKey{role: role, sessionID: sessionID}
		r.renewalFailures.recordStated(r.now(), key, registrationRenewalFailure{role: role, sessionID: sessionID, cause: cause})
		r.sharedFailures.share(key)
		onlyStated = append(onlyStated, role)
	}
	return onlyStated
}

func (r *Registry) recordRenewalFailure(role, sessionID string, stated roleEpochStatement, err error) {
	if !stated.onRecord && !errors.Is(err, ErrServedElsewhere) {
		key := renewalFailureKey{role: role, sessionID: sessionID}
		r.renewalFailures.record(r.now(), key, err)
		r.sharedFailures.share(key)
	}
}

type registrationRenewalFailure struct {
	role      string
	sessionID string
	cause     error
}

func (failure registrationRenewalFailure) Error() string {
	return fmt.Sprintf("renew role %s's claim held by %s: the registration failed before its renewal: %v",
		failure.role, failure.sessionID, failure.cause)
}

func (failure registrationRenewalFailure) Unwrap() error { return failure.cause }

// RenewalFailedWithin answers the failure this registry recorded of a renewal of role's claim for
// sessionID, when it was recorded less than window ago on the registry's clock, and false when no
// failure was or the last one is older. A renewal of that claim for that session that wrote clears
// it, so a true answer is a claim this listener should have renewed and has not renewed since.
// POST /v1/roles/set's grant guard reads it through RenewalFailedFor (cmd/listener's
// roleOwnSessionVerdict), which also reads the record the machine's other listener pods shared, and
// refuses a second process of the session the role for as long as either answers true.
//
// The record is kept by role and session, not by process. A failure of the process the claim names is
// cleared by that process's next registration that renews the claim. A failure another process of the
// session recorded is under the same key, though: a restarted process whose registration or claim read
// failed while the claim still names the process before it, which has stopped. No renewal of that claim
// can land: its own process no longer registers, and no other process's renewal writes it. A window of
// zero answers false, as ClaimRenewedWithin keeps nothing at a zero window.
func (r *Registry) RenewalFailedWithin(role, sessionID string, window time.Duration) (RenewalFailure, bool) {
	now := r.now()
	r.renewalFailures.prune(now, window)
	failure, ok := r.renewalFailures.get(renewalFailureKey{role: role, sessionID: sessionID})
	if !ok || now.Sub(failure.At) >= window {
		return RenewalFailure{}, false
	}
	return failure, true
}
