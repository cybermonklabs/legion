//go:build testhooks

package callerfixture

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AppendRows(&CallerDaemonMounts, "callerDaemonMounts", apitest.Itself, []string{
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v2/issues/{key}/steps/{id}/experiment",
	"PUT /api/v2/issues/{key}/steps/{id}/rating",
})

var _ = apitest.AppendRows(&CallerIssuePlanMounts, "callerIssuePlanMounts", apitest.Itself, []string{
	"PUT /api/v2/issues/{key}/plans/{id}",
})

var _ = callerWriteRows.Add("callerWriteRows", map[string]callerWrite{
	ReportWriteRow: func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		t.Helper()
		made := CallerTourWrites(testserver.TourSteps())[ReportWriteRow].Setup(t, tour)
		bound, err := tour.Database.Pool.Exec(context.Background(), `update workflow_run_launches set session = $2 where run_id = $1::uuid`, made.Path["run"], apitest.TourSession)
		if err != nil || bound.RowsAffected() != 1 {
			t.Fatalf("bind the launch of the run %s to %s: %v (%v)", made.Path["run"], apitest.TourSession, bound, err)
		}
		return CallerSend{Target: CallerFilled(t, strings.TrimPrefix(ReportWriteRow, "PUT "), made.Path, nil), Body: made.Body}
	},
	"PUT /api/v1/projects/{key}/legion/daemon": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/projects/" + tour.ProjectOf(t, tour.Issue(t)) + "/legion/daemon", Body: callerDaemonBody()}
	},
	"DELETE /api/v1/projects/{key}/legion/daemon": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		key := tour.ProjectOf(t, tour.Issue(t))
		if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/legion/daemon", callerDaemonBody(), "alice"); put.Code != http.StatusOK {
			t.Fatalf("name %s's Legion daemon: status=%d body=%s", key, put.Code, apitest.CutBody(put.Body.String()))
		}
		return CallerSend{Target: "/api/v1/projects/" + key + "/legion/daemon"}
	},
	"PUT /api/v2/projects/{key}/legion/daemon": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v2/projects/" + tour.ProjectOf(t, tour.Issue(t)) + "/legion/daemon", Body: callerDaemonBody()}
	},
	"DELETE /api/v2/projects/{key}/legion/daemon": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		key := tour.ProjectOf(t, tour.Issue(t))
		if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/legion/daemon", callerDaemonBody(), "alice"); put.Code != http.StatusOK {
			t.Fatalf("name %s's Legion daemon: status=%d body=%s", key, put.Code, apitest.CutBody(put.Body.String()))
		}
		return CallerSend{Target: "/api/v2/projects/" + key + "/legion/daemon"}
	},
})

var _ = callerRequestRows.Add("callerRequestRows", map[string]CallerRequest{
	"POST /api/v2/issues/{key}/tasks/{task}/take":                     callerTaskWrite,
	"POST /api/v2/issues/{key}/tasks/{task}/release/close":            callerTaskWrite,
	"POST /api/v2/issues/{key}/tasks/{task}/release/open":             callerTaskWrite,
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution": callerTaskWrite,
	"PUT /api/v2/issues/{key}/workflow/waits/{id}":                    callerWorkflowWait,
	"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement":    callerWorkflowWait,
	"PUT /api/v2/issues/{key}/workflow/import":                        callerWorkflowImport,
	"PUT /api/v2/issues/{key}/workflow/import/continuation":           callerWorkflowImport,
})

var _ = callerRequestChanges.Add("callerRequestChanges", map[string]func(CallerRequest) CallerRequest{
	"POST /api/v2/issues/{key}/parent-approvals": func(build CallerRequest) CallerRequest {
		return func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
			made := build(t, w, m)
			return func(t *testing.T) CallerBuilt {
				built := made(t)
				child := m.PathValue(built.Send.Target, "{key}")
				w.HoldParentArchitect(t, child, w.Session)
				return built
			}
		}
	},
})

func callerDaemonBody() map[string]any {
	return map[string]any{"state_url": "http://legion-tour.example:13370"}
}
