//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func requireRepeated(t *testing.T, serve func(*http.Request) *httptest.ResponseRecorder, first, other, key string, status int, at func(string) *http.Request) {
	t.Helper()
	under := func(path string) *httptest.ResponseRecorder {
		request := at(path)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return serve(request)
	}
	settled, repeat := under(first), under(other)
	if settled.Code != status || apitest.Replayed(settled) {
		t.Errorf("the write at %s answered %d %s (replayed: %t), want %d", first, settled.Code, settled.Body.String(), apitest.Replayed(settled), status)
	}
	apitest.RequireAnswerAgain(t, "the repeat at "+other, settled, repeat)
}

func TestARepeatOfAProjectsWriteGetsItsFirstAnswerAtTheOtherAddress(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	by := func(method string, body any) func(string) *http.Request {
		return func(path string) *http.Request {
			return rig.caller.Presenting(t, method, path, fenceDaemonTokenOf(fenceTestProject), body)
		}
	}
	binding := func(session string, revision int) func(string) *http.Request {
		return by(http.MethodPut, map[string]any{"session": session, "status_session": session, "revision": revision})
	}
	const public, internal = "/api/v2/projects/" + fenceTestProject, "/api/internal/projects/" + fenceTestProject
	requireRepeated(t, rig.Serve, public+"/controller", internal+"/controller", "a-controller-at-v2", http.StatusOK, binding("ses-first-controller", 1))
	requireRepeated(t, rig.Serve, internal+"/controller", public+"/controller", "a-controller-at-internal", http.StatusOK, binding("ses-second-controller", 2))

	requireRepeated(t, rig.Serve, public+"/legion-outages", internal+"/outages", "a-join", http.StatusOK,
		by(http.MethodPost, apitest.OutageJoin(1, 1, fenceTestProject+"-1/task", "launch refused")))
	requireRepeated(t, rig.Serve, internal+"/outages", public+"/legion-outages", "an-end", http.StatusOK,
		by(http.MethodPost, map[string]any{"action": "end", "item": 1, "effect": 2}))
	if effects := apitest.CountRows(t, rig.Database, "select count(*) from core_outage_effects"); effects != 2 {
		t.Errorf("a join and an end, each sent at both addresses, left %d effects, want 2", effects)
	}

	raise := by(http.MethodPut, map[string]any{"epoch": 2})
	requireRepeated(t, rig.Serve, public+"/legion/fence", internal+"/fence", "a-raise-at-v2", http.StatusOK, raise)
	requireRepeated(t, rig.Serve, internal+"/fence", public+"/legion/fence", "a-raise-at-internal", http.StatusOK, raise)
}
