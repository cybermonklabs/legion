//go:build testhooks

package rest_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAListenerRefusingTheTokenSettlesTheSendAtOnce(t *testing.T) {
	t.Parallel()
	listener := apitest.StartTakeOverListener(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.Server.URL)

	unauthorized := apitest.TakeOverAnswer{Route: apitest.TakeOverRegistry, Answer: apitest.AnswerJSON(http.StatusUnauthorized, `{"error":"unauthorized"}`)}
	script := make([]apitest.TakeOverAnswer, 64)
	for i := range script {
		script[i] = unauthorized
	}
	listener.Play(script...)

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages",
		map[string]any{"body": "Token refused", "delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("send: status=%d body=%s", response.Code, response.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, response)
	if len(message.Deliveries) != 1 {
		t.Fatalf("deliveries = %#v, want attempt 1 alone", message.Deliveries)
	}
	attempt := message.Deliveries[0]
	if attempt.State != "failed" || attempt.Error == nil || !strings.Contains(*attempt.Error, "unauthorized") {
		t.Fatalf("attempt = %#v, want failed with the listener's unauthorized answer", attempt)
	}
	tries := listener.RequestsTo(apitest.TakeOverRegistry)
	if tries != 2 {
		t.Fatalf("a listener answering 401 unauthorized was asked for the registry %d times, want twice "+
			"(the identity token, then the same file read again) and settled at once: a refused token is the "+
			"listener's answer, not a take-over to wait out (envoy Client.Session maps the 401 to ErrUnavailable, "+
			"which the take-over wait retries)", tries)
	}
	if states := apitest.AttemptStates(t, database, "message_deliveries", "message_id", message.ID); !slices.Equal(states, []string{"1:failed"}) {
		t.Fatalf("attempts = %v, want attempt 1 alone, failed", states)
	}
}
