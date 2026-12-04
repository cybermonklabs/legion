//go:build !testhooks

package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

// blockIndexResetFence is empty: the production build has no test reset fence or block-index test
// seams. The testhooks build's twin holds the mutex, hold counter, epoch and test seams.
type blockIndexResetFence struct{}

func (*Service) enterBlockIndexResetGuard() (int64, bool) { return 0, true }

func (*Service) afterBlockIndexSafeRead(context.Context, int64) {}

func (*Service) commitBlockIndexEventCursor(ctx context.Context, tx pgx.Tx, _ int64) (bool, error) {
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (*Service) blockIndexClock() clock.Clock { return clock.Real() }
