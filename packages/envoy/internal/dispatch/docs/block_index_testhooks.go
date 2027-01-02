//go:build testhooks

package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

// RunBlockIndexReconciliationOnWake lets tests wake the same ticks under the same leases without
// waiting for the next periodic attempt. Normal dispatch starts the periodic worker.
func (s *Service) RunBlockIndexReconciliationOnWake(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	passes := s.blockIndexPasses(nil, 0)
	duty.RunWoken(poolguard.WithTransactionTracking(ctx), duty.WokenLoop{Wake: wake, Pass: func(ctx context.Context) time.Time {
		return s.runWokenPasses(ctx, leases, passes)
	}})
}

func (s *Service) runWokenPasses(ctx context.Context, leases duty.Leases, passes []duty.LeasedPass) time.Time {
	var next time.Time
	for _, leased := range passes {
		wait := duty.Jittered(blockIndexStep)
		duty.Exclusive(ctx, s.logger, leases, leased.Lease, time.Time{}, 0, func(ctx context.Context) {
			wait = leased.Pass(ctx, 0)
		})
		if ctx.Err() != nil {
			return time.Time{}
		}
		if at := time.Now().Add(wait); next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return next
}

type blockIndexSeams struct {
	afterBlockIndexWrite func(artifactID string, writes int, last bool) error
	afterBlockBatch      func(artifactID string, last bool) error
}

// AfterBlockBatchForTest runs after behind the commit of each batch of a block index, where the step has freed the
// document's owner, so that after can write to the document.
func (s *Service) AfterBlockBatchForTest(after func(artifactID string)) {
	s.afterBlockBatch = func(artifactID string, _ bool) error {
		after(artifactID)
		return nil
	}
}

func (seams *blockIndexSeams) afterWrite(artifactID string, result batchResult, err error) (batchResult, error) {
	if seams.afterBlockIndexWrite != nil && err == nil && result.wrote() {
		if err := seams.afterBlockIndexWrite(artifactID, result.writes, result.outcome == batchLast); err != nil {
			return batchResult{}, err
		}
	}
	return result, err
}

func (seams *blockIndexSeams) afterBatch(artifactID string, result batchResult) (batchResult, error) {
	if seams.afterBlockBatch != nil {
		if err := seams.afterBlockBatch(artifactID, result.outcome == batchLast); err != nil {
			return batchResult{}, err
		}
	}
	return result, nil
}
