//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

type childBlockerAnswer struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type childBlockersRow struct {
	Key      string          `json:"key"`
	Title    string          `json:"title"`
	Status   string          `json:"status"`
	Needs    []string        `json:"needs"`
	Blockers json.RawMessage `json:"blockers"`
}

func readChildBlockers(t *testing.T, handler http.Handler, target, childKey string) childBlockersRow {
	t.Helper()
	answer, _ := issuestest.ReadAsAlice[struct {
		Children []childBlockersRow `json:"children"`
	}](t, handler, target)
	for _, child := range answer.Children {
		if child.Key == childKey {
			return child
		}
	}
	t.Fatalf("GET %s: no child %s in %+v", target, childKey, answer.Children)
	return childBlockersRow{}
}

func requireChildBlockers(t *testing.T, child childBlockersRow, want []childBlockerAnswer) {
	t.Helper()
	if len(child.Blockers) == 0 {
		t.Errorf("child %s has no blockers field; want %+v", child.Key, want)
		return
	}
	var got []childBlockerAnswer
	if err := json.Unmarshal(child.Blockers, &got); err != nil {
		t.Fatalf("decode child %s blockers %s: %v", child.Key, child.Blockers, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("child %s blockers = %+v; want %+v", child.Key, got, want)
	}
}

func TestIssueChildrenCarryEachBlockersTitleAndStatus(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CBLK")
	root := apitest.CreateAtCutIssue(t, handler, "CBLK", "Root", nil)
	child := apitest.CreateAtCutIssue(t, handler, "CBLK", "Child A", map[string]any{"parent": root})
	first := apitest.CreateAtCutIssue(t, handler, "CBLK", "Blocker B", nil)
	second := apitest.CreateAtCutIssue(t, handler, "CBLK", "Blocker C", nil)
	empty := apitest.CreateAtCutIssue(t, handler, "CBLK", "Child E", map[string]any{"parent": root})
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+second, map[string]any{"status": "done"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+first, map[string]any{"status": "todo"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"blocked_by": []string{second, first}}, "alice")

	target := "/api/v1/issues/" + root
	blocked := readChildBlockers(t, handler, target, child)
	if blocked.Title != "Child A" || !reflect.DeepEqual(blocked.Needs, []string{first, second}) {
		t.Errorf("child's title and needs = %q, %v; want Child A and [%s %s]", blocked.Title, blocked.Needs, first, second)
	}
	requireChildBlockers(t, blocked, []childBlockerAnswer{
		{Key: first, Title: "Blocker B", Status: "todo"},
		{Key: second, Title: "Blocker C", Status: "done"},
	})
	requireChildBlockers(t, readChildBlockers(t, handler, target, empty), []childBlockerAnswer{})
}

func TestIssueChildrenBlockersAtACutReadTheCut(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	apitest.CreateTestProject(t, handler, "CBCT")
	root := apitest.CreateAtCutIssue(t, handler, "CBCT", "Root", nil)
	child := apitest.CreateAtCutIssue(t, handler, "CBCT", "Child", map[string]any{"parent": root})
	blocker := apitest.CreateAtCutIssue(t, handler, "CBCT", "Old blocker title", nil)
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{"status": "todo"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"blocked_by": []string{blocker}}, "alice")
	cut := apitest.CutAfterSettling(t, database, settle)
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{"title": "New blocker title", "status": "done"}, "alice")
	settle()

	target := "/api/v1/issues/" + root
	requireChildBlockers(t, readChildBlockers(t, handler, target, child), []childBlockerAnswer{
		{Key: blocker, Title: "New blocker title", Status: "done"},
	})
	requireChildBlockers(t, readChildBlockers(t, handler, testserver.WithAsOf(t, target, cut), child), []childBlockerAnswer{
		{Key: blocker, Title: "Old blocker title", Status: "todo"},
	})
}
