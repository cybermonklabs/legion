//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestStatusChangeCommentsKeepForeignIssueDetailsPrivate(t *testing.T) {
	t.Parallel()
	for _, option := range []string{"include_children", "unlink_children"} {
		t.Run(option, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			parent := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
			local := rig.Issue(t, apitest.BrokerTestProject, "Child in the same project", map[string]any{"parent": parent})
			foreign := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", map[string]any{"parent": parent})
			apitest.RequireTaken(t, "start the local child",
				rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+local, map[string]any{"status": "in_progress"}), http.StatusOK)
			apitest.RequireTaken(t, "close the parent",
				rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
					map[string]any{"status": "done", option: true}), http.StatusOK)
			rig.MakePrivate(t)
			apitest.RequireTaken(t, "read the private child without access",
				rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+foreign, nil), http.StatusNotFound)
			localLine := local + " moved from `in_progress` to `done`"
			kind, wantTo := "child.status", any("done")
			if option == "unlink_children" {
				localLine = local + " removed from " + parent
				kind, wantTo = "child.removed", nil
			}
			authorized := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+parent+"/events", nil)
			apitest.RequireTaken(t, "read activity with access to the child", authorized, http.StatusOK)
			sawForeignMove := false
			for _, event := range apitest.DecodeBody[[]model.Event](t, authorized) {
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
				response := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
				apitest.RequireTaken(t, "read the parent's activity", response, http.StatusOK)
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
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Parent in a separate project", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Public child", map[string]any{"parent": parent})
	apitest.RequireTaken(t, "close the parent with its child",
		rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
			map[string]any{"status": "done", "include_children": true}), http.StatusOK)
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "read the private parent without access",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
	response := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+child+"/comments", nil)
	apitest.RequireTaken(t, "read the public child's comments", response, http.StatusOK)
	body := response.Body.String()
	if !strings.Contains(body, "Dispatch moved this issue from `triage` to `done`") || strings.Contains(body, parent) {
		t.Errorf("the child's comment must show its own change but not name the private parent: %s", body)
	}
}

func TestStoredStatusChangeCommentsConcealPrivateChildDetails(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of an earlier status change", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private child", map[string]any{"parent": parent})
	local := rig.Issue(t, apitest.BrokerTestProject, "Public child", map[string]any{"parent": parent})
	const foreignStatus = "moved from `triage` to `done`"
	const localStatus = "moved from `in_progress` to `done`"
	body := fmt.Sprintf("Dispatch changed the issues below, because alice's status change of %s passed `include_children`. %s\n\n- %s %s (`include_children`)\n- %s %s (`include_children`)",
		parent, core.StatusChangeRuleSentenceForTest, child, foreignStatus, local, localStatus)
	id := testserver.StoreLegacyStatusComment(t, rig, parent, body)
	list := "/api/v1/issues/" + parent + "/comments"
	validators := make(map[string]string, 2)
	for _, path := range []string{list, "/api/v2/issues/" + parent + "/comments"} {
		previous := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		apitest.RequireTaken(t, "read public comment list", previous, http.StatusOK)
		if !strings.Contains(previous.Body.String(), child) || previous.Header().Get("ETag") == "" {
			t.Fatalf("%s: the comment was not readable with a validator before the project closed: %s", path, previous.Body)
		}
		validators[path] = previous.Header().Get("ETag")
	}
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "read the child without access",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+child, nil), http.StatusNotFound)
	bodyPath := "/api/v2/comments/" + id + "/body"
	blockResponse := rig.AsPerson(t, http.MethodGet, bodyPath, nil)
	apitest.RequireTaken(t, "read the indexed comment", blockResponse, http.StatusOK)
	indexed := apitest.DecodeBody[conversations.CommentBodyV2ForTest](t, blockResponse)
	if len(indexed.Blocks) != 2 {
		t.Fatalf("expected the summary and its list as separate blocks: %s", blockResponse.Body)
	}
	block := "dispatch://" + parent + "/comment/" + id + "#b-" + indexed.Blocks[1].ID
	for _, read := range []struct{ name, path string }{
		{"the issue's comments on v1", list},
		{"the issue's comments on v2", "/api/v2/issues/" + parent + "/comments"},
		{"the comment itself on v1", "/api/v1/comments/" + id},
		{"the comment's blocks on v1", "/api/v1/comments/" + id + "/blocks"},
		{"the comment with its blocks on v2", "/api/v2/comments/" + id + "?include=blocks"},
		{"the comment's body on v2", bodyPath},
		{"references to the comment's block", "/api/v1/references?to=" + url.QueryEscape(block)},
		{"references to the comment's block at v1", "/api/v1/references?to=" + url.QueryEscape(block+"@v1")},
		{"the issue's events on v1", "/api/v1/issues/" + parent + "/events"},
		{"the issue's events on v2", "/api/v2/issues/" + parent + "/events"},
	} {
		t.Run(read.name, func(t *testing.T) {
			inside := rig.AsPerson(t, http.MethodGet, read.path, nil)
			apitest.RequireTaken(t, "authorized read of "+read.path, inside, http.StatusOK)
			for _, value := range []string{child, foreignStatus, local + " " + localStatus} {
				if !strings.Contains(inside.Body.String(), value) {
					t.Fatalf("authorized read of %s lacks %q: %s", read.path, value, inside.Body)
				}
			}
			outside := rig.Send(t, apitest.ScopedToken, http.MethodGet, read.path, nil)
			apitest.RequireTaken(t, "parent-only read of "+read.path, outside, http.StatusOK)
			if strings.Contains(outside.Body.String(), child) || strings.Contains(outside.Body.String(), foreignStatus) ||
				!strings.Contains(outside.Body.String(), local+" "+localStatus) {
				t.Errorf("parent-only read of %s: want the local move but not private details: %s", read.path, outside.Body)
			}
		})
	}
	t.Run("search matches only the visible text of the generated comment", func(t *testing.T) {
		search := func(query string) string {
			return "/api/v1/search?kind=comment&keywords_only=true&q=" + url.QueryEscape(query)
		}
		authorized := rig.AsPerson(t, http.MethodGet, search("triage"), nil)
		apitest.RequireTaken(t, "search with access to the child", authorized, http.StatusOK)
		full := apitest.DecodeBody[displaymodel.SearchResponse](t, authorized)
		if full.Total != 1 || len(full.Results) != 1 || full.Results[0].ID != id ||
			!strings.Contains(full.Results[0].Snippet, "triage") {
			t.Fatalf("authorized search did not return the one generated comment matching the private term: %s", authorized.Body)
		}
		restricted := rig.Send(t, apitest.ScopedToken, http.MethodGet, search("triage"), nil)
		apitest.RequireTaken(t, "search for the private term without access to the child", restricted, http.StatusOK)
		matches := apitest.DecodeBody[displaymodel.SearchResponse](t, restricted)
		if matches.Total != 0 || matches.Reachable != 0 || len(matches.Results) != 0 {
			t.Errorf("the private term found or counted the generated comment: %s", restricted.Body)
		}
		withoutHighlight := strings.NewReplacer("<mark>", "", "</mark>", "")
		for _, query := range []string{"in_progress", "in_progress -triage"} {
			visibleSearch := rig.Send(t, apitest.ScopedToken, http.MethodGet, search(query), nil)
			apitest.RequireTaken(t, "search the visible move without access to the child", visibleSearch, http.StatusOK)
			visible := apitest.DecodeBody[displaymodel.SearchResponse](t, visibleSearch)
			if visible.Total != 1 || visible.Reachable != 1 || len(visible.Results) != 1 || visible.Results[0].ID != id {
				t.Errorf("search %q must find and count the one generated comment: %s", query, visibleSearch.Body)
				continue
			}
			snippet := withoutHighlight.Replace(visible.Results[0].Snippet)
			if !strings.Contains(snippet, "in_progress") || strings.Contains(snippet, "triage") || strings.Contains(snippet, child) {
				t.Errorf("search %q must find and count the visible move only: %s", query, visibleSearch.Body)
			}
		}
	})
	t.Run("cache validators change when access changes", func(t *testing.T) {
		for path, tag := range validators {
			request := rig.Caller.Presenting(t, http.MethodGet, path, apitest.ScopedToken, nil)
			request.Header.Set("If-None-Match", tag)
			fresh := rig.Serve(request)
			if fresh.Code != http.StatusOK || strings.Contains(fresh.Body.String(), child) {
				t.Errorf("%s: the old validator must not let the reader reuse private details: %d %s", path, fresh.Code, fresh.Body)
			}
		}
	})
	t.Run("a person's identical text stays unchanged", func(t *testing.T) {
		person := rig.AsPerson(t, http.MethodPost, list, map[string]any{"body": body})
		apitest.RequireTaken(t, "post the same text as a person", person, http.StatusCreated)
		personID := apitest.DecodeBody[model.Comment](t, person).ID
		if personID == "" {
			t.Fatalf("human comment has no ID: %s", person.Body)
		}
		outside := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/comments/"+personID, nil)
		apitest.RequireTaken(t, "read the person's text", outside, http.StatusOK)
		if got := apitest.DecodeBody[core.CommentReadForTest](t, outside).Comment.Body; got != body {
			t.Errorf("the person's own text changed: %q", got)
		}
	})
}

func TestGeneratedStatusReferenceExcerptUsesVisibleSource(t *testing.T) {
	t.Parallel()
	trace := &apitest.BackendStatements{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: trace})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible issue named in the comment", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private issue named in the comment", nil)
	prefix := "Dispatch reopened " + visible + " because "
	suffix := " with " + hidden
	var cuts []string
	for _, filler := range []string{"r", "s"} {
		cut := prefix + strings.Repeat(filler, 480-len(prefix)-len(suffix)) + suffix
		cuts = append(cuts, cut)
		testserver.StoreLegacyStatusComment(t, rig, parent, cut+" still open.")
	}
	rig.MakePrivate(t)
	path := "/api/v1/references?to=" + url.QueryEscape("dispatch://"+visible)
	authorized := rig.AsPerson(t, http.MethodGet, path, nil)
	apitest.RequireTaken(t, "read generated status excerpts with both projects", authorized, http.StatusOK)
	find := func(response *httptest.ResponseRecorder) []string {
		t.Helper()
		var excerpts []string
		for _, edge := range apitest.DecodeBody[core.GraphReferencesReadForTest](t, response).Edges {
			if edge.Excerpt != nil && strings.HasPrefix(edge.Excerpt.Text, prefix) {
				excerpts = append(excerpts, edge.Excerpt.Text)
			}
		}
		return excerpts
	}
	slices.Sort(cuts)
	if got := find(authorized); !slices.Equal(slices.Sorted(slices.Values(got)), cuts) {
		t.Fatalf("authorized excerpts must end at the private issue key, got %q: %s", got, authorized.Body)
	}
	from := len(trace.Statements())
	restricted := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	apitest.RequireTaken(t, "read generated status excerpts without the named project", restricted, http.StatusOK)
	if got := find(restricted); len(got) != len(cuts) {
		t.Errorf("the restricted reader lost the visible excerpts: %s", restricted.Body)
	}
	var reads int
	readEdgesInTx := make(map[uint32]bool)
	for _, event := range trace.Statements()[from:] {
		switch {
		case apitest.SearchTransactionBegins(event.Sql):
			readEdgesInTx[event.Pid] = false
		case apitest.SearchTransactionEnds(event.Sql):
			delete(readEdgesInTx, event.Pid)
		case strings.Contains(event.Sql, refs.EdgesTag):
			if _, inTx := readEdgesInTx[event.Pid]; !inTx {
				t.Errorf("the edge read on backend %d had no open transaction", event.Pid)
				continue
			}
			readEdgesInTx[event.Pid] = true
		case strings.Contains(event.Sql, "from comment_block_texts"):
			reads++
			if !readEdgesInTx[event.Pid] {
				t.Errorf("comment block text was read outside the reference list's transaction")
			}
		}
	}
	if reads != 1 {
		t.Errorf("the %d generated excerpts read full comment block text in %d statements, want one", len(cuts), reads)
	}
	if strings.Contains(restricted.Body.String(), hidden) {
		t.Errorf("restricted response contains the private issue: %s", restricted.Body)
	}
}

func TestAQueuedCommentNamesAnIssueThatItsTransactionCreates(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The issue of the comment", "Context\n")
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, ledger := deps.Docs.Join(t.Context(), tx)
	defer ledger.Discard()
	if err := core.LockPatchOwnersForTest(t.Context(), tx, issue.Key); err != nil {
		t.Fatal(err)
	}
	ledger.RegisterPendingIssue("TEST-99")
	event, _, err := api.ServerQueueIssueCommentForTest(served, t.Context(), tx, ledger, core.IssueOwnerForTest(issue.Key), core.ParentStatusRuleActorForTest, "It follows dispatch://TEST-99.")
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	changed := event.Payload.(model.CommentEventPayload).ReferencesChanged
	if !slices.ContainsFunc(changed, func(target model.ChangedReference) bool { return target.Kind == "issue" && target.ID == "TEST-99" }) {
		t.Errorf("the comment's event names the changed references %+v, want the issue that the same transaction creates", changed)
	}
}

func TestCommentEventsProjectTheGeneratedSourceNotTheEventActor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private child", map[string]any{"parent": parent})
	const privateStatus = "triage"
	const replyBody = "This reply stays visible."
	body := "Dispatch changed these issues.\n\n- " + child + " moved from `" + privateStatus + "` to `done` (`include_children`)"
	comment := testserver.StoreLegacyStatusComment(t, rig, parent, body)
	bodyResponse := rig.AsPerson(t, http.MethodGet, "/api/v2/comments/"+comment+"/body", nil)
	apitest.RequireTaken(t, "read the generated comment's blocks", bodyResponse, http.StatusOK)
	blocks := apitest.DecodeBody[conversations.CommentBodyV2ForTest](t, bodyResponse).Blocks
	if len(blocks) != 2 {
		t.Fatalf("want the generated move in its own block: %s", bodyResponse.Body)
	}
	quotingStatus := map[string]any{
		"body": replyBody, "reply_to": comment, "reply_to_block": blocks[1].ID, "quote": privateStatus,
	}
	const colleague = "bob"
	as := func(login, method, path string, body any) *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), login))
	}
	ownReply := as(colleague, http.MethodPost, "/api/v1/issues/"+parent+"/comments", quotingStatus)
	apitest.RequireTaken(t, "a colleague quotes the status before the project is private", ownReply, http.StatusCreated)
	ownReplyID := apitest.DecodeBody[model.Comment](t, ownReply).ID
	rig.MakePrivate(t)
	reply := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", quotingStatus)
	apitest.RequireTaken(t, "a person quotes just the private status", reply, http.StatusCreated)
	replyID := apitest.DecodeBody[model.Comment](t, reply).ID
	apitest.RequireTaken(t, "a person resolves the generated comment",
		rig.AsPerson(t, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", nil), http.StatusOK)
	path := "/api/v1/issues/" + parent + "/events"
	for _, authorized := range []bool{true, false} {
		var response *httptest.ResponseRecorder
		if authorized {
			response = rig.AsPerson(t, http.MethodGet, path, nil)
		} else {
			response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		}
		apitest.RequireTaken(t, "read comment events", response, http.StatusOK)
		var resolved, quoted bool
		for _, event := range apitest.DecodeBody[[]apitest.FeedEvent](t, response) {
			if !strings.HasPrefix(event.Type, "comment.") {
				continue
			}
			var payload model.CommentEventPayload
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			switch {
			case payload.ID == comment && event.Type == "comment.resolved":
				resolved = true
				if strings.Contains(payload.Body, child) != authorized || strings.Contains(payload.Body, privateStatus) != authorized {
					t.Errorf("person's resolve, both-projects reader %t: %s", authorized, event.Payload)
				}
			case payload.ID == replyID && event.Type == "comment.created":
				quoted = true
				if payload.Body != replyBody || payload.ReplyBlock == nil ||
					strings.Contains(payload.ReplyBlock.Text, child) != authorized ||
					(payload.ReplyBlock.Quote != nil && *payload.ReplyBlock.Quote == privateStatus) != authorized {
					t.Errorf("person's reply, both-projects reader %t: %s", authorized, event.Payload)
				}
			}
		}
		if !resolved || !quoted {
			t.Errorf("did not exercise both the resolve and reply event, authorized %t: %s", authorized, response.Body)
		}
	}
	requireSeen := func(t *testing.T, login string, response *httptest.ResponseRecorder, id string) {
		t.Helper()
		apitest.RequireTaken(t, "a reply that quotes the status, as "+login, response, http.StatusOK)
		if login == apitest.BrokerTestPerson {
			apitest.RequireQuoted(t, "the reply as "+login, response.Body.Bytes(), id, apitest.Quoting(privateStatus, 0))
			return
		}
		apitest.RequireQuoted(t, "the reply as "+login, response.Body.Bytes(), id, apitest.Withheld)
		for _, private := range []string{child, "Private child", privateStatus} {
			if strings.Contains(response.Body.String(), private) {
				t.Errorf("the answer to %s holds %q: %s", login, private, response.Body)
			}
		}
	}
	for _, login := range []string{apitest.BrokerTestPerson, colleague} {
		for _, read := range []string{
			"/api/v1/comments/" + replyID,
			"/api/v2/comments/" + replyID,
			"/api/v1/issues/" + parent + "/comments",
			"/api/v1/issues/" + parent + "/comments?order=activity",
			"/api/v1/issues/" + parent + "/messages/" + replyID,
		} {
			t.Run(login+read, func(t *testing.T) {
				requireSeen(t, login, as(login, http.MethodGet, read, nil), replyID)
			})
		}
	}
	t.Run("the answer to a colleague's edit", func(t *testing.T) {
		requireSeen(t, colleague, as(colleague, http.MethodPatch, "/api/v1/comments/"+ownReplyID,
			map[string]any{"body": "This reply stays visible, edited."}), ownReplyID)
	})
}

func TestStoredStatusRepairCommentsConcealPrivateIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible repaired issue", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private issue named in repair", nil)
	rig.MakePrivate(t)
	for _, body := range []string{
		fmt.Sprintf("Dispatch's parent status rule (R24): %s, in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.", child),
		fmt.Sprintf("Dispatch's parent status rule (R24): %s is done and this issue is not, so Dispatch removed the link. This issue keeps its status, its labels and the issues under it.", child),
	} {
		id := testserver.StoreLegacyStatusComment(t, rig, parent, body)
		path := "/api/v1/comments/" + id
		full := rig.AsPerson(t, http.MethodGet, path, nil)
		apitest.RequireTaken(t, "read a repair comment with both projects", full, http.StatusOK)
		if got := apitest.DecodeBody[core.CommentReadForTest](t, full).Comment.Body; got != body {
			t.Fatalf("authorized repair text changed: %q", got)
		}
		limited := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		apitest.RequireTaken(t, "read a repair comment without the named project", limited, http.StatusOK)
		if got := apitest.DecodeBody[core.CommentReadForTest](t, limited).Comment.Body; got != "Dispatch changed this issue because of an issue." {
			t.Errorf("restricted repair text: %q", got)
		}
	}
}
