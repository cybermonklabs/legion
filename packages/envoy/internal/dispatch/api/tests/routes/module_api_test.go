//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// Another full member of the deployment did not turn the check-in on.
	"DELETE /api/v2/issues/{key}/check-in",
	// A credential that holds no scope, and a session's own token, are held to what the request names.
	"PATCH /api/v2/me/marks",
	// It admits the session that the request names, on its own token, and no other caller.
	"POST /api/v2/issues/{key}/check-in/reminders",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/check-in/reminders": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			remark := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+fixture.issue+"/comments",
				map[string]any{"body": "Report here on what moved."}, "alice")
			apitest.RequireTaken(t, "write the thread a check-in reminds", remark, http.StatusCreated)
			thread := apitest.DecodeBody[model.Comment](t, remark).ID
			apitest.RequireTaken(t, "turn on the check-in", apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
				"/api/v2/issues/"+fixture.issue+"/check-in", map[string]any{"thread_id": thread, "session_id": "s1"}, "alice"), http.StatusCreated)
			var checkIn string
			if err := rig.Database.Pool.QueryRow(t.Context(), `update check_ins set anchor_at = anchor_at - interval '1 day'
				where thread_id = $1::uuid and state = 'active' returning id::text`, thread).Scan(&checkIn); err != nil {
				t.Fatalf("bring the check-in of thread %s due: %v", thread, err)
			}
			return apitest.BearerRequest(t, rig.Handler, method, fixture.Path(pattern),
				map[string]any{"check_in_id": checkIn, "actor": map[string]any{"kind": "session", "id": "s1"}})
		},
	},
	"POST /api/internal/ci/facts": {postCall: noObject},
})

var _ = apitest.AddRows(callerUnadmitted, "callerUnadmitted", map[string]string{
	"POST /api/internal/ci/facts":        callerNoHostedJob,
	"PUT /api/internal/ci/censuses/{id}": callerNoHostedJob,
})

const callerNoHostedJob = "a hosted CI route admits only a GitHub-hosted job's Actions OIDC token that one hosted CI grant admits, and no caller of these worlds presents one"

var _ = apitest.AddRows(routeCacheControls, "routeCacheControls", map[string]string{
	"GET /api/internal/openapi": openAPICacheControl,
	"GET /api/v2/openapi":       openAPICacheControl,
})

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/me/inbox": true,
})

var _ = callerRequestRows.Add("callerRequestRows", map[string]callerRequest{
	http.MethodGet + " " + core.LiveSocketPatternForTest: func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(m, func(*testing.T) callerSend {
			return callerSend{method: http.MethodGet, target: core.LiveSocketPatternForTest + "?" + contracts.LiveSocketWebBuildParam + "=dev"}
		})
	},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/me/threads": {
		{Name: "an after outside the dismissed threads", Change: refusalQuery("after", "1"), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/issues/{key}/check-in/reminders": {
		{Name: "an ID that names no check-in of the issue", Change: refusalBody("check_in_id", "00000000-0000-4000-8000-000000000000"), Code: apicode.CheckInNotFound},
	},
	"PATCH /api/v2/me/marks": {
		{Name: "a mark whose members are not its kind's", Change: refusalBody("items", []map[string]any{{"kind": "issue", "id": "TOUR-1", "pinned": "yes"}}), Code: apicode.InvalidJSON},
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	map[string]callerWrite{
		"POST /api/v2/issues/{key}/check-in/reminders": func(t *testing.T, tour *testserver.RouteTour) callerSend {
			issueKey, id := testserver.TourDueCheckInOf(t, tour, apitest.TourSession)
			return callerSend{target: "/api/v2/issues/" + issueKey + "/check-in/reminders", body: map[string]any{"check_in_id": id}}
		},
		"POST /api/internal/ci/facts": func(_ *testing.T, _ *testserver.RouteTour) callerSend {
			return callerSend{target: "/api/internal/ci/facts", body: map[string]any{"repository": "example-org/example-repo",
				"workflow": ".github/workflows/envoy.yaml", "ref": "refs/heads/main", "run_id": 30000001, "run_attempt": 1}}
		},
		"PUT /api/internal/ci/censuses/{id}": func(_ *testing.T, _ *testserver.RouteTour) callerSend {
			return callerSend{target: "/api/internal/ci/censuses/" + callerHostedCIRequest, body: map[string]any{"version": 1, "scope": callerHostedCIScope}}
		},
	},
	callerHook("POST /api/v1/check-ins/_test/clock", func(_ *testing.T, _ *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: pattern, body: map[string]any{"offset_seconds": 0}}
	}),
)

var callerHostedCIScope = map[string]string{"repository": "example-org/example-repo", "workflow": ".github/workflows/envoy.yaml", "branch": "main", "event": "workflow_dispatch"}

const callerHostedCIRequest = "fedcba9876543210fedcba9876543210"
