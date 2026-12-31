//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/toolspec"
)

func TestTheV2IssueReadNamesWhatItBlocksAndCountsItsComments(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "BARV")
	blocker := apitest.CreateOutcomeIssue(t, handler, "BARV", "API: rate limit headers")
	waiting := apitest.CreateOutcomeIssue(t, handler, "BARV", "API: client retries on 429")
	if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+waiting, map[string]any{
		"blocked_by": []string{blocker},
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("block %s on %s: status=%d body=%s", waiting, blocker, patched.Code, patched.Body.String())
	}
	for _, body := range []string{"Which headers does the limit send?", "Retry-After and X-RateLimit-Remaining."} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+blocker+"/comments",
			map[string]any{"body": body}, "chen"); response.Code != http.StatusCreated {
			t.Fatalf("comment on %s: status=%d body=%s", blocker, response.Code, response.Body.String())
		}
	}
	read := func(path string) map[string]json.RawMessage {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[map[string]json.RawMessage](t, response)
	}
	members := func(key string) (blocks []string, comments int) {
		t.Helper()
		answer := read("/api/v2/issues/" + key + "?" + url.Values{"include": {"blocks,comment_count"}}.Encode())
		raw, held := answer["blocks"]
		if !held {
			t.Fatalf("the /api/v2 read of %s with include=blocks carries no blocks: %v", key, answer)
		}
		if err := json.Unmarshal(raw, &blocks); err != nil || blocks == nil {
			t.Fatalf("the /api/v2 read of %s carries blocks %s, want a list: %v", key, raw, err)
		}
		raw, held = answer["comment_count"]
		if !held {
			t.Fatalf("the /api/v2 read of %s with include=comment_count carries no comment_count: %v", key, answer)
		}
		if err := json.Unmarshal(raw, &comments); err != nil {
			t.Fatalf("the /api/v2 read of %s carries comment_count %s: %v", key, raw, err)
		}
		return blocks, comments
	}

	blocks, comments := members(blocker)
	if !slices.Equal(blocks, []string{waiting}) || comments != 2 {
		t.Errorf("the /api/v2 read of %s answers blocks %v and comment_count %d, want [%s] and 2", blocker, blocks, comments, waiting)
	}
	v1 := apitest.DecodeBody[struct {
		Blocks       []string `json:"blocks"`
		CommentCount int      `json:"comment_count"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+blocker, nil, "alice"))
	if !slices.Equal(blocks, v1.Blocks) || comments != v1.CommentCount {
		t.Errorf("the /api/v2 read of %s answers blocks %v and comment_count %d, where /api/v1 answers %v and %d",
			blocker, blocks, comments, v1.Blocks, v1.CommentCount)
	}
	if blocks, comments := members(waiting); len(blocks) != 0 || comments != 0 {
		t.Errorf("the /api/v2 read of %s, which blocks nothing and holds no comment, answers blocks %v and comment_count %d, want [] and 0",
			waiting, blocks, comments)
	}
	for _, member := range []string{"blocks", "comment_count"} {
		if value, held := read("/api/v2/issues/" + blocker)[member]; held {
			t.Errorf("the /api/v2 read of %s with no include= carries %s %s, want none", blocker, member, value)
		}
	}
}

func TestTheV2SearchNamesWhoWroteACommentAMessageAndAnAsk(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCV", "Navigation instruments", "# Instruments\n\nThe astrolabe measures altitude.\n")
	written := func(path string, body map[string]any) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+path, body, "bob")
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	comment := written("/comments", map[string]any{"body": "Replace the sextant diagram."})
	message := written("/messages", map[string]any{"body": "Compass calibration done."})
	ask := written("/asks", map[string]any{"question": "Keep the quadrant?", "options": []map[string]string{{"label": "Yes"}}})
	for _, row := range []struct{ query, kind, id, author string }{
		{"sextant", "comment", comment, "bob"},
		{"compass", "message", message, "bob"},
		{"quadrant", "ask", ask, "bob"},
		{"instruments", "issue", issue.Key, ""},
		{"astrolabe", "document", issue.PrimaryArtifactID, ""},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?"+url.Values{"q": {row.query}}.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("search %q: status=%d body=%s", row.query, response.Code, response.Body.String())
		}
		var hit *displaymodel.SearchResult
		for _, result := range apitest.DecodeBody[search.SearchResultsV2ForTest](t, response).Items {
			if result.Kind == row.kind && result.ID == row.id {
				hit = &result
			}
		}
		switch {
		case hit == nil:
			t.Errorf("search %q answered no %s %s: %s", row.query, row.kind, row.id, response.Body.String())
		case row.author == "" && hit.Author != nil:
			t.Errorf("the %s hit names the author %+v, want none", row.kind, *hit.Author)
		case row.author != "" && (hit.Author == nil || hit.Author.ID != row.author):
			t.Errorf("the %s hit names the author %+v, want %s, who wrote it", row.kind, hit.Author, row.author)
		}
	}
}

func TestTheV2CatalogueServesEachArgumentsBounds(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	argument := func(fields []toolspec.ToolField, name string) toolspec.ToolField {
		t.Helper()
		at := slices.IndexFunc(fields, func(field toolspec.ToolField) bool { return field.Name == name })
		if at < 0 {
			t.Fatalf("dispatch_issue_update takes no %s: %+v", name, fields)
		}
		return fields[at]
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/going-actions", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/going-actions: status=%d body=%s", response.Code, response.Body.String())
	}
	testserver.NewTourContract(t).Hold(t, core.ApiRouteForTest{RouteRow: core.RouteRow{Method: http.MethodGet, Pattern: "/api/v2/going-actions"}}, response)
	actions := apitest.DecodeBody[core.PageForTest[core.GoingActionV2ForTest]](t, response).Items
	at := slices.IndexFunc(actions, func(action core.GoingActionV2ForTest) bool { return action.Action == "dispatch_issue_update" })
	if at < 0 {
		t.Fatalf("GET /api/v2/going-actions holds no dispatch_issue_update: %s", response.Body.String())
	}
	request := actions[at].Request
	bound := func(value *float64) float64 {
		if value == nil {
			return -1
		}
		return *value
	}
	labels := argument(request, "labels_add")
	if bound(labels.Min) != -1 || bound(labels.Max) != contracts.MaxIssueLabels || labels.Item == nil ||
		bound(labels.Item.Min) != 1 || bound(labels.Item.Max) != contracts.IssueLabelMax {
		t.Fatalf("labels_add carries min %v and max %v, each label %+v; want max %d, each label 1 to %d",
			labels.Min, labels.Max, labels.Item, contracts.MaxIssueLabels, contracts.IssueLabelMax)
	}
	if route := argument(request, "route"); route.Min != nil || route.Max != nil {
		t.Errorf("route, which states no bound, carries min %v and max %v, want neither", route.Min, route.Max)
	}
}
