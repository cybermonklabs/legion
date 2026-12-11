// A role claim's renewal: the heartbeat that says its holder's process is still answering for
// the claim, written by the registration every client repeats while it runs (RenewRoleClaims),
// the one test of it every decision that turns on a renewal reads
// (Registry.ClaimRenewedWithin), and this listener's record of the renewals that failed
// (RecordRenewalFailures, RenewalFailedWithin). It is a concern of its own, split from roles.go
// the way interest_writes.go and reaper.go are: nothing here takes a role or gives one away, and
// nothing here reads a session record - a claim's renewal is the holder's own word, and a role
// moves on the claim alone.
//
// The roles a registration renews are the role topics of the interest record its own write
// returned and the roles the role claim copy names for its session, and each is renewed only as
// its own claim record, read for that renewal, says. Neither the record nor the copy decides a
// renewal: a claim the copy lost is renewed from the record, and a claim the copy names that the
// store gives another session, or nobody, is left as the store holds it.

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// RoleRenewal is what one registration's renewal of its role claims weighed and what it wrote
// (RenewRoleClaims), which the registration route logs at DEBUG and the tests read to tell where
// a renewal took a role from.
type RoleRenewal struct {
	// Set is every role whose claim record the renewal read to renew it, sorted and without
	// repeats: the role topics of the interest record it was given (rolesOfTopics) and the roles
	// the role claim copy names for the session (RolesHeldBy) while that copy can be served
	// (weighedRoles), less the roles RoleRenewalRequest.Holds refused.
	Set []string
	// Renewed is the roles of Set whose claim the renewal wrote, sorted. A role of Set it did
	// not renew is one whose claim record names another session, a process this registration is
	// not or a hand-back, one with no claim record at all, or one whose final stage failed.
	// Success before a later restamp is not proof of renewal at that later stamp.
	Renewed []string
}

// RenewalFences captures the role copy's epoch and revisions before a session write.
// Its zero value cannot prove that a claim version preceded that write.
type RenewalFences struct {
	epoch     uint64
	revisions map[string]uint64
	watched   bool
}

// CaptureRenewalFences captures the weighed roles without I/O or applying an edge hold.
// The copy supplies only version fences, never permission to renew a claim.
func (r *Registry) CaptureRenewalFences(sessionID string, record Interest) RenewalFences {
	if r.roleWatcher == nil {
		return RenewalFences{}
	}
	set, _ := r.weighedRoles(sessionID, record.Topics)
	r.holdersMu.RLock()
	defer r.holdersMu.RUnlock()
	_, epoch := r.roleWatcher.Handle()
	fences := RenewalFences{epoch: epoch, watched: true, revisions: make(map[string]uint64, len(set))}
	for _, role := range set {
		if revision := r.roleHolders.FenceFor(epoch, role); revision > 0 {
			fences.revisions[role] = revision
		}
	}
	return fences
}

// RoleRenewalRequest describes a registration's renewal of its own process's claims.
// Record is the interest row its write returned; the copy contributes additional role names.
// Neither source decides eligibility: each authoritative claim read and CAS does.
type RoleRenewalRequest struct {
	SessionID        string
	ClientInstanceID string
	Record           Interest
	// Fences were captured before the session write that returned RegisteredAt.
	Fences RenewalFences
	// RegisteredAt is that write's actual UpdatedAt, not a maximum of listener clocks.
	RegisteredAt int64
	// Restamp writes only the standing registration's UpdatedAt and reports missing explicitly.
	// Every fallback round reads claims, restamps once, then writes at those read revisions.
	// Nil with a zero RegisteredAt selects legacy registry-clock, single-pass mode only.
	Restamp func(context.Context) (stamp int64, found bool, err error)
	// Holds is the caller's eligibility hold, nil for none.
	Holds func(role string) bool
}

// RenewRoleClaims renews the weighed claims of req.SessionID under their existing process,
// hand-back and first-heartbeat adoption rules. A processless registration renews only a
// processless claim and marks it RenewedWithoutProcess, preventing later adoption.
//
// The original stamp is used only when every eligible claim's positive revision matches its
// captured fence in the same watcher epoch. Otherwise a fresh stamp-only session write follows
// all claim reads. A CAS race restarts the whole batch, including roles already written, for
// at most three fallback rounds in ctx. Each writeRoleClaim has one attempt: a reread must
// never reuse an earlier session receipt. No eligible claim means no session write.
//
// A completed own-process stage leaves the claims at its actual session-write stamp, which
// may be numerically lower than a prior listener's. Another process's registration, an edge-only
// renewal, an abandoned operation or a bucket restore is not such a stage. Lookup judges the
// shared session record and is live at its window boundary; ClaimRenewedWithin is strict.
// Read, source and still-eligible final write failures are role-specific, recorded for the
// grant guard, and returned beside the final stage's Renewed set. Registration still succeeds.
func (r *Registry) RenewRoleClaims(ctx context.Context, req RoleRenewalRequest) (RoleRenewal, error) {
	set, _ := r.weighedRoles(req.SessionID, req.Record.Topics)
	if req.Holds != nil {
		set = slices.DeleteFunc(set, func(role string) bool { return !req.Holds(role) })
	}
	renewed, err := r.renewStage(ctx, renewalStage{
		set: set, sessionID: req.SessionID, instanceID: req.ClientInstanceID,
		fences: req.Fences, stamp: req.RegisteredAt, restamp: req.Restamp,
		legacy: req.Restamp == nil && req.RegisteredAt == 0,
	})
	return RoleRenewal{Set: set, Renewed: renewed}, err
}

// ReleaseRefusedRoleClaims frees each claim sessionID holds of a role holds refuses, whatever
// process the claim names (releaseHeldRoleClaim), and answers the roles it freed, sorted; a nil
// holds refuses none, as a nil holds renews every role (RenewRoleClaims). The roles it weighs are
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
func (r *Registry) ReleaseRefusedRoleClaims(ctx context.Context, sessionID string, holds func(role string) bool) ([]string, error) {
	if holds == nil {
		return nil, nil
	}
	var topics []string
	if row, ok := r.Cached(sessionID); ok {
		topics = row.Topics
	}
	set, viewErr := r.weighedRoles(sessionID, topics)
	var weighed, released []string
	var failures []error
	for _, role := range set {
		if holds(role) {
			continue
		}
		weighed = append(weighed, role)
		freed, err := r.releaseHeldRoleClaim(ctx, sessionID, role)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if freed {
			released = append(released, role)
		}
	}
	// weighedRoles returns only RolesHeldBy's refusal, so any refusal is the copy that could not
	// say which roles the session holds, and the scan is its answer.
	if viewErr != nil {
		scanned, err := r.releaseRefusedRoleClaimsByScan(ctx, sessionID, holds, weighed, viewErr)
		released = append(released, scanned...)
		failures = append(failures, err)
		slices.Sort(released)
		released = slices.Compact(released)
	}
	return released, errors.Join(failures...)
}

// releaseRefusedRoleClaimsByScan is ReleaseRefusedRoleClaims' fallback while the role claim copy
// cannot be served (viewErr, which the one INFO line it writes carries, as
// releaseAllRoleClaimsByScan's does): every claim of sessionID the role bucket holds of a role
// holds refuses, read from one scan of the bucket (roleClaimsUntil, bounded by ctx), is freed from
// the record the scan delivered (releaseReadRoleClaim, forced as releaseHeldRoleClaim forces it),
// and the roles freed are answered. A role of weighed, which the caller's release of the row's
// roles read already, is left alone: reading it again here would take a grant made since that
// read for the claim this release read, and free it. A key the bus refuses and a record no build
// can decode name no holder, and are left as they stand: the copy decodes each record it holds,
// so neither is a claim a servable copy would have named either. A listing that did not answer
// and a release that failed are the error, each naming what failed, and the caller refuses the
// registration.
func (r *Registry) releaseRefusedRoleClaimsByScan(ctx context.Context, sessionID string, holds func(role string) bool, weighed []string, viewErr error) ([]string, error) {
	r.logger().Info("role registry fell back to a scan of the role bucket to release a session's claims of roles it may not hold; its claim view cannot be served",
		slog.String("session_id", sessionID),
		slog.String("reason", viewErr.Error()),
	)
	claims, answered, err := bus.Bounded(ctx, r.roles().Conn(), func() ([]scannedRoleClaim, error) { return r.roleClaimsUntil(ctx) })
	if !answered || err != nil {
		return nil, fmt.Errorf("list the role bucket's keys to release %s's claims of roles it may not hold: %w", sessionID, err)
	}
	var released []string
	var failures []error
	for _, scanned := range claims {
		if scanned.Err != nil || scanned.Claim.HolderSessionID != sessionID || holds(scanned.Role) || slices.Contains(weighed, scanned.Role) || r.roles().RefusesRead(scanned.Role) != nil {
			continue
		}
		stands, err := r.releaseReadRoleClaim(ctx, sessionID, scanned.Role, scanned.Claim, RoleReleaseAuthority{Force: true})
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

// releaseHeldRoleClaim frees role's claim when it names sessionID, whatever process it names, and
// reports whether it freed it: the release of a refused role (ReleaseRefusedRoleClaims), which
// the registration of that very session asks for, so the process a claim names does not decide
// it as it decides a hand-back (RoleReleaseAuthority.Force). A claim of another session, a role no
// record claims and a claim granted since the read, to another or to this session again
// (RoleClaim.sameGrant), are none of its business, and none is an error. A claim it could not
// read is: nothing can say it is not the session's.
func (r *Registry) releaseHeldRoleClaim(ctx context.Context, sessionID, role string) (bool, error) {
	claim, err := r.RoleClaim(ctx, role)
	if err != nil {
		return false, fmt.Errorf("read role %s's claim to release it from %s: %w", role, sessionID, err)
	}
	if claim.Revision == 0 || claim.HolderSessionID != sessionID {
		return false, nil
	}
	stands, err := r.releaseReadRoleClaim(ctx, sessionID, role, claim, RoleReleaseAuthority{Force: true})
	if err != nil {
		return false, err
	}
	return !stands, nil
}

// weighedRoles is the roles an act on sessionID's claims weighs: the role topics of topics, an
// interest record's (rolesOfTopics), and the roles the role claim view names for sessionID
// (RolesHeldBy), sorted and without repeats. It reads nothing from either bucket. Each source only
// names a claim to read, and the claim records decide every role of the set.
//
// A view that cannot be served (ErrRoleViewNotReady) names no roles, so the set is the record's
// roles alone, and the view's refusal is returned beside it. A renewal weighs that set and reads
// the refusal as no error (RenewRoleClaims, RecordRenewalFailures). A deregistration releases
// that set and then falls back to the scan of the bucket the refusal calls for
// (releaseAllRoleClaims), since a set without the view's roles is not every claim the session
// holds.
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

// rolesOfTopics is the roles whose lane topics topics names (roleOfTopic), sorted and without
// repeats: the roles an interest record says its session was given, since a grant writes the
// role's lane topic into its holder's record beside the claim (SetRoleWithPrevious). It is the
// one reading of a record's roles, so every act that takes roles from an interest record reads
// them the same way.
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

// roleOfTopic is the claim key of the role whose lane topic (contracts.RoleTopicPrefix) topic is,
// and false for a topic that is not a role lane's. The lane is read in either form: the new form
// names a project before the role (contracts.RoleSubject) and is keyed as a claim of that name is
// (RoleClaimKeyOf), so a free-form role under a project key reads as that project's own claim;
// its old form (contracts.LegacyTwin) is the role's lane as a record of the old form holds it,
// which is also how a lane under every project (`*`) reads. A lane topic whose role is empty, or
// holds a subscription wildcard (* or >), names no one role and answers false too. It is the one
// reading of a topic's role, so a release of named topics (releaseRoleClaims) and a record's roles
// (rolesOfTopics) read a topic the same way.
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

// renewalStage is the shared batch protocol for a registration and an unacknowledged grant.
// A held claim supplies its first read and forbids adoption; later rounds always read again.
type renewalStage struct {
	set                   []string
	sessionID, instanceID string
	fences                RenewalFences
	stamp                 int64
	restamp               func(context.Context) (int64, bool, error)
	legacy                bool
	held                  *RoleClaim
}

type renewalStageClaim struct {
	claim   RoleClaim
	err     error
	renewed bool
	raced   bool
}

func (s renewalStage) eligible(claim RoleClaim) bool {
	if claim.Revision == 0 || claim.HolderSessionID != s.sessionID || claim.HandedBack {
		return false
	}
	if s.held != nil {
		return claim.HeldByProcess(s.instanceID)
	}
	if claim.ClientInstanceID == "" {
		return s.instanceID == "" || !claim.RenewedWithoutProcess
	}
	return claim.HeldByProcess(s.instanceID)
}

// renewStage compares the entire eligible batch before a write and never reuses a receipt after
// a reread. The legacy single pass intentionally drops CAS losses without retry or failure.
func (r *Registry) renewStage(ctx context.Context, req renewalStage) ([]string, error) {
	claims := make([]renewalStageClaim, len(req.set))
	for round, first := 0, true; ; first = false {
		eligible := 0
		for i, role := range req.set {
			var claim RoleClaim
			var err error
			if first && req.held != nil {
				claim = *req.held
			} else {
				claim, err = r.RoleClaim(ctx, role)
			}
			claims[i] = renewalStageClaim{claim: claim, err: err}
			if err == nil && req.eligible(claim) {
				eligible++
			}
		}
		if eligible == 0 {
			break
		}
		fast := first && req.fences.watched && r.roleWatcher != nil &&
			r.roleViewEpoch() == req.fences.epoch && req.stamp > 0
		if fast {
			for i, current := range claims {
				if current.err == nil && req.eligible(current.claim) &&
					req.fences.revisions[req.set[i]] != current.claim.Revision {
					fast = false
					break
				}
			}
		}
		stamp := req.stamp
		var sourceErr error
		if req.legacy {
			stamp = r.now().UnixMilli()
		} else if !fast {
			round++
			if req.restamp == nil {
				sourceErr = errors.New("no stamp-only registration writer")
			} else {
				var found bool
				stamp, found, sourceErr = req.restamp(ctx)
				if sourceErr == nil && !found {
					sourceErr = errors.New("the registration is missing")
				}
			}
		}
		if sourceErr == nil && stamp <= 0 && !req.legacy {
			sourceErr = errors.New("the registration stamp is not positive")
		}
		if sourceErr != nil {
			for i := range claims {
				if claims[i].err == nil && req.eligible(claims[i].claim) {
					claims[i].err = sourceErr
				}
			}
			break
		}
		raced := false
		for i, role := range req.set {
			current := &claims[i]
			if current.err != nil || !req.eligible(current.claim) {
				continue
			}
			outcome, _, err := r.writeRoleClaim(ctx, current.claim, roleClaimWrite{
				role: role, attempts: 1, writes: req.eligible,
				send: func(claim RoleClaim) (uint64, error) {
					claim.RenewedAt = stamp
					if req.held == nil {
						claim.ClientInstanceID = req.instanceID
						claim.RenewedWithoutProcess = req.instanceID == ""
					}
					data, err := encodeRoleClaim(claim)
					if err != nil {
						return 0, err
					}
					return r.roles().Update(role, data, claim.Revision)
				},
				landed: func(_ RoleClaim, revision, epoch uint64) {
					r.setOwnRoleHolder(role, req.sessionID, revision, epoch)
				},
			})
			current.err = err
			current.renewed = outcome == roleClaimWriteLanded
			current.raced = outcome == roleClaimWriteRaced || outcome == roleClaimWriteMissing
			raced = raced || current.raced
		}
		if !raced || req.legacy {
			break
		}
		if round == 3 {
			// A changed holder, process or hand-back is skipped, not guarded as an eligible failure.
			for i, role := range req.set {
				if !claims[i].raced {
					continue
				}
				claim, err := r.RoleClaim(ctx, role)
				if err == nil && req.eligible(claim) {
					err = errors.New("the claim changed under every renewal stage")
				}
				claims[i].err = err
			}
			break
		}
	}
	var renewed []string
	var failures []error
	for i, role := range req.set {
		current := claims[i]
		key := renewalFailureKey{role: role, sessionID: req.sessionID}
		if current.err != nil {
			err := fmt.Errorf("renew role %s's claim held by %s: %w", role, req.sessionID, current.err)
			r.renewalFailures.record(r.now(), key, err)
			failures = append(failures, err)
		} else if current.renewed {
			r.renewalFailures.clear(key)
			renewed = append(renewed, role)
		}
	}
	return renewed, errors.Join(failures...)
}

// ClaimRenewedWithin reports whether claim's holder answered for it less than liveWindow ago
// (RoleClaim.LastAnsweredAt), as of this registry's clock. It is the one test of a claim's
// renewal, and every decision that turns on one reads it through this method - this registry's
// own role claim reaper (ReapRoleClaims) and POST /v1/roles/set weighing a claim held under the
// claimant's own session id - so the sweep and the route can never disagree over which claims a
// holder still renews, nor over the instant they weigh them at: there is one clock, this
// registry's, which a test moves (WithClock) and both readings then move with.
//
// A liveWindow of zero is a caller that configured no live window, and keeps nothing; so is a
// claim that carries neither a renewal nor a claim time, whose renewal is older than any window.
// A claim an earlier build wrote carries no renewal and is weighed at the moment it was claimed,
// which LastAnsweredAt says: it is renewed while that moment is inside the window, and stale
// once it is older.
func (r *Registry) ClaimRenewedWithin(claim RoleClaim, liveWindow time.Duration) bool {
	return liveWindow > 0 && r.now().Sub(time.UnixMilli(claim.LastAnsweredAt())) < liveWindow
}

// RenewalFailure is one renewal of a role's claim for one holder session that failed, as this
// registry recorded it (RenewalFailedWithin).
type RenewalFailure struct {
	// At is when the failure was recorded, on the registry's clock (WithClock).
	At time.Time
	// Err is the failure, naming the role and the session: the renewal's own read or write
	// (RenewRoleClaims), or the registration's store work that failed before its renewal could
	// run (RecordRenewalFailures).
	Err error
}

// renewalFailureKey names the renewal a failure is recorded against: one role's claim, for one
// holder session.
type renewalFailureKey struct {
	role      string
	sessionID string
}

// renewalFailures is this registry's record of the renewals that failed, keyed by role and
// holder session: the one place that says a claim this listener should have renewed may have
// gone unrenewed, since the claim record itself cannot say a heartbeat was missed. It is in
// memory and this listener's own: another listener's failures are not in it, and a restart
// forgets them, as it forgets the registrations behind them. Its mutex is its own and not
// holdersMu, since nothing in it is the claim copy's, and every caller reads the copy before it
// takes this lock and never under it.
type renewalFailures struct {
	mu      sync.Mutex
	entries map[renewalFailureKey]RenewalFailure
}

// record records err against key at now, in place of any earlier failure of that key.
func (f *renewalFailures) record(now time.Time, key renewalFailureKey, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.entries == nil {
		f.entries = map[renewalFailureKey]RenewalFailure{}
	}
	f.entries[key] = RenewalFailure{At: now, Err: err}
}

// clear removes key's failure.
func (f *renewalFailures) clear(key renewalFailureKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.entries, key)
}

// get answers key's failure, if one is recorded.
func (f *renewalFailures) get(key renewalFailureKey) (RenewalFailure, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	failure, ok := f.entries[key]
	return failure, ok
}

// prune removes every entry window old or older as of now: such an entry is outside the window
// RenewalFailedWithin reads it in, so no reader at that window can be answered with it. The role
// claim reaper's pass calls it (ReapRoleClaims), the one caller handed the deployment's live
// window. An entry that passes the window between two passes only takes memory until the next,
// since RenewalFailedWithin answers none older than the window it is asked about.
func (f *renewalFailures) prune(now time.Time, window time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	maps.DeleteFunc(f.entries, func(_ renewalFailureKey, failure RenewalFailure) bool {
		return now.Sub(failure.At) >= window
	})
}

// RecordRenewalFailures records cause as a renewal failure of every role sessionID may hold, for a
// registration that failed before its renewal could run: at its store work (the interest record's
// read or write, or the session entry's write), or at a consumer call that went unanswered because
// NATS is reconnecting or the request was lost with its connection (cmd/listener's
// deliveryRefusal.unanswered). Such a registration renews nothing, so every claim it would have
// renewed goes unrenewed as surely as one whose own read failed. The
// roles are the ones the renewal would have weighed but for the record it never got
// (weighedRoles): the role claim copy's for sessionID while it can be served, and the role topics
// of the session's cached interest row (Cached), so a role the copy lost still gets its record
// when the registration's own read of the interest record is what failed. It reads nothing from
// either bucket, since the bus it would read is the one that just failed the registration.
func (r *Registry) RecordRenewalFailures(sessionID string, cause error) {
	var topics []string
	if row, ok := r.Cached(sessionID); ok {
		topics = row.Topics
	}
	roles, _ := r.weighedRoles(sessionID, topics)
	for _, role := range roles {
		r.renewalFailures.record(r.now(), renewalFailureKey{role: role, sessionID: sessionID},
			fmt.Errorf("renew role %s's claim held by %s: the registration failed before its renewal: %w", role, sessionID, cause))
	}
}

// RenewalFailedWithin answers the failure this registry recorded of a renewal of role's claim for
// sessionID, when it was recorded less than window ago on the registry's clock, and false when no
// failure was or the last one is older. A renewal of that claim for that session that wrote clears
// it, so a true answer is a claim this listener should have renewed and has not renewed since.
// POST /v1/roles/set's grant guard reads it (cmd/listener's roleOwnSessionVerdict), and refuses a
// second process of the session the role for as long as it answers true.
//
// This is the one place that says how long the record stands, and every reader points here. The
// record is kept by role and session, not by process, so only a renewal that writes the claim
// clears it. A failure of the process the claim names is cleared by that process's next
// registration that renews the claim. A failure another process of the session recorded is under
// the same key, though: a restarted process whose registration or claim read failed while the
// claim still names the process before it, which has stopped. No renewal of that claim can land -
// its own process no longer registers, and no other process's renewal writes it - so nothing
// clears that record, and it answers until window has passed since the last failure, whatever
// the session's later registrations do. A window of zero answers false, as ClaimRenewedWithin
// keeps nothing at a zero window.
func (r *Registry) RenewalFailedWithin(role, sessionID string, window time.Duration) (RenewalFailure, bool) {
	failure, ok := r.renewalFailures.get(renewalFailureKey{role: role, sessionID: sessionID})
	if !ok || r.now().Sub(failure.At) >= window {
		return RenewalFailure{}, false
	}
	return failure, true
}
