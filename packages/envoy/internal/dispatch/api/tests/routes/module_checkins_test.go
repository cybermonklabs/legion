//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// Another full member of the deployment did not turn the check-in on.
	"DELETE /api/v2/issues/{key}/check-in",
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
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"POST /api/v2/issues/{key}/check-in/reminders": {
		{Name: "an ID that names no check-in of the issue", Change: refusalBody("check_in_id", "00000000-0000-4000-8000-000000000000"), Code: apicode.CheckInNotFound},
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	map[string]callerWrite{
		"POST /api/v2/issues/{key}/check-in/reminders": func(t *testing.T, tour *testserver.RouteTour) callerSend {
			issueKey, id := testserver.TourDueCheckInOf(t, tour, apitest.TourSession)
			return callerSend{target: "/api/v2/issues/" + issueKey + "/check-in/reminders", body: map[string]any{"check_in_id": id}}
		},
	},
	callerHook("POST /api/v1/check-ins/_test/clock", func(_ *testing.T, _ *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: pattern, body: map[string]any{"offset_seconds": 0}}
	}),
)
