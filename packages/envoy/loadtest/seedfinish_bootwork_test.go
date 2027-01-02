package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

type oneWorkDB struct {
	needs   []string
	reads   []int64
	readErr error
	armed   bool
	ran     []string
}

func newOneWorkDB(work bootwork.Work) *oneWorkDB {
	var needs []string
	for _, need := range work.Needs {
		table, column, isColumn := strings.Cut(need, ".")
		needs = append(needs, "'public."+table+"'")
		if isColumn {
			needs = append(needs, "attname = '"+column+"'")
		}
	}
	return &oneWorkDB{needs: needs}
}

func (db *oneWorkDB) present(sql string) bool {
	for _, need := range db.needs {
		if !strings.Contains(sql, need) {
			return false
		}
	}
	return true
}

func (db *oneWorkDB) read() (int64, error) {
	db.armed = false
	if db.readErr != nil {
		return 0, db.readErr
	}
	n := db.reads[0]
	if len(db.reads) > 1 {
		db.reads = db.reads[1:]
	}
	return n, nil
}

func (db *oneWorkDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	db.ran = append(db.ran, sql)
	if strings.HasPrefix(sql, "select to_regclass(") {
		db.armed = db.present(sql)
		return fakeRow{db.armed}
	}
	if !db.armed {
		return fakeRow{int64(0)}
	}
	n, err := db.read()
	if err != nil {
		return errRow{err}
	}
	return fakeRow{n}
}

func (db *oneWorkDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	db.ran = append(db.ran, sql)
	if !db.armed {
		return nil, errors.New("oneWorkDB: a Query no planted Work sent")
	}
	_, err := db.read()
	return nil, err
}

func (db *oneWorkDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	db.ran = append(db.ran, sql)
	return pgconn.CommandTag{}, nil
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// declaredIndexDB answers as a database that holds the tables of the meaning vectors and of the declared indexes alone,
// whose meaning vector work is done and one of whose declared indexes is missing.
type declaredIndexDB struct{ fakeSeedDB }

func (db *declaredIndexDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	return scannedRow(func(dest any) error {
		switch d := dest.(type) {
		case *bool:
			*d = strings.HasPrefix(sql, "select to_regclass(") &&
				(strings.Contains(sql, "public.meaning_vectors") || strings.Contains(sql, "public.index_build_declarations"))
		case *int64:
			*d = 0
		case *string:
			*d = "ready"
			if sql == owedIndexesWork.sql {
				*d = "pending:public.events_owed on events is missing"
			}
		}
		return nil
	})
}

func TestEverySeedFinishThatWaitsForGraphsWaitsForTheDeclaredIndexes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		only          string
		imageMigrated bool
	}{{"", false}, {"meaning_vectors", false}, {"", true}, {"meaning_vectors", true}, {"server_work", true}} {
		f, _ := fakeFinisher(10*time.Second, &logtest.Buffer{})
		f.only, f.imageMigrated = c.only, c.imageMigrated
		err := f.finish(t.Context(), &declaredIndexDB{})
		if err == nil || !strings.Contains(err.Error(), "public.events_owed on events is missing after 10 s") {
			t.Errorf("-only %q, -image-migrated %t: seed-finish answered %v, want the missing index named at its bound", c.only, c.imageMigrated, err)
		}
	}
}

// TestSeedFinishReadsEveryBootWork: on a database that holds one Work's tables, seed-finish reads
// that Work, and a read of it that fails stops seed-finish naming the Work. It runs once for each
// Work of bootwork.Works, the predicate whose inventory test holds it to the server's boot work.
func TestSeedFinishReadsEveryBootWork(t *testing.T) {
	t.Parallel()
	for _, work := range bootwork.Works {
		db := newOneWorkDB(work)
		db.readErr = errors.New("planted read failure")
		f, _ := fakeFinisher(10*time.Second, &logtest.Buffer{})
		err := f.finish(context.Background(), db)
		if err == nil || !strings.Contains(err.Error(), work.Name) || !strings.Contains(err.Error(), "planted read failure") {
			t.Errorf("%s: seed-finish answered %v, want the failed read of %s", work.Name, err, work.Name)
		}
	}
}

// TestSeedFinishWaitsForTheDisplayTreeFillThenPasses: seed-finish polls the display tree fill's
// pass (text_tree_rebuild) every 2 s until it is done, then goes on.
func TestSeedFinishWaitsForTheDisplayTreeFillThenPasses(t *testing.T) {
	t.Parallel()
	work, _ := bootWorkNamed("text_tree_rebuild")
	db := newOneWorkDB(work)
	db.reads = []int64{1, 1, 0}
	var logged logtest.Buffer
	f, clock := fakeFinisher(15*time.Minute, &logged)
	start := *clock
	if err := f.finish(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if waited := clock.Sub(start); waited != 2*seedFinishPoll {
		t.Errorf("waited %s, want two polls of 2 s", waited)
	}
	if !strings.Contains(logged.String(), "waiting for Dispatch's text_tree_rebuild") {
		t.Errorf("the log lacks the display tree fill's wait:\n%s", logged.String())
	}
}

// TestSeedFinishRefusesABootWorkStillOwedAfterTheBound: once it has waited -timeout and a Work is
// still owed, seed-finish fails naming the Work and how much of it, and nothing after it runs.
func TestSeedFinishRefusesABootWorkStillOwedAfterTheBound(t *testing.T) {
	t.Parallel()
	work, _ := bootWorkNamed("search_items_queue")
	db := newOneWorkDB(work)
	db.reads = []int64{3}
	f, clock := fakeFinisher(10*time.Second, &logtest.Buffer{})
	start := *clock
	err := f.finish(context.Background(), db)
	want := "Dispatch still owes search_items_queue (3), " + work.What + " after 10 s"
	if err == nil || err.Error() != want {
		t.Fatalf("error %v, want %q", err, want)
	}
	if waited := clock.Sub(start); waited != 10*time.Second {
		t.Errorf("refused after %s, want the 10 s bound", waited)
	}
	if count(db.ran, sqlVacuumAnalyze)+count(db.ran, commitTriggerSQL) != 0 {
		t.Errorf("a step after the wait ran: %q", db.ran)
	}
}

// TestSeedFinishHurriesTheKeyFillAndPutsItsPaceBack: while seed-finish waits for a key fill that runs,
// key_fill_control holds the highest duty and a high write-ahead log rate, and once that wait has
// ended, well or not, the columns' defaults stand again, which a measured run needs. A paused fill
// keeps the pace that its operator gave it, and the pace that a killed seed-finish left is taken back.
func TestSeedFinishHurriesTheKeyFillAndPutsItsPaceBack(t *testing.T) {
	t.Parallel()
	const defaults, hurried, own = "0.25 2097152", "1 1073741824", "0.5 1000"
	for _, c := range []struct {
		name, control, during, after string
		done, ends                   bool
	}{
		{name: "a fill that ends", control: `paused = false`, during: hurried, after: defaults, ends: true},
		{name: "a fill that never ends", control: `paused = false`, during: hurried, after: defaults},
		{name: "a fill paused at an operator's pace", control: `paused = true, duty = 0.5, wal_bytes_per_second = 1000`, after: own, ends: true},
		{name: "an ended fill that a killed seed-finish hurried", control: `paused = false, duty = 1, wal_bytes_per_second = 1073741824`, after: defaults, done: true, ends: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			pace := func() (held string) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `select duty || ' ' || wal_bytes_per_second from key_fill_control`).Scan(&held); err != nil {
					t.Fatal(err)
				}
				return held
			}
			exec(`update key_fill_control set ` + c.control)
			exec(`delete from key_fills`)
			exec(`insert into key_fills (table_name, done_at) values ('issues', case when $1 then now() end)`, c.done)
			f, clock := fakeFinisher(10*time.Second, &logtest.Buffer{})
			var during string
			f.sleep = func(_ context.Context, d time.Duration) bool {
				*clock, during = clock.Add(d), pace()
				if c.ends {
					exec(`update key_fills set done_at = now()`)
				}
				return true
			}
			work, ok := bootWorkNamed(seedFinishKeyFill)
			if !ok {
				t.Fatalf("no Work of the boot work has the name %s", seedFinishKeyFill)
			}
			if err := f.waitWork(ctx, database.Pool, work); (err == nil) != c.ends {
				t.Errorf("the wait ended with %v, want an error: %t", err, !c.ends)
			}
			if during != c.during {
				t.Errorf("the fill ran at the pace %q during the wait, want %q", during, c.during)
			}
			if after := pace(); after != c.after {
				t.Errorf("the pace after the wait is %q, want %q", after, c.after)
			}
		})
	}
}

// TestSeedFinishReadsItsBootWorkAtOnceAfterEachTurn: a Work that read settled in its turn and is
// owed again by the time every Work has had its turn is waited for again, and refused at the bound
// by name.
func TestSeedFinishReadsItsBootWorkAtOnceAfterEachTurn(t *testing.T) {
	t.Parallel()
	work, _ := bootWorkNamed("text_tree_rebuild")
	db := newOneWorkDB(work)
	db.reads = []int64{0, 1}
	f, _ := fakeFinisher(10*time.Second, &logtest.Buffer{})
	err := f.finish(context.Background(), db)
	if err == nil || !strings.Contains(err.Error(), "again") || !strings.Contains(err.Error(), "text_tree_rebuild (1)") {
		t.Fatalf("error %v, want the Work owed again named", err)
	}
	db = newOneWorkDB(work)
	db.reads = []int64{0, 1, 0}
	f, _ = fakeFinisher(10*time.Second, &logtest.Buffer{})
	if err := f.finish(context.Background(), db); err != nil {
		t.Fatalf("a Work owed again and then settled refused: %v", err)
	}
}

// On Postgres, seed-finish -only meaning_vectors waits on the meaning vector work alone. A server
// run with NATS disabled builds each project's partition and graph but never publishes its outbox,
// so without -only seed-finish refuses at the outbox wait, and with it seed-finish returns once the
// server's loops have built the partition and its graph: the events stay unpublished and no step
// after the boot work runs.
func TestSeedFinishOnlyMeaningVectorsReturnsOnceTheirWorkSettlesWhileEventsStayUnpublished(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('MVON', 'Meaning vectors only', 'alice')`)
	exec(`update meaning_vectors_fill set done = false, paused = false, requires_backup = false`)
	exec(`insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
	unpublished := func() int64 {
		t.Helper()
		var n int64
		if err := database.Pool.QueryRow(ctx, sqlUnpublishedEvents).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	held := unpublished()
	endFirstCount(t, database)

	whole, _ := fakeFinisher(10*time.Second, &logtest.Buffer{})
	if err := whole.finish(ctx, database.Pool); err == nil || !strings.Contains(err.Error(), "unpublished events") {
		t.Fatalf("seed-finish without -only answered %v, want the outbox wait refused at its bound", err)
	}

	var logged logtest.Buffer
	f, clock := fakeFinisher(10*time.Second, &logged)
	f.only = "meaning_vectors"
	start, waits := *clock, 0
	f.sleep = func(ctx context.Context, d time.Duration) bool {
		waits++
		*clock = clock.Add(d)
		if waits == 2 {
			exec(`update meaning_vectors_fill set done = true`)
			if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
				t.Fatal(err)
			}
		}
		return true
	}
	if err := f.finish(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	if waited := clock.Sub(start); waited != 2*seedFinishPoll {
		t.Errorf("returned after %s, want the two polls before the server's loops built the graph", waited)
	}
	if n := unpublished(); n != held {
		t.Errorf("%d events are unpublished after seed-finish, want the %d it found", n, held)
	}
	var trigger bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.loadtest_event_commits') is not null`).Scan(&trigger); err != nil || trigger {
		t.Errorf("the commit-time trigger's table is there (%t, %v), want no step after the wait run", trigger, err)
	}
	if !strings.Contains(logged.String(), "meaning_vectors") {
		t.Errorf("the log does not name the work it waited for:\n%s", logged.String())
	}
}

func TestSeedFinishOnlyVectorsWaitsUntilEachWindowHasItsVector(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into embedding_queue (kind, id, text_snapshot, content_hash) values ('comment_block', 'owed#1', 'one', 'h1'), ('comment_block', 'owed#2', 'two', 'h2')`)
	exec(`insert into embedding_queue (kind, id, text_snapshot, content_hash, dead) values ('comment_block', 'dead#1', 'three', 'h3', true)`)
	endFirstCount(t, database)
	exec(`delete from search_upkeep_marks`)
	var logged logtest.Buffer
	f, clock := fakeFinisher(10*time.Second, &logged)
	f.only = seedFinishVectors
	if err := f.finish(ctx, database.Pool); err == nil || !strings.Contains(err.Error(), "2 search windows still have no vector") {
		t.Fatalf("two windows with no vector gave %v, want the wait refused at its bound, naming both", err)
	}
	waits := 0
	f.sleep = func(_ context.Context, d time.Duration) bool {
		*clock = clock.Add(d)
		if waits++; waits == 2 {
			exec(`delete from embedding_queue where not dead`)
		}
		return true
	}
	if err := f.finish(ctx, database.Pool); err != nil || waits != 2 {
		t.Fatalf("the wait ended with %v after %d polls, want it done at the second, once both windows had a vector: the dead one never gets one", err, waits)
	}
}

// The wait for the block index ends at the count of documents that the server can never index, and
// one more than that count is still a document owed. The whole seed-finish holds both its waits to
// the same count, and so does the wait for the texts owed their reference forms, which settle with
// a document's index; no other work takes it.
func TestSeedFinishLeavesTheDocumentsNoServerIndexes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		only, work string
		reads      []int64
		polls      int
		err        string
	}{
		{only: seedFinishVectors, work: seedFinishDocuments, reads: []int64{6, 5, 4}, polls: 2},
		{only: seedFinishVectors, work: seedFinishDocuments, reads: []int64{5}, polls: 5, err: "Dispatch still owes block_index_documents (5)"},
		{work: seedFinishDocuments, reads: []int64{5, 4}, polls: 1},
		{work: seedFinishDocuments, reads: []int64{4, 5}, polls: 5, err: "again after each part of it settled: [block_index_documents (5)]"},
		{work: "refs_forms_owed", reads: []int64{5, 4}, polls: 1},
		{work: "refs_forms_owed", reads: []int64{5}, polls: 5, err: "Dispatch still owes refs_forms_owed (5)"},
		{work: "refs_decisions_forms_seed_owed", reads: []int64{5, 4}, polls: 1},
		{work: "refs_one_source_seed_owed", reads: []int64{4}},
		{work: "refs_grammar_owed", reads: []int64{4}, polls: 5, err: "Dispatch still owes refs_grammar_owed (4)"},
		{work: "search_items_queue", reads: []int64{4}, polls: 5, err: "Dispatch still owes search_items_queue (4)"},
	} {
		work, _ := bootWorkNamed(c.work)
		db := newOneWorkDB(work)
		db.reads = c.reads
		f, clock := fakeFinisher(10*time.Second, &logtest.Buffer{})
		f.only, f.unindexed = c.only, 4
		start := *clock
		err := f.finish(context.Background(), db)
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("-only %q, %v of %s owed: %v, want %q", c.only, c.reads, c.work, err, c.err)
		}
		if err != nil {
			option := fmt.Sprintf("%d, as -unindexed-documents (cluster.sh --unindexed-documents)", c.reads[len(c.reads)-1])
			if named := strings.Contains(err.Error(), "-unindexed-documents"); named != neverSettles(c.work) || named && !strings.Contains(err.Error(), option) {
				t.Errorf("-only %q, %v of %s owed ends with %q, want the option %q named only where a document without an index stays owed", c.only, c.reads, c.work, err, option)
			}
		}
		if waited := clock.Sub(start); waited != time.Duration(c.polls)*seedFinishPoll {
			t.Errorf("-only %q, %v of %s owed: ended after %s, want %d polls", c.only, c.reads, c.work, waited, c.polls)
		}
	}
}

// A migration of the server ends each statement of its role at 30 s, and loadgen signs in to a copy
// as that role.
func TestLoadgensSessionsTakeNoDefaultStatementTimeout(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	settings := func() (timeout, memory string) {
		t.Helper()
		conn, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		if err := conn.QueryRow(ctx, "select current_setting('statement_timeout'), current_setting('work_mem')").Scan(&timeout, &memory); err != nil {
			t.Fatal(err)
		}
		return timeout, memory
	}
	t.Setenv("PGOPTIONS", "-c work_mem=8MB")
	if timeout, _ := settings(); timeout != "30s" {
		t.Fatalf("the server's role starts at a statement_timeout of %s, want the 30s this test lifts", timeout)
	}
	if err := liftDefaultStatementTimeout(); err != nil {
		t.Fatal(err)
	}
	if timeout, memory := settings(); timeout != "0" || memory != "8MB" {
		t.Errorf("loadgen's sessions start at statement_timeout %s and work_mem %s, want none and the caller's own 8MB kept", timeout, memory)
	}
}

// On Postgres, a meaning vector fill paused for a backup reads as settled, and the server builds no
// graph until an operator resumes it, so `loadgen seed-finish -only meaning_vectors` exits 1 at
// once naming the paused fill, rather than end with nothing built.
func TestSeedFinishOnlyMeaningVectorsRefusesAPausedFill(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done = false, paused = true, requires_backup = true`); err != nil {
		t.Fatal(err)
	}
	pgFile := credentialFileAt(t, "pg-url", database.Pool.Config().ConnString()+"\n")
	var stdout, stderr bytes.Buffer
	started := time.Now()
	code, _ := runLoadgen([]string{"seed-finish", "-pg-file", pgFile, "-only", "meaning_vectors", "-timeout", "1s"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "meaning_vectors_fill") || !strings.Contains(stderr.String(), "paused") {
		t.Fatalf("exit %d, stderr %q, want 1 and the paused fill named", code, stderr.String())
	}
	if took := time.Since(started); took >= seedFinishPoll {
		t.Errorf("refused after %s, want at once rather than after a poll", took)
	}
}

// A build older than the meaning vector migration has no meaning_vectors_fill, which reads as
// owing none of the work, so -only meaning_vectors refuses it at once, naming the table, having
// read nothing but the table check.
func TestSeedFinishOnlyMeaningVectorsRefusesABuildWithoutTheirFill(t *testing.T) {
	f, _ := fakeFinisher(10*time.Second, &logtest.Buffer{})
	f.only = "meaning_vectors"
	db := &fakeSeedDB{counts: map[string][]int64{sqlUnpublishedEvents: {0}}}
	err := f.finish(context.Background(), db)
	if err == nil || !strings.Contains(err.Error(), "meaning_vectors_fill") {
		t.Fatalf("error %v, want the missing meaning_vectors_fill named", err)
	}
	if len(db.ran) != 1 || !strings.HasPrefix(db.ran[0], "select to_regclass(") {
		t.Errorf("seed-finish ran %q, want the table check alone", db.ran)
	}
}

// TestSeedFinishLeavesTheDisplayTreeFillToTheRunWhenTold: with -skip-tree-fill, a display tree fill
// (text_tree_rebuild) still owed past the bound neither holds nor fails seed-finish, which logs that
// it left the fill to the run's wait before its window; without it, the same fill fails at the bound.
func TestSeedFinishLeavesTheDisplayTreeFillToTheRunWhenTold(t *testing.T) {
	t.Parallel()
	work, _ := bootWorkNamed("text_tree_rebuild")
	db := newOneWorkDB(work)
	db.reads = []int64{1}
	var logged logtest.Buffer
	f, clock := fakeFinisher(10*time.Second, &logged)
	f.skipTreeFill = true
	start := *clock
	if err := f.finish(context.Background(), db); err != nil {
		t.Fatalf("seed-finish -skip-tree-fill refused an unfinished display tree fill: %v", err)
	}
	if waited := clock.Sub(start); waited != 0 {
		t.Errorf("seed-finish -skip-tree-fill waited %s, want none", waited)
	}
	if !strings.Contains(logged.String(), "not waiting for Dispatch's text_tree_rebuild") {
		t.Errorf("the log does not say the display tree fill was left to the run:\n%s", logged.String())
	}
	if count(db.ran, sqlVacuumAnalyze) != 1 {
		t.Errorf("seed-finish -skip-tree-fill did not go on to vacuum: %q", db.ran)
	}

	db = newOneWorkDB(work)
	db.reads = []int64{1}
	f, _ = fakeFinisher(10*time.Second, &logtest.Buffer{})
	if err := f.finish(context.Background(), db); err == nil || !strings.Contains(err.Error(), "text_tree_rebuild (1)") {
		t.Errorf("without -skip-tree-fill, an unfinished display tree fill gave %v, want it refused at the bound", err)
	}
}
