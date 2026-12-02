package main

import (
	"bytes"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchStampsFixture holds the stamp lines of a Dispatch process booted with
// DISPATCH_SEARCH_STAMPS=on; its header says how they were captured.
const searchStampsFixture = "testdata/search-stamps-2026-12-02.txt"

// writeStampLog writes the stamps each logs into a log file of its own, as the server writes them:
// store.LogSearchStamp through slog's text handler, cmd/dispatch's.
func writeStampLog(t *testing.T, each func(logger *slog.Logger)) string {
	t.Helper()
	var logged bytes.Buffer
	each(slog.New(slog.NewTextHandler(&logged, nil)))
	path := filepath.Join(t.TempDir(), "dispatch.log")
	if err := os.WriteFile(path, logged.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A write the worker never took is a miss at the run's end and at the drain's end alike, and one
// it took after the run's end but before the drain's is a miss at the run's end alone: of three
// writes, the one taken 100 ms after its commit is no miss, the one taken 2 s after it is a miss
// at the run's end 1 s in, and the one never taken is a miss at both. The lag is over the writes
// taken by the drain's end, from each one's commit to its earliest taken stamp. A `keyword` mark
// the worker took and an event no committed stamp names are counted apart, and neither is a write.
func TestSearchLagCountsAWriteTheIndexNeverTookAsAMiss(t *testing.T) {
	start := time.Date(2026, 12, 2, 21, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	const document, comment, ask = "4ede2c3a-9941-4f6c-9275-e26b744d263e", "d52ee9f2-dc4d-4090-a586-1a4731a987ee", "3e46035d-5566-419c-b249-7345fef58df9"
	path := writeStampLog(t, func(logger *slog.Logger) {
		committed, taken := store.SearchStampCommittedLine, store.SearchStampTakenLine
		store.LogSearchStamp(logger, committed, "issue", "CAPT-1", store.SearchStampEvent, 1, at(0))
		store.LogSearchStamp(logger, committed, "document", document, store.SearchStampEvent, 2, at(10))
		store.LogSearchStamp(logger, committed, "comment", comment, store.SearchStampEvent, 3, at(20))
		store.LogSearchStamp(logger, taken, "issue", "CAPT-1", store.SearchStampEvent, 1, at(100))
		// A second take of the same write, as a refill after a reset of the log takes it again.
		store.LogSearchStamp(logger, taken, "issue", "CAPT-1", store.SearchStampEvent, 1, at(3000))
		store.LogSearchStamp(logger, taken, "document", document, store.SearchStampEvent, 2, at(2000))
		store.LogSearchStamp(logger, taken, "ask", ask, store.SearchStampMark, 9, at(2100))
		store.LogSearchStamp(logger, taken, "issue", "CAPT-2", store.SearchStampEvent, 4, at(2200))
	})
	stamps, err := readSearchStamps([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	if !stamps.last.Equal(at(3000)) {
		t.Errorf("the latest stamp is %s, want %s", stamps.last, at(3000))
	}
	lag := measureSearchLag(stamps, at(1000), at(5000))
	if lag.writes != 3 || lag.missedByRunEnd != 2 || lag.missedByDrainEnd != 1 {
		t.Errorf("writes %d, missed by the run's end %d and by the drain's end %d, want 3, 2 and 1", lag.writes, lag.missedByRunEnd, lag.missedByDrainEnd)
	}
	if want := []float64{100, 1990}; !slices.Equal(lag.lagMS, want) {
		t.Errorf("lags %v ms, want %v", lag.lagMS, want)
	}
	if lag.marksTaken != 1 || lag.takenAlone != 1 {
		t.Errorf("marks taken %d and events taken alone %d, want 1 and 1", lag.marksTaken, lag.takenAlone)
	}
	var printed strings.Builder
	lag.print(&printed)
	for _, want := range []string{
		"writes: 3\n",
		"missed by the run's end (2026-12-02T21:00:01Z): 2\n",
		"missed by the drain's end (2026-12-02T21:00:05Z): 1\n",
		"over the 2 writes taken: p50 100.0, p95 100.0, p99 100.0\n",
	} {
		if !strings.Contains(printed.String(), want) {
			t.Errorf("search-lag printed\n%s\nwant a line holding %q", printed.String(), want)
		}
	}
}

// The fixture's lines are what a Dispatch process writes: each holds the keys a stamp the server
// logs now holds, and search-lag joins every write it names, issues, their primary documents, a
// comment, a document upload and an ask among them, to the worker's stamp, none missed by the
// drain's end.
func TestSearchLagReadsTheLinesTheServerWrites(t *testing.T) {
	var fixtureKeys []string
	if err := readServerLog([]string{searchStampsFixture}, searchStampMarker, func(fields map[string]string) error {
		if fixtureKeys == nil {
			fixtureKeys = slices.Sorted(maps.Keys(fields))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var nowKeys []string
	if err := readServerLog([]string{writeStampLog(t, func(logger *slog.Logger) {
		store.LogSearchStamp(logger, store.SearchStampCommittedLine, "issue", "CAPT-1", store.SearchStampEvent, 2, time.Now())
	})}, searchStampMarker, func(fields map[string]string) error {
		nowKeys = slices.Sorted(maps.Keys(fields))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if fixtureKeys == nil || !slices.Equal(fixtureKeys, nowKeys) {
		t.Fatalf("the fixture's first stamp holds the keys %v, and a stamp the server logs now %v", fixtureKeys, nowKeys)
	}

	stamps, err := readSearchStamps([]string{searchStampsFixture})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for key := range stamps.committed {
		kinds[key.kind]++
	}
	if want := map[string]int{"issue": 6, "document": 6, "comment": 2, "ask": 1}; !maps.Equal(kinds, want) {
		t.Errorf("the fixture's writes by kind are %v, want %v", kinds, want)
	}
	lag := measureSearchLag(stamps, stamps.last, stamps.last)
	if lag.writes != 15 || lag.missedByDrainEnd != 0 || len(lag.lagMS) != 15 || lag.marksTaken != 0 || lag.takenAlone != 0 {
		t.Errorf("the fixture reads as %d writes, %d missed by the drain's end, %d lags, %d marks and %d events taken alone, want 15, 0, 15, 0 and 0",
			lag.writes, lag.missedByDrainEnd, len(lag.lagMS), lag.marksTaken, lag.takenAlone)
	}
	if lag.lagMS[0] <= 0 {
		t.Errorf("the fixture's shortest lag is %v ms, want a take after its commit", lag.lagMS[0])
	}
}
