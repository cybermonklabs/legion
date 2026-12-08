package runner

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

// The test, simulate, exhaustive and go-tests stages run side by side on the --jobs pool, each
// checker taking two minutes against a one-minute ci limit. With --enforce-limit the limit stops all
// four at once and each records the limit; without it all four run to their end, side by side, and
// the model's time is reported against its limit.
func TestEnforceLimitOnTheOverlappedStages(t *testing.T) {
	for _, enforce := range []bool{true, false} {
		t.Run(fmt.Sprintf("enforce-limit=%t", enforce), func(t *testing.T) {
			s, m := searchFixture(t)
			s.options.Jobs, s.options.EnforceLimit = 4, enforce
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "agrees", Kind: "hold", GoTest: "comparison"}}
			depth := m.Depths["ci"]
			depth.Limit = "1m"
			m.Depths["ci"] = depth
			model := selected(*m, "test", "simulate", "exhaustive", "go-tests")
			s.results.Models = []selection.Model{model}
			var mu sync.Mutex
			started := map[string]time.Duration{}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					stage := stageOf(c)
					if stage == "" {
						return reply(c)
					}
					if _, ok := ctx.Deadline(); ok != enforce {
						t.Errorf("%s checker has a deadline: %t, want %t", stage, ok, enforce)
					}
					mu.Lock()
					started[stage] = time.Since(start)
					mu.Unlock()
					select {
					case <-ctx.Done():
						return checker.Output{Code: -1, Problem: ctx.Err().Error(), Elapsed: new(time.Since(start))}
					case <-time.After(2 * time.Minute):
						out := reply(c)
						out.Elapsed = new(2 * time.Minute)
						return out
					}
				}
				s.model(t.Context(), model, nil)
			})
			for _, stage := range []string{"test", "simulate", "exhaustive", "go-tests"} {
				if at, ok := started[stage]; !ok || at != 0 {
					t.Errorf("%s started at %v (ran: %t), want at once beside the others", stage, at, ok)
				}
			}
			var got []string
			for _, row := range s.results.Rows {
				got = append(got, row.Stage+" "+row.Verdict.Status+" "+row.Verdict.Detail)
			}
			want := []string{
				"test PASS Quint tests passed",
				"simulate PASS no violation of mutex found",
				"exhaustive PASS no violation of mutex found",
				"go-tests PASS Go tests passed: TestComp",
			}
			if enforce {
				want = []string{
					"test NORESULT reached the ci limit of 1m",
					"simulate NORESULT reached the ci limit of 1m",
					"exhaustive NORESULT reached the ci limit of 1m",
					"go-tests NORESULT reached the ci limit of 1m",
				}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("rows %q, want %q", got, want)
			}
			wall := s.results.WallTimes[m.ID]
			wantWall := time.Minute
			if !enforce {
				wantWall = 2 * time.Minute // Four two-minute checkers, side by side.
			}
			if wall.Elapsed != wantWall || wall.OverLimit == enforce {
				t.Fatalf("wall time %v (over the limit: %t), want %v", wall.Elapsed, wall.OverLimit, wantWall)
			}
			if summary := s.results.Summary(); !enforce && !strings.Contains(summary, "wall time, ci limit 1m, over the ci limit).") {
				t.Fatal(summary)
			}
		})
	}
}
