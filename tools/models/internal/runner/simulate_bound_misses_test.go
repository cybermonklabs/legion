package runner

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

func TestInheritedSimulateFaultMissMatchesExplicitBinding(t *testing.T) {
	for _, stage := range []string{"simulate", ""} {
		name := "explicit"
		if stage == "" {
			name = "inherited"
		}
		t.Run(name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties[0].Stage = "simulate"
			f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
			f.Violates, f.Stage = "mutex", stage
			m.Faults = []manifest.Fault{f}
			calls := 0
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c)
				}
				if c.Args[1] != "run" {
					t.Fatalf("simulate-only check ran %v", c.Args)
				}
				calls++
				return checker.Output{Text: simOK}
			}
			s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
			if calls != 2 || len(s.results.Rows) != 2 {
				t.Fatalf("calls=%d rows=%+v", calls, s.results.Rows)
			}
			row := s.results.Rows[1]
			if row.Fault != f.Name || row.Stage != "simulate" || row.Verdict.Status != verdict.Fail || !strings.Contains(row.Verdict.Detail, "fault escaped") || s.results.ExitCode() != 1 {
				t.Fatal(row, s.results.ExitCode())
			}
		})
	}
}

func TestSimulateBoundTraceMissIsFinalButUnstagedMissIsNot(t *testing.T) {
	for _, kind := range []string{"violate", "witness"} {
		for _, stage := range []string{"simulate", ""} {
			name := kind + "/explicit"
			want, exit := verdict.Fail, 1
			if stage == "" {
				name = kind + "/unstaged"
				want, exit = verdict.NotRun, 3
			}
			t.Run(name, func(t *testing.T) {
				s, m := searchFixture(t)
				m.Properties = []manifest.Property{{Name: "missed", Kind: kind, Stage: stage}}
				calls := 0
				s.Capture = func(_ context.Context, c checker.Command) checker.Output {
					calls++
					return checker.Output{Text: simOK + "missed was observed in 0 trace(s) out of 100 explored\n"}
				}
				s.runSearchForTest(t, *m, []string{"simulate"})
				if calls != 1 || len(s.results.Rows) != 1 || s.results.Rows[0].Stage != "simulate" || s.results.Rows[0].Verdict.Status != want || s.results.ExitCode() != exit {
					t.Fatalf("calls=%d exit=%d rows=%+v", calls, s.results.ExitCode(), s.results.Rows)
				}
			})
		}
	}
}

func TestGroupedWitnessMissRespectsEachPropertyBinding(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "bound", Kind: "witness", Stage: "simulate"}, {Name: "unbound", Kind: "witness"}, {Name: "reached", Kind: "witness", Stage: "simulate"}}
	calls := 0
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		calls++
		return checker.Output{Text: simOK + "bound was observed in 0 trace(s) out of 100 explored\nunbound was observed in 0 trace(s) out of 100 explored\nreached was observed in 1 trace(s) out of 100 explored\n"}
	}
	s.runSearchForTest(t, *m, []string{"simulate"})
	if calls != 1 || len(s.results.Rows) != 3 {
		t.Fatalf("calls=%d rows=%+v", calls, s.results.Rows)
	}
	for i, want := range []string{verdict.Fail, verdict.NotRun, verdict.Pass} {
		row := s.results.Rows[i]
		if row.Verdict.Status != want || row.Verdict.Explored == nil || *row.Verdict.Explored != 100 {
			t.Fatal(row)
		}
	}
}

func TestSimulateBoundIncompleteSearchStaysNoResult(t *testing.T) {
	for _, kind := range []string{"violate", "witness"} {
		t.Run(kind, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "missed", Kind: kind, Stage: "simulate"}}
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				return checker.Output{Text: simOK, Problem: "timed out", Code: -1}
			}
			s.runSearchForTest(t, *m, []string{"simulate"})
			if len(s.results.Rows) != 1 || s.results.Rows[0].Verdict.Status != verdict.NoResult {
				t.Fatal(s.results.Rows)
			}
		})
	}
}
