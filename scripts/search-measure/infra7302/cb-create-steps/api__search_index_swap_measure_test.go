//go:build measure

package api

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// indexSwapWatchEvery is how often indexSwapWatch reads the word index's definition.
	indexSwapWatchEvery = 20 * time.Millisecond
	// indexSwapBase and indexSwapHead tell the base's word index from the head's in pg_get_indexdef.
	indexSwapBase = "USING gin (search) "
	indexSwapHead = "USING gin (project_key, kind, search) "
)

// indexSwapReading is what indexSwapWatch saw of search_items_search while the head's builder ran.
type indexSwapReading struct {
	building, swapped time.Time
	missing, readings int
	err               error
}

// indexSwapWatch reads, until ctx ends or the head's definition stands under the name, whether
// search_items_search exists, its definition, and whether its replacement is being built beside it.
func indexSwapWatch(ctx context.Context, pool *store.Pool) indexSwapReading {
	var seen indexSwapReading
	ticker := time.NewTicker(indexSwapWatchEvery)
	defer ticker.Stop()
	for {
		var definition string
		var building bool
		if err := pool.QueryRow(ctx, `select coalesce(pg_get_indexdef(to_regclass('public.search_items_search')), ''),
			to_regclass('public.search_items_search_next') is not null`).Scan(&definition, &building); err != nil {
			if ctx.Err() == nil {
				seen.err = err
			}
			return seen
		}
		seen.readings++
		if definition == "" {
			seen.missing++
		}
		if building && seen.building.IsZero() {
			seen.building = time.Now()
		}
		if strings.Contains(definition, indexSwapHead) {
			seen.swapped = time.Now()
			return seen
		}
		select {
		case <-ctx.Done():
			return seen
		case <-ticker.C:
		}
	}
}

// TestSearchIndexSwapUnderWritesOnTheSeededDatabase is cb-keyword-upkeep's reading of the word index's
// replacement under writes, on the seeded measurement database (benchtime): with the base's gin
// (search) as search_items_search, the search items worker running and writes at keptCountsMultiple
// through the server's own routes, it runs the builder that a boot of the head runs
// (store.BuildSearchIndexes) and prints the time from the replacement's first appearance to its
// taking the name, the lag of the writes committed in that time, from a write's commit to the
// worker's taking it (keptCountsStampBook), and the definition the name ends with.
//
// It fails where the name was ever without an index, where the head's definition does not stand under
// it at the end, where no write committed during the build, and where a write failed. Its readings
// are wall time, so it runs only where DISPATCH_BENCH_TIMING is set beside DISPATCH_BENCH_DATABASE_URL.
func TestSearchIndexSwapUnderWritesOnTheSeededDatabase(t *testing.T) {
	// Not parallel: it times a build and the writes' lag beside it, which another test's work would move.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	runner := benchtime.Open(t, databaseURL)
	ctx := context.Background()
	database := benchtime.OpenStore(t, databaseURL)
	stamps := installKeptCountsStamps(t)
	logKeptCountsPhase(t, "the migration and the base's word index")
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the measurement database to this head: %v", err)
	}
	requireKeptCountsStamps(t, ctx, database.Pool)
	definition := indexSwapDefinition(t, ctx, database)
	if !strings.Contains(definition, indexSwapBase) {
		t.Logf("the database holds %q, so the base's index is built in its place first", definition)
		for _, statement := range []string{
			`drop index if exists public.search_items_search`,
			`create index search_items_search on public.search_items using gin (search) with (fastupdate = off)`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("put the base's word index in place: %s: %v", statement, err)
			}
		}
		definition = indexSwapDefinition(t, ctx, database)
	}
	t.Logf("search_items_search before the build: %s", definition)

	workerStore := keptCountsStore(t, database, keptCountsWorkerName, nil, nil)
	handler, _ := keptCountsServer(t, keptCountsStore(t, database, keptCountsServerName, nil, nil), nil)
	load := newKeptCountsLoad(t, ctx, runner.Conn(), database.Pool, handler, runner.Subjects().Project)
	workerWake := hubtest.Wakes(t, workerStore, EventsChannel)[0]
	workerCtx, stopWorker := context.WithCancel(t.Context())
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		RunSearchItemsWorker(workerCtx, workerStore, workerWake)
	}()
	logKeptCountsPhase(t, "the load's documents and the drained queue")
	load.makeDocuments(t)
	awaitKeptCountsQueueEmpty(t, ctx, database.Pool)

	logKeptCountsPhase(t, "the load's warm-up writes")
	loadCtx, stopLoad := context.WithCancel(t.Context())
	loadStarted := time.Now()
	loadDone := load.run(loadCtx)
	warmUp := uint64(keptCountsRate() * keptCountsWarmUp.Seconds())
	testwait.Until(t, fmt.Sprintf("the load to send its %d warm-up writes", warmUp), func() (uint64, bool) {
		sent := load.sent.Load()
		return sent, sent >= warmUp
	})

	logKeptCountsPhase(t, "the head's index builds under the load")
	watchCtx, stopWatching := context.WithCancel(t.Context())
	watched := make(chan indexSwapReading, 1)
	watchPool := benchtime.OpenStore(t, databaseURL).Pool
	go func() { watched <- indexSwapWatch(watchCtx, watchPool) }()
	buildStarted := time.Now()
	building := make(chan struct{})
	ticking := make(chan struct{})
	go func() {
		defer close(ticking)
		var progress keptCountsProgress
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-building:
				return
			case <-ticker.C:
				progress.note(t, "the load has sent %d writes beside the builds", load.sent.Load())
			}
		}
	}()
	built, buildErr := database.BuildSearchIndexes(ctx)
	buildEnded := time.Now()
	close(building)
	<-ticking
	if buildErr != nil {
		stopWatching()
	}
	seen := <-watched
	stopWatching()

	logKeptCountsPhase(t, "the load's end, its writes' stamp lines and the worker's stop")
	stopLoad()
	<-loadDone
	loadEnded := time.Now()
	writes := load.taken()
	stamps.awaitTaken(keptCountsDuring(writes, buildStarted, buildEnded), keptCountsSettle)
	stopWorker()
	<-workerDone
	if buildErr != nil {
		t.Fatalf("the head's index builds failed after %v: %v", buildEnded.Sub(buildStarted).Round(time.Millisecond), buildErr)
	}
	if seen.err != nil {
		t.Fatalf("the watch of search_items_search failed: %v", seen.err)
	}

	logKeptCountsPhase(t, "the swap's report")
	t.Logf("a boot's builds of every search index took %v and built %v, under writes at %.2f times production's mean rate",
		buildEnded.Sub(buildStarted).Round(time.Millisecond), built, keptCountsMultiple)
	logKeptCountsWrites(t, writes, loadEnded.Sub(loadStarted), load.behind.Load())
	if seen.building.IsZero() || seen.swapped.IsZero() {
		t.Fatalf("the watch saw no replacement of search_items_search built beside it and swapped in: building %v, swapped %v", seen.building, seen.swapped)
	}
	t.Logf("the replacement of search_items_search took %v from its first appearance to its taking the name",
		seen.swapped.Sub(seen.building).Round(time.Millisecond))
	var lags []time.Duration
	untaken := 0
	for _, write := range writes {
		if write.failure != "" {
			continue
		}
		committed, taken := stamps.lagOf(store.SearchItemKey{Kind: write.kind, ID: write.id}, write.started, keptCountsFresh(write.kind))
		switch {
		case committed.Before(seen.building) || committed.After(seen.swapped):
		case taken.IsZero():
			untaken++
		default:
			lags = append(lags, taken.Sub(committed))
		}
	}
	logKeptCountsSpread(t, "the worker's lag of the writes committed while the replacement was built, from a write's commit to the worker's taking it", lags)
	t.Logf("of the writes committed in that time, the worker took %d and logged no taking of %d; %s", len(lags), untaken, stamps.summary())
	if len(lags) == 0 {
		keptCountsJudge(t)("no write that the worker took committed while the replacement was built, so the lag has no reading")
	}
	if untaken != 0 {
		t.Errorf("the worker took none of %d writes committed while the replacement was built", untaken)
	}
	if seen.missing != 0 {
		t.Errorf("search_items_search had no index in %d of %d readings", seen.missing, seen.readings)
	}
	final := indexSwapDefinition(t, ctx, database)
	t.Logf("the final pg_get_indexdef of search_items_search: %s", final)
	if !strings.Contains(final, indexSwapHead) {
		t.Errorf("search_items_search ends as %q, want the head's definition", final)
	}
	requireKeptCountsWritesAnswered(t, writes)
}

func indexSwapDefinition(t *testing.T, ctx context.Context, database *store.Store) string {
	t.Helper()
	var definition string
	if err := database.Pool.QueryRow(ctx, `select coalesce(pg_get_indexdef(to_regclass('public.search_items_search')), '')`).Scan(&definition); err != nil {
		t.Fatalf("read the definition of search_items_search: %v", err)
	}
	return definition
}
