package runner

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// A shared transpile releases the waiting checks' task turns, not the model's checker bound.
// Hold it until every other check is waiting, then keep each TLC run alive until cancellation.
func TestSearchStagesSharedTranspileKeepsJobsBound(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Jobs = 2
	m.Properties = nil
	for i := range 4 {
		m.Properties = append(m.Properties, manifest.Property{Name: fmt.Sprintf("check%d", i), Kind: "hold", Temporal: true})
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		compiled, done := make(chan struct{}), make(chan struct{})
		var transpiles, started atomic.Int32
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if isTranspile(c) {
				transpiles.Add(1)
				<-compiled
				return checker.Output{Text: transpiled}
			}
			started.Add(1)
			<-ctx.Done()
			return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}
		}
		var err error
		go func() {
			defer close(done)
			err = s.searchStages(ctx, selected(*m, "exhaustive"), m.Depths["ci"])
		}()
		synctest.Wait()
		if got := transpiles.Load(); got != 1 {
			t.Errorf("transpiles=%d, want one shared transpile", got)
		}
		if got := started.Load(); got != 0 {
			t.Errorf("started=%d before the transpile ended, want 0", got)
		}
		close(compiled)
		synctest.Wait()
		if got := started.Load(); got != 2 {
			t.Errorf("started=%d while both checker slots are occupied, want 2", got)
		}
		cancel()
		<-done
		if got := started.Load(); got != 2 || err != context.Canceled {
			t.Errorf("started=%d err=%v after interrupt, want 2 and context canceled", got, err)
		}
	})
}
