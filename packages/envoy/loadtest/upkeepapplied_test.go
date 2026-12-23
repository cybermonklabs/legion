package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// upkeepAppliedIn runs loadgen upkeep-applied on a step whose dispatch.log holds log.
func upkeepAppliedIn(t *testing.T, log []byte) (upkeepAppliedReport, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, upkeepAppliedLog), log, 0o644); err != nil {
		t.Fatal(err)
	}
	var report upkeepAppliedReport
	err := runUpkeepApplied([]string{"-step", dir})
	if err == nil {
		if err := readJSONFile(filepath.Join(dir, upkeepAppliedFileName), &report); err != nil {
			t.Fatal(err)
		}
	}
	return report, err
}

// TestTheUpkeepAppliedReportSumsTheLogLines: the report counts the worker's applied lines of a
// step's log and sums their issue text marks, superseded marks and those marks' markdown bytes,
// passing over every other line; a log with no such line, a base step's, reports no batch; and a
// line that lacks a summed field is refused rather than summed as 0.
func TestTheUpkeepAppliedReportSumsTheLogLines(t *testing.T) {
	log, err := os.ReadFile(filepath.Join("testdata", "upkeep-applied.sample"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := upkeepAppliedIn(t, log)
	if err != nil {
		t.Fatalf("upkeep-applied: %v", err)
	}
	// The fixture's three applied lines: 14 + 2 + 96 issue text marks, 5 + 0 + 44 superseded,
	// 61322 + 0 + 1048576 bytes.
	want := upkeepAppliedReport{Log: upkeepAppliedLog, Batches: 3, IssueTextMarks: 112, SupersededMarks: 49, SupersededMarkdownBytes: 1109898}
	if got != want {
		t.Errorf("the report of the fixture is %+v, want %+v", got, want)
	}

	var base []byte
	for line := range strings.Lines(string(log)) {
		if !strings.Contains(line, upkeepAppliedMessage) {
			base = append(base, line...)
		}
	}
	if got, err := upkeepAppliedIn(t, base); err != nil || got != (upkeepAppliedReport{Log: upkeepAppliedLog}) {
		t.Errorf("a log with no applied line reports %+v (%v), want no batch", got, err)
	}

	older := `time=2026-12-04T13:20:01.240Z level=INFO msg="dispatch upkeep: applied" first_id=101 last_id=164 numeric_marks=41 issues=9 queued=7 satisfied=1 repairs=0 committed_at=2026-12-04T13:20:01.239Z` + "\n"
	if _, err := upkeepAppliedIn(t, []byte(older)); err == nil || !strings.Contains(err.Error(), "line 1 holds no whole issue_text_marks") {
		t.Errorf("an applied line with no issue_text_marks gave %v, want it refused by its line", err)
	}
}
