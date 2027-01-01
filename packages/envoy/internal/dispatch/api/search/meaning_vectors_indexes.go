package search

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// RunMeaningVectorIndexBuild runs a pass and then waits a minute, until ctx ends. Each minute's
// pass takes its own session under the meaning-vector build's key (MVECIDXB): a pass that finds
// that key held, or store.MeaningGraphBuildsKey, builds nothing and logs "dispatch: another session
// holds the meaning vector index build's advisory lock …" at INFO, since another process's pass or
// a search index build holds the first key, and a graph build whose process has stopped holds the
// second.
func RunMeaningVectorIndexBuild(ctx context.Context, database *store.Store, budget store.GraphBuildBudget) {
	runMeaningVectorIndexBuildOn(ctx, clock.Real(), database, budget)
}

func runMeaningVectorIndexBuildOn(ctx context.Context, c clock.Clock, database *store.Store, budget store.GraphBuildBudget) {
	for ctx.Err() == nil {
		runMeaningVectorIndexPass(ctx, database, budget)
		if c.Sleep(ctx, time.Minute) != nil {
			return
		}
	}
}

func runMeaningVectorIndexPass(ctx context.Context, database *store.Store, budget store.GraphBuildBudget) {
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil && ctx.Err() == nil {
		slog.Error("dispatch: meaning vector partition maintenance failed", "error", err)
	}
	budget.OwedFirst = platform.IndexBuildOverdueAfter
	built, err := database.BuildMeaningVectorIndexes(ctx, budget)
	switch {
	case err == nil, ctx.Err() != nil:
	case errors.Is(err, store.ErrMeaningVectorIndexBuildHeld):
		slog.Info(meaningVectorIndexBuildHeldLine)
	case errors.Is(err, store.ErrIndexBuildGaveWay):
		slog.Info("dispatch: the meaning vector index build gave way to a migration; trying again at the next pass", "built", built)
	case errors.Is(err, store.ErrIndexBuildDeferred):
		slog.Info(meaningVectorIndexBuildDeferredLine, "why", err, "built", built)
	default:
		slog.Error("dispatch: meaning vector index build failed", "error", err, "built", built)
	}
}

const (
	meaningVectorIndexBuildDeferredLine = "dispatch: the meaning vector index build waits; trying again at the next pass"
	meaningVectorIndexBuildHeldLine     = "dispatch: another session holds the meaning vector index build's advisory lock (another process's meaning vector index build, or a search index build); trying again at the next pass"
)
