package texttreefill

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// unpaced is the pace of a test that measures neither the rests nor the progress: the wall clock,
// no wait after a batch and the default logger.
func unpaced() pacer {
	return pacer{now: time.Now, rest: func(context.Context, time.Duration) error { return nil }, logger: slog.Default()}
}

// workTracer stands for the database's time on the fill's statements. Each statement started on
// the pool it traces moves the fake clock by step, as if the statement had run that long, so a
// batch's time on the pass's clock is its statements' count times step; with no fake clock, as a
// test that times nothing gives it, it moves none. It records, too, the rows each delete from
// text_trees took.
type workTracer struct {
	fake *clocktest.Fake
	step time.Duration

	mu      sync.Mutex
	deletes []int64
}

// tracedSQL carries a statement's SQL from its start to its end.
type tracedSQL struct{}

func (w *workTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if w.fake != nil {
		w.fake.Advance(w.step)
	}
	return context.WithValue(ctx, tracedSQL{}, data.SQL)
}

func (w *workTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(tracedSQL{}).(string)
	if data.Err != nil || !data.CommandTag.Delete() || !strings.Contains(sql, "delete from text_trees") {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deletes = append(w.deletes, data.CommandTag.RowsAffected())
}

// tracedFill is the fill's pool (PoolPurpose) beside a traced copy of a database of the test's own,
// every statement of which moves fake by step where fake is not nil (workTracer): the purpose pool
// copies the copy's configuration, its tracer with it.
func tracedFill(t *testing.T, database *store.Store, fake *clocktest.Fake, step time.Duration) (*store.Pool, *workTracer) {
	t.Helper()
	tracer := &workTracer{fake: fake, step: step}
	traced := storetest.Traced(t, database.Pool, tracer, nil)
	purpose := store.NewPurposePool(traced, PoolPurpose)
	t.Cleanup(purpose.Close)
	opened, err := purpose.Open()
	if err != nil {
		t.Fatalf("open the display tree fill's pool: %v", err)
	}
	return store.NewPool(opened, store.WithSameDecorators(traced)), tracer
}

// restRecorder is the rest of a pass on a fake clock: it records each rest it is asked for, with
// how long the pass had worked since the rest before it ended (or since the recorder was made),
// and moves the fake past the rest rather than waiting for it. stop, when set, is asked before
// each rest and ends the rest with context.Canceled where it answers true: a process stopping
// between two batches.
type restRecorder struct {
	fake  *clocktest.Fake
	since time.Time
	rests []restAfter
	stop  func(rests int) bool
}

type restAfter struct{ worked, rested time.Duration }

func newRestRecorder(fake *clocktest.Fake) *restRecorder {
	return &restRecorder{fake: fake, since: fake.Now()}
}

func (r *restRecorder) rest(_ context.Context, d time.Duration) error {
	if r.stop != nil && r.stop(len(r.rests)) {
		return context.Canceled
	}
	r.rests = append(r.rests, restAfter{worked: r.fake.Now().Sub(r.since), rested: d})
	r.fake.Advance(d)
	r.since = r.fake.Now()
	return nil
}

// pace is the pace the recorder rests for, on its fake clock, logging to logger.
func (r *restRecorder) pace(logger *slog.Logger) pacer {
	return pacer{now: r.fake.Now, rest: r.rest, logger: logger}
}

// discard is a logger that writes nowhere, for a test that reads no line of the pass's.
var discard = slog.New(slog.DiscardHandler)

// The fill rests after each batch for as long as the batch ran, so it works at most half of its
// time: on a corpus of twelve texts in batches of three, the trees it stores a second of its own
// time are at most half the trees a second of its work, the rate it would store them at unpaced.
// The pass runs on a fake clock that every statement of the fill's pool moves by a fixed step, the
// database's time on it (workTracer), and each rest moves the clock past itself rather than
// waiting (restRecorder), so the rows per interval are counted on that clock alone.
func TestTheFillRestsAsLongAsEachBatchRanSoItStoresAtMostHalfItsUnpacedRate(t *testing.T) {
	ctx := context.Background()
	database, _ := openFill(t)
	seedBroadcasts(t, database, 12)
	withFillBatch(t, 3)
	fake := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	fill, _ := tracedFill(t, database, fake, 100*time.Millisecond)
	rests := newRestRecorder(fake)
	started := fake.Now()

	done, err := fillVersion(ctx, fill, database.TextTreeVersions(), pmdoc.DisplayTreeVersionNow(), rests.pace(discard))
	if err != nil {
		t.Fatalf("fill the seeded texts: %v", err)
	}
	if !done.finished || done.texts != 12 {
		t.Fatalf("the pass took %d texts and finished=%v, want 12 and true", done.texts, done.finished)
	}
	if len(rests.rests) != done.batches {
		t.Errorf("the pass rested %d times over %d batches, want once after each batch", len(rests.rests), done.batches)
	}
	var rested time.Duration
	for index, rest := range rests.rests {
		rested += rest.rested
		if rest.worked <= 0 || rest.rested < rest.worked {
			t.Errorf("rest %d was %s after %s of work, want at least as long as the work", index, rest.rested, rest.worked)
		}
	}
	elapsed := fake.Now().Sub(started)
	worked := elapsed - rested
	paced, unpacedRate := float64(done.texts)/elapsed.Seconds(), float64(done.texts)/worked.Seconds()
	if paced > unpacedRate/2 {
		t.Errorf("the pass stored %.2f trees a second of its %s, want at most half the %.2f a second of its %s of work",
			paced, elapsed, unpacedRate, worked)
	}
}

// The fill says where it stands: once as it begins, with the rows of stored texts left past its
// cursor, and then at most once every progressEvery of its time, with the rows and texts it has
// stored, the rows left, its rate over its whole time - its rests counted - and the seconds that
// rate leaves it. Each statement here moves the pass's clock by 20 s, so every batch and its rest
// pass progressEvery and each batch is followed by a line.
func TestTheFillLogsTheRowsLeftItsRateAndItsTimeLeft(t *testing.T) {
	ctx := context.Background()
	database, _ := openFill(t)
	seedBroadcasts(t, database, 12)
	withFillBatch(t, 3)
	fake := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	fill, _ := tracedFill(t, database, fake, 20*time.Second)
	var logs logtest.Buffer
	rests := newRestRecorder(fake)

	done, err := fillVersion(ctx, fill, database.TextTreeVersions(), pmdoc.DisplayTreeVersionNow(), rests.pace(slog.New(slog.NewJSONHandler(&logs, nil))))
	if err != nil || !done.finished {
		t.Fatalf("fill the seeded texts: finished=%v, %v", done.finished, err)
	}
	lines := logtest.JSONLines(t, logs.String())
	began, logged := logtest.LineWhere(lines, func(line map[string]any) bool { return line["msg"] == fillBeganMessage })
	if !logged || began["rows_left"] != float64(12) {
		t.Fatalf("the pass logged %v as it began, want a line with rows_left 12:\n%s", began, logs.String())
	}
	var beganLines int
	var progress []map[string]any
	for _, line := range lines {
		switch line["msg"] {
		case fillBeganMessage:
			beganLines++
		case fillProgressMessage:
			progress = append(progress, line)
		}
	}
	if beganLines != 1 {
		t.Errorf("the pass logged %d lines as it began, want one:\n%s", beganLines, logs.String())
	}
	if len(progress) < done.batches-1 {
		t.Fatalf("the pass logged %d progress lines over %d batches, want one after each batch but the last:\n%s",
			len(progress), done.batches, logs.String())
	}
	for _, line := range progress {
		rows, left := line["rows"].(float64), line["rows_left"].(float64)
		seconds, rate, leftSeconds := line["seconds"].(float64), line["rows_per_second"].(float64), line["left_seconds"].(float64)
		if rows <= 0 || rows+left != 12 {
			t.Errorf("a progress line says %v rows stored and %v left, want a positive count that adds up to the 12 seeded: %v", rows, left, line)
		}
		if want := rows / seconds; seconds <= 0 || rate < want*0.999 || rate > want*1.001 {
			t.Errorf("a progress line says %v rows a second after %v rows in %v s, want %v: %v", rate, rows, seconds, want, line)
		}
		if want := left / rate; leftSeconds < want-1 || leftSeconds > want+1 {
			t.Errorf("a progress line says %v s left for %v rows at %v a second, want %v: %v", leftSeconds, left, rate, want, line)
		}
	}
}

// A pass stopped between two batches - the process stopped for DISPATCH_TEXT_TREE_FILL=off, a
// deploy or a pod replaced - takes no batch after the rest it was stopped in, and the next pass
// takes only the texts past the cursor the stopped one left.
func TestAFillStoppedInItsRestResumesWhereItStopped(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	seedBroadcasts(t, database, 6)
	withFillBatch(t, 2)
	version := pmdoc.DisplayTreeVersionNow()
	fake := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	stopped := newRestRecorder(fake)
	stopped.stop = func(rests int) bool { return rests == 1 }

	first, err := fillVersion(ctx, fill, database.TextTreeVersions(), version, stopped.pace(discard))
	if err != nil {
		t.Fatalf("the stopped pass: %v", err)
	}
	if first.finished || first.texts != 4 || first.batches != 2 {
		t.Fatalf("the pass stopped in its second rest took %d texts in %d batches and finished=%v, want 4 in 2, unfinished",
			first.texts, first.batches, first.finished)
	}
	if counts := versionCounts(t, database); counts[version] != 4 {
		t.Fatalf("the table holds %v after the stopped pass, want the 4 trees of its two batches at version %d", counts, version)
	}

	again, err := fillVersion(ctx, fill, database.TextTreeVersions(), version, newRestRecorder(fake).pace(discard))
	if err != nil {
		t.Fatalf("the pass after the stop: %v", err)
	}
	if !again.finished || again.texts != 2 {
		t.Errorf("the pass after the stop took %d texts and finished=%v, want the 2 past the cursor and true: it started again rather than resuming",
			again.texts, again.finished)
	}
}
