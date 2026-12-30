package outbox

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheLookupPathRecordsRowsOfAPersonsWordsAlone(t *testing.T) {
	t.Parallel()
	const routed = "session-routed"
	person, agent := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: "session-writer"}
	for _, row := range []struct {
		name, eventType string
		actor           model.Actor
		rows            []string
	}{
		{"a person's comment", "comment.created", person, []string{"session route of 14 bytes"}},
		{"a session's comment", "comment.created", agent, nil},
		{"a person's edit of a comment", "comment.edited", person, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, publisher := storetest.Open(t), &recordingPublisher{}
			seedIssue(t, database, "T-1", new("session:"+routed))
			event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: row.eventType, Actor: row.actor,
				Payload: map[string]any{"id": uuid.NewString()}}).ID
			deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()})
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan batch: %v", err)
			}
			recorded := readEventRow(t, database, event)
			if recorded.publishedAt == nil || !slices.Equal(agentTopics(recorded.destinations), []string{contracts.LegacyAgentSubject(routed)}) {
				t.Fatalf("the event is %+v, want it published to the route's session", recorded)
			}
			if rows := rowsInBrief(t, database, event); !slices.Equal(rows, row.rows) {
				t.Errorf("the event has the rows %v, want %v", rows, row.rows)
			}
		})
	}
}
