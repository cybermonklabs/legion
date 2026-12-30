package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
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
	return owedRow{n}
}

// owedRow answers how much is owed, or, to a fill that asks whether it is settled, that it is once
// nothing is.
type owedRow struct{ n int64 }

func (r owedRow) Scan(dest ...any) error {
	if settled, ok := dest[0].(*bool); ok {
		*settled = r.n == 0
		return nil
	}
	return fakeRow{r.n}.Scan(dest...)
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

// TestSeedFinishMarksTheFillsOfANewDatabaseDone: with -new-database, each fill of the rows stored
// before a trigger is marked done and not waited for, although no server runs it any more; without it,
// the same fill fails at the bound. A Work that is no such fill keeps its wait.
func TestSeedFinishMarksTheFillsOfANewDatabaseDone(t *testing.T) {
	t.Parallel()
	for name, mark := range newDatabaseFills {
		work, known := bootWorkNamed(name)
		if !known {
			t.Errorf("%s is no Work of bootwork.Works", name)
			continue
		}
		db := newOneWorkDB(work)
		db.reads = []int64{0}
		f, clock := fakeFinisher(10*time.Second, &logtest.Buffer{})
		f.newDatabase = true
		start := *clock
		if err := f.finish(context.Background(), db); err != nil {
			t.Errorf("seed-finish -new-database refused %s: %v", name, err)
		}
		if count(db.ran, mark) != 1 || clock.Sub(start) != 0 {
			t.Errorf("seed-finish -new-database marked %s done %d times and waited %s, want once and no wait", name, count(db.ran, mark), clock.Sub(start))
		}

		db = newOneWorkDB(work)
		db.reads = []int64{1}
		f, _ = fakeFinisher(10*time.Second, &logtest.Buffer{})
		if err := f.finish(context.Background(), db); err == nil || !strings.Contains(err.Error(), name+" (1)") || count(db.ran, mark) != 0 {
			t.Errorf("without -new-database, %s gave %v, want it refused at the bound and nothing marked", name, err)
		}
	}

	work, _ := bootWorkNamed("search_items_queue")
	db := newOneWorkDB(work)
	db.reads = []int64{3}
	f, _ := fakeFinisher(10*time.Second, &logtest.Buffer{})
	f.newDatabase = true
	if err := f.finish(context.Background(), db); err == nil || !strings.Contains(err.Error(), "search_items_queue (3)") {
		t.Errorf("seed-finish -new-database gave %v for a queue still owed, want it refused at the bound", err)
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

// A migration of the server ends each statement of its role at 30 s, and loadgen signs in to a copy
// as that role, so each of loadgen's sessions starts with no default statement_timeout, keeping the
// other options its caller gave.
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
