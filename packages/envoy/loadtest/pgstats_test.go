package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// fakePGStats is a Postgres these collectors can be run whole against: it answers the catalogue
// reads from its fields, hands out the window's two edge reads in order, one lock-wait answer per
// sample, and records what was called.
type fakePGStats struct {
	mu sync.Mutex

	name, version, extension string
	lockCols, ioCols         []string
	// startStatements and endStatements are the window's two edge reads of pg_stat_statements,
	// handed out in that order; startDealloc and endDealloc the dealloc counter at each edge.
	startStatements, endStatements []pgStatementReading
	startDealloc, endDealloc       int64
	// lockSamples are handed out in order; the last one repeats once they run out.
	lockSamples [][]pgLockObservation
	// sizes are handed out in order, one per databaseSize call.
	sizes []int64
	// startIO and endIO are the window's two edge reads of pg_stat_io, and timing the
	// track_io_timing setting at each edge, handed out in that order.
	startIO, endIO []pgIOReading
	timing         []bool
	// relations are the sizes of the relations the database holds, by name.
	relations map[string]pgRelationSizeReading
	// graphReadings are the meaning graphs' readings, handed out in order; the last one repeats.
	graphReadings []meaningGraphsReading
	// extensionList, buffers and activitySamples answer the extensions, shared_buffers and each
	// pg_stat_activity read, the last sample repeating; activityErr fails the first activity read.
	extensionList   []pgExtension
	buffers         int64
	activitySamples []pgActivitySample

	// The failures a test asks for; graphsErr fails the first meaning graphs reading.
	startReadErr, endReadErr, deallocErr, lockErr, sizeErr, graphsErr, activityErr error

	// What the collector did, and when it read the window's start edge.
	windowReads   int
	deallocReads  int
	lockReads     int
	sizeReads     int
	ioReads       int
	ioBytesSource string
	timingReads   int
	sizesAsked    []string
	sizesAt       int
	closed        bool
	waitstartOn   bool
	startReadAt   time.Time
	// graphsAt is how many statement reads came before each meaning graphs reading, and
	// graphsBounds the bounds the last one was asked at.
	graphsAt      []int
	graphsBounds  map[string]meaningBound
	activityReads int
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
	switch relation {
	case "pg_locks":
		return f.lockCols, nil
	case "pg_stat_io":
		return f.ioCols, nil
	}
	return nil, fmt.Errorf("the fake holds no relation %s", relation)
}

// statIO hands out the start edge of pg_stat_io first and the end edge after.
func (f *fakePGStats) statIO(_ context.Context, bytesSource string) ([]pgIOReading, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ioBytesSource = bytesSource
	f.ioReads++
	if f.ioReads == 1 {
		return f.startIO, nil
	}
	return f.endIO, nil
}

// ioTiming hands out track_io_timing at the start edge first and at the end edge after.
func (f *fakePGStats) ioTiming(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := min(f.timingReads, len(f.timing)-1)
	f.timingReads++
	return f.timing[i], nil
}

// relationSizes answers each name the fake holds with its sizes and any other with none, as
// to_regclass answers null for a relation the database does not hold. It records when it was
// asked, beside the statement reads, so a test can tell the window's start from its end.
func (f *fakePGStats) relationSizes(_ context.Context, names []string) ([]pgRelationSizeReading, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sizesAsked = append(f.sizesAsked, names...)
	f.sizesAt = f.windowReads
	out := make([]pgRelationSizeReading, 0, len(names))
	for _, n := range names {
		r, ok := f.relations[n]
		if !ok {
			r = pgRelationSizeReading{}
		}
		r.Name = n
		out = append(out, r)
	}
	return out, nil
}

// meaningGraphs hands out the seeded readings in order and records when each was asked, beside the
// statement reads, so a test can tell the window's start from its end.
func (f *fakePGStats) meaningGraphs(_ context.Context, bounds map[string]meaningBound) (meaningGraphsReading, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := len(f.graphsAt)
	f.graphsAt = append(f.graphsAt, f.windowReads)
	f.graphsBounds = bounds
	if i == 0 && f.graphsErr != nil {
		return meaningGraphsReading{}, f.graphsErr
	}
	return f.graphReadings[min(i, len(f.graphReadings)-1)], nil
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

func (f *fakePGStats) extensions(context.Context) ([]pgExtension, error) { return f.extensionList, nil }
func (f *fakePGStats) sharedBuffers(context.Context) (int64, error)      { return f.buffers, nil }

// activity hands out the seeded samples in order, each stamped now, the last one repeating.
func (f *fakePGStats) activity(context.Context) (pgActivitySample, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.activityReads
	f.activityReads++
	if i == 0 && f.activityErr != nil {
		return pgActivitySample{}, f.activityErr
	}
	s := f.activitySamples[min(i, len(f.activitySamples)-1)]
	s.At = time.Now().UTC()
	return s, nil
}

// The lock waits' ages below are pointers: pg_locks.waitstart gives one, and a server with no
// such column gives none.

// newFakePGStats is a seeded load-test database: the extension of a current server, two statements
// that grew over the window, two lock waits, pg_stat_io at both edges with track_io_timing on, two
// relations, and a meaning graph above the bound that is walkable at the window's start and cold at
// its end.
func newFakePGStats() *fakePGStats {
	return &fakePGStats{
		name: "dispatch", version: "18.1", extension: "1.12",
		lockCols: []string{"locktype", "database", "relation", "pid", "mode", "granted", "waitstart"},
		ioCols: []string{"backend_type", "object", "context", "reads", "read_bytes", "read_time", "writes", "write_bytes",
			"write_time", "writebacks", "writeback_time", "extends", "extend_bytes", "extend_time", "hits", "evictions",
			"reuses", "fsyncs", "fsync_time", "stats_reset"},
		// queryid 1 (events) grew 9000 ms over the window and queryid 2 (documents) 4000 ms, so
		// the ranked list is the two in that order; the increase is the end read minus the start.
		startStatements: []pgStatementReading{
			{QueryID: 1, Calls: 100, TotalExecTime: 1000, Rows: 100, SharedBlksRead: 10, SharedBlksHit: 900, SharedBlkReadTime: 4, Query: "insert into events ($1)"},
			{QueryID: 2, Calls: 5000, TotalExecTime: 500, Rows: 5000, SharedBlksRead: 0, SharedBlksHit: 5000, Query: "select * from documents where id = $1"},
		},
		endStatements: []pgStatementReading{
			{QueryID: 1, Calls: 1300, TotalExecTime: 10000, Rows: 1300, SharedBlksRead: 60, SharedBlksHit: 9000, SharedBlkReadTime: 34, Query: "insert into events ($1)"},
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
		// Over the window the client backends read 3,000 blocks in 1,500 ms in the normal context
		// and 200 in 100 ms in bulkread, autovacuum read none, and a background worker that started
		// in the window read 10 in 5 ms.
		startIO: []pgIOReading{
			{BackendType: "client backend", Object: "relation", Context: "normal", Reads: 1000, ReadTimeMs: 500, ReadBytes: new(int64(1000 * 8192))},
			{BackendType: "autovacuum worker", Object: "relation", Context: "vacuum", Reads: 200, ReadTimeMs: 100, ReadBytes: new(int64(200 * 8192))},
			{BackendType: "client backend", Object: "relation", Context: "bulkread", Reads: 50, ReadTimeMs: 30, ReadBytes: new(int64(50 * 8192))},
		},
		endIO: []pgIOReading{
			{BackendType: "client backend", Object: "relation", Context: "normal", Reads: 4000, ReadTimeMs: 2000, ReadBytes: new(int64(4000 * 8192))},
			{BackendType: "autovacuum worker", Object: "relation", Context: "vacuum", Reads: 200, ReadTimeMs: 100, ReadBytes: new(int64(200 * 8192))},
			{BackendType: "client backend", Object: "relation", Context: "bulkread", Reads: 250, ReadTimeMs: 130, ReadBytes: new(int64(250 * 8192))},
			{BackendType: "background worker", Object: "relation", Context: "normal", Reads: 10, ReadTimeMs: 5, ReadBytes: new(int64(10 * 8192))},
		},
		timing: []bool{true, true},
		relations: map[string]pgRelationSizeReading{
			"public.embeddings":       {Bytes: new(int64(100 << 20)), TotalBytes: new(int64(1000 << 20))},
			"embeddings_cosine_issue": {Bytes: new(int64(400 << 20)), TotalBytes: new(int64(400 << 20))},
		},
		graphReadings: []meaningGraphsReading{fakeMeaningGraphs(true), fakeMeaningGraphs(false)},
		extensionList: []pgExtension{{Name: "pg_stat_statements", Version: "1.12"}, {Name: "vector", Version: "0.8.1"}},
		buffers:       64 << 30,
		// Twelve active backends: five wait on IO, two on a lock, one on an LWLock, four on nothing.
		activitySamples: []pgActivitySample{{Active: 12, Waiting: map[string]int{"IO": 5, "Lock": 2, "LWLock": 1}}},
	}
}

// fakeMeaningGraphs is a reading of one partition above the bound in issue and comment_block copies
// whose graph is walkable, resident since 09:30, or, where walkable is false, cold after a restart
// at 10:00.
func fakeMeaningGraphs(walkable bool) meaningGraphsReading {
	readAt, started := time.Date(2026, 12, 22, 9, 59, 0, 0, time.UTC), time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	g := meaningGraph{
		Partition: "public.meaning_vectors_p_infra", Graph: "public.meaning_vectors_p_infra_hnsw", CopiesFrom: "statistics",
		Copies: map[string]int64{"ask_part": 0, "comment_block": 10001, "document_block": 0, "issue": 10001, "message_block": 0},
		Large:  true, Bytes: new(int64(9 << 30)), Present: true, Valid: true, Ready: true, Live: true,
		Resident: true, ReadAt: new(time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)), Walkable: true,
	}
	if !walkable {
		readAt, started = time.Date(2026, 12, 22, 10, 5, 0, 0, time.UTC), time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
		g.Resident, g.ReadAt, g.Walkable, g.Why = false, nil, false, "no residency row names the partition"
	}
	return meaningGraphsReading{
		ReadAt: readAt, ServerStarted: &started, Bounds: fakeMeaningBounds, Graphs: []meaningGraph{g},
		AllLargeWalkable: walkable, AllValidResident: walkable,
	}
}

// fakeMeaningBounds are the bounds the watcher is given, as -bound fakeMeaningBoundsFlag gives them.
var fakeMeaningBounds = map[string]meaningBound{"comment_block": {Bound: 10000, LargeWhen: ">"}, "issue": {Bound: 5100, LargeWhen: ">="}}

const fakeMeaningBoundsFlag = "comment_block>10000,issue>=5100"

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

// TestReadRelationListKeepsNamesAndRefusesAnEmptyList: each line's name is kept trimmed, a `#`
// ends a line's name, and blank and comment lines are skipped; a list that names no relation is
// refused by its path, since a hot set or a prewarm of nothing reads as one that found nothing.
func TestReadRelationListKeepsNamesAndRefusesAnEmptyList(t *testing.T) {
	path := credentialFileAt(t, "relations", "# the search hot set\n  embeddings \n\npublic.issues # issue rows\n\t\nembeddings_hnsw_idx\n")
	got, err := readRelationList(path)
	if err != nil {
		t.Fatalf("readRelationList: %v", err)
	}
	if want := []string{"embeddings", "public.issues", "embeddings_hnsw_idx"}; !slices.Equal(got, want) {
		t.Errorf("the list is %q, want %q", got, want)
	}
	empty := credentialFileAt(t, "empty", "# nothing yet\n\n")
	if _, err := readRelationList(empty); err == nil || !strings.Contains(err.Error(), empty) {
		t.Errorf("a list with no relation: want a refusal naming %s, got %v", empty, err)
	}
	missing := filepath.Join(t.TempDir(), "absent")
	if _, err := readRelationList(missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("an absent list: want a refusal naming %s, got %v", missing, err)
	}
}

// TestPGStatementsCarriesEachStatementsReadTime: each ranked statement carries the increase of
// pg_stat_statements' shared_blk_read_time over the window, beside the blocks it read, so the
// judge can give the time of each block read from outside shared buffers.
func TestPGStatementsCarriesEachStatementsReadTime(t *testing.T) {
	_, f, _, err := runPGStatementsAgainst(t, newFakePGStats())
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if len(f.Statements) != 2 {
		t.Fatalf("the file holds %+v, want the fake's two statements", f.Statements)
	}
	// events read 60 - 10 = 50 blocks in 34 - 4 = 30 ms; documents read none.
	if got := f.Statements[0]; got.SharedBlksReadIncrease != 50 || got.SharedBlkReadTimeIncrease != 30 {
		t.Errorf("events' increase is %d blocks in %g ms, want 50 blocks in 30 ms", got.SharedBlksReadIncrease, got.SharedBlkReadTimeIncrease)
	}
	if got := f.Statements[1].SharedBlkReadTimeIncrease; got != 0 {
		t.Errorf("documents read no block and spent %g ms reading, want 0", got)
	}
}

// TestPGStatementsWritesTheWindowsIODelta: pg_stat_io is read at both edges of the window and
// never reset, so the file's io is the end read minus the start read by (backend_type, object,
// context): a row new in the window counts from zero, a row that read nothing in it is left out,
// and the totals sum every row, with the client backends' apart.
func TestPGStatementsWritesTheWindowsIODelta(t *testing.T) {
	db := newFakePGStats()
	_, f, _, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if db.ioReads != 2 || db.timingReads != 2 {
		t.Errorf("the watcher read pg_stat_io %d times and track_io_timing %d times, want each at both edges", db.ioReads, db.timingReads)
	}
	if f.IO == nil {
		t.Fatal("the file holds no io")
	}
	if !f.IO.TrackIOTiming || f.IO.ReadBytesSource != "read_bytes" || db.ioBytesSource != "read_bytes" {
		t.Errorf("io says timing %t and bytes from %q (asked from %q), want timing on and pg_stat_io's read_bytes",
			f.IO.TrackIOTiming, f.IO.ReadBytesSource, db.ioBytesSource)
	}
	want := []pgIODelta{
		{BackendType: "client backend", Object: "relation", Context: "normal", Reads: 3000, ReadTimeMs: 1500, ReadBytes: new(int64(3000 * 8192))},
		{BackendType: "client backend", Object: "relation", Context: "bulkread", Reads: 200, ReadTimeMs: 100, ReadBytes: new(int64(200 * 8192))},
		{BackendType: "background worker", Object: "relation", Context: "normal", Reads: 10, ReadTimeMs: 5, ReadBytes: new(int64(10 * 8192))},
	}
	if len(f.IO.Rows) != len(want) {
		t.Fatalf("io rows are %+v, want the three that read in the window, most reads first", f.IO.Rows)
	}
	for i, w := range want {
		g := f.IO.Rows[i]
		if g.BackendType != w.BackendType || g.Object != w.Object || g.Context != w.Context || g.Reads != w.Reads ||
			g.ReadTimeMs != w.ReadTimeMs || g.ReadBytes == nil || *g.ReadBytes != *w.ReadBytes {
			t.Errorf("io row %d is %+v (bytes %v), want %+v (bytes %d)", i, g, shown(g.ReadBytes), w, *w.ReadBytes)
		}
	}
	for _, c := range []struct {
		what  string
		got   pgIOTotals
		reads int64
		ms    float64
		bytes int64
	}{
		{"totals", f.IO.Totals, 3210, 1605, 3210 * 8192},
		{"client_backend", f.IO.ClientBackend, 3200, 1600, 3200 * 8192},
	} {
		if c.got.Reads != c.reads || c.got.ReadTimeMs != c.ms || c.got.ReadBytes == nil || *c.got.ReadBytes != c.bytes {
			t.Errorf("io %s are %d reads in %g ms, %v bytes; want %d in %g ms, %d bytes",
				c.what, c.got.Reads, c.got.ReadTimeMs, shown(c.got.ReadBytes), c.reads, c.ms, c.bytes)
		}
	}
}

// TestPGStatementsIOReadBytesFollowTheCatalogue: Postgres 18's pg_stat_io gives read_bytes, 16
// and 17 give op_bytes, the bytes of each read, and a server with neither gives no bytes, which
// the file holds as null rather than 0.
func TestPGStatementsIOReadBytesFollowTheCatalogue(t *testing.T) {
	db := newFakePGStats()
	db.ioCols = []string{"backend_type", "object", "context", "reads", "read_time", "op_bytes"}
	_, f, _, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if db.ioBytesSource != "op_bytes" || f.IO.ReadBytesSource != "op_bytes" {
		t.Errorf("a pg_stat_io with op_bytes was asked for %q and recorded %q, want op_bytes", db.ioBytesSource, f.IO.ReadBytesSource)
	}

	db = newFakePGStats()
	db.ioCols = []string{"backend_type", "object", "context", "reads", "read_time"}
	for _, rows := range [][]pgIOReading{db.startIO, db.endIO} {
		for i := range rows {
			rows[i].ReadBytes = nil
		}
	}
	_, f, raw, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if db.ioBytesSource != "" || f.IO.Totals.ReadBytes != nil || f.IO.Totals.Reads != 3210 {
		t.Errorf("a pg_stat_io with no bytes column was asked for %q and gave %v bytes over %d reads, want no bytes and the reads",
			db.ioBytesSource, shown(f.IO.Totals.ReadBytes), f.IO.Totals.Reads)
	}
	if !strings.Contains(string(raw), `"read_bytes": null`) {
		t.Errorf("the file holds no null read_bytes:\n%s", raw)
	}
}

// TestPGStatementsSaysTrackIOTimingWasOff: a window in which track_io_timing was off at either
// edge read no time of its reads, and the file says so.
func TestPGStatementsSaysTrackIOTimingWasOff(t *testing.T) {
	for _, timing := range [][]bool{{false, false}, {true, false}, {false, true}} {
		db := newFakePGStats()
		db.timing = timing
		_, f, _, err := runPGStatementsAgainst(t, db)
		if err != nil {
			t.Fatalf("pg-statements: %v", err)
		}
		if f.IO == nil || f.IO.TrackIOTiming {
			t.Errorf("track_io_timing %v at the two edges gave io %+v, want timing off", timing, f.IO)
		}
	}
}

// TestPGStatementsReadsTheHotSetAtTheWindowsStart: with -hot-set-relations, each listed relation's
// size and total size are read at the window's start, before the end edge, and the file holds
// them, their total and each listed name the database does not hold; without it, it holds none.
func TestPGStatementsReadsTheHotSetAtTheWindowsStart(t *testing.T) {
	db := newFakePGStats()
	list := credentialFileAt(t, "hot-set", "# search's hot set\npublic.embeddings\nembeddings_cosine_issue\ngone_table\n")
	_, f, _, err := runPGStatementsAgainst(t, db, "-hot-set-relations", list)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if !slices.Equal(db.sizesAsked, []string{"public.embeddings", "embeddings_cosine_issue", "gone_table"}) {
		t.Errorf("the watcher asked for the sizes of %q, want the list's three names", db.sizesAsked)
	}
	if db.sizesAt >= 2 {
		t.Errorf("the sizes were read after %d statement reads, want them at the window's start, before the end edge", db.sizesAt)
	}
	h := f.HotSet
	if h == nil {
		t.Fatal("the file holds no hot_set")
	}
	want := []pgRelationSize{
		{Name: "public.embeddings", Bytes: 100 << 20, TotalBytes: 1000 << 20},
		{Name: "embeddings_cosine_issue", Bytes: 400 << 20, TotalBytes: 400 << 20},
	}
	if !slices.Equal(h.Relations, want) {
		t.Errorf("hot_set relations are %+v, want %+v", h.Relations, want)
	}
	if h.TotalBytes != 1400<<20 || !slices.Equal(h.Missing, []string{"gone_table"}) {
		t.Errorf("hot_set totals %d bytes, missing %q; want %d and gone_table", h.TotalBytes, h.Missing, 1400<<20)
	}
	if h.At.Before(f.StartedAt) || h.At.After(f.EndedAt) {
		t.Errorf("hot_set was read at %s, outside the window %s to %s", h.At, f.StartedAt, f.EndedAt)
	}

	db = newFakePGStats()
	_, f, raw, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if f.HotSet != nil || len(db.sizesAsked) != 0 || strings.Contains(string(raw), "hot_set") {
		t.Errorf("a watcher given no list read %q and wrote hot_set %+v", db.sizesAsked, f.HotSet)
	}
}

// TestPGStatementsReadsTheRelationsReadsApart: io's relation totals sum only pg_stat_io's rows of
// object relation, every backend's, while its totals keep every row: a temporary relation's reads
// and the WAL's count in the totals and not among the relations' reads.
func TestPGStatementsReadsTheRelationsReadsApart(t *testing.T) {
	db := newFakePGStats()
	db.endIO = append(db.endIO,
		pgIOReading{BackendType: "client backend", Object: "temp relation", Context: "normal", Reads: 40, ReadTimeMs: 4, ReadBytes: new(int64(40 * 8192))},
		pgIOReading{BackendType: "walsender", Object: "wal", Context: "normal", Reads: 7, ReadTimeMs: 70, ReadBytes: new(int64(7 * 8192))})
	_, f, _, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if r := f.IO.Relation; r.Reads != 3210 || r.ReadTimeMs != 1605 || r.ReadBytes == nil || *r.ReadBytes != 3210*8192 {
		t.Errorf("io relation is %d reads in %g ms, %v bytes; want the relation rows' 3210 in 1605 ms", r.Reads, r.ReadTimeMs, shown(r.ReadBytes))
	}
	if f.IO.Totals.Reads != 3257 {
		t.Errorf("io totals are %d reads, want every row's 3257", f.IO.Totals.Reads)
	}
}

// TestPGStatementsReadsTheDatabaseAtTheWindowsStart: the file holds the database's size, the
// server's shared_buffers and each extension with its version, as the start edge read them.
func TestPGStatementsReadsTheDatabaseAtTheWindowsStart(t *testing.T) {
	_, f, _, err := runPGStatementsAgainst(t, newFakePGStats())
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if f.DatabaseBytes == nil || *f.DatabaseBytes != 4<<30 || f.SharedBuffersBytes == nil || *f.SharedBuffersBytes != 64<<30 {
		t.Errorf("database_bytes %v and shared_buffers_bytes %v, want 4 GiB and 64 GiB", shown(f.DatabaseBytes), shown(f.SharedBuffersBytes))
	}
	if want := []pgExtension{{Name: "pg_stat_statements", Version: "1.12"}, {Name: "vector", Version: "0.8.1"}}; !slices.Equal(f.Extensions, want) {
		t.Errorf("extensions %+v, want %+v", f.Extensions, want)
	}
}

// TestPGStatementsCountsTheActiveBackendsEachInterval: pg_stat_activity is read at the window's
// start and then once every -activity-interval, each sample holding the active backends and those
// waiting by wait-event type; a read that fails is counted apart and costs the watcher neither its
// lock samples nor its file.
func TestPGStatementsCountsTheActiveBackendsEachInterval(t *testing.T) {
	db := newFakePGStats()
	_, f, _, err := runPGStatementsAgainst(t, db, "-activity-interval", "20ms")
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	a := f.Activity
	if a == nil || a.IntervalS != 0.02 || len(a.Samples) < 2 || a.Failures != 0 {
		t.Fatalf("activity is %+v, want a sample every 20 ms over the 60 ms window", a)
	}
	for _, s := range a.Samples {
		if s.Active != 12 || !maps.Equal(s.Waiting, map[string]int{"IO": 5, "Lock": 2, "LWLock": 1}) || s.At.Before(f.StartedAt) {
			t.Errorf("an activity sample is %+v, want the fake's 12 active backends, 8 of them waiting, in the window", s)
		}
	}

	_, f, _, err = runPGStatementsAgainst(t, newFakePGStats())
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if len(f.Activity.Samples) != 1 || f.Activity.IntervalS != 60 {
		t.Errorf("at the default interval a 60 ms window holds %d activity samples every %g s, want the one at its start, every 60 s", len(f.Activity.Samples), f.Activity.IntervalS)
	}

	db = newFakePGStats()
	db.activityErr = errors.New("canceling statement due to statement timeout")
	_, f, _, err = runPGStatementsAgainst(t, db, "-activity-interval", "20ms")
	if err != nil {
		t.Fatalf("pg-statements with a failed activity read: %v", err)
	}
	if f.Activity.Failures != 1 || f.LockSampleFailures != 0 || f.LockSamples == 0 || len(f.Statements) != 2 {
		t.Errorf("a failed activity read gave %d activity failures, %d lock samples, %d lock failures and %d statements; want 1 failure and the rest whole",
			f.Activity.Failures, f.LockSamples, f.LockSampleFailures, len(f.Statements))
	}
}

// TestPGStatementsKeepsEveryStatementOfTheSearchRoute: with -search-statements, every statement of
// the window whose text one of the list's expressions matches is kept in search_statements, though
// -top keeps it out of statements; without it, the file holds no search_statements.
func TestPGStatementsKeepsEveryStatementOfTheSearchRoute(t *testing.T) {
	list := credentialFileAt(t, "search", "# the search route's statements\nfrom documents where\n^select \\* from search_items\n")
	_, f, _, err := runPGStatementsAgainst(t, newFakePGStats(), "-top", "1", "-search-statements", list)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if len(f.Statements) != 1 || f.Statements[0].QueryID != 1 {
		t.Errorf("statements are %+v, want -top's one, events", f.Statements)
	}
	s := f.SearchStatements
	if s == nil || len(s.Statements) != 1 || s.Statements[0].QueryID != 2 || s.Statements[0].CallsIncrease != 40000 {
		t.Fatalf("search_statements are %+v, want documents' read, of 40000 calls in the window", s)
	}
	if want := []string{"from documents where", `^select \* from search_items`}; !slices.Equal(s.Patterns, want) {
		t.Errorf("search_statements' patterns are %q, want %q", s.Patterns, want)
	}

	_, f, raw, err := runPGStatementsAgainst(t, newFakePGStats())
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if f.SearchStatements != nil || strings.Contains(string(raw), "search_statements") {
		t.Errorf("a watcher given no list wrote search_statements %+v", f.SearchStatements)
	}
}

// TestPGStatementsReadsTheMeaningGraphsAtBothEdges: with -meaning-graphs the watcher reads the
// meaning graphs at its -bound at the window's start, before the end edge's statement read, and
// again after it, and the file holds both readings as they were read; without it, it reads none
// and holds no meaning_graphs.
func TestPGStatementsReadsTheMeaningGraphsAtBothEdges(t *testing.T) {
	db := newFakePGStats()
	_, f, _, err := runPGStatementsAgainst(t, db, "-meaning-graphs", "-bound", fakeMeaningBoundsFlag)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if len(db.graphsAt) != 2 || db.graphsAt[0] >= 2 || db.graphsAt[1] != 2 || !maps.Equal(db.graphsBounds, fakeMeaningBounds) {
		t.Errorf("the meaning graphs were read after %v statement reads at bounds %v, want once before the end edge and once after it, at %v", db.graphsAt, db.graphsBounds, fakeMeaningBounds)
	}
	if f.MeaningGraphs == nil {
		t.Fatal("the file holds no meaning_graphs")
	}
	if want := fakeMeaningGraphs(true); !reflect.DeepEqual(f.MeaningGraphs.Start, want) {
		t.Errorf("meaning_graphs.start is %+v, want %+v", f.MeaningGraphs.Start, want)
	}
	if want := fakeMeaningGraphs(false); !reflect.DeepEqual(f.MeaningGraphs.End, want) {
		t.Errorf("meaning_graphs.end is %+v, want %+v", f.MeaningGraphs.End, want)
	}

	db = newFakePGStats()
	_, f, raw, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if f.MeaningGraphs != nil || len(db.graphsAt) != 0 || strings.Contains(string(raw), "meaning_graphs") {
		t.Errorf("a watcher given no -meaning-graphs read the graphs %d times and wrote %+v", len(db.graphsAt), f.MeaningGraphs)
	}
}

// TestPGStatementsRecordsAFailedMeaningGraphsReadingAsUnmeasured: a meaning graphs reading that fails
// is recorded as unmeasured with its error and nothing walkable, and the watcher goes on to write the
// window.
func TestPGStatementsRecordsAFailedMeaningGraphsReadingAsUnmeasured(t *testing.T) {
	db := newFakePGStats()
	db.graphsErr = errors.New(`relation "public.projects" does not exist`)
	_, f, _, err := runPGStatementsAgainst(t, db, "-meaning-graphs", "-bound", fakeMeaningBoundsFlag)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if f.MeaningGraphs == nil {
		t.Fatal("the file holds no meaning_graphs")
	}
	start := f.MeaningGraphs.Start
	if !strings.Contains(start.Unmeasured, `relation "public.projects" does not exist`) || start.AllLargeWalkable || start.AllValidResident || start.Graphs == nil || len(start.Graphs) != 0 || !maps.Equal(start.Bounds, fakeMeaningBounds) {
		t.Errorf("the failed start reading is %+v, want it unmeasured with the error, at the -bound given, with no graph and nothing walkable", start)
	}
	if want := fakeMeaningGraphs(false); !reflect.DeepEqual(f.MeaningGraphs.End, want) {
		t.Errorf("meaning_graphs.end is %+v, want %+v", f.MeaningGraphs.End, want)
	}
	if len(f.Statements) != 2 {
		t.Errorf("the window holds %d statements, want the 2 that grew", len(f.Statements))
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
	// The read time of the CSV's shared_blk_read_time column: 1003's 29.5 - 0.5 = 29 ms over its
	// 60 - 2 = 58 blocks, and 1005's 4.75 ms counted from zero.
	for _, r := range ranked {
		if r.QueryID == 1003 && (r.SharedBlkReadTimeIncrease != 29 || r.SharedBlksReadIncrease != 58) {
			t.Errorf("1003 read %d blocks in %g ms, want 58 in 29 ms", r.SharedBlksReadIncrease, r.SharedBlkReadTimeIncrease)
		}
		if r.QueryID == 1005 && r.SharedBlkReadTimeIncrease != 4.75 {
			t.Errorf("1005 read in %g ms, want 4.75 counted from zero", r.SharedBlkReadTimeIncrease)
		}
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
		{QueryID: 1, Calls: 5, TotalExecTime: 10, Rows: 1, SharedBlksRead: 2, SharedBlksHit: 3, SharedBlkReadTime: 1, Query: "q"},
		{QueryID: 1, Calls: 3, TotalExecTime: 20, Rows: 4, SharedBlksRead: 5, SharedBlksHit: 6, SharedBlkReadTime: 2, Query: "q"},
	}
	end := []pgStatementReading{
		{QueryID: 1, Calls: 12, TotalExecTime: 50, Rows: 10, SharedBlksRead: 12, SharedBlksHit: 13, SharedBlkReadTime: 6, Query: "q"},
		{QueryID: 1, Calls: 4, TotalExecTime: 30, Rows: 6, SharedBlksRead: 7, SharedBlksHit: 8, SharedBlkReadTime: 4, Query: "q"},
	}
	ranked, _ := topStatementsByIncrease(start, end, false, 0)
	if len(ranked) != 1 {
		t.Fatalf("got %d ranked rows, want 1 (rows sharing a queryid summed into one)", len(ranked))
	}
	// summed end total 80 - summed start total 30 = 50; summed calls 16 - 8 = 8; summed read time
	// 10 - 3 = 7.
	if ranked[0].TotalExecTimeIncrease != 50 || ranked[0].CallsIncrease != 8 || ranked[0].SharedBlkReadTimeIncrease != 7 {
		t.Errorf("increase total=%g calls=%d read time=%g, want 50, 8 and 7",
			ranked[0].TotalExecTimeIncrease, ranked[0].CallsIncrease, ranked[0].SharedBlkReadTimeIncrease)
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

// TestPGStatsReadsIOAndRelationSizesFromARealServer: on the test server, the catalogue names the
// bytes column pg_stat_io gives, pg_stat_io's read answers the client backends' rows, and the
// size read answers a table and its index by name, schema-qualified or not, and nothing for a
// relation the database does not hold.
func TestPGStatsReadsIOAndRelationSizesFromARealServer(t *testing.T) {
	admin, _ := restoreTestServer(t)
	ctx := context.Background()
	dsn := testdb.DatabaseOn(t, admin, "", "pgstats_test")
	db, err := openPGStats(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	conn := db.(*pgxStatsDB).conn
	if _, err := conn.Exec(ctx, `create table hot (id bigint primary key, body text);
		insert into hot select g, repeat('x', 200) from generate_series(1, 2000) g`); err != nil {
		t.Fatal(err)
	}
	var heapBytes, indexBytes int64
	if err := conn.QueryRow(ctx, `select pg_relation_size('hot'), pg_relation_size('hot_pkey')`).Scan(&heapBytes, &indexBytes); err != nil {
		t.Fatal(err)
	}
	sizes, err := db.relationSizes(ctx, []string{"public.hot", "hot_pkey", "absent"})
	if err != nil {
		t.Fatalf("relationSizes: %v", err)
	}
	if len(sizes) != 3 || sizes[0].Name != "public.hot" || sizes[1].Name != "hot_pkey" || sizes[2].Name != "absent" {
		t.Fatalf("the sizes are %+v, want one answer for each name, in order", sizes)
	}
	if sizes[0].Bytes == nil || *sizes[0].Bytes != heapBytes || sizes[0].TotalBytes == nil || *sizes[0].TotalBytes < heapBytes+indexBytes {
		t.Errorf("hot is %v bytes, %v in total; want %d and at least its index's %d more", shown(sizes[0].Bytes), shown(sizes[0].TotalBytes), heapBytes, indexBytes)
	}
	if sizes[1].Bytes == nil || *sizes[1].Bytes != indexBytes {
		t.Errorf("hot_pkey is %v bytes, want %d", shown(sizes[1].Bytes), indexBytes)
	}
	if sizes[2].Bytes != nil || sizes[2].TotalBytes != nil {
		t.Errorf("a relation the database does not hold has sizes %v and %v, want none", shown(sizes[2].Bytes), shown(sizes[2].TotalBytes))
	}

	var major int
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int / 10000`).Scan(&major); err != nil {
		t.Fatal(err)
	}
	cols, err := db.relationColumns(ctx, "pg_stat_io")
	if err != nil {
		t.Fatal(err)
	}
	source := pgIOBytesSource(cols)
	if want := map[bool]string{true: "read_bytes", false: "op_bytes"}[major >= 18]; source != want {
		t.Errorf("pg_stat_io of Postgres %d gives bytes from %q, want %q", major, source, want)
	}
	rows, err := db.statIO(ctx, source)
	if err != nil {
		t.Fatalf("statIO: %v", err)
	}
	if !slices.ContainsFunc(rows, func(r pgIOReading) bool {
		return r.BackendType == "client backend" && r.Object == "relation" && r.Context == "normal" && r.ReadBytes != nil
	}) {
		t.Errorf("pg_stat_io answered %+v, want the client backends' relation reads with their bytes", rows)
	}
	if _, err := db.ioTiming(ctx); err != nil {
		t.Errorf("ioTiming: %v", err)
	}
	exts, err := db.extensions(ctx)
	if err != nil || !slices.ContainsFunc(exts, func(e pgExtension) bool { return e.Name == "plpgsql" && e.Version != "" }) {
		t.Errorf("extensions answered %+v (%v), want plpgsql with its version", exts, err)
	}
	var setting int64
	if err := conn.QueryRow(ctx, `select setting::bigint * current_setting('block_size')::bigint from pg_settings where name = 'shared_buffers'`).Scan(&setting); err != nil {
		t.Fatal(err)
	}
	if buffers, err := db.sharedBuffers(ctx); err != nil || buffers != setting {
		t.Errorf("sharedBuffers answered %d (%v), want shared_buffers' %d bytes", buffers, err, setting)
	}
	if s, err := db.activity(ctx); err != nil || s.Waiting == nil || s.At.IsZero() {
		t.Errorf("activity answered %+v (%v), want a sample with its waits", s, err)
	}
}
