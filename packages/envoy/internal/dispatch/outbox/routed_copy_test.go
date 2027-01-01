package outbox

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTwoSessionsCopiesOfAnEventDifferOnlyInTheirTopic(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:session-owner"
	seedIssue(t, database, "T-1", &route)
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-claimant"})
	alice := model.Actor{Kind: "user", ID: "alice"}
	id := seedComment(t, database, "T-1", alice, "a comment", nil)
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, IssueKey: new("T-1"), Author: alice, Body: "a comment"}},
	})
	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
	copies := map[string]contracts.Envelope{}
	for _, item := range publisher.all() {
		copies[item.Topic] = item
	}
	owner, ownerSent := copies[contracts.LegacyAgentSubject("session-owner")]
	claimant, claimantSent := copies[contracts.LegacyAgentSubject("session-claimant")]
	if !ownerSent || !claimantSent {
		t.Fatalf("the scan published on %v, want a copy on each session's agent subject", topicsOf(publisher.all()))
	}
	owner.Topic, claimant.Topic = "", ""
	if !reflect.DeepEqual(owner, claimant) {
		t.Fatalf("the two sessions' copies differ in more than their topic:\nsession-owner:    %+v\nsession-claimant: %+v", owner, claimant)
	}
}
