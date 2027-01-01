package store_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type runStartsPassed struct {
	fill store.TaskRunStartsFill
	err  error
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the warning.
func TestADeadlineAtAPassesFirstWriteWhileItWaitsForAnotherTransactionsLockPassesItsVersionOver(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	document, other := runStartsDoc(1), runStartsDoc(2)
	history := []runStartsVersion{runStartsTask("review")}
	seedRunStartsHistory(t, db, document, history)
	seedRunStartsHistory(t, db, other, history)
	locker := holdRunStartsForms(t, db, document, 1)
	clock := newRunStartsClock(10*time.Second, func(runStartsPosition) time.Duration { return time.Second })
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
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
	pid := testwait.Receive(t, "the first pass's value write", writer)
	if _, early := storetest.WaitForQueuedBehind(t, locker, pid, done); early {
		t.Fatal("the first pass ended before its value write queued behind the held form row")
	}
	clock.fake.Advance(clock.bound)
	cut := testwait.Receive(t, "the first pass to end at its deadline", done)
	if cut.err == nil || cut.fill != (store.TaskRunStartsFill{}) {
		t.Fatalf("the first pass, whose deadline came while its value write waited, returned %+v, %v; want its deadline with nothing counted", cut.fill, cut.err)
	}
	warned := logs.Lines(runStartsSlowLine)
	if strings.Count(warned, "\n") != 1 || !strings.Contains(warned, "artifact="+document) || !strings.Contains(warned, "version=1") {
		t.Fatalf("warnings of a version passed over = %q, want one naming version 1 of %s", warned, document)
	}
	if err := locker.Rollback(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	fill, statements, err := clock.pass(t, filler, traced, trace, nil)
	if got := runStartsTextReads(statements); err != nil || fill.Ended || fill.Filled != 1 || !slices.Equal(got, []runStartsPosition{{other, 1}}) {
		t.Fatalf("the pass after the form row was released returned %+v, %v and read %v; want the other document filled, the version passed over left unread, and no end", fill, err, got)
	}
	if got := runStartsShown(runStartsOutcomes(t, db, document)); !slices.Equal(got, []string{"none"}) || !runStartsOwed(t, db) {
		t.Errorf("the document passed over holds %v, with TaskRunStartsOwed %t; want no value and no record for it, and owed", got, runStartsOwed(t, db))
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
func TestADeadlineWhileAPassesFirstReadComputesItsVersionPassesOverThatVersion(t *testing.T) {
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
	fill, statements, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData, backend uint32) {
		if runStartsTextRead.sent(data) {
			reading = backend
		}
	})
	trace.watchEnds(nil)
	if got := runStartsTextReads(statements); err == nil || fill != (store.TaskRunStartsFill{}) || !slices.Equal(got, []runStartsPosition{{slow, 1}}) {
		t.Fatalf("the first pass, whose deadline came once the text of its first version was read, returned %+v, %v and read %v; want its deadline with nothing counted and only version 1 of %s read",
			fill, err, got, slow)
	}
	warned := logs.Lines(runStartsSlowLine)
	if strings.Count(warned, "\n") != 1 || !strings.Contains(warned, "artifact="+slow) || !strings.Contains(warned, "version=1") {
		t.Fatalf("warnings of a version passed over = %q, want one naming version 1 of %s", warned, slow)
	}
	fill, statements, err = clock.pass(t, filler, traced, trace, nil)
	if got := runStartsTextReads(statements); err != nil || fill.Filled != 1 || fill.Ended || !slices.Equal(got, []runStartsPosition{{other, 1}}) {
		t.Fatalf("the pass after it returned %+v, %v and read %v; want the other document filled, the version passed over left unread, and no end", fill, err, got)
	}
}

func TestABatchThatComputesPastTheIdleLimitOfATransactionStoresItsVersion(t *testing.T) {
	t.Parallel()
	const idle = 400 * time.Millisecond
	for _, row := range []struct {
		name         string
		bound, limit time.Duration
	}{{"in a pass with a deadline", time.Minute, time.Minute}, {"in a pass with no deadline", 0, 5 * time.Minute}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := store.OpenLatestMigratedTestStore(t)
			slow, later := runStartsDoc(1), runStartsDoc(2)
			history := []runStartsVersion{runStartsTask("review")}
			seedRunStartsHistory(t, db, slow, history)
			seedRunStartsHistory(t, db, later, history)
			trace := &runStartsTrace{}
			impatient := storetest.Traced(t, db.Pool, trace, map[string]string{"idle_in_transaction_session_timeout": strconv.FormatInt(idle.Milliseconds(), 10)})
			computing, computed := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(computed) })
			t.Cleanup(release)
			compute := sync.OnceFunc(func() {
				close(computing)
				<-computed
			})
			var reading uint32
			trace.watch(func(data pgx.TraceQueryStartData, backend uint32) {
				if runStartsTextRead.sent(data) {
					reading = backend
				}
			})
			trace.watchEnds(func(data pgx.TraceQueryEndData, backend uint32) {
				if reading != 0 && backend == reading && data.CommandTag.String() == "RELEASE" {
					compute()
				}
			})
			started := time.Now()
			var deadline time.Time
			if row.bound != 0 {
				deadline = started.Add(row.bound)
			}
			ctx := testwait.Context(t)
			var fill store.TaskRunStartsFill
			ended := make(chan error, 1)
			go func() {
				var err error
				fill, err = (&store.TaskRunStartsFiller{}).Fill(ctx, impatient, func() time.Time { return started }, deadline)
				ended <- err
			}()
			testwait.Receive(t, "the pass to read its first text", computing)
			testwait.Quiet(t, "the pass's end", ended, 3*idle, "the wait is the compute that the batch's transaction sits idle for")
			release()
			if err := testwait.Receive(t, "the pass to end once its first version is computed", ended); err != nil || fill.Filled != 2 || !fill.Ended {
				t.Fatalf("the pass whose first version took %s to compute returned %+v, %v; want that version and the later document filled, and the end", 3*idle, fill, err)
			}
			var limits []string
			for _, statement := range trace.since(0) {
				if strings.HasPrefix(statement.SQL, "set local idle_in_transaction_session_timeout") {
					limits = append(limits, statement.SQL)
				}
			}
			if want := []string{store.AllowIdleSetting(row.limit)}; !slices.Equal(slices.Compact(slices.Clone(limits)), want) {
				t.Errorf("the pass let its batches sit idle by %q, want each by %q", limits, want)
			}
			for _, document := range []string{slow, later} {
				requireRunStarts(t, db, document, history, nil, "after the pass")
			}
		})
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
			clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration { return time.Second })
			stored := false
			fill, _, err := clock.pass(t, &store.TaskRunStartsFiller{}, traced, trace, func(data pgx.TraceQueryStartData, _ uint32) {
				if stored || !runStartsValueWriteOf(data, runStartsPosition{document, 3}) {
					return
				}
				stored = true
				storeRunStartsValue(t, db, document, row.valued, `{"review": 7}`)
			})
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

func TestTheFillsWriteGivesAFormRowTheProjectOfItsVersion(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	seedRunStartsHistory(t, db, document, repeatRunStarts(2, runStartsTask("review")))
	projects := func() string {
		return runStartsRead[string](t, db, `
			select string_agg(coalesce(f.project_key, 'none'), ' ' order by v.number)
			from artifact_versions v join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1`, document)
	}
	if err := pgx.BeginFunc(testwait.Context(t), db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into artifact_version_forms (version_id)
			select id from artifact_versions where artifact_id = $1 and number = 1`, document)
		return err
	}); err != nil {
		t.Fatalf("store a form row as a build before the keys stored it: %v", err)
	}
	if got := projects(); got != "none" {
		t.Fatalf("before the fill the form rows hold the projects %q, want one row with none", got)
	}
	if fill, err := fillRunStarts(t, testwait.Context(t), &store.TaskRunStartsFiller{}, db); err != nil || !fill.Ended || fill.Filled != 2 {
		t.Fatalf("the fill returned %+v, %v; want its end with both versions filled", fill, err)
	}
	if got := projects(); got != "RUN RUN" {
		t.Errorf("after the fill the form rows hold the projects %q, want RUN in the row it updated and in the row it inserted", got)
	}
}

func TestTheFillAndTheReleaseFillOfTheBuildBeforeItThatWriteOneDocumentBothCommit(t *testing.T) {
	t.Parallel()
	db := store.OpenLatestMigratedTestStore(t)
	document := runStartsDoc(1)
	seedRunStartsHistory(t, db, document, []runStartsVersion{{kind: runStartsUnparsed}, runStartsTask("review")})
	ids := []string{runStartsVersionID(t, db, document, 1), runStartsVersionID(t, db, document, 2)}
	ctx := testwait.Context(t)
	older := acquireRunStartsOlderBuild(t, db)
	traced, trace := tracedRunStarts(t, db)
	var olderDone chan error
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
		olderDone = older.releaseFill(ctx, ids, `{}`, `{"review": 2}`)
		if err, early := storetest.WaitForQueuedBehindBackend(t, db, backend, older.pid, olderDone); early {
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
	ids := []string{runStartsVersionID(t, db, document, 2), runStartsVersionID(t, db, document, 3)}
	locker := holdRunStartsForms(t, db, document, 3)
	ctx := testwait.Context(t)
	older := acquireRunStartsOlderBuild(t, db)
	type valueWrite struct {
		backend uint32
		written []runStartsPosition
	}
	traced, trace := tracedRunStarts(t, db)
	writes, done := make(chan valueWrite, 1), make(chan runStartsPassed, 1)
	trace.watch(func(data pgx.TraceQueryStartData, backend uint32) {
		if runStartsValueWriteOf(data, runStartsPosition{document, 2}) {
			select {
			case writes <- valueWrite{backend, runStartsPositions(data)}:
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
	olderDone := older.releaseFill(ctx, ids, `{"review": 1}`, `{"review": 1}`)
	if err, early := storetest.WaitForQueuedBehind(t, locker, older.pid, olderDone); early {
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

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read the deadlock and that no version is passed over.
func TestADeadlockThatEndsTheRunOfAPassesFirstReadThenADeadlineInItsRerunPassesNoVersionOver(t *testing.T) {
	db := store.OpenLatestMigratedTestStore(t)
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	document := runStartsDoc(1)
	history := []runStartsVersion{{kind: runStartsUnparsed}, runStartsTask("review")}
	seedRunStartsHistory(t, db, document, history)
	recordRunStartsUnreadable(t, db, document, 1)
	locker := holdRunStartsForms(t, db, document, 2)
	ctx := testwait.Context(t)
	var lockerPID int32
	if err := locker.QueryRow(ctx, `select pg_backend_pid()`).Scan(&lockerPID); err != nil {
		t.Fatal(err)
	}
	if _, err := locker.Exec(ctx, `set local deadlock_timeout = '1h'`); err != nil {
		t.Fatalf("let only the fill's deadlock detector fire: %v", err)
	}
	runStartsExec(t, db, fmt.Sprintf(`
		create function test_task_run_starts_fill_gate() returns trigger language plpgsql as $$
		begin
			if pg_trigger_depth() = 1 and new.version_id = tg_argv[0]::uuid then
				perform pg_advisory_xact_lock(hashtext('task run starts fill test gate'));
				perform set_config('deadlock_timeout', '100ms', true);
			end if;
			return new;
		end $$;
		create trigger test_task_run_starts_fill_gate before insert on artifact_version_forms
			for each row execute function test_task_run_starts_fill_gate('%s')`, runStartsVersionID(t, db, document, 2)))
	gate, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.WithoutCancel(ctx)) })
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(hashtext('task run starts fill test gate'))`); err != nil {
		t.Fatalf("hold the fill's test gate: %v", err)
	}
	clock := newRunStartsClock(30*time.Second, func(runStartsPosition) time.Duration { return time.Second })
	traced, trace := tracedRunStarts(t, db)
	filler := &store.TaskRunStartsFiller{}
	deadline := clock.fake.Now().Add(clock.bound)
	writer, done := make(chan uint32, 1), make(chan runStartsPassed, 1)
	var statements []pgx.TraceQueryStartData
	go func() {
		reads := 0
		fill, sent, err := clock.pass(t, filler, traced, trace, func(data pgx.TraceQueryStartData, backend uint32) {
			switch {
			case runStartsValueWrite.sent(data):
				select {
				case writer <- backend:
				default:
				}
			case runStartsTextRead.sent(data):
				if reads++; reads == 2 {
					clock.fake.Advance(deadline.Sub(clock.fake.Now()))
				}
			}
		})
		statements = sent
		done <- runStartsPassed{fill, err}
	}()
	pid := testwait.Receive(t, "the first pass's value write, which holds version 1's form row", writer)
	if _, early := storetest.WaitForQueuedBehind(t, gate, pid, done); early {
		t.Fatal("the first pass ended before its value write, holding version 1's form row, queued behind the test gate before version 2's")
	}
	locked := make(chan error, 1)
	go func() {
		_, err := locker.Exec(ctx, `select from artifact_version_forms f join artifact_versions v on v.id = f.version_id
			where v.artifact_id = $1 and v.number = 1 for update of f`, document)
		locked <- err
	}()
	if _, early := storetest.WaitForQueuedBehindBackend(t, db, pid, uint32(lockerPID), locked); early {
		t.Fatal("the transaction that holds version 2's form row took version 1's before the first pass's value write released it")
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the lock of version 1's form row, once the deadlock ended the first pass's batch", locked); err != nil {
		t.Fatalf("the transaction that holds version 2's form row was ended by the deadlock, not the fill's batch: %v", err)
	}
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	cut := testwait.Receive(t, "the first pass to end at its deadline in the rerun", done)
	reran := strings.Count(logs.Lines("ended by a deadlock"), "\n")
	if got := runStartsTextReads(statements); cut.err == nil || cut.fill != (store.TaskRunStartsFill{}) || reran != 1 ||
		!slices.Equal(got, []runStartsPosition{{document, 2}, {document, 2}}) {
		t.Fatalf("the first pass returned %+v, %v, logged %d deadlock reruns and read %v; want version 2 read, its batch ended by a deadlock and run again, and the deadline in the rerun's read with nothing counted",
			cut.fill, cut.err, reran, got)
	}
	if warned := logs.Lines(runStartsSlowLine); warned != "" {
		t.Fatalf("the first pass passed over the version whose first read's run a deadlock ended and whose rerun the deadline cut: %q", warned)
	}
	fill, sent, err := clock.pass(t, filler, traced, trace, nil)
	if got := runStartsTextReads(sent); err != nil || !fill.Ended || fill.Filled != 1 || !slices.Equal(got, []runStartsPosition{{document, 2}}) {
		t.Fatalf("the next pass returned %+v, %v and read %v; want version 2 read first and filled, and the end", fill, err, got)
	}
	requireRunStarts(t, db, document, history, nil, "after a deadlock and a deadline in the rerun of a pass's first read")
}
