package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// ErrHolderMarkerUnwritten is the error of a write that would change the session a role's claim names
// and that changed nothing, because the role's holder marker did not store or its fence could not be
// read (WithHolderMarkers).
var ErrHolderMarkerUnwritten = errors.New("the holder marker of the role did not store, so its holder was not changed")

// HolderMarkers reads and writes the holder markers of roles, as bus.Client.ReadHolderFence and
// bus.Client.WriteHolderMarker do.
type HolderMarkers interface {
	ReadHolderFence(ctx context.Context, role string) (bus.HolderFence, error)
	WriteHolderMarker(ctx context.Context, move bus.HolderMove, after uint64) (uint64, error)
}

// WithHolderMarkers has each write of the registry that changes the session a role's claim names (a
// claim by another session, a release, a reap and a restored claim) first store a holder marker
// through markers. Each try reads the role's fence before it reads the claim, stores the marker only
// after that fence's sequence, and sends the claim's write only within holderMoveWriteBound of the
// marker, the bound the marker's give-up time names with holderMoveClockSkew more. A marker that
// meets a newer one starts the try again. A marker that did not store for another reason leaves the
// claim as it is and fails the write with ErrHolderMarkerUnwritten. A write that lost its
// compare-and-swap stores a settling marker that names the holder which stands. A write that keeps
// the claim's session, a renewal, a hand-back or an epoch raise, stores none.
// A registry opened without it stores no marker.
func WithHolderMarkers(markers HolderMarkers) OpenOption {
	return func(o *openOpts) { o.markers = markers }
}

const (
	holderMoveWriteBound = 10 * time.Second
	holderMoveClockSkew  = 10 * time.Second
)

type holderMarkerError struct {
	role string
	err  error
}

func (e *holderMarkerError) Error() string {
	return fmt.Sprintf("%s: role %s: %s", ErrHolderMarkerUnwritten, DiagnosticName(e.role), e.err)
}

func (e *holderMarkerError) Is(target error) bool { return target == ErrHolderMarkerUnwritten }

func (e *holderMarkerError) Unwrap() error { return e.err }

type holderFenceRead struct {
	fence bus.HolderFence
	err   error
}

func (r *Registry) readHolderFence(ctx context.Context, role string) holderFenceRead {
	if r.markers == nil {
		return holderFenceRead{}
	}
	fence, err := r.markers.ReadHolderFence(ctx, role)
	return holderFenceRead{fence: fence, err: err}
}

type holderMove struct {
	role     string
	next     string
	sequence uint64
	cancel   context.CancelFunc
}

func (m *holderMove) done() {
	if m != nil {
		m.cancel()
	}
}

func (r *Registry) markHolderMove(ctx context.Context, read holderFenceRead, role, previous, next string) (context.Context, *holderMove, error) {
	if r.markers == nil || previous == next {
		return ctx, nil, nil
	}
	if read.err != nil {
		return ctx, nil, &holderMarkerError{role: role, err: read.err}
	}
	writes, cancel := r.timerClock().WithTimeout(ctx, holderMoveWriteBound)
	now := r.now()
	sequence, err := r.markers.WriteHolderMarker(writes, bus.HolderMove{
		Role:     role,
		Previous: previous,
		Next:     next,
		MovedAt:  now.UnixMilli(),
		GiveUpAt: now.Add(holderMoveWriteBound + holderMoveClockSkew).UnixMilli(),
	}, read.fence.Sequence)
	switch {
	case errors.Is(err, bus.ErrHolderMoved):
		cancel()
		return ctx, nil, err
	case err != nil:
		cancel()
		return ctx, nil, &holderMarkerError{role: role, err: err}
	}
	return writes, &holderMove{role: role, next: next, sequence: sequence, cancel: cancel}, nil
}

func definiteConflict(answered bool, err error) bool {
	return answered && (bus.IsCASConflict(err) || errors.Is(err, nats.ErrKeyNotFound)) && !errors.Is(err, bus.ErrUnacknowledged)
}

func (r *Registry) settleHolderMove(ctx context.Context, move *holderMove, answered bool, err error) {
	if move == nil || !definiteConflict(answered, err) {
		return
	}
	settles, _, cancel := r.claimCleanupContext(ctx)
	defer cancel()
	standing, settleErr := r.RoleClaimFromLeader(settles, move.role)
	if settleErr == nil {
		now := r.now().UnixMilli()
		_, settleErr = r.markers.WriteHolderMarker(settles, bus.HolderMove{
			Role:     move.role,
			Previous: move.next,
			Next:     move.next + standing.HolderSessionID[:0],
			MovedAt:  now,
			GiveUpAt: now,
		}, move.sequence)
	}
	if settleErr != nil && !errors.Is(settleErr, bus.ErrHolderMoved) {
		r.logger().Warn("registry left a holder marker that names a session whose claim write lost its compare-and-swap, until the marker's give-up time",
			slog.String("role", move.role),
			slog.String("next_session_id", move.next),
			slog.Uint64("marker_sequence", move.sequence),
			slog.String("error", settleErr.Error()))
	}
}
