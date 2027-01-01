//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// TestTheKeyOfAStatusWriteNeedsEveryProjectItsAnswerLists: a status change keeps the issues that it moved in the steps of its key,
// and a write of the state keeps them in the key's own recovery point. Both answers name an issue of another project again when the
// request is repeated, so both keys need that project too.
func TestTheKeyOfAStatusWriteNeedsEveryProjectItsAnswerLists(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "ALPHA", "BETA")
	for _, test := range []struct {
		name, key, method, path string
		body                    map[string]any
	}{
		{"a status change", "status-change", http.MethodPost, "/api/v1/issues/%s/status-change", map[string]any{"status": "done", "include_children": true}},
		{"a write of the state", "state-write", http.MethodPut, "/api/v2/issues/%s/state", map[string]any{"state": "done", "include_children": true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			file := func(project, parent string) string {
				t.Helper()
				body := map[string]any{"project": project, "title": test.name + " in " + project, "force": true}
				if parent != "" {
					body["parent"] = parent
				}
				return apitest.CreatedIssue(t, "file an issue in "+project, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")).Key
			}
			named := file("ALPHA", "")
			file("BETA", named)
			for _, sent := range []struct {
				what     string
				replayed bool
			}{{"the first request", false}, {"its repeat", true}} {
				answer := apitest.WantStatus(t, sent.what, apitest.KeyedRequest(t, handler, test.method, fmt.Sprintf(test.path, named), test.body, "alice", test.key), http.StatusOK)
				if apitest.Replayed(answer) != sent.replayed {
					t.Fatalf("%s is answered as a repeat: %t, want %t", sent.what, !sent.replayed, sent.replayed)
				}
				var project string
				var also []string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(subject_project, ''), target_project_keys from request_keys where idempotency_key = $1`,
					test.key).Scan(&project, &also); err != nil {
					t.Fatal(err)
				}
				if project != "ALPHA" || !slices.Equal(also, []string{"ALPHA", "BETA"}) {
					t.Errorf("after %s the key stands in %q and needs %v, want ALPHA, and ALPHA and BETA", sent.what, project, also)
				}
			}
		})
	}
}
