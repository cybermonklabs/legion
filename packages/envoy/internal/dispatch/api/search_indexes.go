package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SearchIndexBuildRetry is how long the background build of the search indexes waits before it
// tries again after a try that another session held off (store.ErrSearchIndexBuildHeld), that
// waited for another session's build of a partial or expression index (store.ErrIndexBuildDeferred)
// or that failed. A minute: the session that holds the key is another process building, or the
// backend of a process that stopped or was killed in mid-build, which finishes that build, minutes
// at production's volume, before it frees the key. A shorter wait buys nothing while the holder
// builds, and one try a minute costs one statement.
const SearchIndexBuildRetry = time.Minute

// RunSearchIndexBuild builds the search indexes in the background (store.BuildSearchIndexes) until
// they are all built (store.SearchIndexesReady), whichever process builds them, or ctx ends. A
// step-off boot starts it among the background loops, where it did not build them before serving,
// and a step-on process once its readiness opens, where any is missing, so the process serves
// while it builds (cmd/dispatch/startup_search_indexes.go). A try that another session held off,
// or that waited for another session's build of a partial or expression index, whose table scan
// the build's own last wait would wait for (store.ErrIndexBuildDeferred), is logged at INFO and
// one that failed at ERROR, and each is tried again retry later, a fixed interval, once one read of
// the catalog says no other process built them meanwhile;
// a search of the present reads around the ones not built yet (searchIndexesMissing). ctx ending
// is no failure: it is how the server stops the task, and a build whose statement was sent when it
// ended runs on in its backend, which finishes the index and then frees the key
// (store.BuildSearchIndexes), so the next try, this process's or another's, finds the index built,
// except in the cases the first comment of store's search_indexes.go names, which leave the index
// INVALID for the next try to drop and build again.
func RunSearchIndexBuild(ctx context.Context, database *store.Store, retry time.Duration) {
	runSearchIndexBuildOn(ctx, clock.Real(), database, retry)
}

// runSearchIndexBuildOn is RunSearchIndexBuild with its wait between tries on c, so a test moves a
// fake to the next try.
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
		case errors.Is(err, store.ErrIndexBuildDeferred):
			slog.Info(searchIndexBuildDeferredLine, "why", err, "built", built, "retry", retry.String())
		default:
			slog.Error(searchIndexBuildFailedLine, "error", err, "built", built, "retry", retry.String())
		}
		if c.Sleep(ctx, retry) != nil {
			return
		}
		// Another process may have built them while this one waited: one read of the catalog then
		// ends the task, with no key taken and no build tried.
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

// The lines RunSearchIndexBuild writes: the indexes built, a try another session held off, a try
// that failed, a read of the catalog that failed, the indexes found built by another process, and
// a try that waited for another session's build of a partial or expression index.
const (
	searchIndexesBuiltLine          = "dispatch: built the search indexes in the background; a search of the present now reads them"
	searchIndexBuildHeldLine        = "dispatch: another session holds the search index build's advisory lock (another process building, or the backend of one killed in mid-build); trying again later"
	searchIndexBuildFailedLine      = "dispatch: the background build of the search indexes failed; trying again later"
	searchIndexReadyFailedLine      = "dispatch: reading whether the search indexes are built failed; trying the build again"
	searchIndexesBuiltElsewhereLine = "dispatch: another process built the search indexes; this one builds none"
	searchIndexBuildDeferredLine    = "dispatch: the background build of the search indexes waits for another session's build of a partial or expression index; trying again later"
)
