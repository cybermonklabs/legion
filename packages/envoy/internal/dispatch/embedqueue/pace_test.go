//go:build testhooks

package embedqueue

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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

func TestATextAzureFailsOnEveryTimeHoldsUpNoOtherText(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, id := range []string{"AZPO-1", "AZPO-2", "AZPO-3"} {
		seedIssue(t, database, "AZPO", id, "Title of "+id)
	}
	fake := &azureFake{poison: "AZPO-1"}
	server := httptest.NewServer(fake)
	defer server.Close()
	client := azureClientFor(t, server)
	queueClock := newQueueClock(t, database)
	deps := Deps{Store: database, Embedder: client, Clock: queueClock}.Paced()
	pace := deps.pace.Interval()

	succeeded, failed, blocked, throttled, err := processBatchOnQueueClock(t, queueClock, nil, deps)
	if err != nil || blocked || throttled || succeeded != 2 || failed != 1 {
		t.Fatalf("cycle 0: ProcessBatch = %d, %d, %v, %v, %v; want 2, 1, not blocked, not throttled", succeeded, failed, blocked, throttled, err)
	}
	if got := deps.pace.Interval(); got != pace {
		t.Fatalf("cycle 0 moved the pace from %v to %v, want it where it was", pace, got)
	}
	deps = Deps{Store: database, Embedder: client}
	if requests := fake.take(); len(requests) != 4 || len(requests[0]) != 3 || requests[2][0] != embedCanary {
		t.Fatalf("cycle 0: Azure saw %v, want the batch, the poison alone, the canary and the other two", requests)
	}
	want := map[string]string{
		"AZPO-1": "embedded=false confirmed=1 dead=false",
		"AZPO-2": "embedded=true confirmed=0 dead=false",
		"AZPO-3": "embedded=true confirmed=0 dead=false",
	}
	if got := embeddingStates(t, database); !maps.Equal(got, want) {
		t.Fatalf("after cycle 0: %v, want %v", got, want)
	}
	for cycle := 1; cycle < retry.DeadLetterAttempts; cycle++ {
		forceEligible(t, database, "issue", "AZPO-1")
		if _, _, _, _, err := testBatch(t, context.Background(), deps); err != nil {
			t.Fatalf("cycle %d: ProcessBatch: %v", cycle, err)
		}
	}
	want["AZPO-1"] = fmt.Sprintf("embedded=false confirmed=%d dead=true", retry.DeadLetterAttempts)
	if got := embeddingStates(t, database); !maps.Equal(got, want) {
		t.Fatalf("after %d cycles: %v, want %v", retry.DeadLetterAttempts, got, want)
	}
}

func TestAnAzureWideOutageCountsAgainstNoRow(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		name   string
		outage int
		hang   bool
	}{
		{http.StatusText(http.StatusRequestTimeout), http.StatusRequestTimeout, false},
		{http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError, false},
		{http.StatusText(http.StatusBadGateway), http.StatusBadGateway, false},
		{http.StatusText(http.StatusGatewayTimeout), http.StatusGatewayTimeout, false},
		{"no answer in the call's time", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := storetest.Open(t)
			ids := []string{fmt.Sprintf("AZOU-%d1", i+1), fmt.Sprintf("AZOU-%d2", i+1)}
			for _, id := range ids {
				seedIssue(t, database, "AZOU", id, "Title of "+id)
			}
			fake := &azureFake{outage: tc.outage, hang: tc.hang, released: make(chan struct{})}
			server := httptest.NewServer(fake)
			defer server.Close()
			defer close(fake.released)
			client := azureClientFor(t, server)
			queueClock := newQueueClock(t, database)
			var calls func() int
			if tc.hang {
				calls = fake.seen
			}
			deps := Deps{Store: database, Embedder: client, Clock: queueClock}
			for cycle := range retry.DeadLetterAttempts + 2 {
				for _, id := range ids {
					forceEligible(t, database, "issue", id)
				}
				succeeded, failed, blocked, throttled, err := processBatchOnQueueClock(t, queueClock, calls, deps)
				if err != nil || blocked || throttled || succeeded != 0 || failed != 2 {
					t.Fatalf("cycle %d: ProcessBatch = %d, %d, %v, %v, %v; want 0, 2, not blocked, not throttled", cycle, succeeded, failed, blocked, throttled, err)
				}
				canaries := 0
				requests := fake.take()
				for _, request := range requests {
					if len(request) == 1 && request[0] == embedCanary {
						canaries++
					}
				}
				if len(requests) != 5 || canaries != 2 {
					t.Fatalf("cycle %d: Azure saw %v, want the batch, then each row and a canary after it", cycle, requests)
				}
			}
			states := embeddingStates(t, database)
			if len(states) != len(ids) {
				t.Fatalf("read %d rows, want %d: %v", len(states), len(ids), states)
			}
			for id, state := range states {
				if state != "embedded=false confirmed=0 dead=false" {
					t.Fatalf("%s after a sustained %s: %s, want nothing confirmed and nothing dead", id, tc.name, state)
				}
			}
			deps = deps.Paced()
			pace := deps.pace.Interval()
			for _, id := range ids {
				forceEligible(t, database, "issue", id)
			}
			if _, _, _, _, err := processBatchOnQueueClock(t, queueClock, calls, deps); err != nil {
				t.Fatalf("the paced cycle: ProcessBatch: %v", err)
			}
			if got := deps.pace.Interval(); got != 4*pace {
				t.Fatalf("the paced cycle's two failing canaries took the pace from %v to %v, want %v", pace, got, 4*pace)
			}
		})
	}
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
