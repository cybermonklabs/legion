//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The route moves through the API between an earlier event's record and a later comment. The issue
// is routed to s2, a person's comment is sent to the topic family but its route send to s2 is
// refused, so the outbox records it owing s2's subject as routine debt and backs it off. A person
// then moves the route to s1 (PATCH, the one write of issues.route, which appends issue.updated in
// the same transaction) and writes a later comment. s1 follows no topic family, so it takes the
// earlier event only when the outbox sends it to s1 as the route on its retry. A comment that
// mentions s1 addresses s1 deliberately, and routine debt does not hold a deliberate copy
// (copyrule.DeliberateHolder): the mention reaches s1 first, and the earlier event's routine copy
// still reaches s1 once, after it. The control's later comment mentions no one, so its copy to s1 is
// a routine route copy, and it waits behind the earlier event.
// Only unmarked events follow a route that changes after commit.
func TestADeliberateMentionDoesNotWaitBehindAnEarlierEventsRoutineCopyWhoseRouteMovedToItsSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mention bool
	}{
		{name: "a comment that mentions s1 reaches s1 before the earlier event", mention: true},
		{name: "control: a comment that mentions no one reaches s1 after the earlier event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			t.Logf("start %s", time.Now().UTC().Format(time.RFC3339Nano))
			listener, state := apitest.NewMentionListener(t)
			handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, EnvoyTimeout: 30 * time.Second, ControllerDeliveryGate: true,
			})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A route that moves", "before")
			route := func(to string) {
				t.Helper()
				if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
					"route": to,
				}, "alice"); patched.Code != http.StatusOK {
					t.Fatalf("route %s: status=%d body=%s", to, patched.Code, patched.Body.String())
				}
			}
			route("session:s2")
			view := &sessionView{}
			state.Mu.Lock()
			state.Landed = view.mentionLanded
			state.Mu.Unlock()
			testserver.RunAdmittedOutboxBeside(t, deps, view)
			apitest.WaitUntil(t, "the issue's first events published", func() bool {
				return apitest.UnpublishedEvents(t, database, issue.Key) == 0
			})

			view.mu.Lock()
			view.refused = contracts.LegacyAgentSubject("s2")
			view.mu.Unlock()
			earlierComment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "the earlier event, by a person",
			}))
			earlier := apitest.CommentEventID(t, database, earlierComment.ID)
			apitest.Unmark(t, database, earlier)
			apitest.WaitUntil(t, "the earlier event's route send backed off", func() bool {
				attempts, _ := eventAttempts(t, database, earlier)
				return attempts > 0
			})

			route("session:s1")
			body := "the comment that mentions no one"
			input, wantOwn := map[string]any{"body": body}, []string{contracts.LegacyAgentSubject("s1")}
			if tc.mention {
				body = "the comment that mentions s1"
				input, wantOwn = map[string]any{"body": body, "mentions": []map[string]any{{"target": "session:s1"}}}, []string{mentionChannel}
			}
			later := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, input))
			comment := apitest.CommentEventID(t, database, later.ID)
			want := []int64{earlier, comment}
			if tc.mention {
				want = []int64{comment, earlier}
			}
			apitest.WaitUntil(t, "every event of the issue published and the mention settled", func() bool {
				settled := true
				for _, attempt := range testserver.WaitForCommentDeliveries(t, database, later.ID, "the mention's attempts", func([]model.CommentDelivery) bool { return true }) {
					settled = settled && attempt.State != "pending"
				}
				return settled && apitest.UnpublishedEvents(t, database, issue.Key) == 0
			})

			taken, own := view.Order([]int64{earlier, comment}, map[string]int64{body: comment}, comment)
			t.Logf("s1 takes %v (want %v), the comment's copies on s1's own channels: %v", taken, want, own)
			t.Logf("end %s", time.Now().UTC().Format(time.RFC3339Nano))
			if !slices.Equal(taken, want) {
				t.Fatalf("s1 took %v, want %v: the earlier event's route moved to s1, and the later comment's copy waits behind it only when it is routine", taken, want)
			}
			if copies := view.copiesOf(earlier, contracts.LegacyAgentSubject("s1")); copies != 1 {
				t.Fatalf("the earlier event reached s1 %d times, want once, by its route on its retry", copies)
			}
			if !slices.Equal(own, wantOwn) {
				t.Fatalf("the comment reached s1 on its own channels as %v, want once, as %v", own, wantOwn)
			}
		})
	}
}

// An approval request that already waits on the human, renewed unchanged by another session, makes
// that session a follower of the request - a destination of the issue's later ask events - and
// records it as ask.follower_added in the same transaction, so an earlier event of the issue that
// an older build wrote, and that now reaches the session, holds a later comment's mention to it
// until the outbox has read the change. The renewal still answers 200: the request stood as asked. A second unchanged renewal by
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
