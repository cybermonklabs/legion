package embedqueue

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

const (
	coverageFoldInterval = 10 * time.Second
	coverageFoldJitter   = time.Second
	coverageFoldTimeout  = coverageFoldInterval
)

const recountedKind = "recounted"

const countsLock = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`

func lockCounts(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, countsLock); err != nil {
		return fmt.Errorf("take the counts lock: %w", err)
	}
	return nil
}

const foldDeltas = `
	with moved as (delete from search_coverage_deltas returning kind, model, matched, dead, items)
	insert into search_coverage_counts (kind, model, matched, dead, items)
	select kind, model, matched, dead, sum(items)::bigint from moved group by kind, model, matched, dead
	on conflict (kind, model, matched, dead) do update set items = search_coverage_counts.items + excluded.items`

func (d CountsDeps) fold(ctx context.Context) error {
	c := d.clock()
	deadline := c.Now().Add(coverageFoldTimeout)
	ctx, cancel := c.WithDeadline(ctx, deadline)
	defer cancel()
	return countsTransaction(ctx, c, deadline, d.Store, func(tx pgx.Tx) error {
		kept, err := upkeep.HoldKeptTriggers(ctx, tx)
		if err != nil || !kept {
			return err
		}
		if err := lockCounts(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, foldDeltas); err != nil {
			return fmt.Errorf("fold the coverage counts: %w", err)
		}
		return nil
	})
}

func foldGap(random func() float64) time.Duration {
	return coverageFoldInterval + time.Duration(random()*float64(coverageFoldJitter))
}
