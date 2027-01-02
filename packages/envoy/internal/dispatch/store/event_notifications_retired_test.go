package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

var retiredEventNotifications = []string{
	"20270101082500_drop_search_queue_notifications",
	"20270101082501_drop_event_notifications",
}

func TestEventWritesKeepSearchQueuedWithoutNotificationTriggers(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	var triggers, functions []string
	rows, err := database.Pool.Query(ctx, `
		select tgname from pg_trigger
		where tgrelid in ('public.events'::regclass, 'public.search_items_queue'::regclass)
		  and tgname in ('events_notify', 'search_items_queue_notify') order by tgname`)
	if err != nil {
		t.Fatal(err)
	}
	triggers, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	rows, err = database.Pool.Query(ctx, `
		select proname from pg_proc where pronamespace = 'public'::regnamespace
		  and proname in ('events_notify', 'search_items_queue_notify') order by proname`)
	if err != nil {
		t.Fatal(err)
	}
	functions, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(triggers)+len(functions) != 0 {
		t.Fatalf("event writes still have notification triggers %v or functions %v", triggers, functions)
	}

	facts.LoadHandWrittenRows(t, database.Pool)
	fixture := seedSearchItems(t, database)
	for _, item := range []SearchItemKey{
		{"issue", fixture.issue},
		{"document", fixture.spec},
		{"document", fixture.projectDocument},
		{"comment", fixture.issueComment},
		{"ask", fixture.issueAsk},
		{"message", fixture.issueMessage},
	} {
		var queued bool
		if err := database.Pool.QueryRow(ctx, `select exists (
			select from search_items_queue where kind = $1 and item_id = $2)`, item.Kind, item.ID).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if !queued {
			t.Errorf("the write of %s %s left no search queue row", item.Kind, item.ID)
		}
	}
	drainSearchItems(t, database)
	requireSearchItems(t, storedSearchItems(t, database), expectedSearchItems(t, database))

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('invalid', 'SRCH-1')`); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("an unknown search item kind answered %v, want check_violation", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("the refused queue write left %d rows (%v), want none", queued, err)
	}
}

func TestEventNotificationRollbackRestoresBothTriggersAndReapplies(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	before := schemaDump(t, database.Pool.Config().ConnString())
	for _, name := range slices.Backward(retiredEventNotifications) {
		if err := runDownScript(t, database, name, psqlStops); err != nil {
			t.Fatalf("restore %s: %v", name, err)
		}
	}
	rows, err := database.Pool.Query(ctx, `select tgname from pg_trigger
		where tgrelid in ('public.events'::regclass, 'public.search_items_queue'::regclass)
		  and tgname in ('events_notify', 'search_items_queue_notify') order by tgname`)
	if err != nil {
		t.Fatal(err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(triggers, []string{"events_notify", "search_items_queue_notify"}) {
		t.Fatalf("the rollback restored triggers %v, want both notification triggers", triggers)
	}
	rows, err = database.Pool.Query(ctx, `select proname from pg_proc where pronamespace = 'public'::regnamespace
		  and proname in ('events_notify', 'search_items_queue_notify') and has_function_privilege('public', oid, 'execute') order by proname`)
	if err != nil {
		t.Fatal(err)
	}
	if open, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(open) != 0 {
		t.Fatalf("PUBLIC may execute the restored functions %v (%v), want none", open, err)
	}
	if err := database.migrate(ctx, migrationFiles); err != nil {
		t.Fatalf("apply migrations after restoring notifications: %v", err)
	}
	if difference := dbcompare.SchemaDiff(before, schemaDump(t, database.Pool.Config().ConnString())); difference != "" {
		t.Fatalf("reapplying the removal changed the schema:\n%s", difference)
	}
}

func TestEventNotificationRemovalRefusesAHeldReaderWithoutPartialChange(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20270101005899)
	state := func() [6]bool {
		t.Helper()
		var present [6]bool
		if err := database.Pool.QueryRow(t.Context(), `select
			exists (select from pg_trigger where tgrelid = 'public.events'::regclass and tgname = 'events_notify'),
			exists (select from pg_trigger where tgrelid = 'public.search_items_queue'::regclass and tgname = 'search_items_queue_notify'),
			to_regprocedure('public.events_notify()') is not null,
			to_regprocedure('public.search_items_queue_notify()') is not null,
			exists (select from schema_migrations where version = 20270101082500),
			exists (select from schema_migrations where version = 20270101082501)
		`).Scan(&present[0], &present[1], &present[2], &present[3], &present[4], &present[5]); err != nil {
			t.Fatal(err)
		}
		return present
	}
	requireEachRemovalWaitsForItsReader(t, database, state, [6]bool{true, true, true, true, false, false},
		heldRemoval[[6]bool]{"search_items_queue", retiredEventNotifications[0], [6]bool{true, false, true, false, true, false}},
		heldRemoval[[6]bool]{"events", retiredEventNotifications[1], [6]bool{false, false, false, false, true, true}})
}

type heldRemoval[State comparable] struct {
	table, migration string
	leaves           State
}

// requireEachRemovalWaitsForItsReader applies each migration while a reader holds its table. Each try has to answer
// lock_not_available and leave what state reads as it was, and the try after the reader ends has to apply it.
func requireEachRemovalWaitsForItsReader[State comparable](t *testing.T, database *Store, state func() State, want State, removals ...heldRemoval[State]) {
	t.Helper()
	fake := clocktest.New(time.Unix(0, 0).UTC())
	database.locking.Clock = fake
	ctx := t.Context()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	pending := make(map[string]pgmigrate.Migration)
	for _, migration := range migrations {
		pending[migration.Name] = migration
	}
	before := state()
	if before != want {
		t.Fatalf("before the removals the schema is %v, want %v", before, want)
	}
	type migrationResult struct {
		ran bool
		err error
	}
	for _, removal := range removals {
		reader, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Rollback(context.Background()) }()
		if _, err := reader.Exec(ctx, "select from public."+removal.table+" limit 0"); err != nil {
			t.Fatalf("hold a reader of %s: %v", removal.table, err)
		}
		migration := pending[removal.migration+".up.sql"]
		if migration.Name == "" {
			t.Fatalf("no migration %s", removal.migration)
		}
		if _, err := database.applyMigrationOnce(ctx, database.locking, migrations, migration, nil, true); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Fatalf("apply %s while a reader holds %s: %v, want lock_not_available", migration.Name, removal.table, err)
		}
		if after := state(); after != before {
			t.Fatalf("refused %s changed the schema from %v to %v", migration.Name, before, after)
		}
		applied := make(chan migrationResult, 1)
		go func() {
			ran, err := database.applyMigrationWith(ctx, database.locking, migrations, migration, nil, true)
			applied <- migrationResult{ran: ran, err: err}
		}()
		awaitThePause(t, fake, 1)
		if after := state(); after != before {
			t.Fatalf("retrying %s changed the schema from %v to %v while the reader is held", migration.Name, before, after)
		}
		if migrationKeyHeld(t, database) {
			t.Fatalf("retrying %s held the migration key during its pause", migration.Name)
		}
		if err := reader.Rollback(ctx); err != nil {
			t.Fatalf("release the reader of %s: %v", removal.table, err)
		}
		fake.Advance(retryPause(1))
		result := testwait.Receive(t, "apply "+migration.Name+" after the reader releases", applied)
		if result.err != nil || !result.ran {
			t.Fatalf("apply %s after the reader releases: ran = %t, error = %v", migration.Name, result.ran, result.err)
		}
		if before = state(); before != removal.leaves {
			t.Fatalf("after %s the schema is %v, want %v", migration.Name, before, removal.leaves)
		}
	}
}
