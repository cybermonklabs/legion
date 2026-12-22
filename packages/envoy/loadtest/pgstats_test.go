package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePGStats is a Postgres these collectors can be run whole against: it answers the catalogue
// reads from its fields, hands out the window's two edge reads in order, one lock-wait answer per
// sample, and records what was called.
type fakePGStats struct {
	mu sync.Mutex

	name, version, extension string
	lockCols                 []string
	// startStatements and endStatements are the window's two edge reads of pg_stat_statements,
	// handed out in that order; startDealloc and endDealloc the dealloc counter at each edge.
	startStatements, endStatements []pgStatementReading
	startDealloc, endDealloc       int64
	// lockSamples are handed out in order; the last one repeats once they run out.
	lockSamples [][]pgLockObservation
	// sizes are handed out in order, one per databaseSize call.
	sizes []int64

	// The failures a test asks for.
	startReadErr, endReadErr, deallocErr, lockErr, sizeErr error

	// What the collector did, and when it read the window's start edge.
	windowReads  int
	deallocReads int
	lockReads    int
	sizeReads    int
	closed       bool
	waitstartOn  bool
	startReadAt  time.Time
}

func (f *fakePGStats) database(context.Context) (string, error)      { return f.name, nil }
func (f *fakePGStats) serverVersion(context.Context) (string, error) { return f.version, nil }

func (f *fakePGStats) extensionVersion(_ context.Context, name string) (string, error) {
	if name != pgStatementsExtension {
		return "", fmt.Errorf("the fake was asked for %s", name)
	}
	return f.extension, nil
}

func (f *fakePGStats) relationColumns(_ context.Context, relation string) ([]string, error) {
	if relation == "pg_locks" {
		return f.lockCols, nil
	}
	return nil, fmt.Errorf("the fake holds no relation %s", relation)
}

// windowStatements hands out the start edge on its first call and the end edge after, so one run
// reads both edges of the window from the fake's two seeded reads.
func (f *fakePGStats) windowStatements(context.Context) ([]pgStatementReading, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.windowReads
	f.windowReads++
	if i == 0 {
		f.startReadAt = time.Now()
		if f.startReadErr != nil {
			return nil, f.startReadErr
		}
		return f.startStatements, nil
	}
	if f.endReadErr != nil {
		return nil, f.endReadErr
	}
	return f.endStatements, nil
}

// statementsDealloc hands out the start counter first and the end counter after, so a test that
// raises the end above the start makes the ranked list partial.
func (f *fakePGStats) statementsDealloc(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.deallocReads
	f.deallocReads++
	if f.deallocErr != nil {
		return 0, f.deallocErr
	}
	if i == 0 {
		return f.startDealloc, nil
	}
	return f.endDealloc, nil
}

func (f *fakePGStats) lockWaits(_ context.Context, waitstart bool) ([]pgLockObservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waitstartOn = waitstart
	i := f.lockReads
	f.lockReads++
	if f.lockErr != nil {
		return nil, f.lockErr
	}
	if len(f.lockSamples) == 0 {
		return nil, nil
	}
	if i >= len(f.lockSamples) {
		i = len(f.lockSamples) - 1
	}
	return f.lockSamples[i], nil
}

func (f *fakePGStats) databaseSize(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.sizeReads
	f.sizeReads++
	if f.sizeErr != nil {
		return 0, f.sizeErr
	}
	if i >= len(f.sizes) {
		i = len(f.sizes) - 1
	}
	return f.sizes[i], nil
}

func (f *fakePGStats) close() { f.closed = true }

// The lock waits' ages below are pointers: pg_locks.waitstart gives one, and a server with no
// such column gives none.

// newFakePGStats is a seeded load-test database: the extension of a current server, two statements
// that grew over the window and two lock waits.
func newFakePGStats() *fakePGStats {
	return &fakePGStats{
		name: "dispatch", version: "16.4", extension: "1.10",
		lockCols: []string{"locktype", "database", "relation", "pid", "mode", "granted", "waitstart"},
		// queryid 1 (events) grew 9000 ms over the window and queryid 2 (documents) 4000 ms, so
		// the ranked list is the two in that order; the increase is the end read minus the start.
		startStatements: []pgStatementReading{
			{QueryID: 1, Calls: 100, TotalExecTime: 1000, Rows: 100, SharedBlksRead: 10, SharedBlksHit: 900, Query: "insert into events ($1)"},
			{QueryID: 2, Calls: 5000, TotalExecTime: 500, Rows: 5000, SharedBlksRead: 0, SharedBlksHit: 5000, Query: "select * from documents where id = $1"},
		},
		endStatements: []pgStatementReading{
			{QueryID: 1, Calls: 1300, TotalExecTime: 10000, Rows: 1300, SharedBlksRead: 60, SharedBlksHit: 9000, Query: "insert into events ($1)"},
			{QueryID: 2, Calls: 45000, TotalExecTime: 4500, Rows: 45000, SharedBlksRead: 0, SharedBlksHit: 45000, Query: "select * from documents where id = $1"},
		},
		lockSamples: [][]pgLockObservation{{
			{LockType: "advisory", Target: "commit_order_lock", Mode: "ExclusiveLock",
				WaiterQuery: "insert into events ($1)", BlockerQuery: "select pg_advisory_xact_lock($1, $2)", WaitMs: new(120.0)},
			{LockType: "transactionid", Target: "row_wait", Mode: "ShareLock",
				WaiterQuery: "update documents set body = $1", BlockerQuery: "update documents set body = $1", WaitMs: new(40.0)},
		}, {
			{LockType: "advisory", Target: "commit_order_lock", Mode: "ExclusiveLock",
				WaiterQuery: "insert into events ($1)", BlockerQuery: "select pg_advisory_xact_lock($1, $2)", WaitMs: new(300.0)},
		}},
		sizes: []int64{4 << 30},
	}
}

// runPGStatementsAgainst runs the whole command against the fake, with a window short enough to
// take a few samples, and reads back what it wrote.
func runPGStatementsAgainst(t *testing.T, db pgStatsDB, extra ...string) (string, pgStatementsOut, []byte, error) {
	t.Helper()
	dir := t.TempDir()
	withFakePGStats(t, db)
	args := append([]string{
		"-step", dir, "-pg-file", credentialFileAt(t, "pg-url", "postgres://u:p@127.0.0.1:5432/dispatch\n"),
		"-window", "60ms", "-interval", "20ms",
	}, extra...)
	err := runPGStatements(args)
	out := filepath.Join(dir, pgStatementsFileName)
	var f pgStatementsOut
	b, readErr := os.ReadFile(out)
	if readErr == nil {
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatalf("%s is not JSON: %v: %s", out, err, b)
		}
	}
	return out, f, b, err
}

// withFakePGStats makes every connection of this test reach db.
func withFakePGStats(t *testing.T, db pgStatsDB) {
	t.Helper()
	was := openPGStats
	openPGStats = func(context.Context, string) (pgStatsDB, error) { return db, nil }
	t.Cleanup(func() { openPGStats = was })
}

// TestPGStatementsReadsItsStartEdgeAtTheWindowsStart: with -meta, the start edge is read once the
// run's meta.json names the window's start and that time has come, so the warm-up's statements are
// out: here the run writes meta.json after the watcher starts, naming a start after that. A step
// that ends before its run names a start is refused, so no file reads as the window's statements.
//
//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsReadsItsStartEdgeAtTheWindowsStart(t *testing.T) {
	db := newFakePGStats()
	meta := filepath.Join(t.TempDir(), "meta.json")
	windowStart := time.Now().Add(300 * time.Millisecond).UTC()
	b, err := json.Marshal(metaFile{WindowStart: windowStart, WindowEnd: windowStart.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		written <- os.WriteFile(meta, b, 0o600)
	}()
	_, f, _, err := runPGStatementsAgainst(t, db, "-meta", meta)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if db.startReadAt.Before(windowStart) || f.StartedAt.Before(windowStart) {
		t.Errorf("the start edge was read at %s and the file starts at %s, before the window's start at %s", db.startReadAt.UTC(), f.StartedAt, windowStart)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	never := func() (time.Time, bool) { return time.Time{}, false }
	if _, err := collectPGStatements(ctx, newFakePGStats(), pgStatementsOptions{top: 10, interval: 10 * time.Millisecond, windowStart: never}); err == nil || !strings.Contains(err.Error(), "window's start") {
		t.Errorf("a step that ended before its run named the window's start answered %v, want a refusal naming the start", err)
	}
}

// TestPGStatementsRefusesAFailedStartRead: the window's start read is the baseline every increase
// is measured from, so a step whose start read failed has no window to rank and writes no file.
//
//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsRefusesAFailedStartRead(t *testing.T) {
	db := newFakePGStats()
	db.startReadErr = errors.New("canceling statement due to statement timeout")
	out, _, _, err := runPGStatementsAgainst(t, db)
	if err == nil || !strings.Contains(err.Error(), "statement timeout") {
		t.Fatalf("a failed start read was not reported: %v", err)
	}
	if _, statErr := os.Stat(out); statErr == nil {
		t.Errorf("a watcher whose start read failed wrote %s; it has no window to rank", out)
	}
}

// TestPGStatementsRefusesAFailedEndRead: the window's end read is the other edge of every
// increase, so a step whose end read failed writes no file either.
//
//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsRefusesAFailedEndRead(t *testing.T) {
	db := newFakePGStats()
	db.endReadErr = errors.New("server closed the connection unexpectedly")
	out, _, _, err := runPGStatementsAgainst(t, db)
	if err == nil || !strings.Contains(err.Error(), "server closed the connection") {
		t.Fatalf("a failed end read was not reported: %v", err)
	}
	if _, statErr := os.Stat(out); statErr == nil {
		t.Errorf("a watcher whose end read failed wrote %s", out)
	}
}

// TestPGStatementsMarksTheListPartialOnADeallocRise: pg_stat_statements evicts its least-used
// statements under load, and a statement it evicted between the two reads lost its start figures;
// a rise in pg_stat_statements_info.dealloc between the reads marks the ranked list partial.
//
//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsMarksTheListPartialOnADeallocRise(t *testing.T) {
	db := newFakePGStats()
	db.startDealloc, db.endDealloc = 3, 9
	_, f, _, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if !f.StatementsPartial {
		t.Errorf("the list is not marked partial though dealloc rose from %d to %d", db.startDealloc, db.endDealloc)
	}
	if len(f.Statements) != 2 {
		t.Errorf("a dealloc rise cost the step its statements: %d", len(f.Statements))
	}
}

// TestTopStatementsRankByTheirIncreaseInTheWindow: the statements diagnostic is a window read, two
// reads of every row subtracted by queryid and ranked by the increase of total execution time, not
// the reset-and-cumulative read. Against two synthetic reads where one statement has a small
// cumulative total at the window's start but ran the most during it, that statement ranks first by
// its increase though it is outside the cumulative top; a dealloc rise marks the list partial. The
// expected increase is computed from the fixtures' own fields by hand.
func TestTopStatementsRankByTheirIncreaseInTheWindow(t *testing.T) {
	t.Parallel()
	start := readStatementCSV(t, "testdata/pg-statements/start-synthetic.csv")
	end := readStatementCSV(t, "testdata/pg-statements/end-synthetic.csv")

	ranked, partial := topStatementsByIncrease(start, end, false, 20)
	if partial {
		t.Error("no dealloc rise: the list is not partial")
	}
	if len(ranked) == 0 {
		t.Fatal("the read ranked no statement")
	}
	// queryid 1003 ran most in the window: its cumulative total is 50 at the start and 90000 at
	// the end, an increase of 89950, the greatest of any statement, though its cumulative total is
	// far below the two statements at 900000 and 400000.
	if ranked[0].QueryID != 1003 {
		t.Fatalf("the statement ranked first is queryid %d, want 1003 (the one that ran most in the window)", ranked[0].QueryID)
	}
	if ranked[0].TotalExecTimeIncrease != 89950 {
		t.Errorf("its increase is %g, want 90000 - 50 = 89950", ranked[0].TotalExecTimeIncrease)
	}
	// The two cumulative-top statements increased little (10 and 200), so they rank below it.
	for _, r := range ranked {
		if r.QueryID == 1001 && r.TotalExecTimeIncrease >= ranked[0].TotalExecTimeIncrease {
			t.Error("the cumulative-top statement ranks no higher than the one that ran most in the window")
		}
	}
	// A statement that only ran in the window (queryid 1005) is counted from zero.
	if !slices.ContainsFunc(ranked, func(r rankedStatement) bool { return r.QueryID == 1005 && r.TotalExecTimeIncrease == 300 }) {
		t.Error("a statement new in the window is counted from zero")
	}
	// A dealloc rise between the two reads marks the list partial.
	if _, partial := topStatementsByIncrease(start, end, true, 20); !partial {
		t.Error("a dealloc rise must mark the list partial")
	}
}

// TestTopStatementsSumRowsThatShareAQueryID: pg_stat_statements holds one row per
// (userid, dbid, queryid, toplevel), so a statement run by two roles or at both levels appears as
// several rows of one queryid. topStatementsByIncrease sums those rows at each edge of the window,
// so the statement is one ranked row with the whole increase, not one false increase per duplicate.
// Seen failing first: the diff kept the last row of a queryid and subtracted every end row from it,
// listing the statement several times with wrong increases.
func TestTopStatementsSumRowsThatShareAQueryID(t *testing.T) {
	t.Parallel()
	start := []pgStatementReading{
		{QueryID: 1, Calls: 5, TotalExecTime: 10, Rows: 1, SharedBlksRead: 2, SharedBlksHit: 3, Query: "q"},
		{QueryID: 1, Calls: 3, TotalExecTime: 20, Rows: 4, SharedBlksRead: 5, SharedBlksHit: 6, Query: "q"},
	}
	end := []pgStatementReading{
		{QueryID: 1, Calls: 12, TotalExecTime: 50, Rows: 10, SharedBlksRead: 12, SharedBlksHit: 13, Query: "q"},
		{QueryID: 1, Calls: 4, TotalExecTime: 30, Rows: 6, SharedBlksRead: 7, SharedBlksHit: 8, Query: "q"},
	}
	ranked, _ := topStatementsByIncrease(start, end, false, 0)
	if len(ranked) != 1 {
		t.Fatalf("got %d ranked rows, want 1 (rows sharing a queryid summed into one)", len(ranked))
	}
	// summed end total 80 - summed start total 30 = 50; summed calls 16 - 8 = 8.
	if ranked[0].TotalExecTimeIncrease != 50 || ranked[0].CallsIncrease != 8 {
		t.Errorf("increase total=%g calls=%d, want 50 and 8", ranked[0].TotalExecTimeIncrease, ranked[0].CallsIncrease)
	}
}

// readStatementCSV reads a window read's rows from a --csv fixture.
func readStatementCSV(t *testing.T, path string) []pgStatementReading {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	rows, err := parsePGStatementCSV(f)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return rows
}
