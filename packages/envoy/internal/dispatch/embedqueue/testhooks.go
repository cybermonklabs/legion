//go:build testhooks

package embedqueue

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type depsHooks struct {
	beforeCoverageWait func(awaitingAnswer bool)
	beforeScanWait     func(at time.Time, ok bool)
	beforeScanRest     func()
}

func (h depsHooks) runBeforeCoverageWait(err error, answered <-chan struct{}) {
	if h.beforeCoverageWait == nil || err != nil {
		return
	}
	select {
	case <-answered:
	default:
		h.beforeCoverageWait(answered != nil)
	}
}

func (h depsHooks) wokenHooks() duty.WokenHooks {
	return duty.WokenHooks{Waiting: h.beforeScanWait, Idle: h.beforeScanRest}
}

type countsHooks struct {
	afterRecountInputsLocked func()
}

func (h countsHooks) runAfterRecountInputsLocked() {
	if h.afterRecountInputsLocked != nil {
		h.afterRecountInputsLocked()
	}
}

// DevDepsForTest lets a test drain the queue from a package that may not import embed.
func DevDepsForTest(database *store.Store) Deps {
	return Deps{Store: database, Embedder: embed.NewDev(), Holder: uuid.New()}
}

func ShortenCoverageBoundForTest(timeout time.Duration) (restore func()) {
	healthy := coverageStatementTimeout
	coverageStatementTimeout = store.StatementTimeout(timeout)
	return func() { coverageStatementTimeout = healthy }
}

func (d Deps) PaceIntervalForTest() time.Duration {
	if d.pace == nil {
		return 0
	}
	return d.pace.Interval()
}

func ProcessBatch(ctx context.Context, deps Deps) (succeeded, failed int, blocked, throttled bool, err error) {
	if may, err := deps.mayRun(ctx); err != nil || !may {
		return 0, 0, false, false, err
	}
	if deps.unrecorded == nil {
		deps.unrecorded = newUnrecordedFailures()
	}
	batch, err := nextBatch(ctx, deps, nil, scanStart)
	if err != nil {
		return 0, 0, false, false, err
	}
	succeeded, failed, blocked, throttled, err = processRows(ctx, deps, batch.rows)
	return batch.settled + succeeded, failed, blocked, throttled, err
}

func (d Deps) mayRun(ctx context.Context) (bool, error) {
	err := d.askMayRun(ctx, d.Store.Pool)
	if inactive(err) {
		return false, nil
	}
	return err == nil, err
}

func Cover(ctx context.Context, deps Deps) error {
	if may, err := deps.mayRun(ctx); err != nil || !may {
		return err
	}
	_, err := coverPass(ctx, deps)
	return err
}

// RecountStatementOf answers the statement the recount counts the group of kind with
// (countsGroups), and "" for a kind no group counts, exported so a test can find a session waiting
// on it in pg_stat_activity (cmd/dispatch/coverage_recount_hooks_test.go).
func RecountStatementOf(kind string) string {
	for _, group := range countsGroups {
		if slices.Contains(group.kinds, kind) {
			return group.statement
		}
	}
	return ""
}
