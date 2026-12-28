package api

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var sessionTuplesPacing = FillPacing{Duty: 0.25, WALBytesPerSecond: 2 << 20}

// RunSessionTuples drains session tuple marks for the process's lifetime, at a pace that key_fill_control does not change.
// Privacy preparations, private projects and restricted members disable the pace, but not the worker.
func RunSessionTuples(ctx context.Context, database *store.Store) {
	database.RunSessionTuplesInBackground(ctx, slog.Default(), clock.Real(), sessionTuplesPacing.pause)
}
