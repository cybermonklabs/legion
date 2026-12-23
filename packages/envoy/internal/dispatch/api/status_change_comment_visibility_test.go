package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestStatusChangeCommentsKeepForeignIssueDetailsPrivate(t *testing.T) {
	t.Parallel()
	for _, option := range []string{"include_children", "unlink_children"} {
		t.Run(option, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateProjectRig(t, testServerOptions{})
			parent := rig.issue(t, brokerTestProject, "Public parent", nil)
			local := rig.issue(t, brokerTestProject, "Child in the same project", map[string]any{"parent": parent})
			foreign := rig.issue(t, privateTestProject, "Child in another project", map[string]any{"parent": parent})
			requireTaken(t, "start the local child",
				rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+local, map[string]any{"status": "in_progress"}), http.StatusOK)
			requireTaken(t, "close the parent",
				rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
					map[string]any{"status": "done", option: true}), http.StatusOK)
			rig.makePrivate(t)
			requireTaken(t, "read the private child without access",
				rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+foreign, nil), http.StatusNotFound)
			localLine := local + " moved from `in_progress` to `done`"
			kind, wantTo := "child.status", any("done")
			if option == "unlink_children" {
				localLine = local + " removed from " + parent
				kind, wantTo = "child.removed", nil
			}
			authorized := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+parent+"/events", nil)
			requireTaken(t, "read activity with access to the child", authorized, http.StatusOK)
			sawForeignMove := false
			for _, event := range decodeBody[[]model.Event](t, authorized) {
				fields, _ := event.Payload.(map[string]any)
				if event.Type == kind && fields["child_key"] == foreign && fields["to"] == wantTo {
					sawForeignMove = true
				}
			}
			if !sawForeignMove {
				t.Fatalf("authorized reader did not receive %s for the private child: %s", kind, authorized.Body)
			}
			for _, path := range []string{
				"/api/v1/issues/" + parent + "/comments",
				"/api/v1/issues/" + parent + "/events",
				"/api/v2/issues/" + parent + "/events",
			} {
				response := rig.send(t, scopedToken, http.MethodGet, path, nil)
				requireTaken(t, "read the parent's activity", response, http.StatusOK)
				body := response.Body.String()
				if !strings.Contains(body, "Dispatch changed the issues below") || !strings.Contains(body, localLine) {
					t.Errorf("%s did not show the summary and the local child's change: %s", path, body)
				}
				if strings.Contains(body, foreign) || strings.Contains(body, "moved from `triage` to `done`") {
					t.Errorf("%s disclosed the foreign child's key or status: %s", path, body)
				}
			}
		})
	}
}

func TestStatusChangeChildCommentDoesNotNameItsPrivateParent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "Parent in a separate project", nil)
	child := rig.issue(t, brokerTestProject, "Public child", map[string]any{"parent": parent})
	requireTaken(t, "close the parent with its child",
		rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
			map[string]any{"status": "done", "include_children": true}), http.StatusOK)
	rig.makePrivate(t)
	requireTaken(t, "read the private parent without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
	response := rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+child+"/comments", nil)
	requireTaken(t, "read the public child's comments", response, http.StatusOK)
	body := response.Body.String()
	if !strings.Contains(body, "Dispatch moved this issue from `triage` to `done`") || strings.Contains(body, parent) {
		t.Errorf("the child's comment must show its own change but not name the private parent: %s", body)
	}
}

func TestStoredStatusChangeCommentsConcealPrivateChildDetails(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of an earlier status change", nil)
	child := rig.issue(t, privateTestProject, "Private child", map[string]any{"parent": parent})
	local := rig.issue(t, brokerTestProject, "Public child", map[string]any{"parent": parent})
	const foreignStatus = "moved from `triage` to `done`"
	const localStatus = "moved from `in_progress` to `done`"
	// Recreate the earlier writer's text through the normal comment storage and event path.
	body := fmt.Sprintf("Dispatch changed the issues below, because alice's status change of %s passed `include_children`. %s\n\n- %s %s (`include_children`)\n- %s %s (`include_children`)",
		parent, statusChangeRuleSentence, child, foreignStatus, local, localStatus)
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, ledger := rig.deps.Docs.Join(t.Context(), tx)
	defer ledger.Discard()
	if err := lockPatchOwners(t.Context(), tx, parent); err != nil {
		t.Fatal(err)
	}
	event, _, err := rig.served.queueIssueComment(t.Context(), tx, ledger, parent, parentStatusRuleActor, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	payload, ok := event.Payload.(model.CommentEventPayload)
	if !ok || payload.ID == "" {
		t.Fatalf("earlier comment has no stored ID: %+v", event)
	}
	id := payload.ID
	list := "/api/v1/issues/" + parent + "/comments"
	previous := rig.send(t, scopedToken, http.MethodGet, list, nil)
	requireTaken(t, "read public comment list", previous, http.StatusOK)
	if !strings.Contains(previous.Body.String(), child) || previous.Header().Get("ETag") == "" {
		t.Fatalf("the comment was not readable with a validator before the project closed: %s", previous.Body)
	}
	rig.makePrivate(t)
	requireTaken(t, "read the child without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+child, nil), http.StatusNotFound)
	bodyPath := "/api/v2/comments/" + id + "/body"
	blockResponse := rig.asPerson(t, http.MethodGet, bodyPath, nil)
	requireTaken(t, "read the indexed comment", blockResponse, http.StatusOK)
	indexed := decodeBody[commentBodyV2](t, blockResponse)
	if len(indexed.Blocks) != 2 {
		t.Fatalf("expected the summary and its list as separate blocks: %s", blockResponse.Body)
	}
	block := "dispatch://" + parent + "/comment/" + id + "#b-" + indexed.Blocks[1].ID
	for _, path := range []string{
		list,
		"/api/v2/issues/" + parent + "/comments",
		"/api/v1/comments/" + id,
		"/api/v1/comments/" + id + "/blocks",
		"/api/v2/comments/" + id + "?include=blocks",
		bodyPath,
		"/api/v1/references?to=" + url.QueryEscape(block),
		"/api/v1/references?to=" + url.QueryEscape(block+"@v1"),
		"/api/v1/issues/" + parent + "/events",
		"/api/v2/issues/" + parent + "/events",
	} {
		t.Run(path, func(t *testing.T) {
			inside := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "authorized read", inside, http.StatusOK)
			for _, value := range []string{child, foreignStatus, local + " " + localStatus} {
				if !strings.Contains(inside.Body.String(), value) {
					t.Fatalf("authorized read lacks %q: %s", value, inside.Body)
				}
			}
			outside := rig.send(t, scopedToken, http.MethodGet, path, nil)
			requireTaken(t, "parent-only read", outside, http.StatusOK)
			if strings.Contains(outside.Body.String(), child) || strings.Contains(outside.Body.String(), foreignStatus) ||
				!strings.Contains(outside.Body.String(), local+" "+localStatus) {
				t.Errorf("parent-only read: want the local move but not private details: %s", outside.Body)
			}
		})
	}
	search := "/api/v1/search?q=triage&keywords_only=true"
	authorizedSearch := rig.asPerson(t, http.MethodGet, search, nil)
	requireTaken(t, "search with access to the child", authorizedSearch, http.StatusOK)
	if !slices.ContainsFunc(decodeBody[displaymodel.SearchResponse](t, authorizedSearch).Results, func(hit displaymodel.SearchResult) bool {
		return hit.ID == id && strings.Contains(hit.Snippet, "triage")
	}) {
		t.Fatalf("authorized search did not return the generated comment's matching text: %s", authorizedSearch.Body)
	}
	restrictedSearch := rig.send(t, scopedToken, http.MethodGet, search, nil)
	requireTaken(t, "search without access to the child", restrictedSearch, http.StatusOK)
	matches := decodeBody[displaymodel.SearchResponse](t, restrictedSearch)
	for _, hit := range matches.Results {
		if hit.ID == id && hit.Snippet != "" {
			t.Errorf("search exposed a snippet of the generated comment: %q", hit.Snippet)
		}
	}
	request := rig.caller.presenting(t, http.MethodGet, list, scopedToken, nil)
	request.Header.Set("If-None-Match", previous.Header().Get("ETag"))
	fresh := rig.serve(request)
	if fresh.Code != http.StatusOK || strings.Contains(fresh.Body.String(), child) {
		t.Errorf("the old validator must not let the reader reuse private details: %d %s", fresh.Code, fresh.Body)
	}
	person := rig.asPerson(t, http.MethodPost, list, map[string]any{"body": body})
	requireTaken(t, "post the same text as a person", person, http.StatusCreated)
	personID := decodeBody[model.Comment](t, person).ID
	if personID == "" {
		t.Fatalf("human comment has no ID: %s", person.Body)
	}
	outside := rig.send(t, scopedToken, http.MethodGet, "/api/v1/comments/"+personID, nil)
	requireTaken(t, "read the person's text", outside, http.StatusOK)
	if got := decodeBody[commentRead](t, outside).Comment.Body; got != body {
		t.Errorf("the person's own text changed: %q", got)
	}
}
