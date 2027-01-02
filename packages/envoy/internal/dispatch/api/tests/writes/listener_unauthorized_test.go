//go:build testhooks

package writes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAListenerRefusingTheTokenSettlesTheSendAtOnce(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			asked.Add(1)
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true, SessionsAtListener: true})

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
	if tries := asked.Load(); tries != 2 {
		t.Fatalf("a listener answering 401 unauthorized was asked for the registry %d times, want twice "+
			"(the identity token, then the same file read again) and settled at once: a refused token is the "+
			"listener's answer, not a take-over to wait out (envoy Client.Session maps the 401 to ErrUnavailable, "+
			"which the take-over wait retries)", tries)
	}
	if states := apitest.AttemptStates(t, database, "message_deliveries", "message_id", message.ID); !slices.Equal(states, []string{"1:failed"}) {
		t.Fatalf("attempts = %v, want attempt 1 alone, failed", states)
	}
}
