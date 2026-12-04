//go:build testhooks

package docs

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

// blockIndexResetFence holds the full-interval fence and testhooks seams for block-index
// reconciliation ticks (block_index_roll.go).
type blockIndexResetFence struct {
	blockIndexResetMu    sync.Mutex
	blockIndexResetHeld  int
	blockIndexResetEpoch int64
	afterSafeRead        func(ctx context.Context, safe int64)
	blockIndexTestClock  clock.Clock
}

// HoldBlockIndexReset begins a test-reset interval: any block-index tick that starts while held > 0
// returns immediately without reading safe, and any tick already in flight sees the moved epoch
// before tx.Commit and rolls back without writing block_index_event_cursors.
func (s *Service) HoldBlockIndexReset() {
	s.blockIndexResetMu.Lock()
	s.blockIndexResetHeld++
	s.blockIndexResetEpoch++
	s.blockIndexResetMu.Unlock()
}

// ReleaseBlockIndexReset ends one HoldBlockIndexReset interval. It always bumps the epoch and
// decrements held under blockIndexResetMu; only when committed is true does it reset the service's
// block-index eventHorizon and objectPassFinished, leaving both unchanged after a rolled-back reset.
func (s *Service) ReleaseBlockIndexReset(committed bool) {
	s.blockIndexResetMu.Lock()
	defer s.blockIndexResetMu.Unlock()
	if committed {
		if h := s.eventHorizon.Load(); h != nil {
			h.Reset()
		}
		s.objectPassFinished.Store(0)
	}
	s.blockIndexResetEpoch++
	if s.blockIndexResetHeld > 0 {
		s.blockIndexResetHeld--
	}
}

// enterBlockIndexResetGuard runs at the top of readEventsAfterCursor before reading safe. When a
// reset holds the fence it returns ok=false so the tick returns immediately without reading;
// otherwise it returns the current epoch to check before committing.
func (s *Service) enterBlockIndexResetGuard() (int64, bool) {
	s.blockIndexResetMu.Lock()
	defer s.blockIndexResetMu.Unlock()
	if s.blockIndexResetHeld > 0 {
		return 0, false
	}
	return s.blockIndexResetEpoch, true
}

func (s *Service) afterBlockIndexSafeRead(ctx context.Context, safe int64) {
	s.blockIndexResetMu.Lock()
	hook := s.afterSafeRead
	s.blockIndexResetMu.Unlock()
	if hook != nil {
		hook(ctx, safe)
	}
}

// commitBlockIndexEventCursor checks under blockIndexResetMu right before tx.Commit that no reset
// is held and the epoch has not moved since enterBlockIndexResetGuard; otherwise it leaves tx
// uncommitted so the caller's deferred rollback drops any write to block_index_event_cursors.
func (s *Service) commitBlockIndexEventCursor(ctx context.Context, tx pgx.Tx, epoch int64) (bool, error) {
	s.blockIndexResetMu.Lock()
	defer s.blockIndexResetMu.Unlock()
	if s.blockIndexResetHeld > 0 || s.blockIndexResetEpoch != epoch {
		return false, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) blockIndexClock() clock.Clock {
	s.blockIndexResetMu.Lock()
	c := s.blockIndexTestClock
	s.blockIndexResetMu.Unlock()
	if c == nil {
		return clock.Real()
	}
	return c
}

// AfterBlockIndexSafeReadForTest installs a hook called right after readEventsAfterCursor reads
// the event log's safe horizon and before it opens its cursor transaction. Passing nil clears it.
func (s *Service) AfterBlockIndexSafeReadForTest(hook func(ctx context.Context, safe int64)) {
	s.blockIndexResetMu.Lock()
	s.afterSafeRead = hook
	s.blockIndexResetMu.Unlock()
}

// BlockIndexClockForTest sets the clock RunBlockIndexReconciliation uses to schedule ticks so a
// test can make a tick due at any point (for example while the reset fence is held). Set it before
// starting RunBlockIndexReconciliation. Passing nil restores clock.Real().
func (s *Service) BlockIndexClockForTest(c clock.Clock) {
	s.blockIndexResetMu.Lock()
	s.blockIndexTestClock = c
	s.blockIndexResetMu.Unlock()
}
