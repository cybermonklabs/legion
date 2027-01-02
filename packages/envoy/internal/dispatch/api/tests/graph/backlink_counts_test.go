//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

func countsByAskID(asks []apitest.AskBacklinkCount) map[string]*int {
	counts := make(map[string]*int, len(asks))
	for _, ask := range asks {
		counts[ask.ID] = ask.ReferencedByCount
	}
	return counts
}

func TestAskListsCarryBatchedBacklinkCounts(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	source := apitest.CreateReferenceAPIIssue(t, handler, "OPS")

	citedResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target.Key+"/asks", map[string]any{
		"question": "Which release should ship?",
	}, "alice")
	if citedResponse.Code != http.StatusCreated {
		t.Fatalf("create cited issue ask: status=%d body=%s", citedResponse.Code, citedResponse.Body.String())
	}
	cited := apitest.DecodeBody[apitest.AskBacklinkCount](t, citedResponse)
	uncitedResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target.Key+"/asks", map[string]any{
		"question": "Which rollout should wait?",
	}, "alice")
	if uncitedResponse.Code != http.StatusCreated {
		t.Fatalf("create uncited issue ask: status=%d body=%s", uncitedResponse.Code, uncitedResponse.Body.String())
	}
	uncited := apitest.DecodeBody[apitest.AskBacklinkCount](t, uncitedResponse)

	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(),
		"body":  "The deployment depends on dispatch://" + target.Key + "/ask/" + cited.ID + ".",
	}); response.Code != http.StatusCreated {
		t.Fatalf("create cross-project message: status=%d body=%s", response.Code, response.Body.String())
	}

	inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	inboxCounts := countsByAskID(apitest.DecodeBody[[]apitest.AskBacklinkCount](t, inbox))
	apitest.RequireAskBacklinkCount(t, inboxCounts, cited.ID, 1)
	apitest.RequireAskBacklinkCount(t, inboxCounts, uncited.ID, 0)

	issueAsks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+target.Key+"/asks", nil, "alice")
	if issueAsks.Code != http.StatusOK {
		t.Fatalf("list issue asks: status=%d body=%s", issueAsks.Code, issueAsks.Body.String())
	}
	apitest.RequireAskBacklinkCount(t, countsByAskID(apitest.DecodeBody[[]apitest.AskBacklinkCount](t, issueAsks)), cited.ID, 1)

	askRead := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+cited.ID, nil, "alice")
	if askRead.Code != http.StatusOK {
		t.Fatalf("read ask: status=%d body=%s", askRead.Code, askRead.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Ask apitest.AskBacklinkCount `json:"ask"`
	}](t, askRead)
	apitest.RequireAskBacklinkCount(t, map[string]*int{read.Ask.ID: read.Ask.ReferencedByCount}, cited.ID, 1)

	document := testserver.CreateProjectDocument(t, handler, "CORE", "Decision record", "# Decision record\n")
	documentAskResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Approve the decision record?",
	}, "alice")
	if documentAskResponse.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", documentAskResponse.Code, documentAskResponse.Body.String())
	}
	documentAsk := apitest.DecodeBody[apitest.AskBacklinkCount](t, documentAskResponse)
	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(),
		"body":  "The decision is dispatch://CORE/artifact/decision-record/ask/" + documentAsk.ID + ".",
	}); response.Code != http.StatusCreated {
		t.Fatalf("create document backlink message: status=%d body=%s", response.Code, response.Body.String())
	}
	artifactAsks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/asks", nil, "alice")
	if artifactAsks.Code != http.StatusOK {
		t.Fatalf("list document asks: status=%d body=%s", artifactAsks.Code, artifactAsks.Body.String())
	}
	apitest.RequireAskBacklinkCount(t, countsByAskID(apitest.DecodeBody[[]apitest.AskBacklinkCount](t, artifactAsks)), documentAsk.ID, 1)
}

func TestAV2AskWriteCountsItsBacklinksAsItsCaller(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ASKCT", "An ask a private comment cites", "A spec.")
	opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Which way does the issue go?"}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := apitest.DecodeBody[apitest.WrittenRecord](t, opened).ID

	ctx := t.Context()
	author := model.Actor{Kind: "user", ID: "alice"}
	comment := testserver.SeedAuthorOnlyComment(t, database, issue.Key, author, "A remark alice keeps to herself.")
	if _, err := database.Pool.Exec(ctx, `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at) values ('comment', $1, '', 'mentions', 'ask', $2, now())
	`, comment, ask); err != nil {
		t.Fatalf("write the private comment's mention of the ask: %v", err)
	}

	if counted, err := refs.BacklinkCounts(ctx, database.Pool, core.EveryReaderForTest, "ask", []string{ask}, refs.AskBacklinkExclusions); err != nil {
		t.Fatalf("count the ask's backlinks as everyReader: %v", err)
	} else if counted[ask] != 0 {
		t.Fatalf("everyReader counts %d backlink of the ask, want 0: the one comment citing it is reserved for alice", counted[ask])
	}
	countOf := func(what string, response *httptest.ResponseRecorder) int {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		count := apitest.DecodeBody[apitest.AskBacklinkCount](t, response).ReferencedByCount
		if count == nil {
			t.Fatalf("%s answers no referenced_by_count: %s", what, response.Body.String())
		}
		return *count
	}
	if read := countOf("alice's GET /api/v2/asks/{id}", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+ask, nil, "alice")); read != 1 {
		t.Fatalf("alice's read of the ask counts %d backlink, want 1: her private comment's mention", read)
	}

	route := "/api/v2/asks/" + ask + "/state"
	resolve := map[string]any{"state": "resolved", "reason": "Settled on the issue."}
	wrote := countOf("alice's resolve", apitest.DispatchRequest(t, handler, http.MethodPut, route, resolve, "alice"))
	unchanged := countOf("alice's resolve sent again", apitest.DispatchRequest(t, handler, http.MethodPut, route, resolve, "alice"))
	var resolutions int
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = 'ask.resolved'`,
		issue.Key).Scan(&resolutions); err != nil {
		t.Fatalf("count the issue's ask.resolved events: %v", err)
	}
	if resolutions != 1 {
		t.Fatalf("the two resolves appended %d ask.resolved events, want 1: the first writes and the second, the same state from the same caller, writes nothing", resolutions)
	}
	if wrote != 1 || unchanged != 1 {
		t.Fatalf("alice's resolve answers the ask with %d backlink and the same resolve sent again, which writes nothing, with %d; want 1 for both, the count her read answers",
			wrote, unchanged)
	}
}

func TestReferenceWritesNameChangedTargets(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	source := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target.Key+"/asks", map[string]any{
		"question": "Should the rollout wait?",
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	askID := apitest.DecodeBody[apitest.WrittenRecord](t, askResponse).ID
	targetKey := target.Key

	plain := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(),
		"body":  "Starting the rollout now.",
	})
	if plain.Code != http.StatusCreated {
		t.Fatalf("create plain message: status=%d body=%s", plain.Code, plain.Body.String())
	}
	citing := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(),
		"body":  "Blocked on dispatch://" + target.Key + " and dispatch://" + target.Key + "/ask/" + askID + ".",
	})
	if citing.Code != http.StatusCreated {
		t.Fatalf("create citing message: status=%d body=%s", citing.Code, citing.Body.String())
	}
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.created", apitest.DecodeBody[apitest.WrittenRecord](t, plain).ID, nil)
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.created", apitest.DecodeBody[apitest.WrittenRecord](t, citing).ID, []model.ChangedReference{
		{Kind: "issue", ID: target.Key},
		{Kind: "ask", ID: askID, IssueKey: &targetKey},
	})

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/comments", map[string]any{
		"body": "Also waiting on dispatch://" + target.Key + ".",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create citing comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[apitest.WrittenRecord](t, comment).ID
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.created", commentID, []model.ChangedReference{
		{Kind: "issue", ID: target.Key},
	})

	apitest.RequireIssueBacklinkCount(t, handler, target.Key, 3)

	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+commentID, map[string]any{
		"body": "Unblocked; the dependency is gone.",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("remove the mention: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.edited", commentID, []model.ChangedReference{
		{Kind: "issue", ID: target.Key},
	})
	apitest.RequireIssueBacklinkCount(t, handler, target.Key, 2)

	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+commentID, map[string]any{
		"body": "Unblocked; nothing left to wait on.",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("edit without a mention: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.edited", commentID, nil)
	apitest.RequireIssueBacklinkCount(t, handler, target.Key, 2)
}

func TestAskBacklinksExcludeItsOwnReplies(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Reply-counted?",
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	askID := apitest.DecodeBody[apitest.WrittenRecord](t, askResponse).ID
	for _, body := range []string{"First clarification.", "Second clarification."} {
		if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"actor": apitest.SessionActor(), "ask_id": askID, "body": body,
		}); response.Code != http.StatusCreated {
			t.Fatalf("reply to the ask: status=%d body=%s", response.Code, response.Body.String())
		}
	}

	inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	apitest.RequireAskBacklinkCount(t, countsByAskID(apitest.DecodeBody[[]apitest.AskBacklinkCount](t, inbox)), askID, 0)

	panel := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape("dispatch://"+issue.Key+"/ask/"+askID), nil, "alice")
	if panel.Code != http.StatusOK {
		t.Fatalf("read ask backlinks: status=%d body=%s", panel.Code, panel.Body.String())
	}
	if edges := apitest.DecodeBody[model.GraphReferences](t, panel).Edges; len(edges) != 0 {
		t.Fatalf("ask backlink edges = %#v, want none", edges)
	}

	replies := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape("dispatch://"+issue.Key+"/ask/"+askID)+"&kind=replies_to", nil, "alice")
	if replies.Code != http.StatusOK {
		t.Fatalf("read ask replies: status=%d body=%s", replies.Code, replies.Body.String())
	}
	if edges := apitest.DecodeBody[model.GraphReferences](t, replies).Edges; len(edges) != 2 {
		t.Fatalf("ask reply edges = %d, want 2", len(edges))
	}
}

func TestMalformedReferencesNeverFailAWrite(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	malformed := strings.Join([]string{
		"dispatch://" + issue.Key + "/ask/hello",
		"dispatch://" + issue.Key + "/comment/hello",
		"dispatch://" + issue.Key + "/message/hello",
		"dispatch://CORE/artifact/not-a-document",
		"dispatch://CORE/component/not-a-component",
		"dispatch://CORE-9999",
	}, " and ")

	message := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(),
		"body":  "Citing " + malformed + ".",
	})
	if message.Code != http.StatusCreated {
		t.Fatalf("message citing malformed references: status=%d body=%s", message.Code, message.Body.String())
	}
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.created", apitest.DecodeBody[apitest.WrittenRecord](t, message).ID, nil)

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Also citing " + malformed + ".",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("comment citing malformed references: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[apitest.WrittenRecord](t, comment).ID
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.created", commentID, nil)

	var stored int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from text_links where from_kind = 'comment' and from_id = $1 and to_id = 'hello'
	`, commentID).Scan(&stored); err != nil {
		t.Fatalf("count stored malformed references: %v", err)
	}
	if stored != 3 {
		t.Fatalf("stored malformed references = %d, want 3 (ask, comment and message)", stored)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+commentID, map[string]any{
		"body": "Still citing " + malformed + ", plus a word.",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("edit a comment with malformed stored references: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+commentID, map[string]any{
		"body": "Nothing cited any more.",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("clear malformed stored references: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestDocumentVersionsNameChangedTargets(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Should the document decide this?",
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	askID := apitest.DecodeBody[apitest.WrittenRecord](t, askResponse).ID
	issueKey := issue.Key

	document := testserver.CreateProjectDocument(t, handler, "CORE", "Decision record",
		"# Decision record\n\nWaiting on dispatch://"+issue.Key+"/ask/"+askID+".\n")

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("read document events: status=%d body=%s", events.Code, events.Body.String())
	}
	named := false
	for _, event := range apitest.DecodeBody[[]apitest.ReferenceWriteEvent](t, events) {
		if event.Type != "artifact.created" && event.Type != "artifact.version" {
			continue
		}
		if reflect.DeepEqual(event.Payload.ReferencesChanged, []model.ChangedReference{
			{Kind: "ask", ID: askID, IssueKey: &issueKey},
			{Kind: "issue", ID: issueKey},
		}) {
			named = true
		}
	}
	if !named {
		t.Fatalf("no document event named the cited ask in %s", events.Body.String())
	}
}

func TestDocumentWritePathsNameChangedTargets(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	issueKey := issue.Key
	askIDs := make([]string, 0, 3)
	for _, question := range []string{"Cited by an edit?", "Cited by a named version?", "Cited by a suggestion?"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": question,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create ask %q: status=%d body=%s", question, response.Code, response.Body.String())
		}
		askIDs = append(askIDs, apitest.DecodeBody[apitest.WrittenRecord](t, response).ID)
	}
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Decision record", "# Decision record\n\nPending.\n")
	events := "/api/v1/artifacts/" + document.ID + "/events"

	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/edits", map[string]any{
		"ops": []map[string]string{
			{"op": "replace", "find": "Pending.", "with": "Waiting on dispatch://" + issue.Key + "/ask/" + askIDs[0] + "."},
		},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("edit the document: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireArtifactEventNames(t, handler, events, document.ID, []model.ChangedReference{
		{Kind: "ask", ID: askIDs[0], IssueKey: &issueKey},
		{Kind: "issue", ID: issueKey},
	})

	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/edits", map[string]any{
		"ops": []map[string]string{
			{"op": "insert", "markdown": "Also dispatch://" + issue.Key + "/ask/" + askIDs[1] + ".", "after": "Waiting on"},
		},
		"summary": "Cite the rollout decision",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("edit and name the document: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireArtifactEventNames(t, handler, events, document.ID, []model.ChangedReference{
		{Kind: "ask", ID: askIDs[1], IssueKey: &issueKey},
		{Kind: "issue", ID: issueKey},
	})

	suggestion := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"anchor":     map[string]any{"artifact": document.ID, "quote": "Decision record"},
		"body":       "Cite the third decision too.",
		"suggestion": map[string]any{"replace_with": "Blocked on dispatch://" + issue.Key + "/ask/" + askIDs[2] + "."},
	}, "alice")
	if suggestion.Code != http.StatusCreated {
		t.Fatalf("suggest a citation: status=%d body=%s", suggestion.Code, suggestion.Body.String())
	}
	suggestionID := apitest.DecodeBody[apitest.WrittenRecord](t, suggestion).ID
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggestionID+"/accept", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("accept the suggestion: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireArtifactEventNames(t, handler, events, document.ID, []model.ChangedReference{
		{Kind: "ask", ID: askIDs[2], IssueKey: &issueKey},
		{Kind: "issue", ID: issueKey},
	})
}

func TestAskWritesNameChangedTargets(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	source := apitest.CreateReferenceAPIIssue(t, handler, "OPS")

	opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/asks", map[string]any{
		"question": "Does dispatch://" + target.Key + " ship first?",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open a citing ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	askID := apitest.DecodeBody[apitest.WrittenRecord](t, opened).ID
	want := []model.ChangedReference{{Kind: "issue", ID: target.Key}}
	apitest.RequireReferencesChanged(t, handler, source.Key, "ask.opened", askID, want)
	apitest.RequireIssueBacklinkCount(t, handler, target.Key, 2)

	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
		"question": "Does anything ship first?",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("edit the citation away: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireReferencesChanged(t, handler, source.Key, "ask.edited", askID, want)
	apitest.RequireIssueBacklinkCount(t, handler, target.Key, 1)
}

func TestEditsThatKeepAnEdgeNameItsTargetWhenItsExcerptMoves(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	source := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	cited := "dispatch://" + target.Key
	want := []model.ChangedReference{{Kind: "issue", ID: target.Key}}

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/comments", map[string]any{
		"body": "Waiting on " + cited + ".",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create citing comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[apitest.WrittenRecord](t, comment).ID
	editComment := func(body string) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+commentID, map[string]any{"body": body}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("edit comment: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	editComment("Still waiting on " + cited + ".")
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.edited", commentID, want)
	head := "Still waiting on " + cited + ". " + strings.Repeat("x", 500)
	editComment(head + " One.")
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.edited", commentID, want)
	editComment(head + " Two.")
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.edited", commentID, nil)

	opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/asks", map[string]any{
		"question": "Does " + cited + " ship first?",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open a citing ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	askID := apitest.DecodeBody[apitest.WrittenRecord](t, opened).ID
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
		"question": "Does " + cited + " still ship first?",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("reword the citing ask: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireReferencesChanged(t, handler, source.Key, "ask.edited", askID, want)
	apitest.RequireIssueBacklinkCount(t, handler, target.Key, 3)

	document := testserver.CreateProjectDocument(t, handler, "CORE", "Rollout notes", "# Rollout notes\n\nWaiting on "+cited+".\n\nAn unrelated paragraph.\n")
	events := "/api/v1/artifacts/" + document.ID + "/events"
	edit := func(find, with string) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "replace", "find": find, "with": with}},
		}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("edit the document: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	edit("An unrelated paragraph.", "Another unrelated paragraph.")
	apitest.RequireArtifactEventNames(t, handler, events, document.ID, nil)
	edit("Waiting on", "Still waiting on")
	apitest.RequireArtifactEventNames(t, handler, events, document.ID, want)
}

func TestAnOpenedAskPublishesWhatItsQuestionCites(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	source := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	published, unsubscribe := deps.Events.Subscribe()
	defer unsubscribe()

	opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/asks", map[string]any{
		"question": "Does dispatch://" + target.Key + " ship first?",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open a citing ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	askID := apitest.DecodeBody[apitest.WrittenRecord](t, opened).ID
	for {
		event := testwait.Receive(t, "the ask's ask.opened on the live stream", published)
		if event.Type == "" {
			t.Fatal("the live stream's subscription closed before the ask's ask.opened was published")
		}
		if event.Type != "ask.opened" {
			continue
		}
		encoded, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatalf("encode published payload: %v", err)
		}
		var payload struct {
			ID                string                   `json:"id"`
			OpenedEventID     *int64                   `json:"opened_event_id"`
			ReferencesChanged []model.ChangedReference `json:"references_changed"`
		}
		if err := json.Unmarshal(encoded, &payload); err != nil {
			t.Fatalf("decode published payload: %v", err)
		}
		want := []model.ChangedReference{{Kind: "issue", ID: target.Key}}
		if payload.ID != askID || !reflect.DeepEqual(payload.ReferencesChanged, want) {
			t.Fatalf("published ask.opened = %s, want ask %s naming %#v", encoded, askID, want)
		}
		if payload.OpenedEventID == nil || *payload.OpenedEventID != event.ID {
			t.Fatalf("published ask.opened opened_event_id = %v, want the event's own id %d", payload.OpenedEventID, event.ID)
		}
		return
	}
}

func TestIssueCreateNamesWhatItsSpecCited(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	targetKey := target.Key
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target.Key+"/asks", map[string]any{
		"question": "Which rollout does the new work wait on?",
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	askID := apitest.DecodeBody[apitest.WrittenRecord](t, askResponse).ID

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OPS",
		"title":   "Ship the rollout",
		"spec": "# Ship the rollout\n\nBlocked on dispatch://" + target.Key + "/ask/" + askID +
			" and dispatch://" + target.Key + ".\n",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create citing issue: status=%d body=%s", response.Code, response.Body.String())
	}
	source := apitest.DecodeBody[model.Issue](t, response)

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+source.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", events.Code, events.Body.String())
	}
	created := apitest.ReferenceWriteEvent{}
	for _, event := range apitest.DecodeBody[[]apitest.ReferenceWriteEvent](t, events) {
		if event.Type == "issue.created" && event.Seq >= created.Seq {
			created = event
		}
	}
	if created.Type == "" {
		t.Fatalf("no issue.created event in %s", events.Body.String())
	}
	want := []model.ChangedReference{
		{Kind: "ask", ID: askID, IssueKey: &targetKey},
		{Kind: "issue", ID: target.Key},
	}
	if !reflect.DeepEqual(created.Payload.ReferencesChanged, want) {
		t.Fatalf("issue.created references_changed = %#v, want %#v", created.Payload.ReferencesChanged, want)
	}

	asks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+target.Key+"/asks", nil, "alice")
	if asks.Code != http.StatusOK {
		t.Fatalf("read asks: status=%d body=%s", asks.Code, asks.Body.String())
	}
	apitest.RequireAskBacklinkCount(t, countsByAskID(apitest.DecodeBody[[]apitest.AskBacklinkCount](t, asks)), askID, 1)
}

func TestReferenceWritesNameTheDocumentsTheyCite(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	source := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	runbook := testserver.CreateProjectDocument(t, handler, "CORE", "Runbook", "# Runbook\n")
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "# Notes\n",
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload issue document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	runbookRef := "dispatch://CORE/artifact/" + runbook.Slug
	notesRef := "dispatch://" + target.Key + "/artifact/" + notes.Slug
	specRef := "dispatch://" + target.Key + "/spec"
	runbookNamed := model.ChangedReference{Kind: "artifact", ID: runbook.ID, Ref: runbookRef}
	notesNamed := model.ChangedReference{Kind: "artifact", ID: notes.ID, Ref: notesRef}
	specNamed := model.ChangedReference{Kind: "artifact", ID: target.PrimaryArtifactID, Ref: specRef}

	for _, named := range []model.ChangedReference{runbookNamed, notesNamed, specNamed} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(named.Ref), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the panel of %s: status=%d body=%s", named.Ref, response.Code, response.Body.String())
		}
		if node := apitest.DecodeBody[model.GraphReferences](t, response).Node; node.Kind != "artifact" || node.ID != named.ID {
			t.Fatalf("the panel of %s reads node %#v, want the artifact %s", named.Ref, node, named.ID)
		}
	}

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/comments", map[string]any{
		"body": "Follow " + runbookRef + " and " + notesRef + ", then " + specRef + ".",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create citing comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[apitest.WrittenRecord](t, comment).ID
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.created", commentID, []model.ChangedReference{runbookNamed, notesNamed, specNamed, {Kind: "issue", ID: target.Key}})

	message := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(),
		"body":  "The runbook is " + runbookRef + ".",
	})
	if message.Code != http.StatusCreated {
		t.Fatalf("create citing message: status=%d body=%s", message.Code, message.Body.String())
	}
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.created", apitest.DecodeBody[apitest.WrittenRecord](t, message).ID, []model.ChangedReference{runbookNamed})

	ask := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/asks", map[string]any{
		"question": "Is " + notesRef + " current?",
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("open a citing ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	apitest.RequireReferencesChanged(t, handler, source.Key, "ask.opened", apitest.DecodeBody[apitest.WrittenRecord](t, ask).ID, []model.ChangedReference{notesNamed, {Kind: "issue", ID: target.Key}})

	editComment := func(body string) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+commentID, map[string]any{"body": body}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("edit comment: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	head := "First follow " + runbookRef + " and " + notesRef + ", then " + specRef + ". " + strings.Repeat("x", 500)
	editComment(head)
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.edited", commentID, []model.ChangedReference{runbookNamed, notesNamed, specNamed, {Kind: "issue", ID: target.Key}})
	editComment(head + " More.")
	apitest.RequireReferencesChanged(t, handler, source.Key, "comment.edited", commentID, nil)

	document := testserver.CreateProjectDocument(t, handler, "OPS", "Rollout notes", "# Rollout notes\n\nPending.\n\nAn unrelated paragraph.\n")
	events := "/api/v1/artifacts/" + document.ID + "/events"
	edit := func(find, with string) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "replace", "find": find, "with": with}},
		}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("edit the document: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	edit("Pending.", "Waiting on "+runbookRef+".")
	apitest.RequireArtifactEventNames(t, handler, events, document.ID, []model.ChangedReference{runbookNamed})
	edit("An unrelated paragraph.", "Another unrelated paragraph.")
	apitest.RequireArtifactEventNames(t, handler, events, document.ID, nil)
	edit("Waiting on", "Still waiting on")
	apitest.RequireArtifactEventNames(t, handler, events, document.ID, []model.ChangedReference{runbookNamed})
}

func TestReferenceWritesNameTheBlocksTheyCite(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	spec := issue.PrimaryArtifactID
	blockNamed := model.ChangedReference{Kind: "block", ID: issue.Key + "/spec#ship_it", ArtifactID: &spec, Ref: blockRef}

	if node := apitest.GraphEdges(t, handler, url.Values{"to": {blockRef}}).Node; node.Kind != "block" || node.ID != blockNamed.ID {
		t.Fatalf("the read of %s reads node %#v, want the block %s", blockRef, node, blockNamed.ID)
	}

	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "Decided in "+blockRef+".")
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.created", comment.ID, []model.ChangedReference{blockNamed, {Kind: "issue", ID: issue.Key}})

	events := "/api/v1/issues/" + issue.Key + "/events"
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Other paragraph.", "with": "Another paragraph."}})
	apitest.RequireArtifactEventNames(t, handler, events, spec, nil)
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Ship it.", "with": "Ship it today."}})
	apitest.RequireArtifactEventNames(t, handler, events, spec, []model.ChangedReference{blockNamed, {Kind: "issue", ID: issue.Key}})
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "ship_it"}})
	apitest.RequireArtifactEventNames(t, handler, events, spec, []model.ChangedReference{blockNamed, {Kind: "issue", ID: issue.Key}})

	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "Decided elsewhere."}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("edit comment: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.edited", comment.ID, []model.ChangedReference{blockNamed, {Kind: "issue", ID: issue.Key}})
}

// TestAVersionNamesNoBlockThatOnlyADirectPostCites: a version that changes the text of a paragraph
// names the paragraph in references_changed where a comment of an issue cites it. A direct post, a
// comment of no issue and no document, counts as no reference of what it names, so a version names
// nothing for a paragraph that such a post alone cites.
func TestAVersionNamesNoBlockThatOnlyADirectPostCites(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	spec := issue.PrimaryArtifactID
	blockNamed := model.ChangedReference{Kind: "block", ID: issue.Key + "/spec#ship_it", ArtifactID: &spec, Ref: blockRef}
	apitest.SeedPostLink(t, database, apitest.SeedDirectPost(t, database), blockNamed.Kind, blockNamed.ID)

	events := "/api/v1/issues/" + issue.Key + "/events"
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Ship it.", "with": "Ship it today."}})
	apitest.RequireArtifactEventNames(t, handler, events, spec, nil)
	apitest.CreateReferenceAPIComment(t, handler, issue.Key, "Decided in "+blockRef+".")
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Ship it today.", "with": "Ship it tomorrow."}})
	apitest.RequireArtifactEventNames(t, handler, events, spec, []model.ChangedReference{blockNamed, {Kind: "issue", ID: issue.Key}})
}
