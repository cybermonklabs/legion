package store

import (
	"context"
	"testing"
)

// The owed-row migration adds no trigger work to refs.
// Compare every non-internal trigger and the function it runs immediately before and after only
// this migration. Earlier triggers, including the Inbox's insert trigger, belong on both sides;
// this does not freeze the triggers added by unrelated migrations.
//
// Negative controls: adding a row trigger to this migration fails naming that trigger; replacing
// an existing refs trigger function with a different definition fails naming that function.
func TestTheOwedRowMigrationLeavesRefsTriggersAndTheirFunctionsUnchanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const version = 20261205112557
	const migration = "20261205112557_reference_excerpt_owed"
	beforeVersion := migrationBefore(t, version)
	database := openMigratedTestStore(t, beforeVersion)

	type definition struct {
		trigger, function, body string
	}
	readTriggers := func() map[string]definition {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select t.tgname::text, pg_get_triggerdef(t.oid),
			       t.tgfoid::regprocedure::text, pg_get_functiondef(t.tgfoid)
			from pg_trigger t
			where t.tgrelid = 'refs'::regclass and not t.tgisinternal
			order by t.tgname`)
		if err != nil {
			t.Fatalf("read refs triggers and their functions: %v", err)
		}
		defer rows.Close()
		triggers := make(map[string]definition)
		for rows.Next() {
			var name string
			var held definition
			if err := rows.Scan(&name, &held.trigger, &held.function, &held.body); err != nil {
				t.Fatalf("scan a refs trigger and its function: %v", err)
			}
			triggers[name] = held
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read refs triggers and their functions: %v", err)
		}
		return triggers
	}

	before := readTriggers()
	migrateAbove(t, database, beforeVersion, version)
	after := readTriggers()
	for name, want := range before {
		got, ok := after[name]
		if !ok {
			t.Errorf("%s removed refs trigger %s (function %s)", migration, name, want.function)
			continue
		}
		if got.trigger != want.trigger {
			t.Errorf("%s changed refs trigger %s:\nbefore:\n%s\nafter:\n%s", migration, name, want.trigger, got.trigger)
		}
		if got.function != want.function || got.body != want.body {
			t.Errorf("%s changed function %s to %s for refs trigger %s:\nbefore:\n%s\nafter:\n%s",
				migration, want.function, got.function, name, want.body, got.body)
		}
	}
	for name, got := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("%s added refs trigger %s (function %s):\n%s", migration, name, got.function, got.trigger)
		}
	}
}
