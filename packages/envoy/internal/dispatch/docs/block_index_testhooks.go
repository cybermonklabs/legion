//go:build testhooks

package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

// RunBlockIndexReconciliationOnWake lets tests wake the same index pass and lease without
// waiting for the next periodic attempt. Normal dispatch starts the periodic worker.
func (s *Service) RunBlockIndexReconciliationOnWake(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	loop := s.newBlockIndexLoop()
	duty.RunWoken(poolguard.WithTransactionTracking(ctx), duty.WokenLoop{
		Lease: BlockIndexLease, Leases: leases, Logger: s.logger, Wake: wake, Retry: blockIndexStep,
		Pass: func(ctx context.Context) time.Time { return time.Now().Add(loop.tick(ctx)) },
	})
}

// RunRefsFormsReconciliationOnWake is the same for the pass over refs_forms_owed.
func (s *Service) RunRefsFormsReconciliationOnWake(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	drain := newFormsDrain()
	duty.RunWoken(poolguard.WithTransactionTracking(ctx), duty.WokenLoop{
		Lease: RefsFormsLease, Leases: leases, Logger: s.logger, Wake: wake, Retry: blockIndexStep,
		Pass: func(ctx context.Context) time.Time { return time.Now().Add(s.refsFormsTick(ctx, drain)) },
	})
}

type blockIndexSeams struct {
	afterBlockIndexWrite func(artifactID string, writes int) error
	afterBlockBatch      func(artifactID string, last bool) error
}

func (seams *blockIndexSeams) afterWrite(artifactID string, result batchResult, err error) (batchResult, error) {
	if seams.afterBlockIndexWrite != nil && err == nil && result.wrote() {
		if err := seams.afterBlockIndexWrite(artifactID, result.writes); err != nil {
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
