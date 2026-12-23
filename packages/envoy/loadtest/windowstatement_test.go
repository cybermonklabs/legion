package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The pg-statements-window-*.sample fixtures are the collector's own files, reduced as
// jq '{reset: .reset, kept: {window: .kept.window}}' reduces a step's pg-statements.json. They were
// captured before a comparison ran, from loadgen pg-statements of this tree with
// -keep window='insert into embedding_window_states' on the pgserver 16.2 Postgres this stack ran
// before its native PostgreSQL 18, with pg_stat_statements built from PostgreSQL 16.2's source and
// preloaded, over statements shaped like each build's write of an owner's windows (refs/blocks.go
// at main and at the head) on stand-in tables: base and head each from a reset that worked, and
// reset-failed right after the head's, by a role with pg_read_all_stats whose reset the server
// refused (permission denied, SQLSTATE 42501), so its counters hold the head's calls.

// windowStatementIn runs loadgen window-statement on the step directory dir and reads what it wrote.
func windowStatementIn(t *testing.T, dir string) windowStatementReport {
	t.Helper()
	if err := runWindowStatement([]string{"-step", dir}); err != nil {
		t.Fatalf("window-statement: %v", err)
	}
	var report windowStatementReport
	if err := readJSONFile(filepath.Join(dir, windowStatementFileName), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

// stepHolding is a step directory holding name with content.
func stepHolding(t *testing.T, name string, content []byte) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestTheWindowStatementReportSumsItsRows: where the collector's reset worked, the calls and the
// total are the sums over the kept rows and the mean is the total over the calls; a file that
// keeps no row reports no call and no mean; after a failed reset, a stack with no
// pg_stat_statements, or a collector that kept nothing under kept.window, the step has no figure;
// and a comparison step whose collector wrote neither its file nor its refusal fails.
func TestTheWindowStatementReportSumsItsRows(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		// The sums of the fixture's two kept rows.
		calls   int64
		totalMs float64
	}{
		{"pg-statements-window-base.sample", 24 + 12, 7.25866 + 1.6696619999999998},
		{"pg-statements-window-head.sample", 24 + 12, 6.021808 + 1.121959},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			fixture, err := os.ReadFile(filepath.Join("testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			r := windowStatementIn(t, stepHolding(t, pgStatementsFileName, fixture))
			if !r.Measured || !r.Extension || r.Rows != 2 || r.Reason != "" || r.Source != pgStatementsFileName {
				t.Fatalf("the report is %+v, want the two kept rows measured", r)
			}
			if r.Calls == nil || *r.Calls != tc.calls || r.TotalMs == nil || math.Abs(*r.TotalMs-tc.totalMs) > 1e-9 {
				t.Errorf("the report gives %v calls and %v ms, want %d calls and %g ms", r.Calls, r.TotalMs, tc.calls, tc.totalMs)
			}
			if r.MeanMs == nil || math.Abs(*r.MeanMs-tc.totalMs/float64(tc.calls)) > 1e-12 {
				t.Errorf("the report's mean is %v ms, want the total over the calls, %g ms", r.MeanMs, tc.totalMs/float64(tc.calls))
			}
		})
	}

	t.Run("a reset that failed", func(t *testing.T) {
		fixture, err := os.ReadFile(filepath.Join("testdata", "pg-statements-window-reset-failed.sample"))
		if err != nil {
			t.Fatal(err)
		}
		r := windowStatementIn(t, stepHolding(t, pgStatementsFileName, fixture))
		if r.Measured || !r.Extension || r.Calls != nil || r.TotalMs != nil || r.MeanMs != nil {
			t.Fatalf("the report is %+v, want no figure from counters a failed reset left", r)
		}
		if !strings.Contains(r.Reason, "the measurement is unavailable for this step") ||
			!strings.Contains(r.Reason, "permission denied for function pg_stat_statements_reset") {
			t.Errorf("the report's reason is %q, want the measurement unavailable with the reset's error", r.Reason)
		}
	})

	t.Run("no kept row", func(t *testing.T) {
		r := windowStatementIn(t, stepHolding(t, pgStatementsFileName, []byte(`{"reset":{"ok":true},"kept":{"window":[]}}`)))
		if !r.Measured || r.Rows != 0 || r.Calls == nil || *r.Calls != 0 || r.TotalMs == nil || *r.TotalMs != 0 || r.MeanMs != nil {
			t.Errorf("the report is %+v, want no call and no mean", r)
		}
	})

	t.Run("a stack with no pg_stat_statements", func(t *testing.T) {
		const line = "loadgen pg-statements: the database dispatch has no pg_stat_statements extension, so this step has no slowest statements to record"
		r := windowStatementIn(t, stepHolding(t, pgStatementsRefusedFileName,
			[]byte(`{"exit_status":3,"first_line":"`+line+`"}`)))
		if r.Measured || r.Extension || r.Calls != nil || r.MeanMs != nil || r.Source != pgStatementsRefusedFileName {
			t.Fatalf("the report is %+v, want no extension and no figure", r)
		}
		if !strings.Contains(r.Reason, "the stack had no pg_stat_statements") || !strings.Contains(r.Reason, line) {
			t.Errorf("the report's reason is %q, want no pg_stat_statements and the collector's refusal", r.Reason)
		}
	})

	for _, tc := range []struct {
		name, file, content, want string
	}{
		{"neither file", "", "", "holds neither pg-statements.json nor pg-statements-refused.json"},
		{"no -keep window", pgStatementsFileName, `{"reset":{"ok":true},"kept":{}}`, "keeps nothing under kept.window"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.file != "" {
				dir = stepHolding(t, tc.file, []byte(tc.content))
			}
			err := runWindowStatement([]string{"-step", dir})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("window-statement on a step with %s: want an error naming %q, got %v", tc.name, tc.want, err)
			}
			if _, statErr := os.Stat(filepath.Join(dir, windowStatementFileName)); statErr == nil {
				t.Errorf("a failed window-statement wrote %s", windowStatementFileName)
			}
		})
	}
}

// TestAComparisonStepReportsTheWindowStatement reads a head comparison step that a fresh stack ran:
// stack.sh start preloaded pg_stat_statements on the native PostgreSQL 18, and run-step.sh
// ran the step under LOADTEST_COMPARISON_REPORTS=1 with --window-end-burst 20.
// LOADTEST_COMPARISON_STEP names that step's directory, such as one of the comparison Job's head-N
// archives unpacked; the test needs no stack itself, which is why it runs only where one ran. The
// collector found the extension at 1.12, the default version PostgreSQL 18 ships, and kept the
// window statement, the step recorded no refusal, and its report gives the window statement's calls
// and mean.
func TestAComparisonStepReportsTheWindowStatement(t *testing.T) {
	dir := os.Getenv("LOADTEST_COMPARISON_STEP")
	if dir == "" {
		t.Skip("LOADTEST_COMPARISON_STEP is not set")
	}
	var f pgStatementsOut
	if err := readJSONFile(filepath.Join(dir, pgStatementsFileName), &f); err != nil {
		t.Fatalf("the step's collector left no file: %v", err)
	}
	if f.ExtensionVersion != "1.12" {
		t.Errorf("the step's collector read %s %q, want the 1.12 PostgreSQL 18 ships", pgStatementsExtension, f.ExtensionVersion)
	}
	kept := f.Kept[windowStatementKeep]
	if len(kept) == 0 {
		t.Errorf("the step's collector kept no statement under kept.%s", windowStatementKeep)
	}
	for _, row := range kept {
		if !strings.Contains(row.Query, "insert into embedding_window_states") {
			t.Errorf("kept.%s holds %q, which is not the window statement", windowStatementKeep, row.Query)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, pgStatementsRefusedFileName)); err == nil {
		t.Errorf("the step recorded %s on a stack that preloads the library", pgStatementsRefusedFileName)
	}
	var r windowStatementReport
	if err := readJSONFile(filepath.Join(dir, windowStatementFileName), &r); err != nil {
		t.Fatalf("the step left no window statement report: %v", err)
	}
	if !r.Measured || r.Calls == nil || *r.Calls <= 0 || r.MeanMs == nil {
		t.Errorf("the step's window statement report is %+v, want calls above 0 and a mean", r)
	}
}
