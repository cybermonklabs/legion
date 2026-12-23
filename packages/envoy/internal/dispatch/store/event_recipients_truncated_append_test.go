package store_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A reset of the event log that restarts its ids gives the next append an id an earlier event
// held. The reset's trigger takes that event's mark and rows with it, so the append's insert of its
// own mark meets none, and the id holds one mark and the new event's rows alone: the route of the
// issue as the new event's write reads it, and not the route the earlier event's write recorded.
func TestAnAppendAfterAResetOfTheEventLogIsMarkedOnce(t *testing.T) {
	t.Parallel()
	for _, reset := range []struct {
		name       string
		statements []string
	}{
		{"truncate restart identity", []string{`truncate events restart identity cascade`}},
		{"delete and restart the sequence", []string{`delete from events`, `alter sequence events_id_seq restart`}},
	} {
		t.Run(reset.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := store.OpenLatestMigratedTestStore(t)
			seedProjectAndIssues(t, ctx, db, "RST", "RST-1")
			broker := events.NewBroker()
			comment := func(route string) model.Event {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, `update issues set route = $1 where key = 'RST-1'`, "session:"+route); err != nil {
					t.Fatalf("route RST-1 to %s: %v", route, err)
				}
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the append: %v", err)
				}
				defer tx.Rollback(ctx)
				appended, err := broker.Append(ctx, tx, model.Event{
					IssueKey: new("RST-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: map[string]any{"body": "Which route reads this?"},
				})
				if err != nil {
					t.Fatalf("append the comment routed to %s: %v", route, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the comment routed to %s: %v", route, err)
				}
				return appended
			}

			before := comment("session-before")
			for _, statement := range reset.statements {
				if _, err := db.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("reset the event log (%s): %v", statement, err)
				}
			}
			after := comment("session-after")

			if after.ID != before.ID {
				t.Fatalf("the append after the reset took id %d, want %d, the id the reset restarted", after.ID, before.ID)
			}
			var marks int
			if err := db.Pool.QueryRow(ctx, `select count(*) from event_recipients_written where event_id = $1`, after.ID).Scan(&marks); err != nil {
				t.Fatalf("count the marks of event %d: %v", after.ID, err)
			}
			if marks != 1 {
				t.Errorf("event %d holds %d marks, want 1", after.ID, marks)
			}
			var held []storetest.RecipientRow
			for _, row := range storetest.ReadRecipientRows(t, db, []int64{after.ID})[after.ID] {
				held = append(held, storetest.RecipientRow{Kind: row.Kind, Addressee: row.Addressee, Reason: row.Reason})
			}
			if want := []storetest.RecipientRow{{Kind: "session", Addressee: "session-after", Reason: "route"}}; !slices.Equal(held, want) {
				t.Errorf("event %d holds the rows %+v, want %+v alone", after.ID, held, want)
			}
		})
	}
}
