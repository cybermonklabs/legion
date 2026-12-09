package embedqueue

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A client-side upper bound, from the start of BEGIN through the answer to COMMIT or ROLLBACK.
// The scale run gives its test pool an explicit transaction timeout; it never raises a part's
// work budget. The serving process does not install that whole-transaction timeout.
type windowTimedTransaction struct {
	started time.Time
	took    time.Duration
	part    bool
}

func seedWindowScaleWriters(t *testing.T, database *store.Store) {
	t.Helper()
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash)
		select kind, md5(kind || writer::text) || '#scale-writer-' || writer,
		       'A live scale writer changes this window class', 'scale-writer'
		from unnest($1::text[]) kind cross join generate_series(0, 1) writer`, windowCoverageKinds)
}

// runWindowScaleWriters runs two multi-part writers and a fold beside a scale recount. Each uses
// a short transaction and a pool connection of its own. The return function stops and joins all
// three, reports their counts and the longest fold (an upper bound on its lock wait), and refuses
// a run that made no writes or folds. A cleanup also joins them if the recount fails first.
func runWindowScaleWriters(t *testing.T, database *store.Store, stage string) func() {
	t.Helper()
	database = &store.Store{Pool: storetest.Traced(t, database.Pool, nil, map[string]string{"transaction_timeout": "4s"})}
	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		worker  int
		calls   int
		longest time.Duration
		err     error
	}
	ended := make(chan result, 3)
	ready := make(chan struct{}, 3)
	for worker := range 3 {
		go func() {
			r := result{worker: worker}
			defer func() { ended <- r }()
			for ctx.Err() == nil {
				started := time.Now()
				work, done := context.WithTimeout(ctx, countsWorkTimeout)
				var err error
				if worker == 2 {
					err = quietCounts(database).fold(work)
				} else {
					_, err = database.Pool.Exec(work, `update embeddings set dead = not dead
						where (kind, id) in (
							select kind, md5(kind || $2::text) || '#scale-writer-' || $2::text
							from unnest($1::text[]) kind)`, windowCoverageKinds, fmt.Sprint(worker))
				}
				done()
				if err != nil {
					if ctx.Err() == nil {
						r.err = err
					}
					return
				}
				r.calls++
				r.longest = max(r.longest, time.Since(started))
				if r.calls == 1 {
					ready <- struct{}{}
				}
				timer := time.NewTimer(10 * time.Millisecond)
				select {
				case <-ctx.Done():
					timer.Stop()
				case <-timer.C:
				}
			}
		}()
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			for range 3 {
				r := testwait.Receive(t, "the live scale writers and fold to stop", ended)
				fmt.Printf("coverage-scale: %s: load worker %d completed %d transactions; longest %s\n", stage, r.worker, r.calls, inMilliseconds(r.longest))
				if r.err != nil || r.calls == 0 {
					t.Errorf("%s: load worker %d: %d transactions, %v", stage, r.worker, r.calls, r.err)
				}
				if r.longest >= 5*time.Second || r.worker == 2 && r.longest >= 300*time.Millisecond {
					t.Errorf("%s: worker %d longest transaction %v; want all <5s and folds <300ms", stage, r.worker, r.longest)
				}
			}
		})
	}
	t.Cleanup(stop)
	for range 3 {
		select {
		case <-ready:
		case r := <-ended:
			// Preserve the result for stop's join before failing the test.
			ended <- r
			t.Fatalf("%s: scale load worker %d stopped before every worker wrote once: %v", stage, r.worker, r.err)
		case <-testwait.Context(t).Done():
			t.Fatal("scale load never started")
		}
	}
	return stop
}

func TestWindowScaleLoadExercisesWritersAndFolds(t *testing.T) {
	// Not parallel: the scale helper's 300 ms fold bound measures wall time.
	database := storetest.Open(t)
	seedWindowScaleWriters(t, database)
	fillCounts(t, database)
	stop := runWindowScaleWriters(t, database, "small load-helper check")
	if err := quietCounts(database).recount(context.Background()); err != nil {
		t.Fatal(err)
	}
	stop()
	requireWindowLedger(t, database)
	requireMainsAnswer(t, database, "after live scale writers and folds")
}
