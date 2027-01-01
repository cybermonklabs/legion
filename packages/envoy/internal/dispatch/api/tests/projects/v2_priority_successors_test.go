//go:build testhooks

package projects_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func TestTheV2IssueListTakesOwnAsTheV1ListDoes(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "OWN")
	priority := apitest.CreateTestPriority(t, handler, map[string]any{"id": "keep-the-lights", "title": "Keep the lights"}, "alice").ID
	parent := apitest.CreateIssue(t, handler, map[string]any{
		"project": "OWN", "title": "States the priority", "force": true, "advances": []string{priority},
	}, "alice")
	inherits := apitest.CreateIssue(t, handler, map[string]any{
		"project": "OWN", "title": "Inherits the priority", "force": true, "parent": parent.Key,
	}, "alice")
	restates := apitest.CreateIssue(t, handler, map[string]any{
		"project": "OWN", "title": "Restates the priority", "force": true, "parent": parent.Key, "advances": []string{priority},
	}, "alice")
	v2Keys := func(t *testing.T, target string) []string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		keys := []string{}
		for _, row := range apitest.DecodeBody[issues.IssueListPageV2ForTest](t, response).Items {
			if row.LastEventID == nil {
				t.Errorf("GET %s item %s has null last_event_id, want its newest event id", target, row.Key)
			}
			keys = append(keys, row.Key)
		}
		slices.Sort(keys)
		return keys
	}
	for _, each := range []struct {
		query string
		want  []string
	}{
		{"advances=" + priority, []string{parent.Key, inherits.Key, restates.Key}},
		{"advances=" + priority + "&own=true", []string{parent.Key}},
		{"advances=any&own=true", []string{parent.Key}},
		{"advances=none&own=true", []string{}},
	} {
		want := slices.Sorted(slices.Values(each.want))
		var v1 []string
		for _, row := range issuestest.V1ListedIssues(t, handler, "project=OWN&"+each.query) {
			v1 = append(v1, row.Key)
		}
		slices.Sort(v1)
		if !slices.Equal(v1, want) {
			t.Errorf("GET /api/v1/issues?project=OWN&%s answers %v, want %v", each.query, v1, want)
		}
		if v2 := v2Keys(t, "/api/v2/issues?project=OWN&"+each.query); !slices.Equal(v2, want) {
			t.Errorf("GET /api/v2/issues?project=OWN&%s answers %v, want %v as /api/v1 answers", each.query, v2, want)
		}
		if v2 := v2Keys(t, "/api/v2/projects/OWN/issues?"+each.query); !slices.Equal(v2, want) {
			t.Errorf("GET /api/v2/projects/OWN/issues?%s answers %v, want %v as /api/v1 answers", each.query, v2, want)
		}
	}
}

func TestTheV2PriorityRoutesAnswerExactnessAndTakeExpected(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	const (
		id      = "exact-heading"
		exact   = "# Why\n\nEvery machine runs the daemon."
		refused = "# Why\n\n<div>now HTML</div>"
	)
	created := apitest.DecodeBody[displaymodel.Priority](t, priorityTreesRequest(t, handler, http.MethodPost, "/api/v2/priorities",
		map[string]any{"id": id, "title": "Exact heading", "description": exact}, http.StatusCreated))
	requireExactness(t, "the /api/v2 create's answer", created, true)

	listed := apitest.DecodeBody[core.PageForTest[displaymodel.PriorityRow]](t, apitest.TreesRequest(t, handler, "/api/v2/priorities", true))
	index := slices.IndexFunc(listed.Items, func(row displaymodel.PriorityRow) bool { return row.ID == id })
	if index < 0 {
		t.Fatalf("GET /api/v2/priorities lists no %s: %+v", id, listed.Items)
	}
	requireExactness(t, "the /api/v2 listing's row", listed.Items[index].Priority, true)

	patched := apitest.DecodeBody[displaymodel.Priority](t, priorityTreesRequest(t, handler, http.MethodPatch, "/api/v2/priorities/"+id,
		map[string]any{"description": refused, "expected": map[string]any{"description": exact}}, http.StatusOK))
	requireExactness(t, "the /api/v2 write's answer", patched, false)

	stale := priorityTreesRequest(t, handler, http.MethodPatch, "/api/v2/priorities/"+id,
		map[string]any{"description": "Written over a change unseen", "expected": map[string]any{"description": exact}},
		http.StatusConflict)
	if code, _ := testserver.RefusalOf(t, stale); code != apicode.PriorityChanged.Name() {
		t.Fatalf("a write from a description no longer stored: code=%s, want %s", code, apicode.PriorityChanged.Name())
	}
	if got := apitest.ReadTestPriority(t, handler, id).Description; got != refused {
		t.Fatalf("the refused write left the description %q, want %q", got, refused)
	}
}
