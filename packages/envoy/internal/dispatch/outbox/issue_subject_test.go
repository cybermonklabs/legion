package outbox

import (
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestIssueSubjectsRetryOnlyTheDeniedProjectSubject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	legacy := contracts.LegacyDispatchIssueSubject("T-1", "issue.updated")
	canonical := contracts.DispatchIssueSubject("TT", "T-1", "issue.updated")
	allow := []string{legacy, "_INBOX.>", "$JS.API.>"}
	client, subscriber, grant := grantedNATS(t, allow...)
	oldReceived := subscribe(t, subscriber, legacy)
	newReceived := subscribe(t, subscriber, canonical)
	write := func() model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Project: "QQ"}},
		})
	}
	first, second := write(), write()
	outbox := holding(t, Deps{Store: database, Publisher: client, Broker: broker})
	outbox.scan(ctx, unfenced{})
	if row := readEventRow(t, database, first.ID); !slices.Equal(row.destinations, []string{legacy}) || row.publishedAt != nil || row.attempts != 1 {
		t.Fatalf("first attempt = %+v, want the legacy subject recorded and the project subject owed", row)
	}
	if row := readEventRow(t, database, second.ID); len(row.destinations) != 0 || row.publishedAt != nil || row.attempts != 0 {
		t.Fatalf("second event = %+v, want it held behind the first", row)
	}
	grant.Grant(t, append(allow, canonical)...)
	dueNow(t, database, first.ID)
	dueNow(t, database, second.ID)
	outbox.scan(ctx, unfenced{})
	for _, event := range []model.Event{first, second} {
		if row := readEventRow(t, database, event.ID); row.publishedAt == nil || !slices.Equal(row.destinations, []string{legacy, canonical}) {
			t.Fatalf("event %d after retry = %+v, want published once to both subjects", event.ID, row)
		}
	}
	flushSubscriber(t, subscriber)
	for _, received := range []struct {
		subject string
		frames  <-chan *natsgo.Msg
	}{{legacy, oldReceived}, {canonical, newReceived}} {
		if len(received.frames) != 2 {
			t.Fatalf("%s received %d publishes, want one per event, including across the retry", received.subject, len(received.frames))
		}
		for _, event := range []model.Event{first, second} {
			if got := envelopeEventID(t, (<-received.frames).Data); got != event.ID {
				t.Fatalf("%s received event %d, want %d in owner order", received.subject, got, event.ID)
			}
		}
	}
}
