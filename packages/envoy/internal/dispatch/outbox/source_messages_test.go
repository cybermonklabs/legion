package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A source project controls admission and transport, never ownership: a Rewrite is still an
// issue-less conversation. Its events must settle without any outbox card, even though the batch
// can now resolve their source project. The API's targeted attempt is the only sender.
func TestSourceBoundConversationEventsStayOwnerlessAndPublishNoCard(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{"public", "private"} {
		t.Run(visibility, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			var actual string
			if err := database.Pool.QueryRow(t.Context(), `update projects set visibility = $1, owner = 'alice' where key = 'TT' returning visibility`, visibility).Scan(&actual); err != nil || actual != visibility {
				t.Fatalf("set the real source project's visibility: %q, error %v", actual, err)
			}
			var message string
			if err := database.Pool.QueryRow(t.Context(), `
				insert into messages (author, body, target, source_project)
				values ('{"kind":"system","id":"dispatch-reviewer"}', 'The source question.', 'session:writer', 'TT')
				returning id::text`).Scan(&message); err != nil {
				t.Fatal(err)
			}
			target := "session:writer"
			created := appendEvent(t, database, broker, model.Event{
				Type: "message.created", Actor: model.Actor{Kind: "system", ID: "dispatch-reviewer"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: message, Body: "The source question.", Target: &target}},
			})
			receipt := appendEvent(t, database, broker, model.Event{
				Type: "message.delivery", Actor: model.Actor{Kind: "system", ID: "dispatch-reviewer"},
				Payload: model.MessageDeliveryEventPayload{MessageID: message, Target: target, SessionID: "writer", Attempt: 1, Delivery: "btw", State: "sent"},
			})
			publisher := &recordingPublisher{}
			holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(context.Background(), unfenced{})
			if got := publisher.all(); len(got) != 0 {
				t.Fatalf("source-bound conversations published %d cards: %+v", len(got), got)
			}
			if publishedAt(t, database, created.ID) == nil || publishedAt(t, database, receipt.ID) == nil {
				t.Fatal("the source-bound ownerless events were not settled")
			}
		})
	}
}
