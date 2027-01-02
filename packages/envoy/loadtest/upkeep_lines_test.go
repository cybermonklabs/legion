package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeUpkeepLog(t *testing.T, path string, lines ...string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func runUpkeepLines(t *testing.T, logs ...string) upkeepSummaryRead {
	t.Helper()
	out := filepath.Join(t.TempDir(), "index-upkeep.json")
	var stdout, stderr bytes.Buffer
	if code, _ := runLoadgen(append([]string{"upkeep-lines", "-out", out}, logs...), &stdout, &stderr); code != 0 {
		t.Fatalf("upkeep-lines exited %d: %s", code, &stderr)
	}
	var s upkeepSummaryRead
	b, err := os.ReadFile(out)
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err != nil {
		t.Fatalf("upkeep-lines wrote %s: %v", b, err)
	}
	return s
}

type upkeepSummaryRead struct {
	Logs             int      `json:"logs"`
	Pods             []string `json:"pods"`
	LoopStartedPods  []string `json:"loop_started_pods"`
	RebuilderStarted bool     `json:"rebuilder_started"`
	Started          []struct {
		Pod, Table, Statement, Index string
	} `json:"started"`
	Rebuilds []struct {
		Pod, Table, Index, Outcome string
	} `json:"rebuilds"`
	Refused map[string]struct {
		Count int               `json:"count"`
		Last  map[string]string `json:"last"`
	} `json:"refused"`
	NoGaugePods []string `json:"no_gauge_pods"`
	Gauge       struct {
		State        string            `json:"state"`
		At           string            `json:"at"`
		Reading      map[string]string `json:"reading"`
		FailingSince string            `json:"failing_since"`
		LastError    string            `json:"last_error"`
	} `json:"gauge"`
}

// A run whose pods started the upkeep loop but logged only that it has no gauge, or that the gauge
// fails, with refusals, records that the rebuilder never started, each refusal by its guard with
// its last reading, and the gauge never read or failing since its first pass.
func TestUpkeepLinesRecordsARebuilderThatNeverStarted(t *testing.T) {
	dir := t.TempDir()
	start := `{"time":"2026-12-22T10:00:00Z","level":"INFO","msg":"dispatch: starting the index upkeep"}`
	noGauge := `{"time":"2026-12-22T10:00:01Z","level":"INFO","msg":"dispatch: index upkeep has no gauge; it starts no rebuild"}`
	s := runUpkeepLines(t,
		writeUpkeepLog(t, filepath.Join(dir, "shape", "final-metrics-dispatch-a.log"), start, noGauge),
		writeUpkeepLog(t, filepath.Join(dir, "shape", "after-dispatch-b.log"), start, noGauge))
	if s.Logs != 2 || !slices.Equal(s.LoopStartedPods, []string{"dispatch-a", "dispatch-b"}) || s.RebuilderStarted || len(s.Started) != 0 ||
		!slices.Equal(s.NoGaugePods, []string{"dispatch-a", "dispatch-b"}) || s.Gauge.State != "never_read" {
		t.Errorf("with no gauge the summary is %+v, want both pods' loops started, no rebuilder, both pods with no gauge and the gauge never read", s)
	}
	failing := runUpkeepLines(t, writeUpkeepLog(t, filepath.Join(dir, "shape", "final-metrics-dispatch-c.log"), start,
		`time=2026-12-22T10:01:00Z level=INFO msg="dispatch: index upkeep refused" table=public.meaning_vectors_p_acme statement=rebuild index=public.meaning_vectors_p_acme_issue_hnsw guard=gauge error="no core count"`,
		`time=2026-12-22T10:02:00Z level=INFO msg="dispatch: index upkeep refused" table=public.meaning_vectors_p_acme statement=rebuild index=public.meaning_vectors_p_acme_issue_hnsw guard=gauge error="still no core count"`,
		`time=2026-12-22T11:00:00Z level=WARN msg="dispatch: database gauge failing" gauge=example-project:us-west1:x last_error="its tier names no core count" never_answered=true first_pass_at=2026-12-22T10:00:30Z failing_after=1h0m0s`))
	refused := failing.Refused["gauge"]
	if failing.RebuilderStarted || len(failing.Started) != 0 || refused.Count != 2 || refused.Last["error"] != "still no core count" ||
		failing.Gauge.State != "failing" || failing.Gauge.FailingSince != "2026-12-22T10:00:30Z" || failing.Gauge.LastError != "its tier names no core count" {
		t.Errorf("with a failing gauge the summary is %+v, want no rebuilder, two refusals by the gauge with the last one's reading, and the gauge failing since its first pass", failing)
	}
}

// Started and rebuild lines are each recorded once with the table and graph they name, though a
// pod's log is followed again in a later step, and the gauge's last good reading is the latest line
// that carries one.
func TestUpkeepLinesRecordsTheStatementsStartedAndTheRebuildsEnded(t *testing.T) {
	dir := t.TempDir()
	lines := []string{`{"time":"2026-12-22T10:00:00Z","level":"INFO","msg":"dispatch: starting the index upkeep"}`,
		`{"time":"2026-12-22T10:05:00Z","level":"INFO","msg":"dispatch: index upkeep started","table":"public.meaning_vectors_p_acme","statement":"rebuild","index":"public.meaning_vectors_p_acme_issue_hnsw","busy_cores":3.5,"current_cores":48,"free_bytes":1000}`,
		`{"time":"2026-12-22T10:20:00Z","level":"INFO","msg":"dispatch: index upkeep rebuild","table":"public.meaning_vectors_p_acme","index":"public.meaning_vectors_p_acme_issue_hnsw","outcome":"completed"}`,
		`{"time":"2026-12-22T10:21:00Z","level":"INFO","msg":"dispatch: index upkeep started","table":"public.meaning_vectors_p_acme","statement":"cleanup","busy_cores":2,"current_cores":48}`}
	s := runUpkeepLines(t, writeUpkeepLog(t, filepath.Join(dir, "shape", "final-metrics-dispatch-a.log"), lines...),
		writeUpkeepLog(t, filepath.Join(dir, "headroom-1.2", "final-metrics-dispatch-a.log"), lines...))
	switch {
	case !s.RebuilderStarted || !slices.Equal(s.LoopStartedPods, []string{"dispatch-a"}) || len(s.Started) != 2 || len(s.Rebuilds) != 1:
		t.Errorf("the summary is %+v, want the rebuilder started, one pod's loop, two statements started and one rebuild, each once", s)
	case s.Started[0].Table != "public.meaning_vectors_p_acme" || s.Started[0].Index != "public.meaning_vectors_p_acme_issue_hnsw" || s.Started[1].Statement != "cleanup":
		t.Errorf("the statements started are %+v, want the rebuild of the acme issue graph, then the cleanup", s.Started)
	case s.Rebuilds[0].Outcome != "completed" || s.Rebuilds[0].Index != "public.meaning_vectors_p_acme_issue_hnsw":
		t.Errorf("the rebuilds are %+v, want the acme issue graph's, completed", s.Rebuilds)
	case s.Gauge.State != "read" || s.Gauge.At != "2026-12-22T10:21:00Z" || s.Gauge.Reading["busy_cores"] != "2" || s.Gauge.Reading["current_cores"] != "48":
		t.Errorf("the gauge is %+v, want read at the cleanup's start with its busy and current cores", s.Gauge)
	}
}

// TestTheCoveragePassesOfARunAreReadAroundItsMeasuredHour reads each pass that counts its repairs once,
// from JSON and logfmt logs, and sums them at the start and the end of the hour. A pass line without the
// count is none, and a record made before the passes were read says nothing of them.
func TestTheCoveragePassesOfARunAreReadAroundItsMeasuredHour(t *testing.T) {
	dir := t.TempDir()
	pass := func(at, repaired string) string {
		return `{"time":"2026-12-30T` + at + `Z","level":"INFO","msg":"dispatch embedqueue: coverage pass","identity":"m","repaired":` + repaired + `}`
	}
	first := writeUpkeepLog(t, filepath.Join(dir, "a", "final-metrics-worker-1.log"), pass("09:50:00", "40"), pass("10:10:00", "2"),
		`{"time":"2026-12-30T10:11:00Z","level":"WARN","msg":"dispatch embedqueue: coverage pass left other identities' vectors and dead rows in place","vectors":7}`)
	again := writeUpkeepLog(t, filepath.Join(dir, "b", "final-metrics-worker-1.log"), pass("10:10:00", "2"),
		`time=2026-12-30T10:20:00Z level=INFO msg="dispatch embedqueue: coverage pass; the search coverage counts are not filled yet, so it reports no coverage" repaired=1`,
		pass("11:00:00", "9"))
	s, err := summarizeUpkeep([]string{first, again})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.CoveragePasses) != 4 {
		t.Fatalf("the logs hold the passes %+v, want four", s.CoveragePasses)
	}
	hour := reportWindow{From: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC)}
	h := upkeepInHour(&shapeIndexUpkeep{InBuild: true, Passes: s.CoveragePasses}, hour)
	if want := (shapeRepairs{AtStart: 40, InHour: 3, AtEnd: 43, Passes: 2}); h.Repairs == nil || *h.Repairs != want {
		t.Errorf("the hour's repairs are %+v, want %+v", h.Repairs, want)
	}
	if !strings.Contains(h.Says, "repaired 40 issues' hashes at the hour's start and 43 at its end") || !strings.Contains(h.Says, shapeRepairsMean) {
		t.Errorf("the hour says %q, want both numbers and what they mean", h.Says)
	}
	if h := upkeepInHour(&shapeIndexUpkeep{InBuild: true, Passes: []coveragePass{}}, hour); h.Repairs == nil || h.Repairs.AtEnd != 0 || strings.Contains(h.Says, shapeRepairsMean) {
		t.Errorf("an hour with no pass says %q of %+v, want 0 and no meaning", h.Says, h.Repairs)
	}
	if h := upkeepInHour(&shapeIndexUpkeep{InBuild: true}, hour); h.Repairs != nil || strings.Contains(h.Says, "coverage passes") {
		t.Errorf("a record made before the passes were read says %q", h.Says)
	}
}
