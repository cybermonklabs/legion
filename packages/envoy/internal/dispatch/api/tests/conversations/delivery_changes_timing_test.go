//go:build testhooks

package conversations_test

import (
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestATakeAtTheDeliverysAddressNotesItsTimesOnlyTogether takes texts with both times of the handoff, with one and with none. The
// access log names both or neither, as it does for a take at an older address: a span that did not come is not a span of zero.
//
//nolint:paralleltest // it swaps the default logger (CaptureLog, logtest.SetDefault).
func TestATakeAtTheDeliverysAddressNotesItsTimesOnlyTogether(t *testing.T) {
	logged := apitest.CaptureLog(t)
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, EnvoyURL: listener.URL, Relay: true, Clock: clocktest.Held(),
	})
	const storedAt = "2026-12-03T04:05:06.123456789Z"
	for _, row := range []struct {
		name            string
		times           map[string]any
		stored, elapsed string
	}{
		{"with both times", map[string]any{"envoy_stored_at": "2026-12-03T05:05:06.123456789+01:00", "plugin_receipt_to_accept_ms": 12.5}, storedAt, "12.5"},
		{"with the store time alone", map[string]any{"envoy_stored_at": storedAt}, "", ""},
		{"with the plugin's span alone", map[string]any{"plugin_receipt_to_accept_ms": 12.5}, "", ""},
		{"with a store time that does not read", map[string]any{"envoy_stored_at": "yesterday", "plugin_receipt_to_accept_ms": 12.5}, "", ""},
		{"with no time", nil, "", ""},
	} {
		post := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/agents/s1/messages",
			map[string]any{"body": "Is it dry?", "delivery": "steer"}, "alice"))
		take := map[string]any{"state": "accepted", "attempt": 1, "actor": apitest.SessionActorOf("s1")}
		maps.Copy(take, row.times)
		before := len(apitest.AccessLines(t, logged))
		apitest.WantStatus(t, "the take "+row.name,
			apitest.BearerRequest(t, handler, http.MethodPatch, "/api/v2/deliveries/"+displaymodel.DeliveryID(post, "session:s1"), take), http.StatusOK)
		t.Logf("the take %s", row.name)
		apitest.Carries(t, apitest.OneAccessLogLine(t, logged, before),
			"message_id="+post, "envoy_stored_at="+row.stored, "plugin_receipt_to_accept_ms="+row.elapsed)
	}
}
