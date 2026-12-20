package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every read of a head runs the gave-up gap's query (record.go readGaveUp), so the run times it
// beside the step's own query and the view's reading covers both.

func writeExplain(t *testing.T, dir, name string, e Explain) {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheViewsReadingFailsOnASlowGaveUpGapQuery(t *testing.T) {
	dir := t.TempDir()
	writeExplain(t, dir, "explain-before.json", Explain{Runs: []float64{12}, MaxMillis: 12, Pass: true,
		GaveUp: &QueryTiming{Head: "simorg/repo-01 at abc", Runs: []float64{150}, MaxMillis: 150, Pass: false}})
	read := viewReading(dir)
	if read.Verdict != Fail {
		t.Errorf("a 150 ms gave-up gap query read %s, want %s", read.Verdict, Fail)
	}
	if !strings.Contains(read.Value, "150.0 ms") {
		t.Errorf("the value %q does not name the gave-up gap query's time", read.Value)
	}
}

func TestTheViewsReadingPassesWhenBothQueriesAreUnder100ms(t *testing.T) {
	dir := t.TempDir()
	writeExplain(t, dir, "explain-after.json", Explain{Runs: []float64{12}, MaxMillis: 12, Pass: true,
		GaveUp: &QueryTiming{Head: "simorg/repo-01 at abc", Runs: []float64{8}, MaxMillis: 8, Pass: true}})
	if read := viewReading(dir); read.Verdict != Pass {
		t.Errorf("both queries under 100 ms read %s, want %s: %s", read.Verdict, Pass, read.Value)
	}
}

func TestTheViewsReadingIsUnknownWithoutAGaveUpGapTiming(t *testing.T) {
	dir := t.TempDir()
	writeExplain(t, dir, "explain-after.json", Explain{Runs: []float64{12}, MaxMillis: 12, Pass: true})
	if read := viewReading(dir); read.Verdict != Unknown {
		t.Errorf("an explain file with no gave-up gap timing read %s, want %s", read.Verdict, Unknown)
	}
}
