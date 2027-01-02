//go:build testhooks

package store

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// DrainSearchItemsQueue drains the queue in batches, each a transaction of its own, until none leaves
// rows behind (SearchItemsBatch's More), and answers how many rows it took in all. Its batches are
// sized as the worker's are, and share their sizes and turns (TryDrainSearchItemsQueue). It waits for
// the search items lock whoever holds it, and tries for no lease, so the queue is empty of what was
// committed before the call, whoever else drains it.
func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (int, error) {
	drained := 0
	for {
		ask := s.nextSearchItemsAsk(nil)
		batch, took, err := s.drainSearchItemsBatchUnleased(ctx, form, ask)
		taken, more, _, err := s.settleSearchItemsBatch(ctx, ask, batch, true, took, err)
		drained += taken
		if err != nil || !more {
			return drained, err
		}
	}
}

func (s *Store) drainSearchItemsBatchUnleased(ctx context.Context, form versions.Form, ask SearchItemsAsk) (SearchItemsBatch, time.Duration, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return SearchItemsBatch{}, 0, fmt.Errorf("begin a batch of the search items queue: %w", err)
	}
	defer tx.Rollback(ctx)
	return s.drainSearchItemsBatchIn(ctx, tx, form, ask)
}
