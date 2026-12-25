package outbox

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's tests rest on this test: they move a frame Dispatch wrote for one session to
// another session's subject by its topic (readdressed in
// cmd/listener/edge_dispatch_payload_test.go). A person's comment on an issue routed to one
// session and claimed by another reaches both sessions' agent subjects through the batch's own
// sends (sendChains).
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

func TestEdgeProjectsStatusSummaryFromOutbox(t *testing.T) {
	t.Parallel()
	const hidden = "PRIV-2"
	body := "Dispatch reopened this issue because " + hidden + " is open."
	author := model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}
	event := model.Event{ID: 41, IssueKey: new("ALPHA-1"), Project: "ALPHA", Seq: 7, Type: "comment.created", Actor: author, Notify: true,
		Payload: map[string]any{"id": "6f1c2a3b-4d5e-4f60-8a1b-2c3d4e5f6a7b", "author": author, "body": body}}
	item, _, err := Envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(item.PayloadSummary, hidden) {
		t.Fatalf("outbox did not include the issue in the old summary: %q", item.PayloadSummary)
	}
	if want := contracts.DispatchPayloadSummary(*event.IssueKey, event.Type, body); item.PayloadSummary != want {
		t.Fatalf("the outbox summarized the status comment as %q, and the listener's fixture frame holds %q (internal/dispatch/envoy/listener_fixtures_test.go)",
			item.PayloadSummary, want)
	}
}
