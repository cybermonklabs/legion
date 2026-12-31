package embedqueue

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAWrappedEmbedderIsStillPaced(t *testing.T) {
	t.Parallel()
	paced := func(deps Deps, inner embed.Embedder) (Deps, *passThrough) {
		wrapper := &passThrough{Embedder: inner}
		deps.Embedder = wrapper
		return deps.Paced(), wrapper
	}
	t.Run("the next call waits for the pace", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			deps, wrapper := paced(Deps{}, &fakeEmbedder{})
			backOffPace(t, deps, retry.MaxDelay)
			start := time.Now()
			if _, err := deps.embedDocuments(t.Context(), []string{"second"}); err != nil {
				t.Fatal(err)
			}
			if got := time.Since(start); got != retry.MaxDelay {
				t.Errorf("the next call waited %v, want %v", got, retry.MaxDelay)
			}
			if wrapper.calls != 2 {
				t.Errorf("the wrapper saw %d calls, want 2", wrapper.calls)
			}
		})
	})
	t.Run("a canary that meets an outage backs the pace off", func(t *testing.T) {
		database := storetest.Open(t)
		seedIssue(t, database, "WRAP", "WRAP-1", "Title of WRAP-1")
		queueClock := newQueueClock(t, database)
		deps, wrapper := paced(Deps{Store: database, Clock: queueClock}, &fakeEmbedder{err: simulatedOutage{}})
		pace := deps.pace.Interval()
		succeeded, failed, blocked, throttled, err := processBatchOnQueueClock(t, queueClock, nil, deps)
		if err != nil || succeeded != 0 || failed != 1 || blocked || throttled {
			t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want 0, 1, not blocked, not throttled", succeeded, failed, blocked, throttled, err)
		}
		if wrapper.calls != 2 {
			t.Errorf("the wrapper saw %d calls, want 2", wrapper.calls)
		}
		if got := deps.pace.Interval(); got != 2*pace {
			t.Errorf("the canary's outage left the pace at %v, want it backed off from %v to %v", got, pace, 2*pace)
		}
	})
}

func backOffPace(t *testing.T, deps Deps, interval time.Duration) {
	t.Helper()
	if _, err := deps.embedDocuments(context.Background(), []string{"first"}); err != nil {
		t.Fatalf("first call: %v", err)
	}
	for deps.pace.Interval() < interval {
		deps.pace.BackOff()
	}
	if got := deps.pace.Interval(); got != interval {
		t.Fatalf("the pace holds a call %v, want %v", got, interval)
	}
}

type passThrough struct {
	embed.Embedder
	calls int
}

func (p *passThrough) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	p.calls++
	return p.Embedder.Embed(ctx, texts, inputType)
}

type simulatedOutage struct{}

func (simulatedOutage) Error() string { return "simulated: the model service failed" }
func (simulatedOutage) Outage() bool  { return true }
