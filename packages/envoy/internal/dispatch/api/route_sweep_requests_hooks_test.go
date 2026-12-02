package api

// route_sweep_requests_hooks_test.go is the write test-hook family of the sweep's request
// builders (sweepRequests, plan A2/A3): every mutating test hook (mounted only under
// Deps.TestHooksEnabled, never by a deployment), at both its /api/v1 path and its /api/v2/_test/
// path (testHookV2Pattern).

import (
	"net/http"
	"strings"
	"testing"
)

// sweepStreamSessionUUID is the valid session UUID sent to the agent-stream publish test hook,
// which parses {session_id} as a UUID (agentStreamSessionID).
const sweepStreamSessionUUID = "11111111-2222-3333-4444-555555555555"

// sweepWriteHookRequests builds the request builder of every mutating test hook at both /api/v1
// and /api/v2 (11 hooks per version, 22 mounts). The three document room/pause hooks per version
// (6 mounts) answer 404 TEST_HOOKS_OFF on newRLSServer because docs.New is built without
// docs.Deps.TestHooks, matching the six GET document test hooks in readRowDrives.
func sweepWriteHookRequests() map[string]sweepRequest {
	requests := map[string]sweepRequest{}
	add := func(method, v1Pattern string, status int, build func(t *testing.T, w *sweepWorld, pattern string, twin bool) sweepSend) {
		for _, pattern := range []string{v1Pattern, testHookV2Pattern(v1Pattern)} {
			mount := method + " " + pattern
			pat := pattern
			requests[mount] = func(_ *testing.T, w *sweepWorld) sweepCall {
				return sweepCall{
					hidden: withSweepIdempotency(mount, func(t *testing.T) sweepSend {
						s := build(t, w, pat, false)
						s.method = method
						return s
					}),
					control: w.alice,
					missing: withSweepIdempotency(mount, func(t *testing.T) sweepSend {
						s := build(t, w, pat, true)
						s.method = method
						return s
					}),
					status: status,
				}
			}
		}
	}
	onDoc := func(method, v1Pattern string, status int, body any) {
		add(method, v1Pattern, status, func(t *testing.T, w *sweepWorld, pattern string, twin bool) sweepSend {
			id := missingUUID()
			if !twin {
				id = w.tour.document(t)
			}
			target := strings.ReplaceAll(pattern, "{id}", id)
			target = strings.ReplaceAll(target, "{point}", "after-commit")
			return sweepSend{target: target, id: id, body: body}
		})
	}
	plain := func(method, v1Pattern string, status int, body any) {
		add(method, v1Pattern, status, func(_ *testing.T, _ *sweepWorld, pattern string, _ bool) sweepSend {
			return sweepSend{target: pattern, body: body}
		})
	}

	add(http.MethodPost, "/api/v1/agents/{session_id}/stream/_test/publish", http.StatusOK,
		func(_ *testing.T, _ *sweepWorld, pattern string, twin bool) sweepSend {
			id := sweepStreamSessionUUID
			if twin {
				id = missingUUID()
			}
			return sweepSend{
				target:      strings.ReplaceAll(pattern, "{session_id}", id),
				id:          id,
				raw:         []byte(`{"v":1,"kind":"test"}`),
				contentType: "application/json",
			}
		})
	onDoc(http.MethodPost, "/api/v1/artifacts/{id}/_test/hold-persistence", http.StatusNotFound, map[string]any{"duration": "10ms"})
	onDoc(http.MethodPut, "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}", http.StatusNotFound, nil)
	onDoc(http.MethodDelete, "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}", http.StatusNotFound, nil)
	onDoc(http.MethodPost, "/api/v1/artifacts/{id}/_test/newer-content", http.StatusNoContent, nil)
	onDoc(http.MethodPost, "/api/v1/artifacts/{id}/_test/outside-schema", http.StatusNoContent, nil)
	plain(http.MethodPost, "/api/v1/artifacts/_test/quiesce", http.StatusOK, nil)
	plain(http.MethodPost, "/api/v1/live/_test/disconnect", http.StatusOK, nil)
	plain(http.MethodPost, "/api/v1/live/_test/rotate", http.StatusOK, nil)
	plain(http.MethodPost, "/api/v1/settings/new-issue/_test", http.StatusOK, map[string]any{"label": "", "session": ""})
	plain(http.MethodPost, "/api/v1/writes/_test/slow", http.StatusOK, map[string]any{"method": "POST", "path": "/api/v1/issues", "delay_ms": 0})

	return requests
}
