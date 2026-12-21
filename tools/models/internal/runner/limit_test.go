package runner

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestModelLimitStopsCheckerAndReportsRemainingChecks(t *testing.T) {
	s, m := searchFixture(t)
	s.options.EnforceLimit = true
	m.Quint.Tests = []string{"model.qnt"}
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "reached", Kind: "witness"}, {Name: "race", Kind: "violate"}}
	m.Faults = []manifest.Fault{{Name: "no-guard", Violates: "mutex"}}
	d := m.Depths["ci"]
	d.Limit = "500ms"
	m.Depths["ci"] = d
	pidFile := filepath.Join(t.TempDir(), "pid")
	calls := 0
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		calls++
		if c.Args[1] != "typecheck" {
			t.Fatalf("another checker started: %v", c.Args)
		}
		c.Args = []string{"sh", "-c", `printf '%s\n' "$$" > "$1"; exec sleep 30`, "checker", pidFile}
		return checker.Capture(ctx, c)
	}
	model := selected(*m, "typecheck", "test", "simulate", "exhaustive")
	s.results.Models = []selection.Model{model}
	s.model(t.Context(), model, nil)
	if calls != 1 || s.results.ExitCode() != 1 {
		t.Fatalf("%d checker calls, rows: %v", calls, s.results.Rows)
	}
	transpiled, err := filepath.Glob(filepath.Join(s.work, "tla-*"))
	if err != nil || len(transpiled) != 0 {
		t.Fatalf("TLA+ transpiled after the deadline: %v (%v)", transpiled, err)
	}
	var simulate int
	for _, row := range s.results.Rows {
		if row.Stage == "test" && (row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Line(), "seed=none")) {
			t.Fatal(row.Line())
		}
		if row.Stage == "simulate" {
			if row.Fault == "" {
				simulate++
			}
			if row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Line(), "seed=none") {
				t.Fatal(row.Line())
			}
		}
	}
	if simulate != len(m.Properties) {
		t.Fatalf("simulate rows: %d, want %d", simulate, len(m.Properties))
	}
	pid, err := strconv.Atoi(strings.TrimSpace(contents(t, pidFile)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(-pid, 0); err != syscall.ESRCH {
		t.Fatalf("checker group %d still exists: %v", pid, err)
	}
	stdout := s.Stdout.(*bytes.Buffer).String()
	for _, row := range []string{"fixture typecheck", "fixture test", "fixture mutex simulate", "fixture mutex exhaustive", "fixture mutex fault no-guard exhaustive"} {
		if !strings.Contains(stdout, "NORESULT "+row+": reached the ci limit of 500ms") {
			t.Fatal(stdout)
		}
	}
	if !strings.Contains(s.results.Summary(), "wall time, ci limit 500ms).") || s.results.Interrupted {
		t.Fatal(s.results.Summary())
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := s.results.Write(path); err != nil {
		t.Fatal(err)
	}
	for _, event := range reportEvents(t, path) {
		if event.Test == "mutex" && (event.Action == "pass" || event.Action == "fail") {
			t.Fatalf("undecided property got a terminal event: %+v", event)
		}
	}
}

func TestModelLimitDuringTLCRunLeavesPropertyUndecided(t *testing.T) {
	s, m := searchFixture(t)
	depth := m.Depths["ci"]
	depth.Limit = "1s"
	m.Depths["ci"] = depth
	t.Setenv("MODELS_JAVA", "1")
	s.env["APALACHE_VERSION"], s.env["JAVA_HOME"] = "0.62.4", "/jre"
	s.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) { return s.env, nil }
	verified := false
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case isTranspile(c):
			return checker.Output{Text: transpiled}
		case c.Args[1] == "run":
			return checker.Output{Text: simOK}
		case isTLC(c):
			verified = true
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("TLC did not receive the model deadline")
			}
			<-ctx.Done()
			return checker.Output{Code: -1, Problem: ctx.Err().Error(), Elapsed: new(time.Second)}
		default:
			t.Fatalf("unexpected checker: %v", c.Args)
			return checker.Output{}
		}
	}
	reportPath, summaryPath := filepath.Join(s.work, "report.jsonl"), filepath.Join(s.work, "summary.md")
	status, err := s.Run(t.Context(), []selection.Model{selected(*m, "simulate", "exhaustive")},
		Options{Depth: "ci", EnforceLimit: true, Report: reportPath, Summary: summaryPath})
	if status != 1 || err != nil || !verified {
		t.Fatalf("status=%d, err=%v, TLC started=%v", status, err, verified)
	}
	if stdout := s.Stdout.(*bytes.Buffer).String(); !strings.Contains(stdout, "PASS fixture mutex simulate:") {
		t.Fatal(stdout)
	}
	for _, e := range reportEvents(t, reportPath) {
		if e.Package == "models:fixture" && e.Test == "mutex" && e.Action == "pass" {
			t.Errorf("mutex ends with pass, but its TLC run reached the model limit: %+v", e)
		}
	}
	summary := contents(t, summaryPath)
	if !strings.Contains(summary, "`fixture` / `mutex` (exhaustive): **NORESULT** — reached the ci limit of 1s") ||
		!strings.Contains(summary, "`fixture` / `mutex`: not decided by this run.") {
		t.Fatal(summary)
	}
}

func TestPostgresCheckNeedsDSNBeforeRunningGo(t *testing.T) {
	for _, key := range []string{"", "LEGION_TEST_PG_DSN", "DISPATCH_TEST_DATABASE_URL"} {
		t.Run("DSN="+key, func(t *testing.T) {
			s, m, stdout := fixture(t)
			m.GoTests[0].Postgres, m.GoTests[0].Run = true, "^TestComparison$"
			delete(s.env, "LEGION_TEST_PG_DSN")
			delete(s.env, "DISPATCH_TEST_DATABASE_URL")
			want := 1
			if key != "" {
				s.env[key], want = "test-dsn", 0
			} else {
				s.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) {
					t.Fatal("listed Go dependencies without a DSN")
					return nil, nil
				}
			}
			calls := 0
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				calls++
				if key == "" || c.Env[key] != "test-dsn" {
					t.Fatalf("Go called without the required DSN: %v", c.Args)
				}
				if c.Args[1] == "list" {
					return checker.Output{Text: goPackage + "\n"}
				}
				return checker.Output{Text: goEvents("TestComparison", "pass")}
			}
			for _, value := range []string{"unset", "empty"} {
				if value == "empty" {
					if key != "" {
						break
					}
					s.env["LEGION_TEST_PG_DSN"], s.env["DISPATCH_TEST_DATABASE_URL"] = "", ""
					stdout.Reset()
					s.results.Rows = nil
				}
				s.model(t.Context(), selected(m, "go-tests"), nil)
				if s.results.ExitCode() != want || (key == "" && !strings.Contains(stdout.String(), "NORESULT fixture agrees go-tests: PostgreSQL test requires LEGION_TEST_PG_DSN")) {
					t.Fatal(stdout.String())
				}
			}
			if key != "" && calls != 2 {
				t.Fatalf("Go called %d times, want list and test", calls)
			}
		})
	}
}
