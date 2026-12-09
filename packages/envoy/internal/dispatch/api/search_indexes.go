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
// tries again after a try that another session held off (store.ErrSearchIndexBuildHeld) or that
// failed. A minute: the session that holds the key is another process building, or the backend
// of a process that stopped or was killed in mid-build, which finishes that build, minutes at
// production's volume, before it frees the key. A shorter wait buys nothing while the holder
// builds, and one try a minute costs one statement.
const SearchIndexBuildRetry = time.Minute

// RunSearchIndexBuild builds the search indexes and then the binary meaning graphs in the
// background (store.BuildSearchIndexes) until every one of them is built (store.SearchIndexesReady,
// store.MeaningIndexesReady), whichever process builds them, or ctx ends. The boot starts it among
// the background loops, so the process serves while it builds, where the boot did not build them
// before serving (cmd/dispatch/startup_search_indexes.go). A try that another session held off is
// logged at INFO and one that failed at ERROR, and each is tried again retry later, a fixed
// interval, once one read of the catalog says no other process built them meanwhile; a search of
// the present refuses until the search indexes are built (searchIndexesReady), and runs its comment
// and document meaning arms on the float graph until the binary graphs are (meaningWalkNow). ctx
// ending is no failure: it is how the server stops the task, and a build whose statement was sent
// when it ended, of a search index or a graph, runs on in its backend, which finishes the index and
// then frees the key (store.BuildSearchIndexes), so the next try, this process's or another's,
// finds the index built. A build is still lost, its index left INVALID for the next try to drop
// and build again, where the server stops, restarts or fails over before the build ends, an
// operator cancels or terminates its backend, one of its lock waits outlasts
// pgmigrate.IndexBuildLockTimeout, a statement_timeout the session takes from a role or database
// default runs out, or the build fails with an error of its own.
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
		default:
			slog.Error(searchIndexBuildFailedLine, "error", err, "built", built, "retry", retry.String())
		}
		if c.Sleep(ctx, retry) != nil {
			return
		}
		// Another process may have built them while this one waited: one read of the catalog then
		// ends the task, with no key taken and no build tried.
		ready, err := searchAndMeaningIndexesReady(ctx, database)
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

// searchAndMeaningIndexesReady reads whether every index store.BuildSearchIndexes builds is built:
// the search indexes, and then the binary meaning graphs.
func searchAndMeaningIndexesReady(ctx context.Context, database *store.Store) (bool, error) {
	ready, err := database.SearchIndexesReady(ctx)
	if err != nil || !ready {
		return false, err
	}
	return database.MeaningIndexesReady(ctx)
}

// The lines RunSearchIndexBuild writes: the indexes built, a try another session held off, a try
// that failed, a read of the catalog that failed, and the indexes found built by another process.
const (
	searchIndexesBuiltLine          = "dispatch: built the search indexes in the background; a search of the present now reads them, and its meaning arms walk the binary graphs"
	searchIndexBuildHeldLine        = "dispatch: another session holds the search index build's advisory lock (another process building, or the backend of one killed in mid-build); trying again later"
	searchIndexBuildFailedLine      = "dispatch: the background build of the search indexes failed; trying again later"
	searchIndexReadyFailedLine      = "dispatch: reading whether the search indexes are built failed; trying the build again"
	searchIndexesBuiltElsewhereLine = "dispatch: another process built the search indexes; this one builds none"
)
