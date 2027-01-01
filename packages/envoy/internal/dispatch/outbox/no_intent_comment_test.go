package outbox

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A stored comment whose pending mention attempts have no delivery intent is published as any other
// event: at once, to its route and its thread's author, under the event's own key, whatever the
// attempts and the payload's route suppression say.
func TestACommentWithNoIntentGoesOutAsAnyEvent(t *testing.T) {
	t.Parallel()
	const routed, author = "s-no-intent-route", "s-no-intent-author"
	for _, attempt := range []string{"pending", "resumed"} {
		t.Run(attempt, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			broker := events.NewBroker()
			route := "session:" + routed
			seedIssue(t, database, "T-1", &route)
			alice := model.Actor{Kind: "user", ID: "alice"}
			root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: author}, "Which order holds?", nil)
			const body = "Both of you, please look."
			comment := seedComment(t, database, "T-1", alice, body, &root)
			created := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{
					Comment: model.Comment{
						ID: comment, IssueKey: new("T-1"), Author: alice, Body: body, ReplyTo: &root,
						Mentions: append(mentionOf(routed), mentionOf(author)...),
					},
					SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new(routed),
				},
			})
			unmark(t, database, created.ID)
			seedMentionDelivery(t, database, comment, routed, attempt)
			seedMentionDelivery(t, database, comment, author, attempt)

			publisher := &recordingPublisher{}
			deps := Deps{Store: database, Publisher: publisher, Broker: broker}
			if _, err := scanBatch(ctx, deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan batch: %v", err)
			}

			var held int
			if err := database.Pool.QueryRow(ctx, `select count(*) from comment_fallback_copies`).Scan(&held); err != nil {
				t.Fatalf("count the fallback copies: %v", err)
			}
			if held != 0 {
				t.Errorf("the batch wrote %d rows of comment_fallback_copies, want none", held)
			}
			row := readEventRow(t, database, created.ID)
			if row.publishedAt == nil || row.attempts != 0 {
				t.Fatalf("the comment has published_at %v and attempt_count %d after one batch, want it published at once", row.publishedAt, row.attempts)
			}
			want := []string{contracts.LegacyAgentSubject(routed), contracts.LegacyAgentSubject(author)}
			if got := agentTopics(row.destinations); !slices.Equal(got, want) {
				t.Fatalf("the comment reached %v, want its route and its thread's author, %v", got, want)
			}
			for _, item := range publisher.all() {
				if item.DedupeKey != envelopeKey(created.ID) {
					t.Errorf("the copy to %s is keyed %q, want the event's own key %q", item.Topic, item.DedupeKey, envelopeKey(created.ID))
				}
			}
		})
	}
}
