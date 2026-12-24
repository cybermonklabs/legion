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
	SessionID         string
	MachineID         string
	ClientInstanceID  string
	RegisteredAt      int64
	Role              string
	PreviousSessionID string
	Soft              bool
	IfClaimRevision   *uint64
	Supersedable      []string
	BeforeTry         func(ctx context.Context, read RoleClaim) error
	Sent              bus.Sent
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
// over nothing that came after its read. A write over no entry is sent only after the guard of a
// write that expects its subject empty and keeps its read (bus.CreateIfAbsentKeepingRead) reads
// the role's subject from that leader: a value or a release's marker it finds there landed after
// the claim's read, so the guard sends no write and the claim takes it as its write's own conflict
// (an error matching nats.ErrKeyExists); any other error of the guard's reads, a subject the leader
// lists but cannot read among them (bus.ErrUnreadableSubject, counted under WithUnreadableSubjects),
// sends no write and is no conflict. A hard claim that names no IfClaimRevision is not refused
// for a conflict: it reads the record again and writes again, until ctx ends, and the last write
// still wins, so two honest concurrent claimants both land, the later write holding the role; one
// that meets a conflict at every try until ctx ends writes nothing and is ErrRoleClaimContended. A
// soft claim's write is one try, so it lands only if no other claim did since; the loser of that
// race is answered *ErrRoleHeld for the holder it then reads, and the write's own refusal (an
// error matching nats.ErrKeyExists) where the claim that beat it was released again before that
// read, so no holder is left to name. A claim that names an IfClaimRevision is one try too, hard
// or soft, since that revision is the precondition described below. Either way the claim that
// lands makes req.SessionID the holder it asked to be; the interest write is UpsertWithin's.
// req.BeforeTry runs before each try, on the record that try read.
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
	tries, cancelTries := r.claimTriesContext(ctx)
	defer cancelTries()
	oldClaim, writeRev, floorEpoch, err := r.readRoleRecordFromLeader(tries, req.Role)
	if err != nil {
		return Interest{}, RoleClaim{}, err
	}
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

	item, err := r.UpsertWithin(tries, Interest{SessionID: req.SessionID, MachineID: req.MachineID}, []string{roleTopic}, req.Sent)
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
		var answered bool
		revision, answered, err = bus.BoundedOn(tries, roles, func() (uint64, error) {
			if writeRev == 0 {
				return r.createRoleClaim(tries, roles, req.Role, data)
			}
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
		cleanup, cancelCleanup := r.claimCleanupContext(ctx)
		defer cancelCleanup()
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
	ensureCtx, cancelEnsure := r.claimCleanupContext(ctx)
	if ensured, ensureErr := r.UpsertWithin(ensureCtx, Interest{SessionID: req.SessionID, MachineID: req.MachineID}, []string{roleTopic}, req.Sent); ensureErr == nil {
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

const roleClaimWriter = "role_claim"

func roleClaimStream(roles bus.KeyValue) string {
	return "KV_" + roles.Bucket()
}

type roleGuardRequests interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

type leaderRequests struct{ conn *nats.Conn }

func (l leaderRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return bus.RequestConfirmedOnConn(ctx, l.conn, subject, data)
}

func (r *Registry) subjectGuard(roles bus.KeyValue) bus.JetStreamAPI {
	if r.subjectGuardRequests != nil {
		return bus.JetStreamAPI{Requests: r.subjectGuardRequests, Unreadable: r.unreadableSubjects}
	}
	return bus.JetStreamAPI{Requests: leaderRequests{conn: roles.Conn()}, Unreadable: r.unreadableSubjects}
}

func (r *Registry) createRoleClaim(ctx context.Context, roles bus.KeyValue, role string, data []byte) (uint64, error) {
	revision, err := bus.CreateIfAbsentKeepingRead(ctx, r.subjectGuard(roles), roleClaimStream(roles), "$KV."+roles.Bucket()+"."+role, roleClaimWriter, func(ctx context.Context) (uint64, error) {
		return roles.UpdateWithin(ctx, role, data, 0)
	})
	if errors.Is(err, bus.ErrSubjectExists) || errors.Is(err, bus.ErrChangedSinceRead) {
		return 0, fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return revision, err
}

const claimCleanupWindow = time.Second

func (r *Registry) claimTriesContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	clk := r.timerClock()
	reserve := min(claimCleanupWindow, deadline.Sub(clk.Now())/3)
	return clk.WithDeadline(ctx, deadline.Add(-reserve))
}

func (r *Registry) claimCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	detached := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(detached, deadline)
	}
	return clock.WithShownTimeout(r.timerClock(), detached, claimCleanupWindow)
}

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

func (r *Registry) rollBackUnlessHeld(cleanup context.Context, req RoleClaimRequest, roleTopic string, current RoleClaim, holderErr error) error {
	if holderErr == nil && current.HolderSessionID == req.SessionID {
		return nil
	}
	if err := r.removeInterestTopics(cleanup, req.SessionID, []string{roleTopic}, req.Sent); err != nil {
		return err
	}
	r.restoreClaimTopic(cleanup, req, roleTopic)
	return nil
}

func (r *Registry) restoreClaimTopic(ctx context.Context, req RoleClaimRequest, roleTopic string) {
	current, err := r.RoleClaimFromLeader(ctx, req.Role)
	if err != nil || current.HolderSessionID != req.SessionID {
		return
	}
	if _, err := r.UpsertWithin(ctx, Interest{SessionID: req.SessionID, MachineID: req.MachineID}, []string{roleTopic}, req.Sent); err != nil {
		r.logger().Warn("registry role claim rollback could not restore the role topic another process of its session holds",
			slog.String("role", req.Role),
			slog.String("session_id", req.SessionID),
			slog.String("error", err.Error()))
	}
}
