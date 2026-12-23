// A role's claim write: the request a claim states, the write with the revision it read and its
// retries, and the budget and rollback the write keeps (SetRoleWithPrevious).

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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// ErrRoleClaimContended is an outright claim (no IfClaimRevision, not soft) whose every try of its
// write met a conflict until its context ended: each try read the claim record and wrote with the
// revision it read, and each time another write of the record had landed between the two. Nothing
// was written, and the role stands as the record that is there says. The claim route answers it
// 503 with Retry-After: 1, and its client claims again.
var ErrRoleClaimContended = errors.New("the role's claim record changed under every try of this claim's write")

// RoleClaimRequest is one claim of a role, as SetRoleWithPrevious takes it: who is claiming,
// under which process, what it is claiming, and the preconditions it is claiming under. The
// fields are named because a claim states five strings in a row - the session, the machine, the
// process, the role and the predecessor - and any two of them swapped would still compile and
// would still write a claim, naming the wrong session or taking the role from the wrong one.
//
// The zero value of a field is a caller that states nothing there: no process, no registration
// time, no predecessor, no precondition and nothing supersedable, which is the hard
// last-claim-wins claim SetRole makes.
type RoleClaimRequest struct {
	// SessionID is the session the claim makes the holder of Role, and MachineID the machine
	// its interest record is written for (mergeStoredRow).
	SessionID string
	MachineID string
	// ClientInstanceID is the client instance of the claimant's own process, which the claim
	// records as the process that holds the role (RoleClaim.ClientInstanceID). A caller with
	// no instance to give states none, and the claim then names no process.
	ClientInstanceID string
	// RegisteredAt is the registration time (session.SessionEntry.UpdatedAt, Unix milliseconds)
	// the claimant's registration refresh wrote in the same request, just before this claim
	// (session.SessionRegistry.PutClearingGap, from cmd/listener's roleSetHandler). The claim is
	// stamped claimed and renewed at it (RoleClaim.ClaimedAt, RoleClaim.RenewedAt) in place of this
	// registry's clock. A role lookup judges a holder by its registration time
	// (session.StateOf), and POST /v1/roles/set judges a claim held under the claimant's own
	// session id by the claim's renewal (ClaimRenewedWithin). With one stamp for both, a holder
	// the lookup reads as lapsed is one whose claim the route reads as no longer renewed; a claim
	// stamped at its own write, a few bus round trips after the refresh, read as renewed for that
	// much longer, and a claimant that claimed as soon as the lookup answered 404 was refused 409.
	// The stamp is that time as it stands, never the later of it and the claim it replaces
	// (Registry.RenewRoleClaims says why). Zero, for a caller that refreshes no registration,
	// stamps this registry's clock.
	RegisteredAt int64
	// Role is the role claimed, whose lane topic the claim writes onto the holder's interest
	// record (contracts.RoleTopicPrefix).
	Role string
	// PreviousSessionID is the session a soft claim continues, recorded as the claim's own
	// provenance and weighed nowhere here. It is written only on a soft claim.
	PreviousSessionID string
	// Soft is a claim that takes the role only from a holder listed in Supersedable; a hard
	// claim takes it from whoever holds it.
	Soft bool
	// IfClaimRevision, when it is not nil, is the revision the caller read the role's claim
	// at, and the claim lands only while the bucket still holds that very revision; 0 names a
	// role with no claim record at all.
	IfClaimRevision *uint64
	// Supersedable lists the holders a soft claim may take the role from, which the caller has
	// established may lose it. A soft claim that finds any other holder is refused.
	Supersedable []string
	// BeforeTry, when it is not nil, runs before each try of the claim's write, with the claim
	// record that try read and will write over, once the claim has been decided and before
	// anything of the try is written: a soft claim and a claim with IfClaimRevision make one
	// try, an outright claim one per read until a write lands (SetRoleWithPrevious). An error it
	// returns ends the claim with nothing written, the claimant's interest topic rolled back as a
	// claim that did not land rolls it back, and is returned as it is. The listener's claim
	// route publishes the takeover record of the holder that read names here, so a claim that
	// lands always has its record first.
	BeforeTry func(ctx context.Context, read RoleClaim) error
	// Sent is the series the caller counts the claim's interest-bucket writes on, nil for none:
	// each write of its role topic onto the claimant's record (mergeStoredRow), the topic's removal
	// from the former holder's record, the rollback's removal and its restore (restoreClaimTopic),
	// each counted as it is sent. The claim record's own writes are the role bucket's, and are not.
	Sent bus.Sent
}

// SetRole makes sessionID the holder of role. A hard claim (soft=false) is
// last-claim-wins: it takes the role from whoever holds it. A soft claim
// succeeds only if the role is unheld or held by a session listed in
// supersedable; any other holder returns *ErrRoleHeld and leaves the claim
// untouched, and a holder that is sessionID itself is no exception. A session
// id names no process - a second process can resume a live session's id - so
// a claim whose holder is the claimant's own session id is weighed by the
// caller like any other holder's, and reaches here listed in supersedable or
// refused. Callers decide what "supersedable" means — the listener passes the
// ids it has established may lose the role: a holder that is not live; the
// claimant's own declared predecessor when that predecessor is not live
// either, when its record carries the claimant's own client instance id, or
// when either it or the claimant carries no client instance id; and the
// claimant's own session id when the standing claim names the claimant's own
// process, or when nobody has renewed that claim inside the live window
// (Registry.ClaimRenewedWithin). So a resumed session can recover a role its
// own earlier session held without ever taking one from a live peer, from a
// live session of another client instance, or from another process holding
// the role under the very session id it is claiming as its own.
//
// The claim it writes names no client instance (RoleClaim.ClientInstanceID): its callers hold
// none to give, so each leaves RoleClaimRequest.ClientInstanceID empty, and the claim says which
// session holds the role without saying which process does.
func (r *Registry) SetRole(sessionID, machineID, role string, soft bool, supersedable ...string) (Interest, RoleClaim, error) {
	return r.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID:    sessionID,
		MachineID:    machineID,
		Role:         role,
		Soft:         soft,
		Supersedable: supersedable,
	})
}

// SetRoleWithPrevious writes req's claim, and records the session ID that a successful soft claim
// continues (RoleClaimRequest.PreviousSessionID). The predecessor is provenance only: the
// listener has already evaluated the soft-claim rules against it, and a predecessor it decided
// may not lose the role reaches this call as provenance with no place in Supersedable, so this
// call answers *ErrRoleHeld naming the holder exactly as it does for any other live holder.
//
// A soft claim is refused the role whenever its holder is not listed in Supersedable, and a
// holder equal to req.SessionID is weighed like any other: the claimant's own session id buys it
// nothing here, because a session id names no process and a second process that resumed that id
// would otherwise take the role from the first by claiming under the id it shares. The one
// caller that can tell the two apart lists that holder itself (POST /v1/roles/set, which reads
// the standing claim's own process and renewal), so a claim arriving with its own session id as
// the holder and nothing in Supersedable is *ErrRoleHeld naming that holder.
//
// req.ClientInstanceID is the client instance of the claimant's own process, which the claim
// records as the process that holds the role (RoleClaim.ClientInstanceID), and the claim is
// stamped claimed and renewed at the same moment (ClaimedAt and RenewedAt): req.RegisteredAt, the
// registration time the claimant's refresh wrote in the same request, where the caller states one
// (RoleClaimRequest.RegisteredAt says why), and one reading of this registry's clock otherwise. So
// a claim is live when it lands: that registration time is no earlier than the refresh's own start
// (session.SessionRegistry.PutClearingGap), and a claim's tries end inside its route's budget. A
// caller with no instance to give states none, and the claim then names no process.
//
// The record it writes is a fresh claim and never the standing one amended: every field this
// build knows is written anew, and only the keys this build does not know are carried over from
// the claim it read, whichever session holds that claim (RoleClaim.unknown, encodeRoleClaim).
// So the hand-back mark goes with the claim it was written on (RoleClaim.HandedBack): a role
// granted again to the very process that handed it back is that process's to renew from this
// write on, which is how a holder takes back a role it gave up without waiting out the role claim
// reaper. The record carries a grant id this call draws at random (RoleClaim.GrantID), so a
// hand-back that read the claim before this one tells the two apart whatever millisecond each was
// stamped in.
//
// Each bucket call waits no longer than ctx (bus.BoundedOn): POST /v1/roles/set passes its request's
// own context. A call ctx abandoned may still land after this answer. Every claim's write is
// conditional on the entry its claim was read at, from the role bucket stream's leader
// (readRoleRecordFromLeader): the claim's own revision, the marker of the release that ended the
// last claim, or no entry at all. So the record it writes over is the one it read, a claim
// released again since its read among those it refuses, and an abandoned write landing late lands
// over nothing that came after its read. A hard claim that names no IfClaimRevision is not refused
// for a conflict: it reads the record again and writes again, until ctx ends, and the last write
// still wins, so two honest concurrent claimants both land, the later write holding the role; one
// that meets a conflict at every try until ctx ends writes nothing and is ErrRoleClaimContended. A
// soft claim's write is one try, so it lands only if no other claim did since; the loser of that
// race is answered *ErrRoleHeld for the holder it then reads, and the write's own refusal (an
// error matching nats.ErrKeyExists) where the claim that beat it was released again before that
// read, so no holder is left to name. A claim that names an IfClaimRevision is one try too, hard
// or soft, since that revision is the precondition described below. Either way the claim that
// lands makes req.SessionID the holder it asked to be; the interest write is mergeStoredRow's,
// which merges the role's lane topic only into a row of the claimant the bucket holds and this
// build can decode, and writes nothing otherwise, the claim still landing. req.BeforeTry runs
// before each try, on the record that try read.
//
// The claim alone says who holds the role (RolesHeldBy, and role delivery), so the two cleanups
// that follow are best-effort tidying of interest topics, within ctx like the rest: the rollback of
// req.SessionID's topic when its claim did not land, and the removal of the role's topic from the
// old holder's record once it did. A topic either leaves behind gives nobody the role. A claim that
// landed is a success whatever its old holder's cleanup did: one that failed is logged at WARN, and
// one ctx ended before it finished at INFO, since nothing failed there.
//
// req.IfClaimRevision, when it is not nil, is the revision the caller read the role's claim at,
// and this call takes the role only while the bucket still holds that very revision: another one,
// a record where the caller expected none (IfClaimRevision 0), or none where it expected one is
// *ErrRoleClaimRevisionMismatch, and so is a claim that passed that check and then lost the
// write's own compare-and-swap to a claim that landed in between. It writes no claim record
// either way, so the role is left exactly as the claim that stands left it: the precondition is
// weighed before the claimant's interest record is touched, and a claim that lost the
// compare-and-swap rolls that record's topic back unless the winning claim names that same
// session, whose record then keeps the lane topic of the role it now holds. It is the
// precondition a scheduler needs that last-claim-wins and the soft rules cannot give it: a read of
// the role and the claim that follows are one decision, and a claim that landed between them
// refuses this one rather than being overwritten by it. A nil IfClaimRevision claims as before.
func (r *Registry) SetRoleWithPrevious(ctx context.Context, req RoleClaimRequest) (Interest, RoleClaim, error) {
	roleTopic := contracts.RoleTopicPrefix + req.Role
	// The claim's own work runs under tries, which ends a reserve before ctx does, so the rollback
	// of a claim that wrote nothing still has that reserve of ctx's budget (claimCleanupContext):
	// a claim whose tries ran to their end is answered inside ctx's deadline, rollback included.
	tries, cancelTries := r.claimTriesContext(ctx)
	defer cancelTries()
	oldClaim, writeRev, floorEpoch, err := r.readRoleRecordFromLeader(tries, req.Role)
	if err != nil {
		return Interest{}, RoleClaim{}, err
	}
	// Before the soft rules and before any write: the caller's own precondition, weighed on the
	// read this call made itself, so the revision compared is the one its conditional write is
	// conditional on. A delete or purge marker has oldClaim.Revision == 0 so a marker's storage
	// revision is never compared or answered as claim_revision.
	if req.IfClaimRevision != nil && *req.IfClaimRevision != oldClaim.Revision {
		return Interest{}, RoleClaim{}, &ErrRoleClaimRevisionMismatch{
			Role:        req.Role,
			Expected:    *req.IfClaimRevision,
			Actual:      oldClaim.Revision,
			Holder:      oldClaim.HolderSessionID,
			HolderEpoch: oldClaim.HolderEpoch(),
		}
	}

	oldSessionID := oldClaim.HolderSessionID
	if req.Soft && oldSessionID != "" && !slices.Contains(req.Supersedable, oldSessionID) {
		return Interest{}, RoleClaim{}, &ErrRoleHeld{
			Role:        req.Role,
			Holder:      oldSessionID,
			HolderEpoch: oldClaim.HolderEpoch(),
		}
	}

	item, err := r.mergeStoredRow(tries, Interest{SessionID: req.SessionID, MachineID: req.MachineID}, []string{roleTopic}, req.Sent)
	if err != nil {
		return Interest{}, RoleClaim{}, err
	}

	roles := r.roles()
	randomID := id.New()
	var (
		claim    RoleClaim
		revision uint64
		epoch    uint64
	)
	for {
		var holderEpoch uint64
		sameHolder := oldClaim.Revision != 0 &&
			oldClaim.HolderSessionID == req.SessionID &&
			oldClaim.HeldByProcess(req.ClientInstanceID)
		if sameHolder && oldClaim.HolderEpoch() > 0 {
			holderEpoch = oldClaim.HolderEpoch()
		} else {
			var (
				raiseErr error
				epochAt  time.Time
			)
			holderEpoch, epochAt, raiseErr = r.raiseHolderEpoch(tries, floorEpoch)
			if raiseErr != nil {
				aheadErr := fmt.Errorf("%w: role %s: %w", ErrRoleEpochAheadOfClock, req.Role, raiseErr)
				r.logger().Warn("registry role claim gave up: the role's holder epoch stayed ahead of this listener's clock for the claim's whole budget",
					slog.String("role", req.Role),
					slog.String("session_id", req.SessionID),
					slog.Uint64("floor_epoch", floorEpoch),
					slog.Int64("clock_epoch", epochAt.UnixMicro()),
					slog.String("error", aheadErr.Error()))
				r.rollBackClaimTopic(ctx, req, roleTopic)
				return Interest{}, RoleClaim{}, aheadErr
			}
		}
		if req.BeforeTry != nil {
			if hookErr := req.BeforeTry(tries, oldClaim); hookErr != nil {
				r.rollBackClaimTopic(ctx, req, roleTopic)
				return Interest{}, RoleClaim{}, hookErr
			}
		}
		// The claim replaces the stored one at its revision, keeping the fields a newer build stored
		// in it that this build does not know. It is stamped at the registration time its request
		// wrote, where the caller states one (RoleClaimRequest.RegisteredAt), and otherwise at the
		// registry's clock.
		now := req.RegisteredAt
		if now == 0 {
			now = r.now().UnixMilli()
		}
		claim = RoleClaim{
			HolderSessionID:   req.SessionID,
			ClaimedAt:         now,
			PreviousSessionID: "",
			GrantID:           formatEpochGrantID(holderEpoch, randomID),
			unknown:           oldClaim.unknown,
			ClientInstanceID:  req.ClientInstanceID,
			RenewedAt:         now,
		}
		if req.Soft {
			claim.PreviousSessionID = req.PreviousSessionID
		}
		data, err := encodeRoleClaim(claim)
		if err != nil {
			return Interest{}, RoleClaim{}, err
		}
		epoch = r.roleViewEpoch()
		// Every claim writes with the revision of the record it read, from the bucket stream's
		// leader (readRoleRecordFromLeader): 0 where the subject holds no message, the marker's
		// revision over a delete or purge marker that ended the last claim, and the standing
		// claim's revision over a claim. So the record a claim writes over is the record it read
		// and took E from, and the holder it read - the one whose takeover record BeforeTry
		// published - is the holder it really replaced. A key with no message is written with an
		// update conditional on revision 0, which is the first write of nats.go's Create: Create
		// itself is not used, because a create refused over a marker updates at that marker's
		// revision (nats.go@v1.55.0 kv.go:729-739), sending the same bytes, computed from another
		// record, over a claim and release made after this read.
		//
		// A soft claim and a claim carrying IfClaimRevision make one try, because their refusal is
		// the point: a soft claim read a holder it was allowed to take the role from, and a claim
		// with a revision of its own required that very record, so a claim that landed since must
		// not be taken silently. Their losers are answered below.
		//
		// An outright claim has no refusal at all, so a conflict - another claim landed, or a
		// renewal or a release wrote the record, between this try's read and its write - is read
		// again, its E and its epoch computed again, and written again, each try with its own
		// BeforeTry, until its tries end, and the last write still wins. One conditional write
		// lands per revision, so N claimants of one role take N rounds, each a read and a write of
		// a few milliseconds, well inside the claim route's budget. A claim that meets a conflict
		// at every try until its tries end writes nothing and is ErrRoleClaimContended, which its
		// client meets as a 503 to retry.
		//
		// Every read after a lost conflict, the outright claim's read before its next try and the
		// read below that names the claim that stands to a loser, reads past the record the lost
		// write was conditional on (readRoleRecordPastFromLeader): a bucket of more than one copy
		// refuses the write while the write that won is still being replicated, before its leader
		// stores that write, and a read at once would answer the record both writers read.
		var answered bool
		revision, answered, err = bus.BoundedOn(tries, roles, func() (uint64, error) {
			return roles.UpdateWithin(tries, req.Role, data, writeRev)
		})
		if !answered {
			err = fmt.Errorf("write role %s's claim: %w", req.Role, err)
		}
		if err == nil {
			claim.Revision = revision
			break
		}
		if answered && !req.Soft && req.IfClaimRevision == nil && bus.IsCASConflict(err) {
			var readErr error
			if tries.Err() == nil {
				var (
					nextClaim    RoleClaim
					nextWriteRev uint64
					nextFloor    uint64
				)
				if nextClaim, nextWriteRev, nextFloor, readErr = r.readRoleRecordPastFromLeader(tries, req.Role, writeRev); readErr == nil {
					oldClaim = nextClaim
					writeRev = nextWriteRev
					floorEpoch = nextFloor
					continue
				}
			}
			if tries.Err() != nil {
				r.rollBackClaimTopic(ctx, req, roleTopic)
				return Interest{}, RoleClaim{}, fmt.Errorf("%w: role %s: %w", ErrRoleClaimContended, req.Role, err)
			}
			err = errors.Join(err, readErr)
		}
		// The claim's tries can have ended in the write they abandoned, or before that write
		// started: the read that decides the rollback and the rollback itself still run, in the
		// reserve of ctx's budget (claimCleanupContext), as rollBackClaimTopic's do. Every branch
		// below returns, so the cleanup context is the loop's last.
		cleanup, cancelCleanup := r.claimCleanupContext(ctx)
		defer cancelCleanup()
		// The topic goes back only where the role did not end up with this session, which is
		// the session's and not the process's: one interest record serves every process
		// running under one session id, so a claim refused because the claim that won names
		// this session - the claimant's own process's, another process's, or a claim that
		// names none - leaves that record alone. It carries the lane topic of the role that
		// session now holds, the interest half of the claim that stands (rollBackUnlessHeld).
		var (
			current   RoleClaim
			holderErr error
		)
		if answered && bus.IsCASConflict(err) {
			current, _, _, holderErr = r.readRoleRecordPastFromLeader(cleanup, req.Role, writeRev)
		} else {
			current, holderErr = r.RoleClaimFromLeader(cleanup, req.Role)
		}
		if rollbackErr := r.rollBackUnlessHeld(cleanup, req, roleTopic, current, holderErr); rollbackErr != nil {
			return Interest{}, RoleClaim{}, errors.Join(err, holderErr, rollbackErr)
		}
		holder := current.HolderSessionID
		// A conditional claim that lost the write's own compare-and-swap (bus.IsCASConflict)
		// lost it to a claim that landed after the read this call weighed its precondition on:
		// the precondition failing a moment later, not a storage failure, and the caller is
		// told exactly that rather than reading an unexplained failure or another session's
		// name. A winner naming the claimant itself is no exception here, where it is one for
		// a write whose answer did not come just below: the revision the caller sequenced its
		// decision on is gone either way, and the claim that stands is not the one it made.
		//
		// The claim that stands is this claimant's own concurrent success only where it names
		// the claimant's session and the very process the claimant stated
		// (RoleClaim.HeldByProcess): a session id names no process, so a second process that
		// resumed this id could be the one holding that claim, and answering success over it
		// tells this claimant it holds a role another process holds - which is how two
		// processes of one session id came to answer for one role. A claimant that states no
		// process is told success by no claim at all: an absent instance names no process and
		// matches nothing, here as everywhere else a claim is weighed against a process, and a
		// claim naming none is the one record any process of that session id could have
		// written. Such a claimant is answered the failure its write met, and the role stays
		// with whatever claim stands. Its answer carries that claim, the record that decided it.
		heldBySession := holderErr == nil && holder == req.SessionID
		heldByClaimant := heldBySession && current.HeldByProcess(req.ClientInstanceID)
		conditionalLoss := req.IfClaimRevision != nil && holderErr == nil && bus.IsCASConflict(err)
		if heldByClaimant && !conditionalLoss {
			return item, current, nil
		}
		if holderErr != nil {
			return Interest{}, RoleClaim{}, errors.Join(err, holderErr)
		}
		if conditionalLoss {
			return Interest{}, RoleClaim{}, &ErrRoleClaimRevisionMismatch{
				Role:        req.Role,
				Expected:    *req.IfClaimRevision,
				Actual:      current.Revision,
				Holder:      holder,
				HolderEpoch: current.HolderEpoch(),
			}
		}
		// A soft claim that lost its conditional write (wrong last sequence, bus.IsCASConflict)
		// lost to a concurrent claimant; report that as held rather than as a storage failure.
		if req.Soft && holder != "" {
			return Interest{}, RoleClaim{}, &ErrRoleHeld{
				Role:        req.Role,
				Holder:      holder,
				HolderEpoch: current.HolderEpoch(),
			}
		}
		return Interest{}, RoleClaim{}, err
	}
	oldSessionID = oldClaim.HolderSessionID
	r.setOwnRoleHolder(req.Role, req.SessionID, revision, epoch)
	// A claim of another process of this session that wrote nothing can have taken the topic back
	// off the record between this claim's merge of it and its write: its rollback decides on a read
	// of the claim made before that write landed (restoreClaimTopic). The topic is merged again,
	// in the reserve of ctx's budget, which writes nothing while the record carries it; a merge that
	// fails is logged and changes nothing the claim answers, since the claim record, which every
	// role route reads, stands.
	ensureCtx, cancelEnsure := r.claimCleanupContext(ctx)
	if ensured, ensureErr := r.mergeStoredRow(ensureCtx, Interest{SessionID: req.SessionID, MachineID: req.MachineID}, []string{roleTopic}, req.Sent); ensureErr == nil {
		item = ensured
	} else {
		r.logger().Warn("registry role claim could not confirm its role topic on the claimant's interest record",
			slog.String("role", req.Role),
			slog.String("session_id", req.SessionID),
			slog.String("error", ensureErr.Error()))
	}
	cancelEnsure()
	if oldSessionID != "" && oldSessionID != req.SessionID {
		err := r.removeInterestTopics(ctx, oldSessionID, []string{roleTopic}, req.Sent)
		switch {
		case err == nil, errors.Is(err, nats.ErrKeyNotFound):
		case errors.Is(err, bus.ErrRefused):
			// The old holder's id is a key NATS refuses (too long, or outside its key alphabet): an
			// earlier build registered it, or a stored claim names it. The interest reaper removes
			// the old holder's interest once its session is gone, or skips one no KV call can delete.
			r.logger().Warn("registry role claim left an old holder's interest it cannot write to the reaper",
				slog.String("role", req.Role),
				slog.Int("key_bytes", len(oldSessionID)),
				slog.String("error", err.Error()),
			)
		case ctx.Err() != nil:
			r.logger().Info("registry role claim left its old holder's topic: the request ended first",
				slog.String("role", req.Role),
				slog.String("old_session_id", oldSessionID),
				slog.String("new_session_id", req.SessionID),
			)
		default:
			r.logger().Warn("registry role claim old holder cleanup failed",
				slog.String("role", req.Role),
				slog.String("old_session_id", oldSessionID),
				slog.String("new_session_id", req.SessionID),
				slog.String("error", err.Error()),
			)
		}
	}
	return item, claim, nil
}

// claimCleanupWindow is the reserve of a claim's budget its tries leave to the work after them -
// the rollback of a claim that wrote nothing, and the merge of the topic after a claim that landed
// (claimTriesContext, claimCleanupContext) - and the window that work runs in when the claim's
// context has no deadline.
const claimCleanupWindow = time.Second

// claimTriesContext is the context a claim's own reads, merge, hooks and writes run under: ctx
// ending claimCleanupWindow before ctx's deadline, or a third of the time left when that is less,
// so the work after the tries (claimCleanupContext) still has ctx's budget left. The time left is
// read, and the tries' deadline armed, on the registry's timer clock (WithTimerClock), which is the
// clock that armed ctx's deadline: the real clock in the listener, whose routes arm their budgets on
// it, and in a test that holds its routes on a fake, that fake, so the tries end only where the
// test moves it. A ctx with no deadline is used as it is. Under it a claim that meets no conflict
// makes four NATS round trips on a role no claim has held, for a claimant whose interest record
// exists: the claim's one leader read (readRoleRecordFromLeader), which answers a claim, a delete
// or purge marker or no message alike, the interest record's read and write (mergeStoredRow) and
// the claim write. A claimant with no interest record writes none and makes three reads of it
// instead: the direct get, the delete-marker read that get makes on a miss (getLatest), and the
// read of the stream's leader that confirms the miss. On a role another session's claim holds,
// the claim route's BeforeTry writes that holder's takeover record as well.
func (r *Registry) claimTriesContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	clk := r.timerClock()
	reserve := min(claimCleanupWindow, deadline.Sub(clk.Now())/3)
	return clk.WithDeadline(ctx, deadline.Add(-reserve))
}

// claimCleanupContext is the context the work after a claim's tries runs under: ctx's own deadline,
// whether or not ctx was cancelled first, since a claim whose caller went away still owes its
// rollback, and claimCleanupWindow when ctx has no deadline, on the registry's timer clock
// (WithTimerClock), which a test that does not mean to race the window holds still. That window
// is shown as a deadline (clock.WithShownTimeout): the real clock's own, and on a fake one far off,
// so a bus read under it (bus.KeyValue.NewestFromLeader) arms no wall-clock bound of its own. So a
// claim is answered inside ctx's deadline, rollback included, however its tries ended.
func (r *Registry) claimCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	detached := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(detached, deadline)
	}
	return clock.WithShownTimeout(r.timerClock(), detached, claimCleanupWindow)
}

// rollBackClaimTopic is rollBackUnlessHeld for a claim that wrote nothing because its BeforeTry
// refused a try or every try met a conflict until its tries ended, over the role's claim it reads
// from the role bucket stream's leader. It runs in the reserve of ctx's budget
// (claimCleanupContext), since a claim whose tries ended still owes it, and a rollback that fails
// is logged at WARN and changes nothing the claim answers: a topic it leaves gives nobody the
// role.
func (r *Registry) rollBackClaimTopic(ctx context.Context, req RoleClaimRequest, roleTopic string) {
	cleanup, cancel := r.claimCleanupContext(ctx)
	defer cancel()
	current, holderErr := r.RoleClaimFromLeader(cleanup, req.Role)
	if err := r.rollBackUnlessHeld(cleanup, req, roleTopic, current, holderErr); err != nil {
		r.logger().Warn("registry role claim that wrote nothing left its claimant's role topic",
			slog.String("role", req.Role),
			slog.String("session_id", req.SessionID),
			slog.String("error", err.Error()))
	}
}

// rollBackUnlessHeld is the one rollback rule of a claim that wrote nothing, over current, the
// role's claim its caller read within cleanup from the role bucket stream's leader, and that
// read's error, holderErr: unless current names the claimant's session - whose interest record
// then keeps the topic of the role it holds - it takes the role's lane topic back off that record
// and merges it back if a claim of the session landed meanwhile (restoreClaimTopic). A claim the
// read could not answer names no session, so its topic goes back. A claimant with no record has
// no topic to take back. It answers the removal's error.
func (r *Registry) rollBackUnlessHeld(cleanup context.Context, req RoleClaimRequest, roleTopic string, current RoleClaim, holderErr error) error {
	if holderErr == nil && current.HolderSessionID == req.SessionID {
		return nil
	}
	if err := r.removeInterestTopics(cleanup, req.SessionID, []string{roleTopic}, req.Sent); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return err
	}
	r.restoreClaimTopic(cleanup, req, roleTopic)
	return nil
}

// restoreClaimTopic merges the role's lane topic back into the claimant's interest record after a
// rollback removed it, when the claim record now names the claimant's session. One interest record
// serves every process of a session, and the rollback decided on a read of the claim made before
// its removal: another process of the same session can have claimed the role in between, and that
// claim's record must keep the topic of the role it holds. A claim of that process that lands after
// this read merges the topic itself once its write lands (SetRoleWithPrevious), so between the two
// the topic is back whichever lands last. A read or a merge that fails is logged at WARN.
func (r *Registry) restoreClaimTopic(ctx context.Context, req RoleClaimRequest, roleTopic string) {
	current, err := r.RoleClaimFromLeader(ctx, req.Role)
	if err != nil || current.HolderSessionID != req.SessionID {
		return
	}
	if _, err := r.mergeStoredRow(ctx, Interest{SessionID: req.SessionID, MachineID: req.MachineID}, []string{roleTopic}, req.Sent); err != nil {
		r.logger().Warn("registry role claim rollback could not restore the role topic another process of its session holds",
			slog.String("role", req.Role),
			slog.String("session_id", req.SessionID),
			slog.String("error", err.Error()))
	}
}
