package outbox

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnEventThatAnOlderBuildHalfSentIsFinished(t *testing.T) {
	t.Parallel()
	legacy := contracts.LegacyDispatchIssueSubject("T-1", "issue.updated")
	canonical := contracts.DispatchIssueSubject("TT", "T-1", "issue.updated")
	if destinationKey(legacy) != ownerTopicKey || destinationKey(canonical) != ownerTopicKey {
		t.Errorf("the issue's two names are ordered under %q and %q, want both under %q", destinationKey(legacy), destinationKey(canonical), ownerTopicKey)
	}
	for _, row := range []struct {
		name, recorded string
		want           []string
		sent           uint64
	}{
		{"the old name reached", legacy, []string{legacy, canonical}, 1},
		{"the project's name reached", canonical, []string{canonical}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := testwait.Context(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			client, _, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.IssueEventPayload{Issue: model.Issue{Project: "TT"}},
			})
			if _, err := database.Pool.Exec(ctx,
				`update event_delivery_state set attempt_count = 1, published_destinations = array[$2::text] where id = $1`, event.ID, row.recorded); err != nil {
				t.Fatalf("record the older build's half of the event: %v", err)
			}
			holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})
			if stored := readEventRow(t, database, event.ID); stored.publishedAt == nil || !slices.Equal(stored.destinations, row.want) {
				t.Fatalf("the event = %+v, want it published with %q recorded", stored, row.want)
			}
			if sent := storedCopies(t, client, canonical); sent != row.sent {
				t.Fatalf("the stream holds %d copies under the project's name, want %d", sent, row.sent)
			}
			if sent := storedCopies(t, client, legacy); sent != 0 {
				t.Fatalf("the stream holds %d copies under the old name, want none", sent)
			}
		})
	}
}
