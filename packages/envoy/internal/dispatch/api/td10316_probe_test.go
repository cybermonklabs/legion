package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Review probe for #10316 (never merged). A Retry's delivery receipt names, as its event actor,
// the caller who pressed Retry: at the base the Retry's own send appended the receipt with the
// Retry's actor. The comment is alice's; the Retry is made by session s2 through a bearer token.
func TestTD10316ProbeARetrysReceiptNamesWhoRetried(t *testing.T) {
	t.Parallel()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]},{"session_id":"s2","title":"reviewer","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s2":
			writeSessionRecord(t, w, sessions, "s2")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"probe-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Retry receipt actor", "before")

	t.Run("mention", func(t *testing.T) {
		comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
			"body": "alice mentions s1.", "mentions": []map[string]any{{"target": "session:s1"}},
		}))
		settledCommentDeliveries(t, database, comment.ID)
		retry := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s2"}, "delivery": "steer",
		})
		if retry.Code != http.StatusCreated {
			t.Fatalf("bearer retry: status=%d body=%s", retry.Code, retry.Body.String())
		}
		if got := probeReceiptActors(t, database, "comment.delivery", "comment_id", comment.ID, 2); got != "session:s2" {
			t.Fatalf("the comment.delivery receipt of attempt 2 names actor %q, want %q (the session that pressed Retry)", got, "session:s2")
		}
	})

	t.Run("message", func(t *testing.T) {
		message := createIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "alice writes to s1.", "target": "session:s1", "delivery": "steer",
		}, "alice")
		probeAwaitNoPendingMessageAttempt(t, database, message.ID)
		retry := bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s2"}, "delivery": "steer",
		})
		if retry.Code != http.StatusCreated {
			t.Fatalf("bearer retry: status=%d body=%s", retry.Code, retry.Body.String())
		}
		if got := probeReceiptActors(t, database, "message.delivery", "message_id", message.ID, 2); got != "session:s2" {
			t.Fatalf("the message.delivery receipt of attempt 2 names actor %q, want %q (the session that pressed Retry)", got, "session:s2")
		}
	})
}

func probeAwaitNoPendingMessageAttempt(t *testing.T, database *store.Store, messageID string) {
	t.Helper()
	testwait.Until(t, "message "+messageID+" with no pending attempt", func() (int, bool) {
		var pending, all int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) filter (where state = 'pending'), count(*) from message_deliveries where message_id = $1
		`, messageID).Scan(&pending, &all); err != nil {
			t.Fatalf("read the message's attempts: %v", err)
		}
		return pending, all > 0 && pending == 0
	})
}

// probeReceiptActors is the actor of each receipt of eventType for attempt of the post id names
// under field, oldest first, once there is at least one.
func probeReceiptActors(t *testing.T, database *store.Store, eventType, field, id string, attempt int) string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a %s receipt of attempt %d of %s", eventType, attempt, id), func() (string, bool) {
		var actors string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(string_agg((actor ->> 'kind') || ':' || (actor ->> 'id'), '|' order by id), '')
			from events
			where type = $1 and payload ->> $2 = $3 and (payload ->> 'attempt')::int = $4
		`, eventType, field, id, attempt).Scan(&actors); err != nil {
			t.Fatalf("read the receipts' actors: %v", err)
		}
		return actors, actors != ""
	})
}
