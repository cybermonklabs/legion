package outbox

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestRaisingEventIDsPublishesAfterRepeatedDatabaseRestores(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, _, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	appendOne := func(label string) model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Key: "T-1", Title: label}},
		})
	}
	publishOne := func(event model.Event, duplicate bool) uint64 {
		t.Helper()
		item, err := envelope(event, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := client.PublishAckWithin(t.Context(), item)
		if err != nil {
			t.Fatal(err)
		}
		if ack.Duplicate != duplicate {
			t.Fatalf("publish event %d: duplicate %t, want %t", event.ID, ack.Duplicate, duplicate)
		}
		return ack.Sequence
	}
	first := appendOne("before backup")
	publishOne(first, false)
	second := appendOne("lost after backup")
	secondStored := publishOne(second, false)
	restore := func() {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `with removed as (delete from events where id > $1)
			update issues set last_seq = $2 where key = 'T-1'`, first.ID, first.Seq); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `select setval('public.events_id_seq', $1, true)`, first.ID); err != nil {
			t.Fatal(err)
		}
	}
	restore()
	control := appendOne("silently lost without the raise")
	if control.ID != second.ID || publishOne(control, true) != secondStored {
		t.Fatal("the restore control did not reproduce the lost event's duplicate identity")
	}
	stop := run(t, database, client, broker)
	waitFor(t, "the duplicate control counted as published", func() bool { return publishedAt(t, database, control.ID) != nil })
	stop()
	t.Logf("control: restored id %d was answered duplicate at stream sequence %d and the outbox marked it published", control.ID, secondStored)
	latest := second.ID
	for attempt := range 2 {
		restore()
		testwait.Until(t, "the database clock above every lost id", func() (int64, bool) {
			var now int64
			if err := database.Pool.QueryRow(t.Context(), `select (extract(epoch from clock_timestamp()) * 1000)::bigint`).Scan(&now); err != nil {
				t.Fatal(err)
			}
			return now, now > latest
		})
		if err := events.RaiseIDs(t.Context(), database.Pool); err != nil {
			t.Fatal(err)
		}
		repaired := appendOne(fmt.Sprintf("stored after restore %d", attempt+1))
		if repaired.ID <= latest {
			t.Fatalf("restore %d reused id %d at or below earlier id %d", attempt+1, repaired.ID, latest)
		}
		publishOne(repaired, false)
		latest = repaired.ID
	}
}
