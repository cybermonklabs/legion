package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOverlapBoundariesAndUnion(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows []processRow
		peak int
		busy int64
	}{
		{"empty", nil, 0, 0},
		{"adjacent", []processRow{{StartNS: 10, EndNS: 20}, {StartNS: 20, EndNS: 30}}, 1, 20},
		{"nested", []processRow{{StartNS: 10, EndNS: 40}, {StartNS: 15, EndNS: 25}, {StartNS: 20, EndNS: 30}}, 3, 30},
		{"gap", []processRow{{StartNS: 10, EndNS: 20}, {StartNS: 30, EndNS: 40}}, 1, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peak, busy, err := overlap(tc.rows)
			if err != nil || peak != tc.peak || busy != tc.busy {
				t.Fatalf("peak=%d busy=%d err=%v; want %d %d", peak, busy, err, tc.peak, tc.busy)
			}
		})
	}
	for _, row := range []processRow{{StartNS: 10, EndNS: 9}, {StartNS: 10, EndNS: 10}, {EndNS: 1}} {
		if _, _, err := overlap([]processRow{row}); err == nil {
			t.Fatalf("accepted invalid interval: %+v", row)
		}
	}
}

func recorded(path string, start, end int64) processRow {
	exit := 0
	return processRow{Path: path, Argv: []string{"/native/shellcheck", "--norc", "--severity=error", "--format=gcc", "--", path}, StartNS: start, EndNS: end, PID: 42, PeakRSSKiB: 1024, Exit: &exit}
}

func TestAggregateRetainsMissingCensoredAndDuplicate(t *testing.T) {
	files := []fileRecord{{Path: "done.sh"}, {Path: "missing.sh"}, {Path: "censored.sh"}, {Path: "duplicate.sh"}}
	done := recorded("done.sh", 10, 20)
	censored := recorded("censored.sh", 21, 0)
	censored.Exit = nil
	duplicate := recorded("duplicate.sh", 30, 40)
	starts := map[string]processRow{"done": done, "censored": censored, "dup1": duplicate, "dup2": duplicate}
	ends := map[string]processRow{"done": done, "dup1": duplicate, "dup2": duplicate}
	s := aggregate(files, starts, ends)
	if s.Complete || s.Completed != 1 || len(s.Missing) != 1 || s.Missing[0] != "missing.sh" || len(s.Censored) != 1 || s.Censored[0] != "censored.sh" || len(s.Problems) != 1 || !strings.Contains(s.Problems[0], "multiple calls") {
		t.Fatalf("lost incomplete population: %+v", s)
	}
	if s.PeakOverlap != 1 || s.BusyNS != 10 || s.LargestChildRSSKiB != done.PeakRSSKiB {
		t.Fatalf("incomplete calls entered measured totals: %+v", s)
	}
}

func TestAggregateRejectsUnpairedAndMismatchedRows(t *testing.T) {
	r := recorded("a.sh", 10, 20)
	mismatch := r
	mismatch.StartNS++
	s := aggregate([]fileRecord{{Path: "a.sh"}}, map[string]processRow{"a": r}, map[string]processRow{"a": mismatch, "orphan": r})
	if s.Complete || len(s.Problems) != 2 {
		t.Fatalf("corrupt pair accepted: %+v", s)
	}
	unexpected := recorded("outside.sh", 10, 20)
	s = aggregate([]fileRecord{{Path: "a.sh"}}, map[string]processRow{"outside": unexpected}, map[string]processRow{"outside": unexpected})
	if s.Complete || len(s.Missing) != 1 || len(s.Problems) != 1 {
		t.Fatalf("unexpected file replaced a required file: %+v", s)
	}
}

// A real tiny subprocess checks Linux wait usage, nonzero status and a signal;
// no repository shell population or ShellCheck default is exercised here.
func TestChildExitSignalAndRSS(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		exit         int
		signal       bool
	}{
		{"exit", "printf observed; exit 7", 7, false},
		{"signal", "kill -KILL $$", 137, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("SHELL_PROFILE_NATIVE", "/bin/sh")
			t.Setenv("SHELL_PROFILE_ROWS", dir)
			var stdout, stderr bytes.Buffer
			status := wrap([]string{"-c", tc.script}, &stdout, &stderr)
			if status != tc.exit {
				t.Fatalf("status=%d, want %d; stderr=%s", status, tc.exit, stderr.String())
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var start, end processRow
			for _, entry := range entries {
				row := &start
				if strings.HasSuffix(entry.Name(), ".end.json") {
					row = &end
				}
				if err := readJSON(filepath.Join(dir, entry.Name()), row); err != nil {
					t.Fatal(err)
				}
			}
			if len(entries) != 2 || start.StartNS != end.StartNS || end.EndNS <= start.StartNS || end.ElapsedNS <= 0 || end.PeakRSSKiB <= 0 || end.PID <= 0 || end.Exit == nil || *end.Exit != tc.exit || (end.Signal != "") != tc.signal {
				t.Fatalf("invalid real child records: start=%+v end=%+v", start, end)
			}
			if !tc.signal && stdout.String() != "observed" {
				t.Fatalf("lost native output: %q", stdout.String())
			}
		})
	}
}
