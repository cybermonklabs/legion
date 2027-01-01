package outbox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// A lost publisher hold stops the batch without counting the intent or a publish failure.
func TestAnIntentFencedByThePublisherHoldStopsItsChainWithoutCounting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		hold      fence
		wantCalls int32
	}{
		{"deadline passed", resumedPastTheDeadline{}, 0},
		{"hold lost during relay", unfenced{}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls atomic.Int32
			deps, registry := countingRefusals(Deps{Intents: func(
				ctx context.Context, _ model.DeliveryIntent, turn *model.SendTurn, _ model.Fence,
			) (model.IntentOutcome, error) {
				if err := turn.Await(ctx); err != nil {
					return model.IntentOutcome{}, err
				}
				calls.Add(1)
				return model.IntentOutcome{}, errIntentFenced
			}})
			first := &chainSend{dest: destination{intent: &model.DeliveryIntent{ID: "first"}}}
			second := &chainSend{dest: destination{intent: &model.DeliveryIntent{ID: "second"}}}
			sendChains(t.Context(), deps, row.hold, uuid.Nil, &laneStateSender{},
				[]*chain{{owner: "owner", sends: []*chainSend{first, second}}}, func([]string) {})
			if calls.Load() != row.wantCalls {
				t.Fatalf("relay calls = %d, want %d", calls.Load(), row.wantCalls)
			}
			if !first.fenced || first.state != lost || first.sent() || second.sent() {
				t.Fatalf("first send = %+v, second = %+v; want the first fenced and neither counted", first, second)
			}
			response := httptest.NewRecorder()
			registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if strings.Contains(response.Body.String(), `reason="failed"`) {
				t.Fatalf("a fenced intent counted a publish failure: %s", response.Body.String())
			}
		})
	}
}
