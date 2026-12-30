//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A listener that answers delivers the mention to the session the comment's route or its author
// route also reaches, and that session hears the comment once, from the mention: no event of the
// comment is published to its own topic, the copy the silent listener's failed mention gets
// (TestASilentListenerStillLeavesTheSessionOneCopyOfTheComment) included.
func TestALiveListenerLeavesTheMentionedSessionTheMentionsCopyAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		route     string
		replyToS1 bool
	}{
		{name: "the issue's route is the mentioned session", route: "session:s1"},
		{name: "the comment replies in the mentioned session's thread", replyToS1: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, state := apitest.NewMentionListener(t)
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: time.Second, Relay: true})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A live listener", "before")
			if tc.route != "" {
				if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
					"route": tc.route,
				}, "alice"); patched.Code != http.StatusOK {
					t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
				}
			}
			input := map[string]any{"body": "Are you there?", "mentions": []map[string]any{{"target": "session:s1"}}}
			if tc.replyToS1 {
				root := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "Where should this go?", "actor": map[string]any{"kind": "session", "id": "s1"},
				})
				input["reply_to"] = apitest.DecodeMentionedComment(t, root).ID
			}
			created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, input))

			settled := testserver.SettledCommentDeliveries(t, database, created.ID)
			if len(settled) != 1 || settled[0].State != "sent" || settled[0].SessionID == nil || *settled[0].SessionID != "s1" {
				t.Fatalf("the mention to a listener that answers = %#v, want its one attempt sent to s1", settled)
			}
			if sends := state.Sent(); len(sends) != 1 || sends[0].Session != "s1" {
				t.Fatalf("the listener took sends %#v, want the mention's one, to s1", sends)
			}
			if publishedToSession(t, deps, issue.Key, created.ID, "s1") {
				t.Fatalf("an event of comment %s was published to %s as well as the mention's send: s1 got two copies",
					created.ID, contracts.LegacyAgentSubject("s1"))
			}
		})
	}
}

// A mention whose send fails, to a session no copy of the comment reaches - a reply in a thread a
// person started, on an issue with no route - adds no copy: the comment's comment.created payload
// is unchanged, and once the outbox has looked at it again it still reached no topic of s2's.
//
// The mention's intent is a destination of that event (D4), so the event waits behind it: it is
// unpublished while the send is held, and published once the relay has settled the mention
// failed. The payload the write committed is read from the unpublished row, and the published row
// is read after.
func TestAFailedMentionOfASessionNothingSkippedLeavesTheCommentCreatedEventAlone(t *testing.T) {
	t.Parallel()
	listener, state := apitest.NewMentionListener(t)
	_ = state.Hold("s2")
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: time.Second, Clock: clock.Real(), Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A failed mention", "before")
	root := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{"body": "Where should this go?"}))
	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Are you there?", "reply_to": root.ID, "mentions": []map[string]any{{"target": "session:s2"}},
	}))
	if session := state.AwaitSend(t); session != "s2" {
		t.Fatalf("the mention's send went to %s, want s2", session)
	}
	before := commentCreatedRow(t, database, created.ID)
	if before.publishedAt != nil {
		t.Fatalf("comment.created of %s is published while its mention's intent is still pending", created.ID)
	}

	testserver.RelayOutOfItsRetries(t, database, created.ID)
	settled := testserver.SettledCommentDeliveries(t, database, created.ID)
	if len(settled) != 1 || settled[0].State != "failed" {
		t.Fatalf("the mention whose send never answered = %#v, want its one attempt failed", settled)
	}
	published := apitest.EventDeliveries(t, database, "comment.created", created.ID)
	if len(published) != 1 || slices.Contains(published[0].Destinations, contracts.LegacyAgentSubject("s2")) {
		t.Fatalf("comment.created deliveries after the mention failed = %#v, want the one event's, none of it to s2", published)
	}
	if after := commentCreatedRow(t, database, created.ID); after.payload != before.payload || after.publishedAt == nil {
		t.Fatalf("comment.created after the mention failed = %+v, want its payload as the write left it and published: %+v", after, before)
	}
}

type commentCreatedState struct {
	payload     string
	publishedAt *time.Time
}

func commentCreatedRow(t *testing.T, database *store.Store, commentID string) commentCreatedState {
	t.Helper()
	var row commentCreatedState
	if err := database.Pool.QueryRow(context.Background(), `
		select payload::text, published_at from events where type = 'comment.created' and payload->>'id' = $1
	`, commentID).Scan(&row.payload, &row.publishedAt); err != nil {
		t.Fatalf("read comment.created of %s: %v", commentID, err)
	}
	return row
}

func runOutboxUntilSettled(t *testing.T, deps core.Deps, publisher outbox.Publisher, issueKey string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: publisher, Broker: deps.Events,
			Listen:     deps.Store.Pool.Listener,
			Intents:    testserver.RelayOf(deps),
			RoleClaims: apitest.ClaimedRole{}, Sessions: apitest.ClaimedRole{},
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	testwait.Until(t, "the outbox to publish every event of "+issueKey+" (unpublished)", func() (int, bool) {
		var unpublished int
		if err := deps.Store.Pool.QueryRow(context.Background(), `
			select count(*) from events where issue_key = $1 and published_at is null
		`, issueKey).Scan(&unpublished); err != nil {
			t.Fatalf("count the outbox's work on %s: %v", issueKey, err)
		}
		return unpublished, unpublished == 0
	})
}

// A mentioned session whose mention failed was left by the outbox's publish of the comment to the
// route it read then. Once the issue's route has moved, a person's Retry of that mention that
// fails too reaches no new destination: the outbox publishes nothing of the comment to the new
// route, and the comment.created row keeps the publication its first publish recorded.
func TestAFailedRetryOfAMentionSendsTheCommentToNoNewDestination(t *testing.T) {
	t.Parallel()
	listener, state := apitest.NewMentionListener(t)
	_ = state.Hold("s2")
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: time.Second})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A moved route", "before")
	route := func(to string) {
		t.Helper()
		if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"route": to,
		}, "alice"); patched.Code != http.StatusOK {
			t.Fatalf("route the issue to %s: status=%d body=%s", to, patched.Code, patched.Body.String())
		}
	}
	route("role:planner")
	root := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{"body": "Where should this go?"}))
	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Are you there?", "reply_to": root.ID, "mentions": []map[string]any{{"target": "session:s2"}},
	}))
	testserver.RelayOutOfItsRetries(t, database, created.ID)
	if settled := testserver.SettledCommentDeliveries(t, database, created.ID); len(settled) != 1 || settled[0].State != "failed" {
		t.Fatalf("the mention whose send never answered = %#v, want its one attempt failed", settled)
	}
	published := apitest.EventDeliveries(t, database, "comment.created", created.ID)
	if len(published) != 1 || !slices.Contains(published[0].Destinations, subjectnamestest.RoleTopic("planner")) {
		t.Fatalf("comment.created deliveries = %#v, want the one event's, the planner route among them", published)
	}
	before := commentCreatedRow(t, database, created.ID)

	route("role:implementer")
	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+created.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
	}
	testserver.RelayOutOfItsRetries(t, database, created.ID)
	retried := testserver.SettledCommentDeliveries(t, database, created.ID)
	if len(retried) != 2 || retried[1].Attempt != 2 || retried[1].State != "failed" {
		t.Fatalf("the retried mention = %#v, want its second attempt failed", retried)
	}

	publisher := &apitest.RecordingOutboxPublisher{}
	runOutboxUntilSettled(t, deps, publisher, issue.Key)
	newRoute := contracts.TopicForms(contracts.RoleTopicPrefix + "implementer")
	if topics := publisher.TopicsAbout(t, created.ID); slices.ContainsFunc(topics, func(topic string) bool { return slices.Contains(newRoute, topic) }) {
		t.Fatalf("the outbox published %#v about the comment once its retry failed, want nothing to the new route", topics)
	}
	after := commentCreatedRow(t, database, created.ID)
	if after.publishedAt == nil || !after.publishedAt.Equal(*before.publishedAt) || after.payload != before.payload {
		t.Fatalf("comment.created after the failed retry = %+v, want it as its first publish left it: %+v", after, before)
	}
	again := apitest.EventDeliveries(t, database, "comment.created", created.ID)
	if len(again) != 1 || !slices.Equal(again[0].Destinations, published[0].Destinations) {
		t.Fatalf("comment.created deliveries after the failed retry = %#v, want them as they were: %#v", again, published)
	}
}
