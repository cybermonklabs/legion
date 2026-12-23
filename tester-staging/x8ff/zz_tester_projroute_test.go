package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Tester throwaway (INFRA-7548): what GET /api/v2/projects/{key}/issues answers a person for a
// project that does not exist, in a deployment with no private project, so the sight gate passes
// the request on unread and the handler's own check alone answers it.
func TestZZTesterProjectRouteAnswersAMissingProject(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, next_number) values ('P01', 'One public project', 'alice', 10)`); err != nil {
		t.Fatalf("write the project: %v", err)
	}
	handler, _, _ := newTestServer(t, testServerOptions{store: database, clock: clocktest.Held(), settle: pastTheRun})
	for _, target := range []string{"/api/v2/projects/NOPE/issues", "/api/v2/projects/NOPE/issues?changed_after=0", "/api/v2/projects/P01/issues"} {
		request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
		response := httptest.NewRecorder()
		underTheSharedWait(t, "GET "+target, handler).ServeHTTP(response, request)
		t.Logf("PROBE GET %s: status=%d body=%.200s", target, response.Code, response.Body.String())
		if target != "/api/v2/projects/P01/issues" && response.Code != http.StatusNotFound {
			t.Errorf("GET %s answered %d, want 404 PROJECT_NOT_FOUND", target, response.Code)
		}
	}
}
