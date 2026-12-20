package api

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// searchWorkersMeasureEnv names the variable that runs TestTwoSearchWorkersLockWaitsUnderLoad, a
// measurement of a minute of wall clock that CI leaves unset.
const searchWorkersMeasureEnv = "DISPATCH_SEARCH_WORKERS_MEASURE"

// searchWorkersMeasureFor is how long the measurement's load runs.
const searchWorkersMeasureFor = time.Minute

// A measurement, not a check: what two processes' search items workers cost each other. The two
// start together, as two processes whose tickers fell in step, while a writer commits a write
// every 5 ms for a minute (a comment of about 2 KB, a document of about 20 KB, a change of an
// issue's title, in turn).
//
// It reads the waits two ways. A sampler reads pg_locks every 2 ms (lockwaittest.WaitingOn) for a
// backend of either worker that waits on an advisory lock, and counts the samples that found one
// and each wait that began (a sample that found a worker waiting after one that did not); the
// samples that found one, times the mean time between samples, estimate the time those workers
// spent waiting. And each worker's tracer times each take of the search items lock from its send to
// its answer, which holds the round trip and the statement's own time beside any wait.
//
// Its freshness is a probe comment committed every 100 ms, on a fixed schedule, each timed from
// its commit to the first read, every 10 ms, that shows its row. It logs the probes' p50, p95 and
// worst.
//
// It uses only RunSearchItemsWorker and this file's own helpers beside the item writers of
// search_items_test.go, so the file runs unchanged on a build before the worker key, for the
// comparison.
func TestTwoSearchWorkersLockWaitsUnderLoad(t *testing.T) {
	// Not parallel: a measurement of time, which a parallel test's load would be in.
	if os.Getenv(searchWorkersMeasureEnv) != "1" {
		t.Skipf("set %s=1 to run the two-worker lock wait measurement, a minute of wall clock", searchWorkersMeasureEnv)
	}
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	workers := []*measuredSearchWorker{
		newMeasuredSearchWorker(t, database, "search-worker-first"),
		newMeasuredSearchWorker(t, database, "search-worker-second"),
	}
	began := time.Now()
	for _, worker := range workers {
		worker.start(t)
	}
	loadCtx, stopLoad := context.WithTimeout(ctx, searchWorkersMeasureFor)
	var load sync.WaitGroup
	testcleanup.Add(t, func() {
		stopLoad()
		load.Wait()
	})

	var written int
	load.Go(func() {
		page := strings.Repeat("A paragraph of the measurement's document, with words to index. ", 320)
		comment := strings.Repeat("A comment of the measurement, with words to index. ", 40)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-loadCtx.Done():
				return
			case <-tick.C:
			}
			var statements []searchItemsStatement
			switch i % 3 {
			case 0:
				statements = []searchItemsStatement{insertSearchComment(uuid.NewString(), comment)}
			case 1:
				slug := fmt.Sprintf("load-%06d", i)
				statements = insertSearchDocument(uuid.NewString(), "", slug, slug+".md", page)
			case 2:
				statements = []searchItemsStatement{searchItemsSQL(`update issues set title = $1 where key = 'SRCH-1'`, fmt.Sprintf("Loaded %d", i))}
			}
			if err := pgx.BeginFunc(loadCtx, database.Pool, func(tx pgx.Tx) error {
				return searchItemsRun(loadCtx, tx, statements)
			}); err != nil {
				if loadCtx.Err() == nil {
					t.Errorf("load write %d: %v", i, err)
				}
				return
			}
			written++
		}
	})

	var samples int
	waitingSamples := make([]int, len(workers))
	waitsBegun := make([]int, len(workers))
	load.Go(func() {
		was := make([]bool, len(workers))
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-loadCtx.Done():
				return
			case <-tick.C:
			}
			var first, second int
			if err := database.Pool.QueryRow(loadCtx, `
				select coalesce(sum((application_name = $1)::int), 0)::int, coalesce(sum((application_name = $2)::int), 0)::int
				  from pg_stat_activity
				 where datname = current_database() and application_name in ($1, $2) and `+lockwaittest.WaitingOn("advisory"),
				workers[0].application, workers[1].application).Scan(&first, &second); err != nil {
				if loadCtx.Err() == nil {
					t.Errorf("sample the workers' advisory lock waits: %v", err)
				}
				return
			}
			samples++
			for i, waiting := range []bool{first > 0, second > 0} {
				if waiting {
					waitingSamples[i]++
					if !was[i] {
						waitsBegun[i]++
					}
				}
				was[i] = waiting
			}
		}
	})

	// A probe comment goes out every 100 ms while the load runs, and each reading takes in the probes
	// search_items now holds, at testwait's own pace, until the load has stopped and no probe is
	// pending. Until gives up where testwait.GiveUpAt says, and prints how many probes are pending.
	var latencies []time.Duration
	pending := map[string]time.Time{}
	next := time.Now()
	testwait.Until(t, "every probe comment in search_items once the load stopped", func() (int, bool) {
		if loadCtx.Err() == nil && !time.Now().Before(next) {
			id := uuid.NewString()
			searchItemsCommit(t, database, "a probe comment", []searchItemsStatement{insertSearchComment(id, "A probe comment.")})
			pending[id] = time.Now()
			next = next.Add(100 * time.Millisecond)
		}
		ids := make([]string, 0, len(pending))
		for id := range pending {
			ids = append(ids, id)
		}
		stored := storedSearchItems(t, database, `where kind = 'comment' and id = any($1)`, ids)
		read := time.Now()
		for key := range stored {
			latencies = append(latencies, read.Sub(pending[key.id]))
			delete(pending, key.id)
		}
		return len(pending), loadCtx.Err() != nil && len(pending) == 0
	})
	load.Wait()
	elapsed := time.Since(began)
	for _, worker := range workers {
		worker.stop()
	}

	slices.Sort(latencies)
	rank := func(p float64) time.Duration { return latencies[int(math.Ceil(p*float64(len(latencies))))-1] }
	t.Logf("%d load writes and %d probes over %v; probe commit to row: p50 %v, p95 %v, max %v",
		written, len(latencies), elapsed.Round(time.Millisecond), rank(0.50), rank(0.95), latencies[len(latencies)-1])
	interval := elapsed / time.Duration(max(samples, 1))
	minutes := elapsed.Minutes()
	var begun, waiting int
	for i, worker := range workers {
		durations := worker.takeDurations()
		slices.Sort(durations)
		var total time.Duration
		for _, d := range durations {
			total += d
		}
		worst := time.Duration(0)
		if len(durations) > 0 {
			worst = durations[len(durations)-1]
		}
		begun += waitsBegun[i]
		waiting += waitingSamples[i]
		t.Logf("%s: %d tries for the worker key, %d takes of the search items lock (send to answer: %v in all, max %v); "+
			"%d of %d samples found it waiting on an advisory lock, in %d waits; longest gap between two statements of a batch %v",
			worker.application, worker.tries.Load(), len(durations), total.Round(time.Microsecond), worst.Round(time.Microsecond),
			waitingSamples[i], samples, waitsBegun[i], worker.longestGap().Round(time.Microsecond))
	}
	t.Logf("both: %.3f advisory lock waits begun a second, about %v waited a minute (%d waiting samples at one every %v)",
		float64(begun)/elapsed.Seconds(), time.Duration(float64(time.Duration(waiting)*interval)/minutes).Round(time.Millisecond),
		waiting, interval.Round(time.Microsecond))
}

// measuredSearchWorker is one server process's search items worker for the measurement: a pool of
// its own whose backends pg_stat_activity names by application, and a tracer that counts its tries
// for the worker key, times each take of the search items lock, each known by its text, and keeps
// the longest gap between the end of one statement of a transaction and the start of its next:
// the time the session sits idle in its transaction while the client works.
type measuredSearchWorker struct {
	application string
	database    *store.Store
	tries       atomic.Int64
	stop        func()

	mu    sync.Mutex
	takes []time.Duration
	ended map[*pgx.Conn]time.Time
	gap   time.Duration
}

// measuredSearchTake marks the context of a take of the search items lock with the moment it was
// sent.
type measuredSearchTake struct{}

// measuredSearchStatement marks the context of every statement with its text, so its end knows
// whether it ended a transaction.
type measuredSearchStatement struct{}

func newMeasuredSearchWorker(t *testing.T, database *store.Store, application string) *measuredSearchWorker {
	t.Helper()
	worker := &measuredSearchWorker{application: application, ended: map[*pgx.Conn]time.Time{}}
	worker.database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, worker)
		config.ConnConfig.RuntimeParams["application_name"] = application
	})
	return worker
}

// start runs RunSearchItemsWorker on the worker's pool until stop is called or the test ends.
func (w *measuredSearchWorker) start(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunSearchItemsWorker(ctx, w.database)
	}()
	w.stop = sync.OnceFunc(func() {
		cancel()
		<-stopped
	})
	testcleanup.Add(t, w.stop)
}

func (w *measuredSearchWorker) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	now := time.Now()
	w.mu.Lock()
	if ended, ok := w.ended[conn]; ok && data.SQL != "begin" {
		w.gap = max(w.gap, now.Sub(ended))
	}
	w.mu.Unlock()
	ctx = context.WithValue(ctx, measuredSearchStatement{}, data.SQL)
	switch {
	case strings.Contains(data.SQL, "pg_try_advisory_xact_lock"):
		w.tries.Add(1)
	case strings.Contains(data.SQL, "hashtext('dispatch-search-items')"):
		return context.WithValue(ctx, measuredSearchTake{}, now)
	}
	return ctx
}

func (w *measuredSearchWorker) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	now := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	switch ctx.Value(measuredSearchStatement{}) {
	case "commit", "rollback":
		delete(w.ended, conn)
	default:
		w.ended[conn] = now
	}
	if sent, ok := ctx.Value(measuredSearchTake{}).(time.Time); ok && data.Err == nil {
		w.takes = append(w.takes, now.Sub(sent))
	}
}

// longestGap is the longest time so far between the end of one statement of a transaction of
// the worker's and the start of its next.
func (w *measuredSearchWorker) longestGap() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.gap
}

// takeDurations is how long each take of the search items lock so far took from its send to its
// answer.
func (w *measuredSearchWorker) takeDurations() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.takes)
}
