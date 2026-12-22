package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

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

func TestModelDeadlineReportsOnlyUsedQuintSeeds(t *testing.T) {
	for _, stage := range []struct{ name, command string }{{"simulate", "run"}, {"test", "test"}} {
		for _, started := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/started=%t", stage.name, started), func(t *testing.T) {
				s, m := searchFixture(t)
				depth := m.Depths["ci"]
				cause := &modelLimit{"ci", "1s"}
				ctx, cancel := context.WithDeadlineCause(t.Context(), time.Now().Add(time.Second), cause)
				defer cancel()
				called := false
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					called = true
					if c.Args[1] != stage.command || !slices.Contains(c.Args, "--seed="+depth.Simulate.Seed) {
						t.Fatalf("unexpected checker command: %v", c.Args)
					}
					if _, ok := ctx.Deadline(); !ok {
						t.Fatal("checker did not receive the model deadline")
					}
					<-ctx.Done()
					out := checker.Output{Code: -1, Problem: ctx.Err().Error()}
					if started {
						out.Elapsed = new(time.Second)
					}
					return out
				}
				var err error
				if stage.name == "simulate" {
					err = s.searchStages(ctx, selected(*m, "simulate"), depth)
				} else {
					err = s.quintTest(ctx, *m, depth)
				}
				rows := s.results.Rows
				if err != nil || !called || len(rows) != 1 {
					t.Fatalf("error = %v, checker called = %t, rows = %v", err, called, rows)
				}
				want := "none"
				if started {
					want = depth.Simulate.Seed
				}
				row := rows[0]
				if row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != cause.Error() ||
					!strings.Contains(row.Line(), "; seed="+want+";") {
					t.Fatalf("want NORESULT for the model limit with seed=%s, got %s", want, row.Line())
				}
			})
		}
	}
}

func TestGoDependencyListingUsesModelDeadline(t *testing.T) {
	s, m, stdout := fixture(t)
	s.options.EnforceLimit = true
	m.Depths["ci"] = manifest.Depth{Limit: "50ms"}
	s.Packages = func(ctx context.Context, _ manifest.GoTest) (map[string][]string, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("dependency listing has no model deadline")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.Capture = func(context.Context, checker.Command) checker.Output {
		t.Fatal("checker started after dependency listing hit the model limit")
		return checker.Output{}
	}
	s.model(t.Context(), selected(m, "go-tests"), nil)
	if !strings.Contains(stdout.String(), "NORESULT fixture agrees go-tests: reached the ci limit of 50ms") || s.results.ExitCode() != 1 {
		t.Fatal(stdout.String())
	}
}

func TestModelLimitsAreIndependent(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Stages = []string{"build"}
	m.Depths["ci"] = manifest.Depth{Limit: "1s"}
	other := m
	other.ID = "other"
	calls := 0
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		calls++
		if calls == 1 {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("checker has no model deadline")
			}
			<-ctx.Done()
			return checker.Output{Code: -1, Problem: context.Cause(ctx).Error()}
		}
		if ctx.Err() != nil {
			t.Fatal("second model inherited first model's expired deadline")
		}
		return lakeOutput(t, c)
	}
	r.InstallLean = func(ctx context.Context, _ checker.Env, _ string) error {
		if _, has := ctx.Deadline(); has {
			t.Error("tool installation inherited the model deadline")
		}
		return nil
	}
	run(t, r, []selection.Model{m, other}, Options{Depth: "ci", EnforceLimit: true}, 1)
	if calls != 2 || !strings.Contains(stdout.String(), "NORESULT airlock T1 build: reached the ci limit of 1s") || !strings.Contains(stdout.String(), "PASS other T1 build:") {
		t.Fatal(stdout.String())
	}
}

func TestModelLimitReportsOnlyUsedGoSeeds(t *testing.T) {
	for _, stopAt := range []string{"before list", "list", "test", "before fault"} {
		t.Run(stopAt, func(t *testing.T) {
			s, m, _ := fixture(t)
			test := m.GoTests[0]
			test.Run = "^TestComparison$"
			depth := manifest.Depth{Seeds: []string{"42"}}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			cause := &modelLimit{"ci", "1s"}
			if stopAt == "before list" {
				cancel(cause)
			}
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[1] == "list" && stopAt == "list":
					cancel(cause)
				case c.Args[1] == "list":
					return checker.Output{Text: goPackage + "\n"}
				case c.Args[1] == "test" && stopAt == "test":
					cancel(cause)
				case c.Args[1] == "test" && stopAt == "before fault":
					return checker.Output{Text: goEvents("TestComparison", "pass")}
				default:
					t.Fatalf("unexpected checker: %v", c.Args)
				}
				return checker.Output{Code: -1, Problem: cause.Error(), Elapsed: new(time.Millisecond)}
			}
			row, err := s.checkGo(ctx, m, test, "", depth, false)
			if err != nil {
				t.Fatal(err)
			}
			if stopAt == "before fault" {
				if row.Verdict.Status != verdict.Pass || row.Seed != "42" {
					t.Fatal(row.Line())
				}
				cancel(cause)
				row = s.goFault(ctx, m, manifest.Fault{Name: "planted"}, test, "", "", depth, row)[0]
			}
			want := ""
			if stopAt == "test" {
				want = "42"
			}
			if row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != cause.Error() || row.Seed != want {
				t.Fatal(row.Line())
			}
		})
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
