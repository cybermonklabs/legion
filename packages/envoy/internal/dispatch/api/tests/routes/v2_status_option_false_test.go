//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAV2StatusOptionSentFalseAsksForNothing(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	options := []string{"include_children", "unlink_children", "include_parent", "dry_run"}
	keys := apitest.CreateListedIssues(t, handler, "OPTS", len(options))
	for index, option := range options {
		key := keys[index]
		for _, write := range []struct {
			body  map[string]any
			check func(model.Issue) bool
		}{
			{map[string]any{"title": "x", option: false}, func(issue model.Issue) bool { return issue.Title == "x" }},
			{map[string]any{"status": "in_progress", option: false}, func(issue model.Issue) bool { return issue.Status == "in_progress" }},
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+key, write.body, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("PATCH /api/v2/issues/%s with %v answered %d %s, want 200 with the issue", key, write.body, response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
			_, changed := answer["changed"]
			_, wrapped := answer["issue"]
			issue := apitest.DecodeBody[model.Issue](t, response)
			if changed || wrapped || issue.Key != key || !write.check(issue) {
				t.Fatalf("PATCH /api/v2/issues/%s with %v answered %s, want the issue as the write left it, not {issue, changed}", key, write.body, response.Body.String())
			}
		}
	}
}
