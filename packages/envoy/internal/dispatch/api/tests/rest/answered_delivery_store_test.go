//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func failingSendListener(t *testing.T, sessions ...string) string {
	t.Helper()
	rows := make([]map[string]any, 0, len(sessions))
	known := map[string]map[string]any{}
	for _, id := range sessions {
		row := apitest.LiveRow(id, apitest.FakeSession{Title: id, Capabilities: apitest.QueuedModes})
		rows = append(rows, row)
		known[id] = row
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			row, holds := known[strings.TrimPrefix(r.URL.Path, "/v1/registry/")]
			if !holds {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session","state":"gone"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(row)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"the listener fell over before it took the message"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

func TestAFailedAttemptTheSessionAnswersRecordsTheSessionItReached(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const mentioned, targeted = "answers-a-failed-mention", "answers-a-failed-message"
	handler, database := testserver.NewTargetedMessageHandler(t, failingSendListener(t, mentioned, targeted))
	issue := apitest.CreateInteractionIssue(t, handler, "ANS", "An answer after a failed attempt", "before")

	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "Look at this when you can.",
		"mentions": []map[string]string{{"target": "session:" + mentioned}},
	}))
	attempts := testserver.SettledCommentDeliveries(t, database, comment.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed ||
		attempts[0].SessionID == nil || *attempts[0].SessionID != mentioned {
		t.Fatalf("the mention's settled attempts = %#v, want one failed attempt pinned to %s", attempts, mentioned)
	}
	apitest.RequireNoSessionNode(t, database, mentioned, "an attempt the listener never took")

	created := apitest.PostAgentMessage(t, handler, targeted, map[string]any{
		"body": "Status?", "delivery": "aside",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to %s: status=%d body=%s", targeted, created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if sent := testserver.MessageAttempts(t, database, message.ID); len(sent) != 1 ||
		sent[0].State != model.DeliveryStateFailed || sent[0].SessionID != targeted {
		t.Fatalf("the message's attempts = %#v, want one failed attempt pinned to %s", sent, targeted)
	}
	apitest.RequireNoSessionNode(t, database, targeted, "an attempt the listener never took")

	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": mentioned}, "attempt": 1, "body": "Looked, and it holds.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("the session's answer to its failed mention: status=%d body=%s", reply.Code, reply.Body.String())
	}
	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": targeted}, "attempt": 1, "body": "Back, and green.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("the session's answer to its failed message: status=%d body=%s", answered.Code, answered.Body.String())
	}

	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != model.DeliveryStateSent {
		t.Fatalf("the mention's attempts after the answer = %#v, want the one attempt flipped to sent", settled)
	}
	if settled := testserver.MessageAttempts(t, database, message.ID); len(settled) != 1 || settled[0].State != model.DeliveryStateSent {
		t.Fatalf("the message's attempts after the answer = %#v, want the one attempt flipped to sent", settled)
	}
	for _, session := range []string{mentioned, targeted} {
		if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindSession, session); err != nil || !held {
			t.Errorf("the store holds a node of %s: %t (err %v), want one from the answer on", session, held, err)
		}
	}
	delivered, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindComment, comment.ID,
		[]string{graphstore.TupleDeliveredTo})
	if err != nil {
		t.Fatalf("read what the mentioned comment was delivered to: %v", err)
	}
	if len(delivered) != 1 || delivered[0].ToKind != graphstore.KindSession || delivered[0].ToID != mentioned {
		t.Errorf("the comment states %+v as delivered, want one delivered_to the session that answered it", delivered)
	}
	answer := apitest.DecodeBody[model.Comment](t, reply).ID
	authored, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindComment, answer, []string{graphstore.TupleAuthoredBy})
	if err != nil {
		t.Fatalf("read who wrote the answer to the mention: %v", err)
	}
	if len(authored) != 1 || authored[0].ToKind != graphstore.KindSession || authored[0].ToID != mentioned {
		t.Errorf("the answer to the mention states %+v as its author, want one authored_by the session that answered", authored)
	}
	apitest.RequireStoreCensusZero(t, database, "after a failed attempt was answered by its session")
}
