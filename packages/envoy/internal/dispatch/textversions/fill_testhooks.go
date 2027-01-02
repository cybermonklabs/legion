//go:build testhooks

package textversions

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type fillHooks struct {
	beforeServing     func()
	beforeWait        func(due time.Duration)
	beforeSweepCommit func(ctx context.Context, tx pgx.Tx, result sweepResult)
}

func (h fillHooks) runBeforeServing() {
	if h.beforeServing != nil {
		h.beforeServing()
	}
}

func (h fillHooks) runBeforeWait(due time.Duration) {
	if h.beforeWait != nil {
		h.beforeWait(due)
	}
}

func (h fillHooks) runBeforeSweepCommit(ctx context.Context, tx pgx.Tx, result sweepResult) {
	if h.beforeSweepCommit != nil {
		h.beforeSweepCommit(ctx, tx, result)
	}
}

// SweepToEnd runs one whole first sweep of the pass, from the first issue row to the last, in its
// batches, with no hold and no pause or rest, and answers what it did. Each batch takes the lock on
// the fill's cursor row and reads the event log as a serving process's pass does, so a sweep and a
// fill that run at once take turns on the cursor row. A batch that finds the event log reset under
// the cursor ends the sweep with an error, having written nothing; a fill batch then empties the
// table. A sweep that reaches the last issue row logs the rows whose spec vector
// changed, as the pass does (filler.reportChanged), to the default logger. The pass reads the spec
// versions' vectors in the head schema's form (specVectorParts), so it runs on a migrated database,
// and its filler takes versions.HeadForm.
func SweepToEnd(ctx context.Context, db *store.Store) (SpecVectorSweep, error) {
	wall := clock.Real()
	f := NewFiller(db.Pool, nil, wall, wall.Sleep, db.TextVersionsReachMargin, versions.HeadForm)
	var swept SpecVectorSweep
	var changed []changedSpecVector
	var after sweepKey
	for {
		result, err := f.sweepFrom(ctx, after)
		switch {
		case err != nil:
			return swept, err
		case result.reset:
			return swept, errors.New("keyword spec vector sweep: the event log was reset under the keyword fill's cursor, and the next fill batch empties the table")
		}
		swept.add(result)
		changed = firstChanged(changed, result.changedRows)
		if result.done {
			f.reportChanged(swept.Changed, changed)
			return swept, nil
		}
		after = result.next
	}
}
