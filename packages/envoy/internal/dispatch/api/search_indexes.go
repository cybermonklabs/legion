package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const SearchIndexBuildRetry = time.Minute

func RunSearchIndexBuild(ctx context.Context, database *store.Store, retry time.Duration) {
	runSearchIndexBuildOn(ctx, clock.Real(), database, retry)
}

func runSearchIndexBuildOn(ctx context.Context, c clock.Clock, database *store.Store, retry time.Duration) {
	started := time.Now()
	for {
		built, err := database.BuildSearchIndexes(ctx)
		switch {
		case err == nil:
			slog.Info(searchIndexesBuiltLine, "built", len(built), "took", time.Since(started).String())
			return
		case ctx.Err() != nil:
			return
		case errors.Is(err, store.ErrSearchIndexBuildHeld):
			slog.Info(searchIndexBuildHeldLine, "retry", retry.String())
		case errors.Is(err, store.ErrIndexBuildGaveWay):
			slog.Info("dispatch: the search index build gave way to a migration; trying again later", "built", built, "retry", retry.String())
		case errors.Is(err, store.ErrIndexBuildDeferred):
			slog.Info(searchIndexBuildDeferredLine, "why", err, "built", built, "retry", retry.String())
		default:
			slog.Error(searchIndexBuildFailedLine, "error", err, "built", built, "retry", retry.String())
		}
		if c.Sleep(ctx, retry) != nil {
			return
		}
		ready, err := database.SearchIndexesReady(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			slog.Error(searchIndexReadyFailedLine, "error", err)
		case ready:
			slog.Info(searchIndexesBuiltElsewhereLine, "took", time.Since(started).String())
			return
		}
	}
}

const (
	searchIndexesBuiltLine          = "dispatch: built the search indexes in the background; a search of the present now reads them"
	searchIndexBuildHeldLine        = "dispatch: another session holds the search index build's advisory lock (another process building, or the backend of one killed in mid-build); trying again later"
	searchIndexBuildFailedLine      = "dispatch: the background build of the search indexes failed; trying again later"
	searchIndexReadyFailedLine      = "dispatch: reading whether the search indexes are built failed; trying the build again"
	searchIndexesBuiltElsewhereLine = "dispatch: another process built the search indexes; this one builds none"
	searchIndexBuildDeferredLine    = "dispatch: the background build of the search indexes waits for another session's index build; trying again later"
)
