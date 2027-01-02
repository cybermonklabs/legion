//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// An event whose write recorded no recipients goes to no session, not even to the one that its issue
// is routed to, and the session takes a later mention without it.
func TestAnEventWithNoRecordedRecipientsReachesNoRoutedSession(t *testing.T) {
	t.Parallel()
	listener, state := apitest.NewMentionListener(t)
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, EnvoyTimeout: 30 * time.Second,
	})
	view := &sessionView{}
	state.Mu.Lock()
	state.Landed = view.mentionLanded
	state.Mu.Unlock()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A routed issue", "before")
	if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"route": "session:s1",
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("route the issue to s1: status=%d body=%s", patched.Code, patched.Body.String())
	}
	earlierComment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "the earlier event, by a person",
	}))
	earlier := apitest.CommentEventID(t, database, earlierComment.ID)
	apitest.Unmark(t, database, earlier)
	const body = "the comment that mentions s1"
	mention := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	comment := apitest.CommentEventID(t, database, mention.ID)

	testserver.RunOutboxBeside(t, deps, view)
	apitest.WaitUntil(t, "every event of the issue published and the mention settled", func() bool {
		settled := true
		for _, attempt := range testserver.WaitForCommentDeliveries(t, database, mention.ID, "the mention's attempts", func([]model.CommentDelivery) bool { return true }) {
			settled = settled && attempt.State != "pending"
		}
		return settled && apitest.UnpublishedEvents(t, database, issue.Key) == 0
	})

	taken, own := view.Order([]int64{earlier, comment}, map[string]int64{body: comment}, comment)
	if !slices.Equal(taken, []int64{comment}) {
		t.Errorf("s1 took %v, want the mention %d alone and not event %d, whose write recorded no recipients", taken, comment, earlier)
	}
	if !slices.Equal(own, []string{mentionChannel}) {
		t.Errorf("the comment reached s1 on its own channels as %v, want once, by the mention", own)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from event_recipients where event_id = $1`, earlier).Scan(&rows); err != nil {
		t.Fatalf("count the recipients of event %d: %v", earlier, err)
	}
	if rows != 0 {
		t.Errorf("event %d has %d recipient rows once it is published, want none", earlier, rows)
	}
}

// An approval request that already waits on the human, renewed unchanged by another session, makes
// that session a follower of the request - a destination of the issue's later ask events - and
// records it as ask.follower_added in the same transaction. The renewal still answers 200: the
// request stood as asked. A second unchanged renewal by
// the same session adds nothing and records nothing.
func TestAnUnchangedApprovalRenewalThatAddsAFollowerRecordsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approval followers", "A spec")
	request := func(session string) int {
		return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
			map[string]any{"actor": map[string]any{"kind": "session", "id": session}}).Code
	}
	if code := request("s-architect"); code != http.StatusCreated {
		t.Fatalf("open the approval request: status=%d", code)
	}
	newest := func() (string, string, int64) {
		var kind, session string
		var id int64
		if err := database.Pool.QueryRow(ctx, `
			select type, coalesce(payload ->> 'session_id', ''), id from events where issue_key = $1 order by id desc limit 1
		`, issue.Key).Scan(&kind, &session, &id); err != nil {
			t.Fatalf("read the issue's newest event: %v", err)
		}
		return kind, session, id
	}
	_, _, before := newest()
	if code := request("s-successor"); code != http.StatusOK {
		t.Fatalf("renew the unchanged request as s-successor: status=%d, want 200", code)
	}
	kind, session, id := newest()
	t.Logf("after the renewal: newest event %d %s %s (before %d)", id, kind, session, before)
	if id == before || kind != "ask.follower_added" || session != "s-successor" {
		t.Fatalf("the renewal's newest event is %d %s %s, want ask.follower_added for s-successor after %d", id, kind, session, before)
	}
	if code := request("s-successor"); code != http.StatusOK {
		t.Fatalf("renew it again as s-successor: status=%d, want 200", code)
	}
	if _, _, again := newest(); again != id {
		t.Fatalf("a renewal by a session that already follows recorded event %d, want none after %d", again, id)
	}
}
