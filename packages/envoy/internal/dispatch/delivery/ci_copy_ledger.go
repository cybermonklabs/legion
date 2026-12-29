package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciGapFetchedNotApplied is a copy the copy lane fetched and whose apply never committed, which
// the copy durable's acknowledgement floor then passed.
const ciGapFetchedNotApplied = "fetched_not_applied"

// judgeCopyFetches is a stub with no effect: the copy lane keeps no fetch record yet.
func judgeCopyFetches(context.Context, pgx.Tx, int64, uint64, []uint64) ([]ciGap, error) {
	return nil, nil
}

// lockCopyPosition is a stub with no effect: the apply takes no lock of the copy position first.
func lockCopyPosition(context.Context, store.LockWaiter, string) error {
	return nil
}
