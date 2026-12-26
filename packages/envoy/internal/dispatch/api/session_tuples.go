package api

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RunSessionTuples drains session tuple marks for the process's lifetime at the key fill's pace.
// Privacy preparations, private projects and restricted members disable the pace, but not the worker.
func RunSessionTuples(ctx context.Context, database *store.Store, pacing FillPacing) {
	database.RunSessionTuplesInBackground(ctx, slog.Default(), clock.Real(), pacing.pause)
}
