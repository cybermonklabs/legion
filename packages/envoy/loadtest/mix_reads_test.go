package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheReplaysReadsFindTheirRows(t *testing.T) {
	t.Parallel()
	handler := newCopyTestServer(t, storetest.Open(t))
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"READS","name":"Reads"}`)
	copyTestPost(t, handler, "/api/v1/issues", `{"project":"READS","title":"Harbor bridge telemetry","spec":"An issue."}`)
	copyTestPost(t, handler, "/api/v1/issues/READS-1/comments", `{"body":"The telemetry of the east pier is late."}`)
	for _, c := range []struct{ mount, want string }{
		{"GET /api/v1/issues/{key}/comments", "The telemetry of the east pier is late."},
		{"GET /api/v1/credential-requests", ""},
	} {
		path := strings.ReplaceAll(strings.TrimPrefix(c.mount, "GET "), "{key}", "READS-1")
		req := httptest.NewRequest(http.MethodGet, path+"?"+mixReadQueries[c.mount].Query, nil)
		req.Header.Set("X-Dispatch-User", "alice")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), c.want) {
			t.Errorf("the replay's %s answered %d %s, want 200 holding %q", req.URL, res.Code, res.Body, c.want)
		}
	}
}
