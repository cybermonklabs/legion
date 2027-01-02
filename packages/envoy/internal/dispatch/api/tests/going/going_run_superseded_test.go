//go:build testhooks

package going_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestARunThatThePersonsNextMessageStopsEndsAsReplaced(t *testing.T) {
	t.Parallel()
	mux, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	for _, tc := range []struct {
		body map[string]string
		want string
	}{
		{map[string]string{"state": "stopped", "reason": "superseded"}, "SUPERSEDED: its person's next message replaced it"},
		{map[string]string{"state": "stopped", "reason": "stopped"}, "STOPPED: its person stopped it"},
		{map[string]string{"state": "stopped"}, "STOPPED: its person stopped it"},
	} {
		id := apitest.StartCommandBarRun(t, mux, "alice")
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "replaced"})
		if err != nil || claim.Run == nil || claim.Run.ID != id {
			t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
		}
		if res := apitest.DispatchRequest(t, mux, http.MethodPut, apitest.CommandBarRuns+"/"+id+"/state", tc.body, "alice"); res.Code != http.StatusOK {
			t.Fatalf("stop %v = %d %s", tc.body, res.Code, res.Body)
		}
		err = client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: claim.Run.LeaseToken,
			State: agentwire.StateFailed, Reason: apicode.AgentStaleLease.FrameName()})
		apitest.RequireAgentCode(t, err, apicode.AgentStaleLease.FrameName())
		read := apitest.DispatchRequest(t, mux, http.MethodGet, apitest.CommandBarRuns+"/"+id, nil, "alice")
		run := apitest.DecodeBody[struct {
			State      string `json:"state"`
			StopReason string `json:"stop_reason"`
		}](t, read)
		if read.Code != http.StatusOK || run.State != "stopped" || run.StopReason != tc.want {
			t.Errorf("after the stop %v and its agent's own failed end the run reads %d %s %q, want stopped %q",
				tc.body, read.Code, run.State, run.StopReason, tc.want)
		}
	}
	id := apitest.StartCommandBarRun(t, mux, "alice")
	res := apitest.DispatchRequest(t, mux, http.MethodPut, apitest.CommandBarRuns+"/"+id+"/state",
		map[string]string{"state": "stopped", "reason": "replaced"}, "alice")
	if code, _ := testserver.RefusalOf(t, res); res.Code != http.StatusBadRequest || code != apicode.InvalidInput.Name() {
		t.Errorf("a stop whose reason is no reason of a stop answered %d %s, want 400 %s", res.Code, code, apicode.InvalidInput.Name())
	}
}
