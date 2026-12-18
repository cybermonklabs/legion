package outbox

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// beforeEventKeys is the version of the migration just before events' key columns and their trigger
// (20261218184401_rls_key_events): a database migrated through it stores events as the release
// before those columns stores them.
const beforeEventKeys = 20261218184400

// TestTheOutboxRecordsAnUnfilledEvent: an event the release before the key columns appended, on a
// database migrated through beforeEventKeys, holds no key once the rest of the migrations run, as an
// event the key fill has not reached yet; the outbox's record statement (recordBatch) records it
// published as any other event: the statement succeeds and stores published_at, and the event's key
// columns stay as the record found them, for the fill. The release before records such events too,
// so a check on the key columns waits for the fill (flip slice 3's events_one_subject).
//
// Control: events_one_subject added not valid in the events key migration fails the record, naming
// the check: a check added not valid skips the rows stored before it but holds every update of one.
func TestTheOutboxRecordsAnUnfilledEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (TestTheOutboxRecordsAnUnfilledEvent)", beforeEventKeys),
		func(databaseURL string) error {
			migrated, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			defer migrated.Pool.Close()
			return migrated.MigrateThrough(ctx, beforeEventKeys)
		})
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	updated := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"changed_fields": []string{"title"}},
	})
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the migrations after %d, as the next release's boot does: %v", beforeEventKeys, err)
	}
	unkeyed := func() bool {
		t.Helper()
		var none bool
		if err := database.Pool.QueryRow(ctx, `select num_nonnulls(subject_project, subject_owner, subject_parties) = 0 from events where id = $1`,
			updated.ID).Scan(&none); err != nil {
			t.Fatalf("read issue.updated's key columns: %v", err)
		}
		return none
	}
	if !unkeyed() {
		t.Fatal("issue.updated, stored before events' key columns, holds a key before any fill ran, so this test reads no unfilled event")
	}

	item, err := envelope(updated, "")
	if err != nil {
		t.Fatalf("build issue.updated's envelope: %v", err)
	}
	var lastSeq int
	if err := database.Pool.QueryRow(ctx, `select last_seq from issues where key = 'T-1'`).Scan(&lastSeq); err != nil {
		t.Fatalf("read T-1's last_seq: %v", err)
	}
	deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: broker}
	holder := holding(t, deps)
	outcomes := []outcome{{id: updated.ID, state: published, reached: []string{item.Topic}, owed: []string{}, owedKnown: true, owedSeq: lastSeq}}
	if holds, err := recordBatch(ctx, deps, outcomes, holder.instance, graphWrite{}); err != nil || !holds {
		t.Fatalf("record issue.updated, which the key fill has not reached, as published: holds %v, %v; want it recorded under this process's hold", holds, err)
	}
	var recorded bool
	if err := database.Pool.QueryRow(ctx, `select published_at is not null from events where id = $1`, updated.ID).Scan(&recorded); err != nil {
		t.Fatalf("read issue.updated's record: %v", err)
	}
	if !recorded || !unkeyed() {
		t.Errorf("issue.updated after the outbox's record: published %v, key columns all null %v; want it published and its key left to the fill", recorded, unkeyed())
	}
}
