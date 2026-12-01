package runner

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestConcurrentChecksStopQueuedWorkOnInterruptAndDrainModelLimits(t *testing.T) {
	for _, kind := range []string{"search", "quint-test"} {
		for _, limited := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/model-limit=%t", kind, limited), func(t *testing.T) {
				s, m := searchFixture(t)
				s.options.Jobs = 2
				m.Properties = nil
				m.Quint.Tests = nil
				for i := range 4 {
					name := fmt.Sprintf("check%d", i)
					m.Properties = append(m.Properties, manifest.Property{Name: name, Kind: "hold", Temporal: true})
					m.Quint.Tests = append(m.Quint.Tests, name+".qnt")
					file(t, s.Root, "model/"+name+".qnt", "test\n")
				}
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancelCause(t.Context())
					defer cancel(context.Canceled)
					both, done := make(chan struct{}), make(chan struct{})
					var started atomic.Int32
					s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
						if isTranspile(c) { // One transpile serves every TLC run of the entry.
							return checker.Output{Text: transpiled}
						}
						if started.Add(1) == 2 {
							close(both)
						}
						<-ctx.Done()
						return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}
					}
					var err error
					go func() {
						defer close(done)
						if kind == "quint-test" {
							err = s.quintTest(ctx, *m, m.Depths["ci"])
							return
						}
						tasks := make(faultTasks)
						_, err = s.quintSearch(ctx, selected(*m, "exhaustive"), m.Depths["ci"], tasks)
					}()
					<-both
					// An interrupt records none of the checks it cut short and stops the stage; the
					// model records its one interrupted row. A model limit records each unfinished check.
					want, detail, wantErr := 0, "", error(context.Canceled)
					if limited {
						want, detail, wantErr = 4, "reached the ci limit of 5m", nil
						cancel(&modelLimit{"ci", "5m"})
					} else {
						cancel(context.Canceled)
					}
					<-done
					if started.Load() != 2 || len(s.results.Rows) != want || err != wantErr {
						t.Fatalf("started=%d err=%v rows=%+v", started.Load(), err, s.results.Rows)
					}
					for i, row := range s.results.Rows {
						if row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, detail) {
							t.Fatal(row)
						}
						if kind == "search" && row.Property != m.Properties[i].Name || kind == "quint-test" && !strings.Contains(row.Bounds, m.Quint.Tests[i]) {
							t.Fatal(s.results.Rows)
						}
					}
				})
			})
		}
	}
}
