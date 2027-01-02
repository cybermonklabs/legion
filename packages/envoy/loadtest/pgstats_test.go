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
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type fakePGStats struct {
	mu sync.Mutex

	name, version, extension       string
	lockCols, ioCols               []string
	startStatements, endStatements []pgStatementReading
	startDealloc, endDealloc       int64
	lockSamples                    [][]pgLockObservation
	sizes                          []int64
	startIO, endIO                 []pgIOReading
	timing                         []bool
	relations                      map[string]pgRelationSizeReading
	graphReadings                  []meaningGraphsReading
	extensionList                  []pgExtension
	buffers                        int64
	activitySamples                []pgActivitySample
	queueTableMissing              bool
	queueLength                    int64
	queueErr                       error
	writeReadings                  []pgWritesReading
	blockReadings                  []pgBlocksReading
	lastBlocksErr                  error
	records                        [][]string
	recordsFrom, recordsTo         time.Time
	holdFirstLockRead              func()
	thirdActivityRead              chan struct{}

	startReadErr, endReadErr, deallocErr, lockErr, sizeErr, graphsErr, activityErr error

	windowReads   int
	deallocReads  int
	lockReads     int
	sizeReads     int
	ioReads       int
	ioBytesSource string
	timingReads   int
	sizesAsked    []string
	sizesAt       int
	closes        int
	waitstartOn   bool
	startReadAt   time.Time
	graphsAt      []int
	graphsBounds  map[string]meaningBound
	activityReads int
	queueReads    int

	ioTimingOff, workersCounted bool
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

func (f *fakePGStats) ioTiming(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := min(f.timingReads, len(f.timing)-1)
	f.timingReads++
	return f.timing[i], nil
}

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

func (f *fakePGStats) meaningGraphs(_ context.Context, kinds meaningGraphKinds) (meaningGraphsReading, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := len(f.graphsAt)
	f.graphsAt = append(f.graphsAt, f.windowReads)
	f.graphsBounds = kinds.bounds()
	if i == 0 && f.graphsErr != nil {
		return meaningGraphsReading{}, f.graphsErr
	}
	return f.graphReadings[min(i, len(f.graphReadings)-1)], nil
}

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

func (f *fakePGStats) statementTimings(context.Context) (bool, bool, error) {
	return !f.ioTimingOff, f.workersCounted, nil
}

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
	i := f.lockReads
	f.lockReads++
	f.mu.Unlock()
	if i == 0 && f.holdFirstLockRead != nil {
		f.holdFirstLockRead()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waitstartOn = waitstart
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

func (f *fakePGStats) lateJobs(context.Context) (lateJobsCount, error) {
	return lateJobsCount{At: time.Now().UTC(), Jobs: []lateJob{}}, nil
}

func (f *fakePGStats) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes++
}

func (f *fakePGStats) tableExists(_ context.Context, name string) (bool, error) {
	if name == "search_records" {
		return f.records != nil, nil
	}
	if name != "search_items_queue" {
		return false, fmt.Errorf("the fake was asked for the table %s", name)
	}
	return !f.queueTableMissing, f.queueErr
}

func (f *fakePGStats) queueCount(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queueReads++
	return f.queueLength, nil
}

func (f *fakePGStats) writes(context.Context) (pgWritesReading, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.writeReadings) == 0 {
		return pgWritesReading{}, errors.New("no reading")
	}
	r := f.writeReadings[0]
	f.writeReadings = f.writeReadings[1:]
	return r, nil
}

func (f *fakePGStats) relationBlocks(context.Context) (pgBlocksReading, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.blockReadings) == 0 {
		return pgBlocksReading{}, errors.New("canceling statement due to statement timeout")
	}
	r := f.blockReadings[0]
	if f.blockReadings = f.blockReadings[1:]; len(f.blockReadings) == 0 {
		return r, f.lastBlocksErr
	}
	return r, nil
}

func (f *fakePGStats) searchRecords(_ context.Context, from, to time.Time, row func([]string) error) error {
	f.recordsFrom, f.recordsTo = from, to
	for _, r := range f.records {
		if err := row(r); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakePGStats) extensions(context.Context) ([]pgExtension, error) { return f.extensionList, nil }
func (f *fakePGStats) sharedBuffers(context.Context) (int64, error)      { return f.buffers, nil }

func (f *fakePGStats) activity(context.Context) (pgActivitySample, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.activityReads
	f.activityReads++
	if f.activityReads == 3 && f.thirdActivityRead != nil {
		f.thirdActivityRead <- struct{}{}
	}
	if i == 0 && f.activityErr != nil {
		return pgActivitySample{}, f.activityErr
	}
	s := f.activitySamples[min(i, len(f.activitySamples)-1)]
	s.At = time.Now().UTC()
	return s, nil
}

func newFakePGStats() *fakePGStats {
	return &fakePGStats{
		name: "dispatch", version: "18.1", extension: "1.12",
		lockCols: []string{"locktype", "database", "relation", "pid", "mode", "granted", "waitstart"},
		ioCols: []string{"backend_type", "object", "context", "reads", "read_bytes", "read_time", "writes", "write_bytes",
			"write_time", "writebacks", "writeback_time", "extends", "extend_bytes", "extend_time", "hits", "evictions",
			"reuses", "fsyncs", "fsync_time", "stats_reset"},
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
		graphReadings:   []meaningGraphsReading{fakeMeaningGraphs(true), fakeMeaningGraphs(false)},
		extensionList:   []pgExtension{{Name: "pg_stat_statements", Version: "1.12"}, {Name: "vector", Version: "0.8.1"}},
		buffers:         64 << 30,
		activitySamples: []pgActivitySample{{Active: 12, Waiting: map[string]int{"IO": 5, "Lock": 2, "LWLock": 1}}},
	}
}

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

var fakeMeaningBounds = map[string]meaningBound{"comment_block": {Bound: 10000, LargeWhen: ">"}, "issue": {Bound: 5100, LargeWhen: ">="}}

const fakeMeaningBoundsFlag = "comment_block>10000,issue>=5100"

func fakeMeaningKindsFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "graph-kinds.json")
	if err := writeIndentedJSON(path, map[string]any{
		"bounds": map[string]any{
			"comment_block": map[string]any{"key": "comment", "column": "comment_bits", "predicate": "", "bound": 10000, "large_when": ">"},
			"issue":         map[string]any{"key": "issue", "column": "embedding_prefix", "predicate": "kind = 'issue'", "bound": 5100, "large_when": ">="},
		},
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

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

func withFakePGStats(t *testing.T, db pgStatsDB) {
	t.Helper()
	was := openPGStats
	openPGStats = func(context.Context, string) (pgStatsDB, error) { return db, nil }
	t.Cleanup(func() { openPGStats = was })
}

// TestPGStatementsReadsItsStartEdgeAtTheWindowsStart: with -meta, the start edge is read once the
// run's meta.json names the window's start and that time has come, so the warm-up's statements are
// out: here the run writes meta.json once the watcher has looked for it and found none, naming a
// start after that. A step that ends before its run names a start is refused, so no file reads as
// the window's statements.
//
//nolint:paralleltest // it replaces the package hooks openPGStats (withFakePGStats) and pgStatementsWindowStart.
func TestPGStatementsReadsItsStartEdgeAtTheWindowsStart(t *testing.T) {
	db := newFakePGStats()
	meta := filepath.Join(t.TempDir(), "meta.json")
	var windowStart time.Time
	was := pgStatementsWindowStart
	pgStatementsWindowStart = func(path string) func() (time.Time, bool) {
		read := was(path)
		return func() (time.Time, bool) {
			at, known := read()
			if !known && windowStart.IsZero() {
				windowStart = time.Now().Add(300 * time.Millisecond).UTC()
				b, err := json.Marshal(metaFile{WindowStart: windowStart, WindowEnd: windowStart.Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(meta, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return at, known
		}
	}
	t.Cleanup(func() { pgStatementsWindowStart = was })
	out, f, _, err := runPGStatementsAgainst(t, db, "-meta", meta)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if h := readStepLateJobs(filepath.Dir(out)); h == nil || h.Start == nil || h.End == nil || !h.Start.At.Before(windowStart) || h.End.At.Before(f.EndedAt) {
		t.Errorf("the overdue background work was counted as %+v, want once before the window's start at %s and once after its end at %s", h, windowStart, f.EndedAt)
	}
	if windowStart.IsZero() {
		t.Fatal("the watcher read its start edge without finding the run's meta.json missing first")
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
	if len(f.Activity.Samples) != 1 || f.Activity.IntervalS != 1 {
		t.Errorf("at the default interval a 60 ms window holds %d activity samples every %g s, want the one at its start, every second", len(f.Activity.Samples), f.Activity.IntervalS)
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

// TestPGStatementsSamplesTheActiveBackendsWhileALockReadRuns: the active backends are read on a
// connection of their own, so a read of pg_locks that takes long costs none of their samples.
//
//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsSamplesTheActiveBackendsWhileALockReadRuns(t *testing.T) {
	db := newFakePGStats()
	db.thirdActivityRead = make(chan struct{}, 1)
	sampled := false
	db.holdFirstLockRead = func() { _, sampled = testwait.Within(db.thirdActivityRead, 2*time.Second) }
	_, f, _, err := runPGStatementsAgainst(t, db, "-window", "1s", "-interval", "1s", "-activity-interval", "20ms")
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if !sampled || f.Activity.Failures != 0 {
		t.Errorf("the active backends were not read three times while the first lock read ran (%d failures)", f.Activity.Failures)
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

// TestPGStatementsCountsTheQueueBesideTheWindow: pg-statements counts search_items_queue from the
// window's start on a connection of its own, and puts the count's statement, as the window's own
// pg_stat_statements reading gives it, in queue_count_statements, while statements ranks it as
// measured beside the others; on a database without the table it writes the table as missing,
// with no count and no error.
//
//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsCountsTheQueueBesideTheWindow(t *testing.T) {
	db := newFakePGStats()
	db.queueLength = 4
	db.startStatements = append(db.startStatements, pgStatementReading{QueryID: 3, Calls: 10, TotalExecTime: 5, Rows: 10, Query: "select count(*) from search_items_queue"})
	db.endStatements = append(db.endStatements, pgStatementReading{QueryID: 3, Calls: 70, TotalExecTime: 40, Rows: 70, Query: "select count(*) from search_items_queue"})
	_, f, _, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	q := f.QueueCount
	if q == nil || q.TableMissing || q.Failures != 0 || len(q.Seconds) != 1 || q.Seconds[0].Count != 4 ||
		q.Seconds[0].At.Before(f.StartedAt) || q.Seconds[0].At.After(f.EndedAt) {
		t.Fatalf("queue_count is %+v, want one count of 4 at the 60 ms window's start", q)
	}
	if db.closes != 5 {
		t.Errorf("pg-statements closed %d connections, want 5: the watcher's, the count's own, the active backends' own and the overdue work's at each edge", db.closes)
	}
	if s := f.QueueCountStatements; len(s) != 1 || s[0].QueryID != 3 || s[0].CallsIncrease != 60 || s[0].TotalExecTimeIncrease != 35 {
		t.Errorf("queue_count_statements are %+v, want the count's 60 calls in 35 ms of the window", s)
	}
	if len(f.Statements) != 3 || f.Statements[0].TotalExecTimeIncrease != 9000 || f.Statements[1].TotalExecTimeIncrease != 4000 || f.Statements[2].QueryID != 3 || f.Statements[2].TotalExecTimeIncrease != 35 {
		t.Errorf("statements are %+v, want events' 9000 ms, documents' 4000 ms and the count's 35 ms, as measured", f.Statements)
	}

	db = newFakePGStats()
	db.queueTableMissing = true
	_, f, _, err = runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements on a database without the queue: %v", err)
	}
	if q := f.QueueCount; q == nil || !q.TableMissing || len(q.Seconds) != 0 || q.Failures != 0 || db.queueReads != 0 {
		t.Errorf("on a database without the queue, queue_count is %+v after %d counts, want the table missing and no count", q, db.queueReads)
	}
}

//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsSetsTheJoinsOfAKeywordIndexApartWithTheirLog(t *testing.T) {
	const step = "select s.ran, bm25_level_counts($1::text::regclass)\n\t  from (select case when exists (select from pg_locks) then null else bm25_compact_step($1::text::regclass) end) as s(ran)"
	db := newFakePGStats()
	db.startStatements = append(db.startStatements, pgStatementReading{QueryID: 6, Calls: 10, TotalExecTime: 500, WALBytes: 1000, Query: step})
	db.endStatements = append(db.endStatements, pgStatementReading{QueryID: 6, Calls: 12, TotalExecTime: 2500, WALBytes: 81000, Query: step},
		pgStatementReading{QueryID: 7, Calls: 60, TotalExecTime: 90, WALBytes: 5, Query: "select bm25_level_counts($1::text::regclass)"})
	_, f, _, err := runPGStatementsAgainst(t, db, "-top", "1")
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if want := []rankedStatement{{QueryID: 6, Query: step, CallsIncrease: 2, TotalExecTimeIncrease: 2000, WALBytesIncrease: 80000}}; !slices.Equal(f.JoinStatements, want) {
		t.Errorf("join_statements are %+v, want %+v", f.JoinStatements, want)
	}
}

// TestPGStatementsSetsTheRecountsStatementsApart: a recount's statement stands in recount_statements with
// its own increase, though -top keeps it out of statements, and the fold of the same counts does not.
func TestPGStatementsSetsTheRecountsStatementsApart(t *testing.T) {
	const drift = "select coalesce(c.key, s.key) as key\n\tfrom search_upkeep_issue_classes($2) c full join search_upkeep_issues s using (key)"
	db := newFakePGStats()
	db.startStatements = append(db.startStatements, pgStatementReading{QueryID: 4, Calls: 1, TotalExecTime: 50, Query: drift})
	db.endStatements = append(db.endStatements, pgStatementReading{QueryID: 4, Calls: 2, TotalExecTime: 80, SharedBlksRead: 7, Query: drift},
		pgStatementReading{QueryID: 5, Calls: 60, TotalExecTime: 90, Query: "with moved as (delete from search_coverage_deltas returning kind, model, matched, dead, items)"})
	_, f, _, err := runPGStatementsAgainst(t, db, "-top", "1")
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	want := &recountStatements{Coverage: []rankedStatement{},
		Upkeep: []rankedStatement{{QueryID: 4, Query: drift, CallsIncrease: 1, TotalExecTimeIncrease: 30, SharedBlksReadIncrease: 7}}}
	if !reflect.DeepEqual(f.RecountStatements, want) {
		t.Errorf("recount_statements are %+v, want the drift's one call of 30 ms in the window alone", f.RecountStatements)
	}
}

func TestPGStatementsKeepsTheWindowsWritesAndItsSearchRecords(t *testing.T) {
	db := newFakePGStats()
	db.writeReadings = []pgWritesReading{{inserted: 10, updated: 20, deleted: 1, walBytes: 1000, statementsWALBytes: 400, checkpointsTimed: 3, checkpointsRequested: 40}, {inserted: 15, updated: 50, deleted: 1, walBytes: 9000, statementsWALBytes: 2400, checkpointsTimed: 4, checkpointsRequested: 640}}
	db.records = [][]string{{"2026-12-20T07:00:01Z", "/api/v1/search", "words", "ok", "200", "", "81000", "42000", "embed 42000 ok;bm25_read 9000 ok"}}
	out, f, _, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	if want := (pgWritesWindow{RowsInserted: 5, RowsUpdated: 30, InstanceWALBytes: 8000, StatementsWALBytes: 2000, CheckpointsTimed: 1, CheckpointsRequested: 600}); f.Writes == nil || !reflect.DeepEqual(*f.Writes, want) {
		t.Errorf("writes are %+v, want the window's own %+v", f.Writes, want)
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(out), searchRecordsFile))
	if want := strings.Join(searchRecordsColumns, ",") + "\n" + strings.Join(db.records[0], ",") + "\n"; err != nil || string(b) != want {
		t.Errorf("%s holds %q (%v), want %q", searchRecordsFile, b, err, want)
	}
	if !db.recordsFrom.Equal(f.StartedAt) || !db.recordsTo.Equal(f.EndedAt) {
		t.Errorf("the search records were read from %s to %s, want the window %s to %s", db.recordsFrom, db.recordsTo, f.StartedAt, f.EndedAt)
	}

	out, f, _, err = runPGStatementsAgainst(t, newFakePGStats())
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(out), searchRecordsFile)); err != nil || f.Writes != nil || !os.IsNotExist(statErr) {
		t.Errorf("without either reading pg-statements ended with %v, writes %+v and its search records %v, want its other readings alone", err, f.Writes, statErr)
	}
}

// TestPGStatementsWritesItsReadingsWhenTheQueueCountIsLost: the count owes the step nothing, so a
// count whose catalogue read fails posts its readings as lost, naming the error, and pg-statements
// writes every other reading of the window as a step whose count did not fail writes it.
//
//nolint:paralleltest // it replaces the package hook openPGStats (withFakePGStats).
func TestPGStatementsWritesItsReadingsWhenTheQueueCountIsLost(t *testing.T) {
	_, counted, _, err := runPGStatementsAgainst(t, newFakePGStats())
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	db := newFakePGStats()
	db.queueErr = errors.New("canceling statement due to statement timeout")
	_, f, _, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements with a lost queue count: %v", err)
	}
	if q := f.QueueCount; q == nil || !strings.Contains(q.Lost, "statement timeout") || len(q.Seconds) != 0 || db.queueReads != 0 {
		t.Fatalf("queue_count is %+v after %d counts, want its readings lost, naming the timeout", q, db.queueReads)
	}
	if !reflect.DeepEqual(f.Statements, counted.Statements) || !reflect.DeepEqual(f.IO, counted.IO) || len(f.LockWaits) != len(counted.LockWaits) ||
		!reflect.DeepEqual(f.QueueCountStatements, counted.QueueCountStatements) || f.Activity == nil || len(f.Activity.Samples) != len(counted.Activity.Samples) ||
		f.LockSamples == 0 || f.LockSampleFailures != 0 {
		t.Errorf("with the count lost, pg-statements wrote statements %+v, io %+v, lock waits %+v (%d samples, %d failed) and activity %+v; want the readings of the step whose count did not fail",
			f.Statements, f.IO, f.LockWaits, f.LockSamples, f.LockSampleFailures, f.Activity)
	}
}

// TestPGStatementsCountsTheQueuePastTheWindowUntilItsOwnEnd: with -queue-count-out, the first
// signal ends the window, and pg-statements.json, written then, holds the window's counts alone;
// the count goes on, and the second signal ends it, writing every count from the window's start to
// then, each later count past the window's end, with that end. Without the flag the first signal
// ends both, as it does on the base's control.
//
//nolint:paralleltest // it replaces the package hooks openPGStats (withFakePGStats) and pgStatementsSignals.
func TestPGStatementsCountsTheQueuePastTheWindowUntilItsOwnEnd(t *testing.T) {
	db := newFakePGStats()
	db.queueLength = 4
	withFakePGStats(t, db)
	sigs := withFakePGStatementsSignals(t)
	dir := t.TempDir()
	through := filepath.Join(dir, "queue-count.json")
	ended := make(chan error, 1)
	go func() {
		ended <- runPGStatements([]string{"-step", dir, "-pg-file", credentialFileAt(t, "pg-url", "postgres://u:p@127.0.0.1:5432/dispatch\n"),
			"-interval", "20ms", "-queue-count-out", through})
	}()
	counts := func() int {
		db.mu.Lock()
		defer db.mu.Unlock()
		return db.queueReads
	}
	testwait.Until(t, "the window's first count", func() (int, bool) { n := counts(); return n, n >= 1 })
	sigs <- syscall.SIGTERM
	window := testwait.Until(t, "pg-statements.json at the window's end", func() (pgStatementsOut, bool) {
		var f pgStatementsOut
		b, err := os.ReadFile(filepath.Join(dir, pgStatementsFileName))
		return f, err == nil && json.Unmarshal(b, &f) == nil
	})
	if q := window.QueueCount; q == nil || len(q.Seconds) == 0 || q.Seconds[len(q.Seconds)-1].At.After(window.EndedAt) {
		t.Fatalf("pg-statements.json's queue_count is %+v, want the window's counts alone, each before its end %s", q, window.EndedAt)
	}
	if _, err := os.Stat(through); err == nil {
		t.Fatalf("%s was written at the window's end, before the count's own end", through)
	}
	inWindow := len(window.QueueCount.Seconds)
	testwait.Until(t, "a count past the window's end", func() (int, bool) { n := counts(); return n, n > inWindow })
	sigs <- syscall.SIGTERM
	if err := testwait.Receive(t, "pg-statements to end at the count's end", ended); err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	var all pgQueueCountThrough
	b, err := os.ReadFile(through)
	if err != nil || json.Unmarshal(b, &all) != nil {
		t.Fatalf("no readable %s at the count's end: %v: %s", through, err, b)
	}
	if all.WindowEnd.IsZero() || !all.EndedAt.After(all.WindowEnd) || len(all.Seconds) <= inWindow ||
		!all.Seconds[len(all.Seconds)-1].At.After(all.WindowEnd) || !all.Seconds[0].At.Equal(window.QueueCount.Seconds[0].At) {
		t.Fatalf("%s is %s, want the window's %d counts and each later one past its end, with the window's end and the count's", through, b, inWindow)
	}

	db = newFakePGStats()
	withFakePGStats(t, db)
	sigs = withFakePGStatementsSignals(t)
	dir = t.TempDir()
	go func() {
		ended <- runPGStatements([]string{"-step", dir, "-pg-file", credentialFileAt(t, "pg-url", "postgres://u:p@127.0.0.1:5432/dispatch\n"), "-interval", "20ms"})
	}()
	testwait.Until(t, "the control's first count", func() (int, bool) { n := counts(); return n, n >= 1 })
	sigs <- syscall.SIGTERM
	if err := testwait.Receive(t, "pg-statements with no -queue-count-out to end at its window's end", ended); err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
}

func withFakePGStatementsSignals(t *testing.T) chan os.Signal {
	t.Helper()
	sigs := make(chan os.Signal, 2)
	was := pgStatementsSignals
	pgStatementsSignals = func() (<-chan os.Signal, func()) { return sigs, func() {} }
	t.Cleanup(func() { pgStatementsSignals = was })
	return sigs
}

// TestPGStatementsReadsTheMeaningGraphsAtBothEdges: with -meaning-graphs the watcher reads the
// meaning graphs at its -bound at the window's start, before the end edge's statement read, and
// again after it, and the file holds both readings as they were read; without it, it reads none
// and holds no meaning_graphs.
func TestPGStatementsReadsTheMeaningGraphsAtBothEdges(t *testing.T) {
	db := newFakePGStats()
	_, f, _, err := runPGStatementsAgainst(t, db, "-meaning-graphs", "-bound", fakeMeaningBoundsFlag, "-graph-kinds", fakeMeaningKindsFile(t))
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
	_, f, _, err := runPGStatementsAgainst(t, db, "-meaning-graphs", "-bound", fakeMeaningBoundsFlag, "-graph-kinds", fakeMeaningKindsFile(t))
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

func TestPGStatementsRequiresTheServerKindsRecord(t *testing.T) {
	db := newFakePGStats()
	_, _, _, err := runPGStatementsAgainst(t, db, "-meaning-graphs", "-bound", fakeMeaningBoundsFlag)
	if err == nil || !strings.Contains(err.Error(), "-graph-kinds") {
		t.Fatalf("pg-statements without the server kinds record returned %v", err)
	}
	if len(db.graphsAt) != 0 {
		t.Fatal("pg-statements read graph kinds without their source record")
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
	if ranked[0].QueryID != 1003 {
		t.Fatalf("the statement ranked first is queryid %d, want 1003 (the one that ran most in the window)", ranked[0].QueryID)
	}
	if ranked[0].TotalExecTimeIncrease != 89950 {
		t.Errorf("its increase is %g, want 90000 - 50 = 89950", ranked[0].TotalExecTimeIncrease)
	}
	for _, r := range ranked {
		if r.QueryID == 1001 && r.TotalExecTimeIncrease >= ranked[0].TotalExecTimeIncrease {
			t.Error("the cumulative-top statement ranks no higher than the one that ran most in the window")
		}
	}
	if !slices.ContainsFunc(ranked, func(r rankedStatement) bool { return r.QueryID == 1005 && r.TotalExecTimeIncrease == 300 }) {
		t.Error("a statement new in the window is counted from zero")
	}
	for _, r := range ranked {
		if r.QueryID == 1003 && (r.SharedBlkReadTimeIncrease != 29 || r.SharedBlksReadIncrease != 58) {
			t.Errorf("1003 read %d blocks in %g ms, want 58 in 29 ms", r.SharedBlksReadIncrease, r.SharedBlkReadTimeIncrease)
		}
		if r.QueryID == 1005 && r.SharedBlkReadTimeIncrease != 4.75 {
			t.Errorf("1005 read in %g ms, want 4.75 counted from zero", r.SharedBlkReadTimeIncrease)
		}
	}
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
	if ranked[0].TotalExecTimeIncrease != 50 || ranked[0].CallsIncrease != 8 || ranked[0].SharedBlkReadTimeIncrease != 7 {
		t.Errorf("increase total=%g calls=%d read time=%g, want 50, 8 and 7",
			ranked[0].TotalExecTimeIncrease, ranked[0].CallsIncrease, ranked[0].SharedBlkReadTimeIncrease)
	}
}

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

func fakeBlocks() (start, end pgBlocksReading) {
	heap := func(read, hits, size int64) relationBlocks {
		return relationBlocks{oid: 10, Table: "search_items", Part: blocksPartTable, ReadBytes: read, Hits: hits, SizeBytes: size}
	}
	index := func(oid uint32, name string, read int64) relationBlocks {
		return relationBlocks{oid: oid, Table: "search_items", Part: blocksPartIndex, Index: name, Method: "gin", ReadBytes: read, SizeBytes: 1 << 20}
	}
	start = pgBlocksReading{since: "a", statementsSince: "b", relations: []relationBlocks{heap(8192, 100, 1<<30), index(11, "words", 900*8192), index(12, "labels", 8192),
		{oid: 20, Table: "events", Part: blocksPartTable, ReadBytes: 8192, Hits: 1}}}
	end = pgBlocksReading{since: "a", statementsSince: "b", relations: []relationBlocks{heap(11*8192, 150, 2<<30), index(31, "words", 950*8192), index(12, "labels", 8192), index(32, "made", 3*8192),
		{oid: 20, Table: "events", Part: blocksPartTable, ReadBytes: 8192, Hits: 9}}}
	return start, end
}

// A rebuild of an index without a lock (reindex concurrently) gives the new index the old one's counts, so
// its difference from zero would be false. An index that is new in the window counts from zero.
func TestPGStatementsWritesTheBlocksThatEachRelationReadInTheWindow(t *testing.T) {
	db := newFakePGStats()
	start, end := fakeBlocks()
	db.blockReadings = []pgBlocksReading{start, end}
	const search, unnamed = `select count(*) from (select 1 from search_items s where s.project_key = $1)`, `update documents set body = $1`
	db.startStatements = append(db.startStatements, pgStatementReading{QueryID: 3, Calls: 1, TotalExecTime: 1, SharedBlksRead: 100, SharedBlkReadTime: 10, Query: search})
	db.endStatements = append(db.endStatements, pgStatementReading{QueryID: 3, Calls: 5, TotalExecTime: 2, SharedBlksRead: 500, SharedBlkReadTime: 210, Query: search},
		pgStatementReading{QueryID: 4, Calls: 1, TotalExecTime: 1, SharedBlksRead: 7, SharedBlkReadTime: 7, Query: unnamed})
	_, f, raw, err := runPGStatementsAgainst(t, db)
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	want := &pgBlocksRead{
		Relations: []relationBlocks{
			{Table: "search_items", Part: blocksPartTable, ReadBytes: 10 * 8192, Hits: 50, SizeBytes: 2 << 30},
			{Table: "search_items", Part: blocksPartIndex, Index: "made", Method: "gin", ReadBytes: 3 * 8192, SizeBytes: 1 << 20},
			{Table: "search_items", Part: blocksPartIndex, Index: "words", Method: "gin", SizeBytes: 1 << 20, Unread: "rebuilt in the window"},
			{Table: "search_items", Part: blocksPartIndex, Index: "labels", Method: "gin", SizeBytes: 1 << 20},
		},
		Statements: []statementBlocks{
			{QueryID: 3, Name: "search: keyword-count", Calls: 4, BlocksRead: 400, MsEachBlock: new(0.5)},
			{QueryID: 1, Calls: 1200, BlocksRead: 50, MsEachBlock: new(0.6)},
			{QueryID: 4, Calls: 1, BlocksRead: 7, MsEachBlock: new(1.0)},
		},
	}
	if !reflect.DeepEqual(f.BlocksRead, want) {
		got, _ := json.Marshal(f.BlocksRead)
		t.Errorf("blocks_read is %s, want %+v", got, want)
	}
	var doc struct {
		BlocksRead json.RawMessage `json:"blocks_read"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(doc.BlocksRead), "update documents") || strings.Contains(string(doc.BlocksRead), "events") {
		t.Errorf("blocks_read is %s, want no statement's text, and no table that read nothing and is not always shown", doc.BlocksRead)
	}
}

// Counts that began anew in the window have no difference: it is not read, never 0, and the rest of the file stands.
func TestPGStatementsReadsNoBlocksAcrossAResetOrAFailedReading(t *testing.T) {
	for name, c := range map[string]struct {
		edit                   func(start, end *pgBlocksReading, db *fakePGStats)
		relations, statements  string
		oneReading, ioNotTimed bool
	}{
		"the counts of the relations were reset": {edit: func(_, end *pgBlocksReading, _ *fakePGStats) { end.since = "c" },
			relations: "the database's counts began anew in the window: a restart or a reset"},
		"the counts of the statements were reset": {edit: func(_, end *pgBlocksReading, _ *fakePGStats) { end.statementsSince = "c" },
			statements: "the statements' counts began anew in the window: a reset"},
		"the end was not read": {oneReading: true,
			relations: "the window's end: canceling statement due to statement timeout", statements: "the window's end: canceling statement due to statement timeout"},
		"a lock held the size of a table": {edit: func(_, _ *pgBlocksReading, db *fakePGStats) { db.lastBlocksErr = errors.New("lock timeout") },
			relations: "the window's end: lock timeout"},
		"the time of a read was not counted": {ioNotTimed: true},
	} {
		t.Run(name, func(t *testing.T) {
			db := newFakePGStats()
			start, end := fakeBlocks()
			if c.edit != nil {
				c.edit(&start, &end, db)
			}
			if db.blockReadings = []pgBlocksReading{start, end}; c.oneReading {
				db.blockReadings = db.blockReadings[:1]
			}
			if c.ioNotTimed {
				db.timing = []bool{false, false}
			}
			_, f, _, err := runPGStatementsAgainst(t, db)
			if err != nil || len(f.Statements) != 2 {
				t.Fatalf("pg-statements gives %v and %d statements, want the rest of the file", err, len(f.Statements))
			}
			b := f.BlocksRead
			if b == nil || b.Unread != c.relations || b.StatementsUnread != c.statements || (len(b.Relations) == 0) != (c.relations != "") || (len(b.Statements) == 0) != (c.statements != "") {
				t.Fatalf("blocks_read is %+v, want the relations unread for %q and the statements for %q", b, c.relations, c.statements)
			}
			if c.ioNotTimed && b.Statements[0].MsEachBlock != nil {
				t.Errorf("a statement has the mean time %g with track_io_timing off, want none", *b.Statements[0].MsEachBlock)
			}
		})
	}
}
