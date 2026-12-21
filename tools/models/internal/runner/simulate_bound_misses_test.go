package runner

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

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
