package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"
)

func TestTheEnqueueLagCountsAnOwedWriteWithNoRowAsAMiss(t *testing.T) {
	t.Parallel()
	var f struct {
		Through  time.Time
		Writes   []replayWitness
		Receipts []replayReceipt
	}
	if err := readJSONFile("testdata/replay-enqueue.fixture.json", &f); err != nil {
		t.Fatal(err)
	}
	check := func(misses int) {
		t.Helper()
		got, err := measureReplayEnqueueLag(f.Writes, f.Receipts, f.Through)
		if err != nil || !got.Available || got.Owed != 2 || got.Misses != misses ||
			got.P95 == nil || got.P99 == nil || *got.P95 != 1.25 || *got.P99 != 1.25 {
			t.Fatalf("enqueue lag = %+v, error = %v; want two owed, %d missed, p95 and p99 both 1.25 s", got, err, misses)
		}
	}
	check(1)
	late := f.Through.Add(time.Microsecond)
	f.Receipts = append(f.Receipts, replayReceipt{Key: f.Writes[2].Key, Commit: &late})
	check(1)
	late = f.Through
	check(0)
}

type replayCounterFixture struct {
	rows [][]json.RawMessage
	at   int
}

func (f *replayCounterFixture) Next() bool {
	f.at++
	return f.at <= len(f.rows)
}

func (f *replayCounterFixture) Scan(dst ...any) error {
	row := f.rows[f.at-1]
	if len(dst) != len(row) {
		return fmt.Errorf("counter row has %d columns, reader takes %d", len(row), len(dst))
	}
	for i, d := range dst {
		if err := json.Unmarshal(row[i], d); err != nil {
			return err
		}
	}
	return nil
}

func (*replayCounterFixture) Err() error { return nil }

func TestReplayPGCountersReadsTablesAndSizes(t *testing.T) {
	t.Parallel()
	var rows [][]json.RawMessage
	if err := readJSONFile("testdata/replay-pg-counters.fixture.json", &rows); err != nil {
		t.Fatal(err)
	}
	got, err := readReplayPGCounterRows(&replayCounterFixture{rows: rows}, "end")
	if err != nil {
		t.Fatal(err)
	}
	emb := got.Relations["embeddings"]
	if got.Phase != "end" || len(got.Relations) != 4 || emb.LiveRows != 4 || emb.DeadRows != 5 ||
		emb.Inserted != 6 || emb.Updated != 12 || emb.HOTUpdated != 9 || emb.HeapBytes != 8192 ||
		emb.TOASTBytes != 32768 || emb.IndexBytes != 24576 || emb.TotalBytes != 73728 {
		t.Fatalf("end reading: %+v", got)
	}
	ages := got.Relations["search_upkeep_window_ages"]
	if ages.HeapPerLiveRow == nil || *ages.HeapPerLiveRow != 1024 || ages.ModelIndexBytes == nil || *ages.ModelIndexBytes != 16384 {
		t.Fatalf("age sizes: %+v", ages)
	}
	if got.Relations["search_upkeep_marks"].HeapPerLiveRow != nil {
		t.Fatal("a table with no live rows has no per-row size")
	}
	base, err := readReplayPGCounterRows(&replayCounterFixture{rows: rows[:1]}, "start")
	if err != nil || base.Phase != "start" || len(base.Relations) != 1 {
		t.Fatalf("base reading: %+v, error %v; want embeddings alone", base, err)
	}
}

func TestReplaySucceededIDsTrackCompletedActions(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/failed" {
			w.WriteHeader(http.StatusConflict)
		}
	}))
	defer srv.Close()
	rr := &replayRun{}
	var recs collector[reqRec]
	for _, action := range []struct {
		event int64
		index int
		path  string
	}{
		{42, 1, "/ok"}, {8, 1, "/ok"}, {42, 0, "/failed"}, {8, 0, "/ok"},
	} {
		rr.do(t.Context(), srv.URL, "fixture", &replayAction{EventID: action.event, Index: action.index, Stages: [][]*replayReq{{{Method: http.MethodGet, Path: action.path}}}}, time.Now(), &recs)
	}
	b, err := os.ReadFile("testdata/replay-succeeded.fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	var ids []replayActionID
	if err := json.Unmarshal(b, &ids); err != nil {
		t.Fatal(err)
	}
	got := readReplaySucceeded(rr.succeeded)
	if want := fmt.Sprintf("%x", sha256.Sum256(bytes.TrimSpace(b))); !slices.Equal(got.IDs, ids) || got.SHA256 != want {
		t.Fatalf("succeeded = %+v, want %v and digest %s", got, ids, want)
	}
}

func TestTheUsageWriterReportsOutputFailures(t *testing.T) {
	t.Parallel()
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	fs.String("step", "", "step directory")
	file, err := os.CreateTemp(t.TempDir(), "usage")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	fs.SetOutput(file)
	if err := writeFlagUsage(fs, ""); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("writing usage to a closed file returned %v, want os.ErrClosed", err)
	}
}
