package outbox

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

func TestFollowerMentionReachSettlesAnAbandonedCopyEvenWhenDenied(t *testing.T) {
	t.Parallel()
	const (
		issue   = "T-1"
		comment = "00000000-0000-0000-0003-000000000001"
		session = "private-session"
	)
	writer := model.Actor{Kind: "user", ID: "alice"}
	for _, name := range []string{"allowed", "denied"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := poolguard.WithTransactionTracking(t.Context())
			database := storetest.Open(t)
			seedIssue(t, database, issue, nil)
			seedMentionDelivery(t, database, comment, session, "abandoned")
			event := model.Event{
				ID: 105, IssueKey: new(issue), Type: "comment.created", Actor: writer, Notify: true, CreatedAt: fixtureTime,
				Payload: map[string]any{"id": comment, "mentions": mentionsOf(session)},
			}
			publisher := &recordingPublisher{}
			deps := Deps{
				Store: database, Publisher: publisher, Broker: events.NewBroker(),
				WriterJudge: func(_ context.Context, actor model.Actor, issueKey, artifactID *string) func(model.Route) (bool, error) {
					if actor != writer || issueKey == nil || *issueKey != issue || artifactID != nil {
						t.Errorf("copy judged for actor %+v, issue %v, artifact %v; want the recorded writer on %s", actor, issueKey, artifactID, issue)
					}
					return func(route model.Route) (bool, error) {
						return name == "allowed" || route != (model.Route{Kind: "session", ID: session}), nil
					}
				},
			}
			if err := publish(ctx, deps, event, "", routing{route: new("session:" + session)}, nil); err != nil {
				t.Fatalf("publish the event without waiting on the abandoned attempt: %v", err)
			}

			var state string
			var failure string
			var envelope *string
			var receipts int
			if err := database.Pool.QueryRow(ctx, `select state, envelope_id, coalesce(error, ''),
				(select count(*) from events where type = 'comment.delivery'
				 and payload->>'comment_id' = $1::uuid::text and payload->>'state' = 'failed'
				 and payload->>'error' = comment_deliveries.error)
				from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1`,
				comment, "session:"+session).Scan(&state, &envelope, &failure, &receipts); err != nil {
				t.Fatalf("read the abandoned attempt and its receipt: %v", err)
			}
			if state != "failed" || envelope != nil || receipts != 1 {
				t.Errorf("abandoned attempt state = %q, envelope = %v, failure receipts = %d; want failed, no envelope and one failure receipt", state, envelope, receipts)
			}
			if name == "denied" && strings.Contains(failure, "published") {
				t.Errorf("failure claims a copy was published: %q", failure)
			}
			if held := heldDestinations(t, database, comment); len(held) != 0 {
				t.Errorf("fallback destinations = %v; want none", held)
			}
			want := []string{"notifications.dispatch.issue.T-1.comment.created"}
			if name == "allowed" {
				want = append(want, contracts.LegacyAgentSubject(session))
			}
			if got := topicsOf(publisher.all()); !slices.Equal(got, want) {
				t.Errorf("published topics = %v; want %v", got, want)
			}
		})
	}
}
