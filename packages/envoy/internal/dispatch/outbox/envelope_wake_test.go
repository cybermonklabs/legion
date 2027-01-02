package outbox

import (
	"fmt"
	"strconv"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each copy the outbox publishes of an event carries the event's wake flag (model.DeliveryWake):
// the copy to a session that follows an ask as much as the copy on the issue's topic. A person's
// answer wakes the session; an agent's answer and a person's resolution of the ask do not.
func TestEachCopyOfAnEventCarriesItsWakeFlag(t *testing.T) {
	t.Parallel()
	person := model.Actor{Kind: "user", ID: "alice"}
	agent := model.Actor{Kind: "session", ID: "session-answerer"}
	for _, c := range []struct {
		name      string
		eventType string
		actor     model.Actor
		wake      bool
	}{
		{"a person's answer to an ask", "ask.answered", person, true},
		{"an agent's answer to an ask", "ask.answered", agent, false},
		{"a person's resolution of an ask", "ask.resolved", person, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			client, subscriber, _ := grantedNATS(t,
				"notifications.dispatch.>", "notifications.agent.>", "_INBOX.>", "$JS.API.>")
			issueTopic := "notifications.dispatch.issue.TT.T-1." + c.eventType
			followerTopic := contracts.LegacyAgentSubject("session-asker")
			issue := subscribe(t, subscriber, issueTopic)
			follower := subscribe(t, subscriber, followerTopic)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship it?")
			ask := model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "resolved"}
			var payload any = model.NewAskEventPayload(ask, model.ReferenceChanges{}, "")
			if c.eventType == "ask.answered" {
				ask.State = "answered"
				payload = answeredPayload(ask)
			}
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: c.eventType, Actor: c.actor, Payload: payload,
			})
			stop := run(t, database, client, broker)
			defer stop()

			for _, copied := range []struct {
				topic    string
				received <-chan *natsgo.Msg
			}{{issueTopic, issue}, {followerTopic, follower}} {
				envelope := readSessionAnswer(t, copied.received, copied.topic, askID)
				if envelope.SourceEventID != fmt.Sprint(event.ID) {
					t.Fatalf("the copy on %s came from event %s, want %d", copied.topic, envelope.SourceEventID, event.ID)
				}
				shown := "no flag"
				if envelope.Wake != nil {
					shown = strconv.FormatBool(*envelope.Wake)
				}
				if envelope.Wake == nil || *envelope.Wake != c.wake {
					t.Errorf("the copy on %s of %s carries wake %s, want %t", copied.topic, c.name, shown, c.wake)
				}
			}
		})
	}
}
