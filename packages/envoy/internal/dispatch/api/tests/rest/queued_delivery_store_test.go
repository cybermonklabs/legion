//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const heldSession = "ses_held0a1b2c3d4"

// A mention of a session the listener holds stopped settles `queued`, and a queued attempt is a
// delivery (this change's R14 at version 37: "an attempt the listener took is one",
// model.DeliveryTaken). So that settle makes the session a node of the store, the outbox's
// record of its receipt states the comment delivered to it, and the person the credential
// proved that session for reads the comment on their own page. Before cybermonklabs/legion#2643
// the same send ended failed, no node was written and a fallback copy carried the comment to
// the page; since it the attempt is queued, the mention counts as delivered and no fallback
// copy is published, so this is the one write that puts the comment on that page.
//
// A pending attempt is no delivery ("a pending or failed one is not"), so it earns nothing: the
// test first mentions a session whose send the listener holds, and while that attempt stands
// pending, opened, claimed and pinned to the session as its sender leaves it before the settle,
// it reads no node of the session, no tuple naming it and no receipt the outbox could state one
// from.
func TestAMentionQueuedForAStoppedSessionReachesItsPerson(t *testing.T) {
	t.Parallel()
	hold := newSendHold()
	defer hold.Free()
	listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{
		apitest.BrokerTestSession: {Title: "alice's agent", Capabilities: apitest.QueuedModes, Stopped: true},
		heldSession:               {Title: "a session whose send is held", Capabilities: apitest.QueuedModes, Stopped: true, Hold: hold},
	})
	rig := testserver.NewIdentityRigOn(t, listener.Url)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-proving-alices-stopped-session"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	issue := rig.SeedRoutedIssue(t)
	stopRelay := relayUntilStopped(t, rig.Deps)

	held := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body":     "For a session whose send is still on its way.",
		"mentions": []map[string]any{{"target": "session:" + heldSession}},
	}, "bob"))
	testwait.Receive(t, "the mention of "+heldSession+" to reach the listener, so that its attempt stands pending", hold.Arrived)
	requireAPendingAttemptEarnsNothing(t, rig.Database, held.ID, heldSession)
	hold.Free()
	testserver.SettledCommentDeliveries(t, rig.Database, held.ID)

	mention := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body":     "Pick this up when you are back.",
		"mentions": []map[string]any{{"target": "session:" + apitest.BrokerTestSession}},
	}, "bob"))
	attempts := testserver.SettledCommentDeliveries(t, rig.Database, mention.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateQueued ||
		attempts[0].SessionID == nil || *attempts[0].SessionID != apitest.BrokerTestSession {
		t.Fatalf("the mention's settled attempts = %#v, want one queued attempt pinned to %s", attempts, apitest.BrokerTestSession)
	}
	if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), rig.Database.Pool, graphstore.KindSession, apitest.BrokerTestSession); err != nil || !held {
		t.Errorf("the store holds the queued attempt's session as a node: %t (err %v), want it from the settle on", held, err)
	}
	rig.Created(t, "the proved session's comment", rig.Serve(caller.Presenting(t, http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", token, map[string]any{"body": "Written by the session the broker proved."})))
	stopRelay()
	rig.Publish(t, issue)

	page := rig.Page(t, apitest.BrokerTestPerson, apitest.BrokerTestPerson)
	if !slices.ContainsFunc(page.Rows, func(row graph.PersonNodeForTest) bool {
		return row.ID == mention.ID && slices.Contains(row.Relations, graphstore.TupleDeliveredTo)
	}) {
		t.Errorf("the page of %s after a mention queued for their proved session holds %+v, want the comment as delivered_to",
			apitest.BrokerTestPerson, page.Rows)
	}
}

func requireAPendingAttemptEarnsNothing(t *testing.T, database *store.Store, comment, session string) {
	t.Helper()
	ctx := context.Background()
	attempts := testserver.WaitForCommentDeliveries(t, database, comment, "the attempt of the held send",
		func(attempts []model.CommentDelivery) bool { return len(attempts) > 0 })
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStatePending ||
		attempts[0].SessionID == nil || *attempts[0].SessionID != session {
		t.Fatalf("the held mention's attempts = %#v, want one pending attempt pinned to %s", attempts, session)
	}
	if _, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindSession, session); err != nil || found {
		t.Errorf("the store holds the pending attempt's session %s as a node: %t (err %v), want none", session, found, err)
	}
	var naming, receipts int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples
		where (from_kind = $1 and from_id = $2) or (to_kind = $1 and to_id = $2)
	`, graphstore.KindSession, session).Scan(&naming); err != nil {
		t.Fatalf("count the tuples naming %s: %v", session, err)
	}
	if naming != 0 {
		t.Errorf("the store holds %d tuple(s) naming the pending attempt's session %s, want none: a pending attempt is no delivery", naming, session)
	}
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = $1
	`, comment).Scan(&receipts); err != nil {
		t.Fatalf("count the receipts of %s: %v", comment, err)
	}
	if receipts != 0 {
		t.Errorf("the log holds %d comment.delivery receipt(s) of the pending attempt, want none to state a delivered_to from", receipts)
	}
	t.Logf("the attempt of %s stands pending and pinned to %s, which the store holds no node and no tuple of", comment, session)
}

// A message queued for a stopped session and answered by that session when it runs again leaves
// the census at zero. The settle that queued the attempt writes the session's node, a queued
// attempt and a sent one being one thing to every reader that asks whether the listener took the
// message (model.DeliveryTaken). The answer writes that node again (queueAnsweredDelivery), so the
// census after it holds either way, and the test reads the node before the answer.
func TestAQueuedMessageAnsweredLaterLeavesTheCensusAtZero(t *testing.T) {
	t.Parallel()
	listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{
		"s1": {Title: "planner", Capabilities: apitest.QueuedModes, Stopped: true},
	})
	handler, database := testserver.NewTargetedMessageHandler(t, listener.Url)

	created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Status when you are back?", "delivery": "aside",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to a stopped session: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if attempts := testserver.MessageAttempts(t, database, message.ID); len(attempts) != 1 ||
		attempts[0].State != model.DeliveryStateQueued || attempts[0].SessionID != "s1" {
		t.Fatalf("the stored attempts = %#v, want one queued attempt pinned to s1", attempts)
	}
	if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindSession, "s1"); err != nil || !held {
		t.Errorf("the store holds the queued attempt's session as a node: %t (err %v), want it before the session answers", held, err)
	}

	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Back, and green.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("the session's answer to its queued message: status=%d body=%s", reply.Code, reply.Body.String())
	}
	attempts := testserver.MessageAttempts(t, database, message.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateSent || attempts[0].ReplyID == nil {
		t.Fatalf("the attempts after the answer = %#v, want the one attempt flipped to sent with its reply", attempts)
	}
	apitest.RequireStoreCensusZero(t, database, "after the queued message was answered")
}
