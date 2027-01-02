package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const appendDeliveryEvent = `insert into events (seq, type, actor, payload, notify)
	values ($1, 'test.delivery_state_only', '{"kind":"system","id":"test"}', '{}', false) returning id`

func TestTheStateOnlyMigrationAsksForTheStateOfEveryOldEvent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		seeded, withheld bool
		refused          bool
	}{
		{name: "every event has its row"},
		{name: "an event has no row", withheld: true, refused: true},
		{name: "the release before has ended its copy", seeded: true, withheld: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			before := migrationBefore(t, facts.DeliveryStateOnlyVersion)
			database := openMigratedTestStore(t, before)
			var ids [2]int64
			for index := range ids {
				if err := database.Pool.QueryRow(ctx, appendDeliveryEvent, index+1).Scan(&ids[index]); err != nil {
					t.Fatalf("append event %d: %v", index+1, err)
				}
			}
			execFixture(t, ctx, database, "mark the events' recipients as written", `insert into event_recipients_written (event_id) select unnest($1::bigint[])`, ids[:])
			execFixture(t, ctx, database, "set how far the copy came",
				`update event_delivery_rollout set seeded = $1, through_id = $2`, row.seeded, ids[1])
			if row.withheld {
				execFixture(t, ctx, database, "take the event out of the queue", `delete from event_delivery_queue where id = $1`, ids[1])
				execFixture(t, ctx, database, "take the event's state away", `delete from event_delivery_state where id = $1`, ids[1])
			}

			err := database.Migrate(ctx)
			if !row.refused {
				if err != nil {
					t.Fatalf("migrate: %v", err)
				}
				requireDeliveryRollout(t, database, true, false)
				return
			}
			want := fmt.Sprintf("event %d has no row in event_delivery_state", ids[1])
			if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), want) {
				t.Fatalf("migrate answered %v, want SQLSTATE 55000 and %q", err, want)
			}
			requireDeliveryRollout(t, database, false, true)
			if version := schemaVersion(t, database); version != before {
				t.Fatalf("the refused migration left schema version %d, want %d", version, before)
			}
			if err := facts.CopyDeliveryState(ctx, database.Pool); err != nil {
				t.Fatalf("end the copy: %v", err)
			}
			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("migrate after the copy: %v", err)
			}
			requireDeliveryRollout(t, database, true, false)
		})
	}
}

func TestTheStateOnlyMigrationLeavesTheMirrorOnBesideAnOpenEventWriter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, facts.DeliveryStateOnlyVersion))
	execFixture(t, ctx, database, "leave the copy unended", `update event_delivery_rollout set seeded = false`)
	text := readMigrationText(t, "20270101185000_event_delivery_state_only.up.sql")
	writer, err := connectForTest(t, ctx, database).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	var id int64
	if err := writer.QueryRow(ctx, appendDeliveryEvent, 1).Scan(&id); err != nil {
		t.Fatalf("append an event: %v", err)
	}
	if err := runScript(ctx, database, text); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("beside an open writer of an event the migration answered %v, want SQLSTATE 55P03", err)
	}
	requireDeliveryRollout(t, database, false, true)
	const reached = "notifications.agent.reached"
	if _, err := writer.Exec(ctx, `update events set published_at = now(), published_destinations = array[$2::text] where id = $1`, id, reached); err != nil {
		t.Fatalf("publish the event as a build without the state does: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate once the writer committed: %v", err)
	}
	requireDeliveryRollout(t, database, true, false)
	var kept bool
	if err := database.Pool.QueryRow(ctx, `select published_at is not null and published_destinations = array[$2::text]
		from event_delivery where id = $1`, id, reached).Scan(&kept); err != nil || !kept {
		t.Fatalf("the event reads as published with its destination %t, want true: %v", kept, err)
	}
}

func requireDeliveryRollout(t *testing.T, database *Store, seeded, legacyWrites bool) {
	t.Helper()
	var gotSeeded, gotLegacyWrites bool
	if err := database.Pool.QueryRow(t.Context(), `select seeded, legacy_writes from event_delivery_rollout where one`).Scan(&gotSeeded, &gotLegacyWrites); err != nil {
		t.Fatalf("read event_delivery_rollout: %v", err)
	}
	if gotSeeded != seeded || gotLegacyWrites != legacyWrites {
		t.Fatalf("the rollout has seeded %t and legacy_writes %t, want %t and %t", gotSeeded, gotLegacyWrites, seeded, legacyWrites)
	}
}
