//go:build testhooks

package embedqueue

import (
	"context"
	"errors"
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
	rows, _, err := scanPending(ctx, deps, nil, scanStart)
	if err == nil {
		rows, err = withoutHeldOwners(ctx, deps, rows)
	}
	if err != nil {
		return 0, 0, false, false, err
	}
	rows, settled, err := settleStored(ctx, deps, rows)
	if err != nil {
		return 0, 0, false, false, err
	}
	succeeded, failed, blocked, throttled, err = processRows(ctx, deps, rows)
	return settled + succeeded, failed, blocked, throttled, err
}

func (d Deps) mayRun(ctx context.Context) (bool, error) {
	err := d.askMayRun(ctx, d.Store.Pool)
	if errors.Is(err, errQueueGateOff) || errors.Is(err, errIdentityInactive) {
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
