//go:build gatecontrol

package events

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheControlAppendWritesTheBaseRowOnTheControlSchema holds the gatecontrol build's append to
// the statement that reads no issue_resolved and writes no issue_last_event: on the control's
// schema (openControlSchema), every append path, in a batch marked pending or not, succeeds,
// stores a null issue_list and appends no IssueList, takes its owner's next sequence, and advances
// the issue's last_seq; the logins named after the append's own parameters reach the payload, and
// so do the owner sequence and the ask's own event id.
//
// Negative control: the build without the tag fails the same appends on the same schema
// (TestTheAppendFailsOnTheControlSchema).
func TestTheControlAppendWritesTheBaseRowOnTheControlSchema(t *testing.T) {
	t.Parallel()
	database := openControlSchema(t)
	broker := NewBroker()
	planned := controlAppendPaths()
	seq := 0
	for _, markPending := range []bool{false, true} {
		appended, err := appendInOneTransaction(t, database, broker, markPending, planned)
		if err != nil {
			t.Fatalf("append on the control's schema, marked pending %t: %v", markPending, err)
		}
		for index, event := range appended {
			seq++
			name := planned[index].name
			var listNull, carolNamed bool
			var storedSeq, payloadLastSeq int
			var openedEventID int64
			if err := database.Pool.QueryRow(t.Context(), `
				select issue_list is null, seq, coalesce(payload->'thread_logins' = '["carol"]'::jsonb, false),
				       coalesce((payload->>'last_seq')::int, -1), coalesce((payload->>'opened_event_id')::bigint, 0)
				from events where id = $1
			`, event.ID).Scan(&listNull, &storedSeq, &carolNamed, &payloadLastSeq, &openedEventID); err != nil {
				t.Fatalf("%s: read the stored event: %v", name, err)
			}
			if event.IssueList != nil || !listNull {
				t.Fatalf("%s: appended issue_list %+v, stored null %t, want none and null", name, event.IssueList, listNull)
			}
			if event.Seq != seq || storedSeq != seq {
				t.Fatalf("%s: appended seq %d, stored %d, want %d", name, event.Seq, storedSeq, seq)
			}
			if planned[index].logins != nil {
				message, _ := event.Payload.(model.MessageEventPayload)
				if !carolNamed || !slices.Equal(message.ThreadLogins, []string{"carol"}) {
					t.Fatalf("%s: stored thread_logins [carol] %t, appended %v, want [carol] in both", name, carolNamed, message.ThreadLogins)
				}
			}
			if _, carries := event.Payload.(ownerLastSeqPayload); carries && payloadLastSeq != seq {
				t.Fatalf("%s: stored payload last_seq %d, want %d", name, payloadLastSeq, seq)
			}
			if event.Type == "ask.opened" && openedEventID != event.ID {
				t.Fatalf("%s: stored opened_event_id %d, want the event's own id %d", name, openedEventID, event.ID)
			}
		}
	}
	var lastSeq int
	if err := database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = 'PP-2'`).Scan(&lastSeq); err != nil {
		t.Fatal(err)
	}
	if lastSeq != seq {
		t.Fatalf("PP-2 last_seq %d, want %d, the sequence of its last append", lastSeq, seq)
	}
}
