package store

import (
	"strings"
	"testing"
)

const eventWriteIDsDropVersion = 20270102060004

// TestTheDropOfEventWriteIDsNeedsItsIndex: without the unique index a repeated write would be stored twice, so the table goes
// only where the index is valid.
func TestTheDropOfEventWriteIDsNeedsItsIndex(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, eventWriteIDsDropVersion))
	stands := func(want bool) {
		t.Helper()
		var got bool
		if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.event_write_ids') is not null`).Scan(&got); err != nil || got != want {
			t.Fatalf("event_write_ids stands: %t (%v), want %t", got, err, want)
		}
	}
	changeRow(t, database, `drop index if exists events_write_id`)
	if err := database.MigrateThrough(t.Context(), eventWriteIDsDropVersion); err == nil || !strings.Contains(err.Error(), "events_write_id is missing or not valid") {
		t.Fatalf("without the index the migration ended with %v", err)
	}
	stands(true)
	changeRow(t, database, `create unique index events_write_id on events (lower(payload->>'write_id')) where payload->>'write_id' is not null`)
	if err := database.MigrateThrough(t.Context(), eventWriteIDsDropVersion); err != nil {
		t.Fatal(err)
	}
	stands(false)
}
