package store_test

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type runStartsPassed struct {
	fill store.TaskRunStartsFill
	err  error
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read that no slow read is logged.
func TestADeadlineAtAPassesFirstWriteCutsItsBatchAndPassesOverNoDocument(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	document := runStartsDoc(1)
	history := []runStartsVersion{runStartsTask("review")}
	seedRunStartsHistory(t, db, document, history)
	runStartsExec(t, db, `insert into artifact_version_forms (version_id) select id from artifact_versions where artifact_id = $1`, document)
	ctx := testwait.Context(t)
	locker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := locker.Exec(ctx, `select from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		where v.artifact_id = $1 for update of f`, document); err != nil {
		t.Fatalf("hold version 1's form row: %v", err)
	}
	clock := newRunStartsClock(10*time.Second, func(runStartsPosition) time.Duration { return time.Second })
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	for _, about := range []string{"the first pass", "the next pass, which starts just before version 1"} {
		writer, done := make(chan uint32, 1), make(chan runStartsPassed, 1)
		go func() {
			fill, _, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData, backend uint32) {
				if runStartsValueWrite.sent(data) {
					select {
					case writer <- backend:
					default:
					}
				}
			})
			done <- runStartsPassed{fill, err}
		}()
		pid := testwait.Receive(t, about+"'s value write", writer)
		if _, early := storetest.WaitForQueuedBehind(t, locker, pid, done); early {
			t.Fatalf("%s ended before its value write queued behind the held form row", about)
		}
		clock.fake.Advance(clock.bound)
		cut := testwait.Receive(t, about+" to end at its deadline", done)
		if cut.err == nil || cut.fill != (store.TaskRunStartsFill{}) {
			t.Fatalf("%s, whose deadline came while its value write waited, returned %+v, %v; want its deadline with nothing counted", about, cut.fill, cut.err)
		}
	}
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if fill, _, err := clock.pass(t, filler, traced, trace, nil); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the pass after the form row was released returned %+v, %v; want the document filled and the end", fill, err)
	}
	requireRunStarts(t, db, document, history, nil, "after two deadlines at the first write")
	if warned := logs.Lines(runStartsSlowLine); warned != "" {
		t.Errorf("a deadline at the write was logged as a slow read: %q", warned)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read that no slow read is logged.
func TestAFirstBatchThatRunsAgainAfterAnotherWriterStoresItsVersionReadsOneVersionAlone(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	raced, first, second := runStartsDoc(1), runStartsDoc(2), runStartsDoc(3)
	for _, document := range []string{raced, first, second} {
		seedRunStartsHistory(t, db, document, []runStartsVersion{runStartsTask("review")})
	}
	clock := newRunStartsClock(30*time.Second, func(position runStartsPosition) time.Duration {
		if position.artifactID == raced {
			return time.Second
		}
		return 16 * time.Second
	})
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	stored := false
	fill, _, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData, _ uint32) {
		if stored || !runStartsValueWriteOf(data, runStartsPosition{raced, 1}) {
			return
		}
		stored = true
		storeRunStartsValue(t, db, raced, 1, `{"review": 7}`)
	})
	if !stored {
		t.Fatal("the first pass sent no value write for the first document")
	}
	if err == nil || fill != (store.TaskRunStartsFill{Batches: 1, Filled: 1}) {
		t.Fatalf("the first pass, whose first batch ran again after another writer stored its version, returned %+v, %v; want the next 16 s version read alone and filled, and its deadline in the read of the last", fill, err)
	}
	if warned := logs.Lines(runStartsSlowLine); warned != "" {
		t.Errorf("the first pass passed over a document whose version fits a pass: %q", warned)
	}
	if fill, _, err := clock.pass(t, filler, traced, trace, nil); err != nil || !fill.Ended || fill.Filled != 1 {
		t.Fatalf("the next pass returned %+v, %v; want the last 16 s version filled and the end", fill, err)
	}
	for document, want := range map[string]string{raced: `{"review":7}`, first: `{"review":1}`, second: `{"review":1}`} {
		if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{want}) {
			t.Errorf("document %s holds %v, want %s", document, got, want)
		}
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the warning.
func TestADeadlineWhileAPassesFirstReadComputesItsVersionPassesOverItsDocument(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	slow, other := runStartsDoc(1), runStartsDoc(2)
	seedRunStartsHistory(t, db, slow, []runStartsVersion{runStartsTask("review")})
	seedRunStartsHistory(t, db, other, []runStartsVersion{runStartsTask("review")})
	clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration { return time.Second })
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	var reading uint32
	trace.watchEnds(func(data pgx.TraceQueryEndData, backend uint32) {
		if reading != 0 && backend == reading && data.CommandTag.String() == "RELEASE" {
			reading = 0
			clock.fake.Advance(clock.bound)
		}
	})
	cutOnceRead := func(data pgx.TraceQueryStartData, backend uint32) {
		if runStartsTextRead.sent(data) {
			reading = backend
		}
	}
	for pass, about := range []string{"the first pass, which starts at the first document,", "the next pass, which starts just before the version"} {
		fill, statements, err := clock.pass(t, filler, traced, trace, cutOnceRead)
		if got := runStartsTextReads(statements); err == nil || fill != (store.TaskRunStartsFill{}) || !slices.Equal(got, []runStartsPosition{{slow, 1}}) {
			t.Fatalf("%s whose deadline came once the text of its first version was read, returned %+v, %v and read %v; want its deadline with nothing counted and only version 1 of %s read",
				about, fill, err, got, slow)
		}
		if warned := strings.Count(logs.Lines(runStartsSlowLine), "\n"); warned != pass {
			t.Fatalf("after %s the document of the version it ran out of time in was passed over %d times, want %d", about, warned, pass)
		}
	}
	trace.watchEnds(nil)
	warned := logs.Lines(runStartsSlowLine)
	if !strings.Contains(warned, "artifact="+slow) || !strings.Contains(warned, "version=1") {
		t.Fatalf("warnings of a read alone that outlasted the pass = %q, want one naming version 1 of %s", warned, slow)
	}
	fill, statements, err := clock.pass(t, filler, traced, trace, nil)
	if got := runStartsTextReads(statements); err != nil || fill.Filled != 1 || fill.Ended || !slices.Equal(got, []runStartsPosition{{other, 1}}) {
		t.Fatalf("the pass after it returned %+v, %v and read %v; want the other document filled, the document passed over left unread, and no end", fill, err, got)
	}
}

func TestAValueAnotherWriterStoresBeforeTheFillCommitsStaysAndTheVersionAfterItContinuesFromIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		history  []runStartsVersion
		recorded bool
		valued   int
		want     []string
		filled   int64
	}{
		{"a version of the batch, after a value an earlier build stored",
			[]runStartsVersion{runStartsTask("review"), runStartsTask("review").holding(`{"review": 9}`), runStartsTask("review"), runStartsTask("review")}, false, 3,
			[]string{`{"review":1}`, `{"review":9}`, `{"review":7}`, `{"review":7}`}, 2},
		{"a version the batch reads as unreadable",
			[]runStartsVersion{runStartsTask("review"), {kind: runStartsUnparsed}, runStartsTask("review")}, false, 2,
			[]string{`{"review":1}`, `{"review":7}`, `{"review":7}`}, 2},
		{"a version an earlier pass recorded unreadable",
			[]runStartsVersion{runStartsTask("review").holding(`{"review": 1}`), {kind: runStartsUnparsed}, runStartsTask("review")}, true, 2,
			[]string{`{"review":1}`, `{"review":7}`, `{"review":7}`}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			document := runStartsDoc(1)
			seedRunStartsHistory(t, db, document, row.history)
			if row.recorded {
				recordRunStartsUnreadable(t, db, document, 2)
			}
			traced, trace := tracedRunStarts(t, db)
			stored := false
			trace.watch(func(data pgx.TraceQueryStartData, _ uint32) {
				if stored || !runStartsValueWriteOf(data, runStartsPosition{document, 3}) {
					return
				}
				stored = true
				storeRunStartsValue(t, db, document, row.valued, `{"review": 7}`)
			})
			fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, traced)
			trace.watch(nil)
			if !stored {
				t.Fatal("the fill sent no value write for version 3")
			}
			if err != nil || !fill.Ended || fill.Filled != row.filled || fill.Unreadable != 0 {
				t.Fatalf("the fill returned %+v, %v; want its end with %d versions filled and none recorded", fill, err, row.filled)
			}
			got := runStartsOutcomes(t, db, document)
			for i, want := range row.want {
				if got[i].starts == nil || !maps.Equal(got[i].starts, decodeRunStarts(want)) {
					t.Errorf("version %d holds %v, want %s: another writer's 7 and an earlier build's value stay, and the version after the 7 continues from it (all: %v)",
						i+1, got[i].starts, want, got)
				}
			}
		})
	}
}

const runStartsOlderReleaseFillWrite = `
		insert into public.artifact_version_forms (version_id, task_run_starts)
		select id, starts from unnest($1::uuid[], $2::jsonb[]) as v(id, starts)
		on conflict (version_id) do update set task_run_starts = excluded.task_run_starts
		where artifact_version_forms.task_run_starts is null`

func TestTheFillAndTheReleaseFillOfTheBuildBeforeItThatWriteOneDocumentBothCommit(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	seedRunStartsHistory(t, db, document, []runStartsVersion{{kind: runStartsUnparsed}, runStartsTask("review")})
	ids := []string{runStartsVersionID(t, db, document, 1), runStartsVersionID(t, db, document, 2)}
	ctx := testwait.Context(t)
	older, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer older.Release()
	olderPID := older.Conn().PgConn().PID()
	traced, trace := tracedRunStarts(t, db)
	olderDone := make(chan error, 1)
	wrote, raced := false, false
	trace.watch(func(data pgx.TraceQueryStartData, backend uint32) {
		if !wrote {
			wrote = runStartsValueWriteOf(data, runStartsPosition{document, 2})
			return
		}
		if raced {
			return
		}
		raced = true
		go func() {
			olderDone <- pgx.BeginFunc(ctx, older, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, runStartsOlderReleaseFillWrite, ids, [][]byte{[]byte(`{}`), []byte(`{"review": 2}`)})
				return err
			})
		}()
		if err, early := storetest.WaitForQueuedBehindBackend(t, db, backend, olderPID, olderDone); early {
			t.Errorf("the older build's release fill ended (%v) before it queued behind the fill's batch", err)
			olderDone <- err
		}
	})
	fill, err := fillRunStarts(t, ctx, &store.TaskRunStartsFiller{}, traced)
	trace.watch(nil)
	if !raced {
		t.Fatal("the fill sent no statement after its value write for version 2")
	}
	if err := testwait.Receive(t, "the older build's release fill to end", olderDone); err != nil {
		t.Errorf("the older build's release fill, which writes versions 1 and 2 in that order, failed: %v", err)
	}
	if err != nil || !fill.Ended || fill.Filled != 1 || fill.Unreadable != 1 {
		t.Fatalf("the fill returned %+v, %v; want its end with version 1 recorded and version 2 filled", fill, err)
	}
	values := runStartsRead[string](t, db, `select string_agg(coalesce(f.task_run_starts::text, 'none'), ' ' order by v.number)
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1`, document)
	if want := `{} {"review": 2}`; values != want {
		t.Errorf("versions 1 and 2 hold %s, want %s", values, want)
	}
}

func TestTheFillAndTheReleaseFillOfTheBuildBeforeItBothCommitWhenAThirdTransactionHoldsTheLastRowTheyWrite(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	history := repeatRunStarts(3, runStartsTask("review"))
	seedRunStartsHistory(t, db, document, history)
	runStartsExec(t, db, `insert into artifact_version_forms (version_id) select id from artifact_versions where artifact_id = $1`, document)
	ids := []string{runStartsVersionID(t, db, document, 2), runStartsVersionID(t, db, document, 3)}
	ctx := testwait.Context(t)
	locker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := locker.Exec(ctx, `select from artifact_version_forms where version_id = $1 for update`, ids[1]); err != nil {
		t.Fatalf("hold version 3's form row: %v", err)
	}
	older, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer older.Release()
	olderPID := older.Conn().PgConn().PID()
	type valueWrite struct {
		backend uint32
		written []runStartsPosition
	}
	traced, trace := tracedRunStarts(t, db)
	writes, done := make(chan valueWrite, 1), make(chan runStartsPassed, 1)
	trace.watch(func(data pgx.TraceQueryStartData, backend uint32) {
		if runStartsValueWriteOf(data, runStartsPosition{document, 2}) {
			select {
			case writes <- valueWrite{backend, runStartsWritten(data)}:
			default:
			}
		}
	})
	go func() {
		fill, err := fillRunStarts(t, ctx, &store.TaskRunStartsFiller{}, traced)
		done <- runStartsPassed{fill, err}
	}()
	write := testwait.Receive(t, "the fill's value write of version 2", writes)
	if want := []runStartsPosition{{document, 2}, {document, 3}}; !slices.Equal(write.written, want) {
		t.Fatalf("the fill's value write of version 2 writes %v, want %v", write.written, want)
	}
	if _, early := storetest.WaitForQueuedBehind(t, locker, write.backend, done); early {
		t.Fatal("the fill ended before its value write of versions 2 and 3 queued behind the held form row of version 3")
	}
	olderDone := make(chan error, 1)
	go func() {
		olderDone <- pgx.BeginFunc(ctx, older, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, runStartsOlderReleaseFillWrite, ids, [][]byte{[]byte(`{"review": 1}`), []byte(`{"review": 1}`)})
			return err
		})
	}()
	if err, early := storetest.WaitForQueuedBehind(t, locker, olderPID, olderDone); early {
		t.Fatalf("the older build's release fill of versions 2 and 3 ended (%v) before it queued behind the held form row", err)
	}
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the older build's release fill to end", olderDone); err != nil {
		t.Errorf("the older build's release fill, which writes versions 2 and 3 in that order, failed: %v", err)
	}
	passed := testwait.Receive(t, "the fill to end", done)
	trace.watch(nil)
	if passed.err != nil || !passed.fill.Ended || passed.fill.Filled != 3 {
		t.Fatalf("the fill returned %+v, %v; want its end with the three versions filled by its own writes: versions 2 and 3 in one write that no deadlock ended",
			passed.fill, passed.err)
	}
	requireRunStarts(t, db, document, history, nil, "after the fill and the older build's release fill")
}
