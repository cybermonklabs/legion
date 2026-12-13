package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Nothing else of the issue waits on a credit's copy of a reply, a person's later comment above
// all. The person's reply in B's thread (B live) names @role:R, whose listener lookup went
// unanswered, and the outbox cannot read R's claim, so the attempt names no session and no holder,
// live and within unnamedForwardBound. A's and C's copies of the reply - A and C only the issue's
// primary document credits - wait for that attempt outside the reply's list (creditWaits,
// destinations.waitForCredits), so they hold no key against the owner's later events (planChains)
// and are not owed (owedKeys). The person then writes a comment on the issue, which reaches A and C
// as the primary document's credits.
//
// The later comment reaches A and C with no wait for that attempt, and a mention of A in it waits
// behind nothing (model.MentionCopyHolderSQL): R6 decides whether the session gets the reply's
// copy, not the order in which it arrives.
func TestAPersonsLaterCommentReachesACreditWithoutWaitingOnTheReplysCopy(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	issue := seedThreadRuleIssue(t, database)
	target := "role:legion-reviewer-t1"
	root := seedThreadComment(t, database, "T-1", "", issue.b, nil)
	reply := seedThreadComment(t, database, "T-1", "", issue.person, &root)
	seedDelivery(t, database, reply, target, "", "pending")
	created := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: issue.person,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: reply, IssueKey: new("T-1"), Author: issue.person, ReplyTo: &root,
			Mentions: []model.Mention{{Target: target, Delivery: "steer"}},
		}},
	})
	publisher := &recordingPublisher{}
	deps := Deps{
		Store: database, Publisher: publisher, Broker: events.NewBroker(),
		Registry:   newFakeRegistry(map[string]registryAnswer{issue.b.ID: {state: envoy.StateLive}}),
		RoleClaims: unreadableRoleClaims{}, Sessions: heldRoles{},
	}
	o := holding(t, deps)
	if _, err := scanBatch(ctx, deps, unfenced{}, o.instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	if publishedAt(t, database, created.ID) != nil {
		t.Fatalf("the reply was published while an attempt that names no session, whose holder the outbox cannot name, may yet be pinned to a credit within the bound (%s)", unnamedForwardBound)
	}
	comment := seedThreadComment(t, database, "T-1", "", issue.person, nil)
	later := appendCommentEvent(t, database, broker, "comment.created", issue.person, model.Comment{ID: comment})
	if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = null where published_at is null`); err != nil {
		t.Fatalf("make the events due: %v", err)
	}
	if _, err := scanBatch(ctx, deps, unfenced{}, o.instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	for _, credited := range []string{issue.a.ID, issue.c.ID} {
		if len(copiesOf(publisher.all(), later, credited)) == 0 {
			_, _, reached := eventState(t, database, later.ID)
			t.Errorf("%s got no copy of the person's later comment (it reached %v): the reply's copy to %s, which waits for the reply's @role: attempt within the bound, held it",
				credited, reached, credited)
		}
	}
	by, err := copyHolder(ctx, deps, later.ID, contracts.LegacyAgentSubject(issue.a.ID), issue.a.ID)
	if err != nil {
		t.Fatalf("read the copy rule for A: %v", err)
	}
	if by != nil {
		t.Errorf("a mention of A in the person's later comment waits behind %s, want nothing", describeHolder(by))
	}
}
