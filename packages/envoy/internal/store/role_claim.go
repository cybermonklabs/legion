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
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/rolelease"
)

var ErrRoleClaimContended = errors.New("the role's claim record changed under every try of this claim's write")

// ClaimantRowError is a role claim that wrote no claim because the role's topic was not written on
// its claimant's interest record, or that could not take that topic back. Its text names the
// claimant.
type ClaimantRowError struct{ Err error }

func (e *ClaimantRowError) Error() string { return e.Err.Error() }

func (e *ClaimantRowError) Unwrap() error { return e.Err }

type roleClaimError struct {
	cause   error
	cleanup error
}

func (e *roleClaimError) Error() string { return e.cause.Error() + "\n" + e.cleanup.Error() }
func (e *roleClaimError) Unwrap() error { return e.cause }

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

func (r *Registry) SetRole(sessionID, machineID, role string, soft bool, supersedable ...string) (Interest, RoleClaim, error) {
	return r.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID:    sessionID,
		MachineID:    machineID,
		Role:         role,
		Soft:         soft,
		Supersedable: supersedable,
	})
}

// SetRoleWithPrevious gives req's session the role. Where the role's group moved while it wrote, the claim beside
// ErrRoleMoved is the one that it wrote, which does not count.
func (r *Registry) SetRoleWithPrevious(ctx context.Context, req RoleClaimRequest) (Interest, RoleClaim, error) {
	var item Interest
	var claim RoleClaim
	var refused error
	standing, err := r.inTurn(ctx, rolelease.ActClaim, req.Role, func() (roleWritten, error) {
		if item, claim, refused = r.setRole(ctx, req); refused == nil {
			return writtenClaim(claim), nil
		}
		held, isHeld := errors.AsType[*ErrRoleHeld](refused)
		stale, isStale := errors.AsType[*ErrRoleClaimRevisionMismatch](refused)
		if isHeld && held != nil || isStale && stale != nil {
			return nil, nil
		}
		return nil, refused
	})
	switch {
	case err != nil:
		return item, claim, err
	case refused != nil:
		return Interest{}, RoleClaim{}, refused
	case standing.replaced && standing.claim.HolderSessionID == "":
		return Interest{}, RoleClaim{}, fmt.Errorf("%w: role %s was claimed and released again", ErrRoleClaimContended, req.Role)
	case standing.replaced:
		return Interest{}, RoleClaim{}, &ErrRoleHeld{Role: req.Role, Holder: standing.claim.HolderSessionID, HolderEpoch: standing.claim.HolderEpoch()}
	case standing.looked:
		claim = standing.claim
	}
	return item, claim, nil
}

func (r *Registry) setRole(ctx context.Context, req RoleClaimRequest) (Interest, RoleClaim, error) {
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

	item, err := r.mergeStoredRow(tries, Interest{SessionID: req.SessionID, MachineID: req.MachineID}, []string{roleTopic}, req.Sent)
	if err != nil {
		return Interest{}, RoleClaim{}, &ClaimantRowError{Err: err}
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
		sameHolder := oldClaim.Revision != 0 && oldClaim.HeldByClaimant(req.SessionID, req.ClientInstanceID)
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
		var (
			answered    bool
			disposition bus.WriteDisposition
		)
		// arch: sends id=listener-dispatch-role-holder in="Envoy listener" to="Dispatch server" via="NATS (JetStream key-value)" crosses="Current role holders and their live session registrations"
		revision, answered, disposition, err = bus.BoundedWriteOn(tries, roles, func(sends context.Context) (uint64, error) {
			if writeRev == 0 {
				return r.createRoleClaim(sends, roles, req.Role, data)
			}
			return roles.UpdateWithin(sends, req.Role, data, writeRev)
		})
		if !answered {
			err = fmt.Errorf("write role %s's claim: %w", req.Role, err)
		}
		if err == nil {
			claim.Revision = revision
			break
		}
		conflicted := answered && bus.IsCASConflict(err)
		if conflicted && !req.Soft && req.IfClaimRevision == nil {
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
			err = &roleClaimError{cause: err, cleanup: readErr}
		}
		cleanup, cleanupEnd, cancelCleanup := r.claimCleanupContext(ctx)
		defer cancelCleanup()
		var (
			current   RoleClaim
			holderErr error
		)
		if conflicted {
			var currentRevision uint64
			current, currentRevision, _, holderErr = r.readRoleRecordPastFromLeader(cleanup, req.Role, writeRev)
			current, holderErr = r.confirmClaimForCleanup(cleanup, req.Role, current, currentRevision, holderErr)
		} else {
			current, holderErr = r.readClaimForCleanup(cleanup, req.Role)
		}
		if holderErr == nil && disposition == bus.WriteSentUnsettled &&
			(current.HolderSessionID == "" || current.HolderSessionID == req.SessionID || current.Revision <= writeRev) {
			if current.HeldByClaimant(req.SessionID, req.ClientInstanceID) && current.GrantID == claim.GrantID {
				return item, current, nil
			}
			return Interest{}, RoleClaim{}, err
		}
		if rollbackErr := r.rollBackUnlessHeld(cleanup, cleanupEnd, req, roleTopic, current, holderErr); rollbackErr != nil {
			err = &roleClaimError{cause: err, cleanup: rollbackErr}
			var claimantRow *ClaimantRowError
			if errors.As(rollbackErr, &claimantRow) {
				err = &ClaimantRowError{Err: err}
			}
			return Interest{}, RoleClaim{}, err
		}
		if !conflicted && (disposition == bus.WriteNotSent || disposition == bus.WriteExplicitlyRefused ||
			current.GrantID != claim.GrantID) {
			return Interest{}, RoleClaim{}, err
		}
		holder := current.HolderSessionID
		heldByClaimant := current.HeldByClaimant(req.SessionID, req.ClientInstanceID)
		conditionalLoss := req.IfClaimRevision != nil && conflicted
		if heldByClaimant && !conditionalLoss {
			return item, current, nil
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
	ensureCtx, _, cancelEnsure := r.claimCleanupContext(ctx)
	if ensured, ensureErr := r.mergeStoredRow(ensureCtx, Interest{SessionID: req.SessionID, MachineID: req.MachineID}, []string{roleTopic}, req.Sent); ensureErr == nil {
		item = ensured
	} else {
		r.logger().Warn("registry role claim could not confirm its role topic on the claimant's interest record",
			slog.String("role", req.Role),
			slog.String("session_id", req.SessionID),
			slog.String("error", ensureErr.Error()))
	}
	cancelEnsure()
	r.unfollowReplaced(ctx, req.Role, oldSessionID, req.SessionID, req.Sent)
	return item, claim, nil
}

func (r *Registry) unfollowReplaced(ctx context.Context, role, replaced, holder string, sent kvchunk.Sent) {
	if replaced == "" || replaced == holder {
		return
	}
	_, err := r.removeInterestTopics(ctx, replaced, []string{contracts.RoleTopicPrefix + role}, sent)
	switch {
	case err == nil, errors.Is(err, nats.ErrKeyNotFound):
	case errors.Is(err, bus.ErrRefused):
		r.logger().Warn("registry role claim left an old holder's interest it cannot write to the reaper",
			slog.String("role", role),
			slog.Int("key_bytes", len(replaced)),
			slog.String("error", err.Error()),
		)
	case ctx.Err() != nil:
		r.logger().Info("registry role claim left its old holder's topic: the request ended first",
			slog.String("role", role),
			slog.String("old_session_id", replaced),
			slog.String("new_session_id", holder),
		)
	default:
		r.logger().Warn("registry role claim old holder cleanup failed",
			slog.String("role", role),
			slog.String("old_session_id", replaced),
			slog.String("new_session_id", holder),
			slog.String("error", err.Error()),
		)
	}
}

const roleClaimWriter = "role_claim"

func roleClaimStream(roles bus.KeyValue) string {
	return "KV_" + roles.Bucket()
}

type roleStreamRequests struct{ registry *Registry }

func (r roleStreamRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return bus.RequestConfirmedOnConn(ctx, r.registry.roles().Conn(), subject, data)
}

func (r *Registry) createRoleClaim(ctx context.Context, roles bus.KeyValue, role string, data []byte) (uint64, error) {
	revision, err := bus.CreateIfAbsentKeepingRead(ctx, r.subjectGuard, roleClaimStream(roles), "$KV."+roles.Bucket()+"."+role, roleClaimWriter, func(ctx context.Context) (uint64, error) {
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
	return clk.WithDeadline(ctx, ClaimTriesDeadline(deadline, clk.Now()))
}

// ClaimTriesDeadline is when a role claim's tries end, for a caller whose deadline is deadline,
// at now: it keeps back the lesser of claimCleanupWindow and a third of the time left, for the
// cleanup read that answers a claim whose tries ran out.
func ClaimTriesDeadline(deadline, now time.Time) time.Time {
	return deadline.Add(-min(claimCleanupWindow, deadline.Sub(now)/3))
}

func (r *Registry) claimCleanupContext(ctx context.Context) (context.Context, time.Time, context.CancelFunc) {
	clk := r.timerClock()
	detached := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		cleanup, cancel := clk.WithDeadline(detached, deadline)
		shown, _ := clock.WithShownDeadline(cleanup)
		return shown, deadline, cancel
	}
	deadline := clk.Now().Add(claimCleanupWindow)
	cleanup, cancel := clock.WithShownTimeout(clk, detached, claimCleanupWindow)
	return cleanup, deadline, cancel
}

func (r *Registry) readClaimForCleanup(ctx context.Context, role string) (RoleClaim, error) {
	current, revision, _, err := r.readRoleRecordFromLeader(ctx, role)
	return r.confirmClaimForCleanup(ctx, role, current, revision, err)
}

func (r *Registry) confirmClaimForCleanup(ctx context.Context, role string, current RoleClaim, revision uint64, err error) (RoleClaim, error) {
	if err != nil || revision != 0 {
		return current, err
	}
	return r.readClaimFromGuardForCleanup(ctx, role)
}

func (r *Registry) readClaimFromGuardForCleanup(ctx context.Context, role string) (RoleClaim, error) {
	roles := r.roles()
	api := r.subjectGuard
	api.Unreadable = nil
	read, err := bus.ReadSubject(ctx, api, roleClaimStream(roles), "$KV."+roles.Bucket()+"."+role, roleClaimWriter)
	if err != nil {
		return RoleClaim{}, fmt.Errorf("confirm role %s's cleanup claim: %v", role, err)
	}
	if !read.Listed || read.Marker {
		return RoleClaim{}, nil
	}
	leader, answered, err := bus.BoundedOn(ctx, roles, func() (bus.LeaderEntry, error) {
		return roles.ReadRevisionFromLeader(ctx, role, read.Seq)
	})
	if !answered || err != nil {
		return RoleClaim{}, fmt.Errorf("read role %s's cleanup claim at revision %d: %v", role, read.Seq, err)
	}
	if leader.Kind != bus.LeaderPut || leader.Revision != read.Seq {
		return RoleClaim{}, fmt.Errorf("read role %s's cleanup claim at revision %d: the leader answered no ordinary claim at that sequence", role, read.Seq)
	}
	current, err := DecodeRoleClaim(leader.Value)
	if err != nil {
		return RoleClaim{}, err
	}
	current.Revision = leader.Revision
	return current, nil
}

func (r *Registry) rollBackClaimTopic(ctx context.Context, req RoleClaimRequest, roleTopic string) {
	cleanup, cleanupEnd, cancel := r.claimCleanupContext(ctx)
	defer cancel()
	current, holderErr := r.readClaimForCleanup(cleanup, req.Role)
	if err := r.rollBackUnlessHeld(cleanup, cleanupEnd, req, roleTopic, current, holderErr); err != nil {
		r.logger().Warn("registry role claim that wrote nothing left its claimant's role topic",
			slog.String("role", req.Role),
			slog.String("session_id", req.SessionID),
			slog.String("error", err.Error()))
	}
}

func (r *Registry) rollBackUnlessHeld(cleanup context.Context, cleanupEnd time.Time, req RoleClaimRequest, roleTopic string, current RoleClaim, holderErr error) error {
	if holderErr != nil {
		return holderErr
	}
	if current.HolderSessionID == req.SessionID {
		return nil
	}
	clk := r.timerClock()
	usable := cleanupEnd.Sub(clk.Now()) - 2*bus.NoStreamMargin
	if usable <= 0 {
		return &ClaimantRowError{Err: fmt.Errorf("keep role %s's topic on %s: cleanup has no time reserved for compensation", req.Role, req.SessionID)}
	}
	reserve := bus.NoStreamMargin + min(claimCleanupWindow, usable/3)
	reread, cancelReread := clk.WithDeadline(cleanup, cleanupEnd.Add(-reserve))
	defer cancelReread()
	_, removeErr := r.removeInterestTopics(reread, req.SessionID, []string{roleTopic}, req.Sent)
	r.restoreClaimTopic(cleanup, reread, req, roleTopic, removeErr != nil && !errors.Is(removeErr, nats.ErrKeyNotFound))
	if removeErr == nil || errors.Is(removeErr, nats.ErrKeyNotFound) {
		return nil
	}
	return &ClaimantRowError{Err: removeErr}
}

func (r *Registry) restoreClaimTopic(ctx, reread context.Context, req RoleClaimRequest, roleTopic string, fence bool) {
	current, err := r.readClaimForCleanup(reread, req.Role)
	restore := err != nil || current.HolderSessionID == req.SessionID
	if !restore && !fence {
		return
	}
	if err := r.restoreClaimInterestTopic(ctx, req, roleTopic, fence, restore); err != nil {
		r.logger().Warn("registry role claim rollback could not restore the possible holder's role topic",
			slog.String("role", req.Role),
			slog.String("session_id", req.SessionID),
			slog.String("error", err.Error()))
	}
}

func (r *Registry) restoreClaimInterestTopic(ctx context.Context, req RoleClaimRequest, roleTopic string, fence, restore bool) error {
	sessionID := req.SessionID
	for range interestWriteAttempts {
		current, revision, err := r.getLatest(ctx, sessionID, readCompensation)
		if err != nil {
			return err
		}
		present := slices.Contains(current.Topics, roleTopic)
		if present && !fence {
			return nil
		}
		if !present && !restore {
			if !fence {
				return nil
			}
			deadline, bounded := ctx.Deadline()
			clk := r.timerClock()
			usable := deadline.Sub(clk.Now()) - 2*bus.NoStreamMargin
			if !bounded || usable <= 0 {
				return nil
			}
			readEnd := clk.Now().Add(min(claimCleanupWindow, usable/2))
			ownership, cancel := clk.WithDeadline(ctx, readEnd)
			holder, readErr := r.readClaimForCleanup(ownership, req.Role)
			cancel()
			if readErr != nil || holder.HolderSessionID != sessionID {
				return nil
			}
			restore = true
		}
		row := current.Interest
		if !present {
			row.Topics = append(slices.Clone(row.Topics), roleTopic)
			slices.Sort(row.Topics)
		}
		value, err := encodeInterest(row)
		if err != nil {
			return err
		}
		written, epoch, err := r.putInterestAt(ctx, sessionID, row, value, revision, current.layout, req.Sent)
		if err != nil {
			return err
		}
		if !written.Stored {
			continue
		}
		r.recordInterest(storedRow{Interest: row, layout: written.Layout}, written.Revision, epoch, nil)
		return nil
	}
	return fmt.Errorf("restore the role topic on %s's interest record: %w after %d attempts",
		sessionID, ErrInterestTopicsNotMerged, interestWriteAttempts)
}
