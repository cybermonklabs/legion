package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

var ErrRoleClaimContended = errors.New("the role's claim record changed under every try of this claim's write")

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
	AfterWrite        WriteCheck
	Sent              bus.Sent
}

func (r *Registry) SetRole(sessionID, machineID, role string, soft bool, supersedable ...string) (Interest, RoleClaim, error) {
	return r.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID:    sessionID,
		MachineID:    machineID,
		Role:         role,
		Soft:         soft,
		Supersedable: supersedable,
	})
}

func (r *Registry) SetRoleWithPrevious(ctx context.Context, req RoleClaimRequest) (Interest, RoleClaim, error) {
	roleTopic := contracts.RoleTopicPrefix + req.Role
	tries, cancelTries := r.claimTriesContext(ctx)
	defer cancelTries()
	oldClaim, writeRev, floorEpoch, oldValue, err := r.readRoleRecordFromLeader(tries, req.Role)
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
					nextValue    []byte
				)
				if nextClaim, nextWriteRev, nextFloor, nextValue, readErr = r.readRoleRecordPastFromLeader(tries, req.Role, writeRev); readErr == nil {
					oldClaim, writeRev, floorEpoch, oldValue = nextClaim, nextWriteRev, nextFloor, nextValue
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
		casConflict := answered && bus.IsCASConflict(err)
		if casConflict {
			current, _, _, _, holderErr = r.readRoleRecordPastFromLeader(cleanup, req.Role, writeRev)
		} else {
			current, holderErr = r.RoleClaimFromLeader(cleanup, req.Role)
			if req.AfterWrite != nil && !storedNothing(err) {
				if holderErr != nil {
					return Interest{}, RoleClaim{}, errors.Join(err, holderErr)
				}
				if current.HolderSessionID == req.SessionID && current.GrantID == claim.GrantID {
					claim, revision = current, current.Revision
					cancelCleanup()
					break
				}
			}
		}
		if rollbackErr := r.rollBackUnlessHeld(cleanup, req, roleTopic, current, holderErr); rollbackErr != nil {
			return Interest{}, RoleClaim{}, errors.Join(err, holderErr, rollbackErr)
		}
		holder := current.HolderSessionID
		heldBySession := holderErr == nil && holder == req.SessionID
		heldByClaimant := heldBySession && current.HeldByProcess(req.ClientInstanceID)
		conditionalLoss := req.IfClaimRevision != nil && holderErr == nil && casConflict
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
	if checkErr := r.checkClaimWrite(ctx, req, roleTopic, oldValue, claim); checkErr != nil {
		return Interest{}, RoleClaim{}, checkErr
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

func (r *Registry) checkClaimWrite(ctx context.Context, req RoleClaimRequest, roleTopic string, prior []byte, written RoleClaim) error {
	if req.AfterWrite == nil {
		return nil
	}
	undo := func(checked context.Context) { r.undoClaimWrite(checked, req, prior, written) }
	if err := req.AfterWrite.run(r, ctx, undo); err != nil {
		r.rollBackClaimTopic(ctx, req, roleTopic)
		return err
	}
	return nil
}

func (r *Registry) undoClaimWrite(ctx context.Context, req RoleClaimRequest, prior []byte, written RoleClaim) {
	roles := r.roles()
	_, answered, err := bus.BoundedOn(ctx, roles, func() (struct{}, error) {
		if prior == nil {
			return struct{}{}, roles.DeleteWithHeader(ctx, req.Role, written.Revision, epochDeleteHeader(written.epochFloor()))
		}
		_, err := roles.UpdateWithin(ctx, req.Role, prior, written.Revision)
		return struct{}{}, err
	})
	switch {
	case answered && bus.IsCASConflict(err):
		r.logger().Info("registry left a refused role claim to the write that landed over it since",
			slog.String("role", req.Role),
			slog.String("session_id", req.SessionID),
			slog.Uint64("claim_revision", written.Revision))
	case !answered || err != nil:
		r.logger().Warn("registry could not take back a role claim its check refused; the claim stands",
			slog.String("role", req.Role),
			slog.String("session_id", req.SessionID),
			slog.Uint64("claim_revision", written.Revision),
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
