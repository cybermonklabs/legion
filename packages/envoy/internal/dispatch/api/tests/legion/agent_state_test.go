//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestPerUserAgentStateRoundTripsAndIsIsolated(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	cutoff := testserver.DatabaseNow(t, database.Pool).UTC().Add(-time.Minute).Truncate(time.Millisecond)
	saved := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/planner-session/state", map[string]any{
		"cleared_before": cutoff.Format(time.RFC3339Nano),
	}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("save Alice agent state: status=%d body=%s", saved.Code, saved.Body.String())
	}
	if got := apitest.DecodeBody[core.UserAgentStateForTest](t, saved); !apitest.ParseTimestamp(t, *got.ClearedBefore).Equal(cutoff) {
		t.Fatalf("saved cleared_before = %v, want %s", got.ClearedBefore, cutoff.Format(time.RFC3339Nano))
	}

	alice := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice")
	if alice.Code != http.StatusOK {
		t.Fatalf("Alice agent state: status=%d body=%s", alice.Code, alice.Body.String())
	}
	state := apitest.DecodeBody[map[string]core.UserAgentStateForTest](t, alice)
	if entry, ok := state["planner-session"]; !ok || !apitest.ParseTimestamp(t, *entry.ClearedBefore).Equal(cutoff) {
		t.Fatalf("Alice agent state = %#v, want planner-session cleared before %s", state, cutoff.Format(time.RFC3339Nano))
	}

	later := cutoff.Add(30 * time.Second)
	moved := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/planner-session/state", map[string]any{
		"cleared_before": later.Format(time.RFC3339Nano),
	}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("move Alice cutoff: status=%d body=%s", moved.Code, moved.Body.String())
	}
	state = apitest.DecodeBody[map[string]core.UserAgentStateForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice"))
	if len(state) != 1 || !apitest.ParseTimestamp(t, *state["planner-session"].ClearedBefore).Equal(later) {
		t.Fatalf("Alice agent state after second clear = %#v, want one entry at %s", state, later.Format(time.RFC3339Nano))
	}

	bob := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "bob")
	if bob.Code != http.StatusOK || strings.Contains(bob.Body.String(), "planner-session") {
		t.Fatalf("Bob agent state leaked Alice's clear: status=%d body=%s", bob.Code, bob.Body.String())
	}
	if bob.Body.String() != "{}\n" && bob.Body.String() != "{}" {
		t.Fatalf("Bob agent state = %q, want an empty object (not null)", bob.Body.String())
	}

	for _, probe := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/me/agents/state", nil},
		{http.MethodPut, "/api/v1/me/agents/planner-session/state", map[string]any{
			"actor": map[string]string{"kind": "session", "id": "planner-session"}, "cleared_before": cutoff.Format(time.RFC3339Nano),
		}},
	} {
		session := apitest.AgentRequest(t, handler, probe.method, probe.path, probe.body, "agent-token")
		if session.Code != http.StatusForbidden || !strings.Contains(session.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) ||
			!strings.Contains(session.Body.String(), model.ScopePerson) {
			t.Fatalf("%s %s as the shared token: status=%d body=%s, want 403 %s naming the %s scope",
				probe.method, probe.path, session.Code, session.Body.String(), apicode.OAuthScopeRequired.V1Name(), model.ScopePerson)
		}
	}
	own := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil,
		testserver.PersonalTokenHolding(t, database, model.ScopePerson))
	if own.Code != http.StatusOK {
		t.Fatalf("Alice's own token reading her agent state: status=%d body=%s", own.Code, own.Body.String())
	}
	if read := apitest.DecodeBody[map[string]core.UserAgentStateForTest](t, own); len(read) != 1 ||
		!apitest.ParseTimestamp(t, *read["planner-session"].ClearedBefore).Equal(later) {
		t.Fatalf("Alice's own token read %#v, want her one entry at %s", read, later.Format(time.RFC3339Nano))
	}
}

func TestPerUserAgentStateRejectsMalformedAndFutureCutoffs(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	for name, body := range map[string]map[string]any{
		"missing":    {},
		"not a time": {"cleared_before": "yesterday"},
		"future":     {"cleared_before": fake.Now().Add(inbox.AgentStateCutoffSkewForTest + time.Microsecond).Format(time.RFC3339Nano)},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/planner-session/state", body, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_STATE"`) {
			t.Fatalf("%s cutoff: status=%d body=%s, want 400 INVALID_STATE", name, response.Code, response.Body.String())
		}
	}
	state := apitest.DecodeBody[map[string]core.UserAgentStateForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice"))
	if len(state) != 0 {
		t.Fatalf("a rejected cutoff was stored: %#v", state)
	}
	ahead := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/planner-session/state", map[string]any{
		"cleared_before": fake.Now().Add(5 * time.Second).Format(time.RFC3339Nano),
	}, "alice")
	if ahead.Code != http.StatusOK {
		t.Fatalf("cutoff seconds ahead of the server clock: status=%d body=%s", ahead.Code, ahead.Body.String())
	}
}
