//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// TestEveryIssueWriteKeepsItsKeyItsProjectsKeyAndNumber holds the server's issue writes to the
// shape the /api/v2 issue list's roots= reads a parent's project from (issueBoardRootsArmV2): an
// issue's key is its project's key, a hyphen and its number. It creates an issue in each of two
// projects and a child of each under the other's issue, then writes the child through each field
// the issue PATCH takes, its parent moved back across the projects and cleared among them, and
// through the status change, and after each write reads every issue's key, project and number.
// No write may change an existing issue's key or project_key, so the creates are the writes that
// make the shape.
//
// The control is issue_create.go building the key from another project's key than the one it
// inserts: the test fails at the first create, naming the issue.
func TestEveryIssueWriteKeepsItsKeyItsProjectsKeyAndNumber(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keep := func(write string) {
		t.Helper()
		rows, err := database.Pool.Query(context.Background(), `
			select key, project_key, number from issues
			where key is distinct from project_key || '-' || number
			order by key`)
		if err != nil {
			t.Fatalf("after %s: read the issues' keys: %v", write, err)
		}
		defer rows.Close()
		for rows.Next() {
			var key, project string
			var number int
			if err := rows.Scan(&key, &project, &number); err != nil {
				t.Fatalf("after %s: read the issues' keys: %v", write, err)
			}
			t.Errorf("after %s: issue %s is in project %s with number %d, so its key is not %s-%d", write, key, project, number, project, number)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("after %s: read the issues' keys: %v", write, err)
		}
	}
	write := func(name, method, target string, body any) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, method, target, body, "alice"); response.Code >= 300 {
			t.Fatalf("%s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		keep(name)
	}

	first := apitest.CreateInteractionIssue(t, handler, "KEYA", "The first project's issue", "# Spec\n\nA.\n").Key
	keep("the create of " + first)
	second := apitest.CreateInteractionIssue(t, handler, "KEYB", "The second project's issue", "# Spec\n\nB.\n").Key
	keep("the create of " + second)
	create := func(project, parent string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "A child in " + project + " under " + parent, "parent": parent,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create a child in %s under %s: status=%d body=%s", project, parent, response.Code, response.Body.String())
		}
		key := apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
		keep("the create of " + key)
		return key
	}
	child := create("KEYB", first)
	create("KEYA", second)

	path := "/api/v1/issues/" + child
	for _, edit := range []struct {
		name string
		body map[string]any
	}{
		{"title", map[string]any{"title": "A renamed child"}},
		{"status", map[string]any{"status": "in_progress"}},
		{"priority", map[string]any{"priority": 1}},
		{"assignee", map[string]any{"assignee": "bob"}},
		{"labels", map[string]any{"labels": []string{"keys"}}},
		{"route", map[string]any{"route": "role:reviewer"}},
		{"parent, moved into its own project", map[string]any{"parent": second}},
		{"parent, moved back across the projects", map[string]any{"parent": first}},
		{"parent, cleared", map[string]any{"parent": nil}},
	} {
		write(fmt.Sprintf("the PATCH of %s's %s", child, edit.name), http.MethodPatch, path, edit.body)
	}
	write("the status change of "+first+" and its children", http.MethodPost, "/api/v1/issues/"+first+"/status-change",
		map[string]any{"status": "in_progress", "include_children": true})
}
