//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func eventNaming(t *testing.T, database *store.Store, eventType, id string) int64 {
	t.Helper()
	var event int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events
		where type = $1 and $2 in (payload->>'id', payload->'message'->>'id', payload->'ask'->>'id', payload->'comment'->>'id')
		order by id desc limit 1
	`, eventType, id).Scan(&event); err != nil {
		t.Fatalf("read the %s event naming %s: %v", eventType, id, err)
	}
	return event
}

// TestEveryAskCreateStoresItsNode holds every writer of an ask to writing its node before its row,
// in the project of the issue or the document it is asked on, caused by its ask.opened: a
// question on an issue, a question on a project document, an approval request
// and the ask a settled document's new ask block opens.
func TestEveryAskCreateStoresItsNode(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ASKN", "Asks name their project", "The spec.\n")
	runbook := testserver.CreateProjectDocument(t, handler, "ASKN", "Runbook.md", "# Runbook\n\nStep one.\n")

	onIssue := apitest.CreateIssueAsk(t, handler, issue.Key, "Does the issue's ask name its project?")
	requireObjectNode(t, database, graphstore.KindAsk, onIssue, graphstore.SupertagAsk, "ASKN", nil,
		eventNaming(t, database, "ask.opened", onIssue))

	asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+runbook.ID+"/asks", map[string]any{
		"actor": apitest.SessionActor(), "question": "Does the document's ask name its project?",
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on the runbook: status=%d body=%s", asked.Code, asked.Body.String())
	}
	onDocument := apitest.DecodeBody[model.Ask](t, asked).ID
	requireObjectNode(t, database, graphstore.KindAsk, onDocument, graphstore.SupertagAsk, "ASKN", nil,
		eventNaming(t, database, "ask.opened", onDocument))

	apitest.RequestApproval(t, handler, issue.PrimaryArtifactID)
	var approval string
	if err := database.Pool.QueryRow(context.Background(),
		`select id::text from asks where kind = 'approval' and issue_key = $1`, issue.Key).Scan(&approval); err != nil {
		t.Fatalf("read the approval request: %v", err)
	}
	requireObjectNode(t, database, graphstore.KindAsk, approval, graphstore.SupertagAsk, "ASKN", nil,
		eventNaming(t, database, "ask.opened", approval))

	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec.md",
		"content":      "Before\n\n:::ask{#node-ask urgency=\"high\" multiple=\"false\"}\nShip the decision?\n\n- Ship: Now.\n- Hold: Later.\n:::\n",
		"precondition": apitest.UploadBaseNamed(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", "spec.md"),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload a spec holding an ask block: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	settled := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"node-ask": "Ship the decision?"})["node-ask"]
	requireObjectNode(t, database, graphstore.KindAsk, settled, graphstore.SupertagAsk, "ASKN", nil,
		eventNaming(t, database, "ask.opened", settled))
}

// TestEveryMessageCreateStoresItsNode holds every writer of a message to writing its node before
// its row, caused by the event that records it: a message on an issue, in that issue's project; a
// direct message to a session, between the person who sent it and that session; the session's
// reply in that thread, between the same two, read off the root it joins; and a broadcast's copy,
// between its sender and its recipient.
func TestEveryMessageCreateStoresItsNode(t *testing.T) {
	t.Parallel()
	handler, database, root, reply, _ := testserver.DirectConversationFrom(t, "alice")
	direct := []string{"person:alice", "session:s1"}

	requireObjectNode(t, database, graphstore.KindMessage, root.ID, graphstore.SupertagMessage, "", direct,
		eventNaming(t, database, "message.created", root.ID))

	answered := reply("The session's answer.")
	if answered.Code != http.StatusCreated {
		t.Fatalf("the session's reply: status=%d body=%s", answered.Code, answered.Body.String())
	}
	sessionReply := apitest.DecodeBody[model.Message](t, answered).ID
	requireObjectNode(t, database, graphstore.KindMessage, sessionReply, graphstore.SupertagMessage, "", direct,
		eventNaming(t, database, "message.answered", sessionReply))

	second := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{
		"body": "A second direct message.", "delivery": "btw",
	}, "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("a second direct message: status=%d body=%s", second.Code, second.Body.String())
	}
	secondID := apitest.DecodeBody[model.Message](t, second).ID
	requireObjectNode(t, database, graphstore.KindMessage, secondID, graphstore.SupertagMessage, "", direct,
		eventNaming(t, database, "message.created", secondID))

	broadcast := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "To everyone.", "delivery": "btw", "session_ids": []string{"s1"},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("a broadcast: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	var copyID string
	if err := database.Pool.QueryRow(context.Background(),
		`select id::text from messages where broadcast_id is not null`).Scan(&copyID); err != nil {
		t.Fatalf("read the broadcast's copy: %v", err)
	}
	requireObjectNode(t, database, graphstore.KindMessage, copyID, graphstore.SupertagMessage, "", direct,
		eventNaming(t, database, "message.created", copyID))

	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "MSGN", "name": "Messages name their project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "MSGN", "title": "Messages on an issue", "spec": "The spec.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issueKey := apitest.DecodeBody[model.Issue](t, created).Key
	onIssue := apitest.CreateIssueMessage(t, handler, issueKey, map[string]any{"body": "A message on the issue."}, "alice")
	requireObjectNode(t, database, graphstore.KindMessage, onIssue.ID, graphstore.SupertagMessage, "MSGN", nil,
		eventNaming(t, database, "message.created", onIssue.ID))
}

// TestACommentNodeCarriesItsProject holds the one comment writer (commentStored, through
// graphstore.CommentFacts) to giving a comment's node the project of what it belongs to, through
// both of its callers: a comment on an issue and on a project document (createCommentFor), and a
// session's reply to a mention (replyComment).
func TestACommentNodeCarriesItsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStoreWriterRig(t)
	for name, path := range map[string]string{
		"an issue's comment":   "/api/v1/issues/" + rig.Issue + "/comments",
		"a document's comment": "/api/v2/artifacts/" + rig.Document + "/comments",
	} {
		created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, map[string]any{"body": "A remark."}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", name, created.Code, created.Body.String())
		}
		id := apitest.DecodeMentionedComment(t, created).ID
		requireCommentProject(t, rig.Database, id, "LOCK")
	}

	answered := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
		"body": "Does this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	testserver.RelaySeededIntents(t, rig.Served, rig.Database, answered.ID)
	testserver.SettledCommentDeliveries(t, rig.Database, answered.ID)
	replied := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+answered.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, it ships.",
	})
	if replied.Code != http.StatusCreated {
		t.Fatalf("the session's reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	requireCommentProject(t, rig.Database, apitest.DecodeMentionedComment(t, replied).ID, "LOCK")
}

func requireCommentProject(t *testing.T, database *store.Store, id, project string) {
	t.Helper()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindComment, id)
	if err != nil || !held {
		t.Fatalf("the store holds no node of comment %s (held %t, %v)", id, held, err)
	}
	if node.Project != project || node.Parties != nil {
		t.Errorf("comment %s's node carries project %q and parties %v, want %q and none", id, node.Project, node.Parties, project)
	}
	value, stated, err := graphstoretest.CurrentValue(context.Background(), database.Pool, graphstore.KindComment, id, graphstore.AttributeProject)
	if err != nil || !stated || value != project {
		t.Errorf("comment %s states project %q (stated %t, %v), want %q", id, value, stated, err, project)
	}
}
