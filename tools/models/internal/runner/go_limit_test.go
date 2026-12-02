package runner

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

// Three Go tests on a pool of two: the first two, in manifest order, run side by side, though they
// test one package, and the third follows; a planted fault reruns the first test in its own tree.
// Each baseline go test takes two minutes against a one-minute ci limit. With --enforce-limit the
// limit stops both running tests, and the later test and the fault record the limit without
// starting. Without the flag every Go test runs to its end, the fault is caught, and the summary
// notes the overrun.
func TestEnforceLimitInTheGoTestStage(t *testing.T) {
	for _, enforce := range []bool{true, false} {
		t.Run(fmt.Sprintf("enforce-limit=%t", enforce), func(t *testing.T) {
			s, m, _ := fixture(t)
			s.options.Jobs, s.options.EnforceLimit = 2, enforce
			m.Depths["ci"] = manifest.Depth{Limit: "1m"}
			tests := []manifest.GoTest{m.GoTests[0], m.GoTests[0], m.GoTests[0]}
			tests[0].Name, tests[0].Run = "first", "^TestFirst$"
			tests[1].Name, tests[1].Run = "second", "^TestSecond$"
			tests[2].Name, tests[2].Run, tests[2].Package = "other", "^TestOther$", "other"
			m.GoTests, m.Properties = tests, nil
			for _, test := range tests {
				m.Properties = append(m.Properties, manifest.Property{Name: test.Name + "Agrees", Kind: "hold", GoTest: test.Name})
			}
			f := faultPatch(t, s, "change", "source/logic.go", "original", "changed")
			f.Violates = "firstAgrees"
			m.Faults = []manifest.Fault{f}
			deadline := func(what string, ctx context.Context) {
				if _, ok := ctx.Deadline(); ok != enforce {
					t.Errorf("%s has a deadline: %t, want %t", what, ok, enforce)
				}
			}
			packages := s.Packages
			s.Packages = func(ctx context.Context, test manifest.GoTest) (map[string][]string, error) {
				deadline("dependency listing of "+test.Name, ctx)
				return packages(ctx, test)
			}
			var mu sync.Mutex
			started := map[string]time.Duration{}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					if c.Args[0] == "git" {
						return checker.Capture(ctx, c)
					}
					deadline(strings.Join(c.Args, " "), ctx)
					if c.Args[1] == "list" {
						return checker.Output{Text: goPackage + "\n"}
					}
					name := strings.Trim(c.Args[slices.Index(c.Args, "-run")+1], "^$")
					source, err := os.ReadFile(filepath.Join(filepath.Dir(c.Dir), "source/logic.go"))
					if err != nil {
						t.Error(err)
					}
					if string(source) == "changed\n" {
						return checker.Output{Text: goEvents(name, "fail"), Code: 1} // The fault's tree.
					}
					mu.Lock()
					started[name] = time.Since(start)
					mu.Unlock()
					select {
					case <-ctx.Done():
						return checker.Output{Code: -1, Problem: ctx.Err().Error(), Elapsed: new(time.Since(start))}
					case <-time.After(2 * time.Minute):
						return checker.Output{Text: goEvents(name, "pass"), Elapsed: new(2 * time.Minute)}
					}
				}
				model := selected(m, "go-tests")
				s.results.Models = []selection.Model{model}
				s.model(t.Context(), model, nil)
			})
			var got []string
			for _, row := range s.results.Rows {
				subject := row.Property
				if row.Fault != "" {
					subject += " fault " + row.Fault
				}
				got = append(got, subject+" "+row.Stage+" "+row.Verdict.Status+" "+row.Verdict.Detail)
			}
			want := []string{
				"firstAgrees go-tests PASS Go tests passed: TestFirst",
				"secondAgrees go-tests PASS Go tests passed: TestSecond",
				"otherAgrees go-tests PASS Go tests passed: TestOther",
				"firstAgrees fault change go-tests PASS caught: Go tests failed: TestFirst",
			}
			wantStarted := map[string]time.Duration{"TestFirst": 0, "TestSecond": 0, "TestOther": 2 * time.Minute}
			wantWall, wantExit := 4*time.Minute, 0 // TestFirst and TestSecond side by side, then TestOther.
			if enforce {
				want = []string{
					"firstAgrees go-tests NORESULT reached the ci limit of 1m",
					"secondAgrees go-tests NORESULT reached the ci limit of 1m",
					"otherAgrees go-tests NORESULT reached the ci limit of 1m",
					"firstAgrees fault change go-tests NORESULT reached the ci limit of 1m",
				}
				wantStarted = map[string]time.Duration{"TestFirst": 0, "TestSecond": 0}
				wantWall, wantExit = time.Minute, 1
			}
			if !slices.Equal(got, want) {
				t.Errorf("rows %q, want %q", got, want)
			}
			if !maps.Equal(started, wantStarted) {
				t.Errorf("Go tests started at %v, want %v", started, wantStarted)
			}
			wall := s.results.WallTimes[m.ID]
			if wall.Elapsed != wantWall || wall.OverLimit == enforce || s.results.ExitCode() != wantExit {
				t.Errorf("wall time %v (over the limit: %t), exit %d; want %v, exit %d", wall.Elapsed, wall.OverLimit, s.results.ExitCode(), wantWall, wantExit)
			}
			wallLine := "wall time, ci limit 1m)."
			if !enforce {
				wallLine = "wall time, ci limit 1m, over the ci limit)."
			}
			if summary := s.results.Summary(); !strings.Contains(summary, wallLine) {
				t.Errorf("summary with --enforce-limit=%t lacks %q:\n%s", enforce, wallLine, summary)
			}
		})
	}
}
