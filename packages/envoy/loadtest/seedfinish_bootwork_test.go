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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// requireBootWorkSettled fails t naming each of the Works named that the database q reads still
// owes: what seed-finish's boot work wait reads before it ends.
func requireBootWorkSettled(t *testing.T, ctx context.Context, q store.Queryer, names ...string) {
	t.Helper()
	for _, name := range names {
		work, ok := bootWorkNamed(name)
		if !ok {
			t.Fatalf("no Work of bootwork.Works is named %s", name)
		}
		if n, err := work.Owed(ctx, q); err != nil || n != 0 {
			t.Errorf("the database owes %s (%d, %v), which seed-finish waits for", name, n, err)
		}
	}
}

func bootWorkNamed(name string) (bootwork.Work, bool) {
	for _, work := range bootwork.Works {
		if work.Name == name {
			return work, true
		}
	}
	return bootwork.Work{}, false
}

// oneWorkDB is a database that holds one Work's tables and none of any other's: its table check
// (bootwork's presence statement, which names each relation the Work needs) reads true, and the
// read right after it answers the next of reads, or readErr. Every other table check reads false,
// the outbox and request_keys counts read 0. ran is every statement in order.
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

// errRow is a row whose Scan answers err.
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
