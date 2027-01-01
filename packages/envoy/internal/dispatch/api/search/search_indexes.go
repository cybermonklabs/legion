package search

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const SearchIndexBuildRetry = time.Minute

// RunSearchIndexBuild builds the search indexes in the background (store.BuildSearchIndexes) until
// they are all built (store.SearchIndexesReady), whichever process builds them, or ctx ends. A
// step-off boot starts it among the background loops, where it did not build them before serving,
// and a step-on process once its readiness opens, where any is missing, so the process serves
// while it builds (cmd/dispatch/startup_search_indexes.go). A try that another session held off,
// or that left an index for later (store.ErrIndexBuildDeferred), is logged at INFO and one that
// failed at ERROR, and each is tried again retry later, a fixed interval, once one read of the catalog says no other process built them meanwhile;
// a search of the present reads around the ones not built yet (server.searchRead). ctx ending
// is no failure: it is how the server stops the task, and a build whose statement was sent when it
// ended runs on in its backend, which finishes the index and then frees the key
// (store.BuildSearchIndexes), so the next try, this process's or another's, finds the index built,
// except in the cases store/README.md names, which leave the index INVALID for the next try to drop
// and build again. Once every index is built it clears the first tries that no build needs any
// longer: a try reads that a changed definition's replacement is needed and then records it, and
// another process can finish that change in between.
func RunSearchIndexBuild(ctx context.Context, database *store.Store, retry time.Duration) {
	runSearchIndexBuildOn(ctx, clock.Real(), slog.Default(), database, retry)
}

func runSearchIndexBuildOn(ctx context.Context, c clock.Clock, log *slog.Logger, database *store.Store, retry time.Duration) {
	started := time.Now()
	for {
		results, err := database.BuildSearchIndexes(ctx)
		switch {
		case err == nil:
			log.Info(searchIndexesBuiltLine, "built", len(results), "took", time.Since(started).String())
			ClearSearchIndexFirstTries(ctx, log, database)
			return
		case ctx.Err() != nil:
			return
		case errors.Is(err, store.ErrSearchIndexBuildHeld):
			log.Info(searchIndexBuildHeldLine, "retry", retry.String())
		case errors.Is(err, store.ErrIndexBuildGaveWay):
			log.Info("dispatch: the search index build gave way to a migration; trying again later", "built", results, "retry", retry.String())
		case errors.Is(err, store.ErrIndexBuildDeferred):
			log.Info(searchIndexBuildDeferredLine, "why", err, "built", results, "retry", retry.String())
		default:
			log.Error(searchIndexBuildFailedLine, "error", err, "built", results, "retry", retry.String())
		}
		if c.Sleep(ctx, retry) != nil {
			return
		}
		ready, err := database.SearchIndexesReady(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			log.Error(searchIndexReadyFailedLine, "error", err)
		case ready:
			log.Info(searchIndexesBuiltElsewhereLine, "took", time.Since(started).String())
			ClearSearchIndexFirstTries(ctx, log, database)
			return
		}
	}
}

// ClearSearchIndexFirstTries deletes the first-try rows that no search index build needs any longer
// (store.ClearSearchIndexFirstTries), and logs a failure at ERROR unless ctx ended.
func ClearSearchIndexFirstTries(ctx context.Context, log *slog.Logger, database *store.Store) {
	if err := database.ClearSearchIndexFirstTries(ctx); err != nil && ctx.Err() == nil {
		log.Error(searchFirstTriesUnclearedLine, "error", err)
	}
}

const (
	searchIndexesBuiltLine          = "dispatch: built the search indexes in the background; a search of the present now reads them"
	searchIndexBuildHeldLine        = "dispatch: another session holds the search index build's advisory lock (another process building, or the backend of one killed in mid-build); trying again later"
	searchIndexBuildFailedLine      = "dispatch: the background build of the search indexes failed; trying again later"
	searchIndexReadyFailedLine      = "dispatch: reading whether the search indexes are built failed; trying the build again"
	searchIndexesBuiltElsewhereLine = "dispatch: another process built the search indexes; this one builds none"
	searchIndexBuildDeferredLine    = "dispatch: the background build of the search indexes waits; trying again later"
	searchFirstTriesUnclearedLine   = "dispatch: clearing settled search index first tries failed"
)
