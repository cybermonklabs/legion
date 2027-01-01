package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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

func TestTheReplayReadsBlocksThatStand(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	upload := func(name, text string) string {
		t.Helper()
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/artifacts", "", map[string]any{"name": name, "content": text, "actor": writer})
		return c.value(t, `select id::text from artifacts where issue_key = 'ED-1' and name = $1`, name)
	}
	upload("lanes.md", "# Lanes\n\nThe first lane.\n\nThe second lane.\n")
	lanes := upload("lanes.md", "# Lanes\n\nNo lane is left.\n")
	deleted := upload("old.md", "# Old\n\nThe queue is gone.\n")
	c.exec(t, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, deleted)
	_, d := c.drawerFor(t, mixRoute{Method: http.MethodGet, Route: "/api/v1/artifacts/{id}/blocks/{block_id}", Family: familyDocuments, Kind: kindRead,
		RequestsPerDay: 1000, Basis: mixBasisExact, Statuses: landing, CallerKinds: map[string]float64{accesslog.KindSharedToken: 1000}, AnswerBytes: mixBytes{P50: 100, P95: 200}})
	read := map[string]bool{}
	for _, pair := range d.s.pools.blockPairs {
		read[pair[0]] = true
		answer := sendAsTheReplay(t, t.Context(), c.handler, mixRequest{method: http.MethodGet, path: "/api/v1/artifacts/" + pair[0] + "/blocks/" + url.PathEscape(pair[1])})
		if answer.Code != http.StatusOK {
			t.Errorf("a block that the replay reads was answered %d, want 200", answer.Code)
		}
	}
	if !read[lanes] || read[deleted] || len(read) < 2 {
		t.Errorf("the replay reads blocks of %d documents (the rewritten one %t, the deleted one %t), want those that stand", len(read), read[lanes], read[deleted])
	}
}
