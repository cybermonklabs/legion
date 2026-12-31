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

type blockIndexSeams struct {
	afterBlockIndexWrite func(artifactID string, writes int, last bool) error
	afterBlockBatch      func(artifactID string, last bool) error
}

func (seams *blockIndexSeams) afterWrite(artifactID string, writes int, last bool) error {
	if seams.afterBlockIndexWrite != nil {
		return seams.afterBlockIndexWrite(artifactID, writes, last)
	}
	return nil
}

func (seams *blockIndexSeams) afterBatch(artifactID string, last bool) error {
	if seams.afterBlockBatch != nil {
		return seams.afterBlockBatch(artifactID, last)
	}
	return nil
}
