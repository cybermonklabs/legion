package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

// Each checker needs its peer to start. The tests run under synctest, so serial execution blocks
// every goroutine and reaches the deadline at once, and overlapping checkers meet however loaded
// the machine is.
func checkBarrier(t *testing.T, first string) (checker.Run, *atomic.Int32) {
	t.Helper()
	var started atomic.Int32
	both, secondDone := make(chan struct{}), make(chan struct{})
	return func(ctx context.Context, c checker.Command) checker.Output {
		if isTranspile(c) { // One transpile precedes the runs it serves, so it is not a peer.
			return checker.Output{Text: transpiled}
		}
		if started.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-ctx.Done():
			return checker.Output{Code: -1, Problem: "peer checker did not start"}
		}
		if strings.Contains(checkText(t, c), first) {
			select {
			case <-secondDone:
			case <-ctx.Done():
				return checker.Output{Code: -1, Problem: "peer checker did not finish"}
			}
		} else {
			close(secondDone)
		}
		if c.Args[1] == "test" {
			return checker.Output{Text: "1 passing (2ms)\n", Elapsed: new(2 * time.Millisecond)}
		}
		return checker.Output{Text: tlcOK, Elapsed: new(2 * time.Millisecond)}
	}, &started
}

func TestIndependentSearchChecksOverlapAndReportInPropertyOrder(t *testing.T) {
	for _, kind := range []string{"temporal", "violate", "hold and temporal", "hold fallbacks"} {
		t.Run(kind, func(t *testing.T) {
			s, m := searchFixture(t)
			s.options.Jobs = 2
			m.Properties = []manifest.Property{{Name: "first", Kind: "hold", Temporal: true}, {Name: "second", Kind: "hold", Temporal: true}}
			if kind == "violate" {
				for i := range m.Properties {
					m.Properties[i].Kind, m.Properties[i].Temporal = "violate", false
				}
			}
			if kind == "hold and temporal" {
				m.Properties[0].Temporal = false
			}
			if kind == "hold fallbacks" {
				for i := range m.Properties {
					m.Properties[i].Temporal = false
				}
			}
			synctest.Test(t, func(t *testing.T) {
				peer, count := checkBarrier(t, "first")
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					if isTranspile(c) {
						return checker.Output{Text: transpiled}
					}
					if isTLC(c) && strings.Contains(tlcCheckOf(t, c), "/\\") && kind == "hold fallbacks" {
						return checker.Output{Text: tlcBad, Code: 1, Elapsed: new(time.Millisecond)}
					}
					out := peer(ctx, c)
					if kind == "violate" && out.Problem == "" {
						out.Text, out.Code = tlcBad, 1
					}
					return out
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				q, err := s.newSearch(ctx, *m, "exhaustive", *m.Depths["ci"].Exhaustive)
				if err != nil {
					t.Fatal(err)
				}
				tree, err := s.quintTree(ctx, *m, treeOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer s.removeTree(tree)
				q.baseline(ctx, tree, m.Properties, false, nil)
				if count.Load() != 2 || len(s.results.Rows) != 2 {
					t.Fatalf("started=%d rows=%+v", count.Load(), s.results.Rows)
				}
			})
			for i, row := range s.results.Rows {
				if row.Property != m.Properties[i].Name || row.Verdict.Status != verdict.Pass {
					t.Fatal(s.results.Rows)
				}
			}
			wantRuns, wantTime := 2, 4*time.Millisecond
			if kind == "hold fallbacks" {
				wantRuns, wantTime = 3, 5*time.Millisecond
			}
			var total time.Duration
			for _, timing := range s.results.Timings[m.ID] {
				total += timing.Elapsed
			}
			if len(s.results.Timings[m.ID]) != wantRuns || total != wantTime {
				t.Fatalf("timings=%+v, want %d runs and %s", s.results.Timings[m.ID], wantRuns, wantTime)
			}
			output := fmt.Sprint(s.Stdout)
			lines := strings.Split(output, "\n")
			previous := -1
			for _, expected := range []string{"PASS fixture first exhaustive:", "PASS fixture second exhaustive:"} {
				count, index := 0, -1
				for i, line := range lines {
					if strings.HasPrefix(line, expected) {
						count++
						index = i
					}
				}
				if count != 1 {
					t.Fatalf("expected one result line starting %q, got %d:\n%s", expected, count, output)
				}
				if index <= previous {
					t.Fatalf("result line %q is out of order:\n%s", expected, output)
				}
				previous = index
			}
		})
	}
}

func TestQuintTestFilesOverlapAndReportInFileOrder(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Jobs = 2
	m.Quint.Tests = []string{"first.qnt", "second.qnt", "first.qnt"}
	file(t, s.Root, "model/first.qnt", "first\n")
	file(t, s.Root, "model/second.qnt", "second\n")
	synctest.Test(t, func(t *testing.T) {
		peer, count := checkBarrier(t, "first.qnt")
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			out := peer(ctx, c)
			if strings.Contains(c.Args[2], "first.qnt") && out.Problem == "" {
				out.Text, out.Code = "1 failed\n", 1
			}
			return out
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := s.quintTest(ctx, *m, m.Depths["ci"]); err != nil {
			t.Fatal(err)
		}
		if count.Load() != 2 || len(s.results.Rows) != 2 {
			t.Fatalf("started=%d rows=%+v", count.Load(), s.results.Rows)
		}
	})
	for i, row := range s.results.Rows {
		want := verdict.Pass
		if i == 0 {
			want = verdict.Fail
		}
		if row.Verdict.Status != want || !strings.Contains(row.Bounds, "file=model/"+m.Quint.Tests[i]) || row.Elapsed == nil {
			t.Fatal(s.results.Rows)
		}
	}
}

func TestCheckConcurrencyRespectsJobsAndTLCWorkers(t *testing.T) {
	for _, kind := range []string{"search", "quint-test"} {
		for _, tc := range []struct{ jobs, workers, want int }{{1, 1, 1}, {2, 1, 2}, {8, 3, 2}, {1, 3, 1}} {
			if kind == "quint-test" && tc.workers != 1 {
				continue
			}
			t.Run(fmt.Sprintf("%s/jobs=%d/workers=%d", kind, tc.jobs, tc.workers), func(t *testing.T) {
				s, m := searchFixture(t)
				s.options.Jobs = tc.jobs
				m.Depths["ci"].Exhaustive.Workers = json.Number(fmt.Sprint(tc.workers))
				m.Properties = nil
				m.Quint.Tests = nil
				for i := range 4 {
					name := fmt.Sprintf("check%d", i)
					m.Properties = append(m.Properties, manifest.Property{Name: name, Kind: "hold", Temporal: true})
					m.Quint.Tests = append(m.Quint.Tests, name+".qnt")
					file(t, s.Root, filepath.Join("model", name+".qnt"), "test\n")
				}
				synctest.Test(t, func(t *testing.T) {
					release, done := make(chan struct{}), make(chan struct{})
					var mu sync.Mutex
					active, peak, started := 0, 0, 0
					s.Capture = func(_ context.Context, c checker.Command) checker.Output {
						if isTranspile(c) { // The one transpile precedes the TLC runs it serves.
							return checker.Output{Text: transpiled}
						}
						mu.Lock()
						active++
						started++
						peak = max(peak, active)
						mu.Unlock()
						<-release
						mu.Lock()
						active--
						mu.Unlock()
						if kind == "quint-test" {
							return checker.Output{Text: "1 passing (2ms)\n"}
						}
						return checker.Output{Text: tlcOK}
					}
					go func() {
						defer close(done)
						if kind == "quint-test" {
							if err := s.quintTest(t.Context(), *m, m.Depths["ci"]); err != nil {
								t.Error(err)
							}
						} else {
							s.runSearchForTest(t, *m, []string{"exhaustive"})
						}
					}()
					synctest.Wait()
					mu.Lock()
					firstWave := started
					mu.Unlock()
					close(release)
					<-done
					if firstWave != tc.want || peak != tc.want || started != 4 {
						t.Fatalf("first wave=%d peak=%d started=%d, want %d/%d/4", firstWave, peak, started, tc.want, tc.want)
					}
				})
			})
		}
	}
}
