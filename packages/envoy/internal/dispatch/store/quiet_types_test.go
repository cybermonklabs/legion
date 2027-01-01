package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const announcingFunction = `select pg_get_functiondef('block_schema_changed()'::regprocedure)`

const touchAType = `update graph_nodes set attributes = attributes where kind = 'supertag' and id = 'plan_task'`

// addTheSupersessionType adds the type that the first of quietTypeMigrations adds, so a transaction
// that holds it makes that migration wait.
const addTheSupersessionType = `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
	values ('supertag', 'supersession', 'supertag', 'project', 'live', '{}', now(), '{"id": "test", "kind": "system"}', 0)`

// typeAnnouncements listens for announced changes of the block types. Each call answers how many
// committed since the one before.
func typeAnnouncements(t *testing.T, database *Store) func() int {
	t.Helper()
	const mark = "quiet_types_mark"
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, channel := range []string{"dispatch_block_schema", mark} {
		if _, err := conn.Exec(ctx, "listen "+channel); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return func() int {
		t.Helper()
		execFixture(t, ctx, database, "mark the end of what has committed", `select pg_notify('`+mark+`', '')`)
		for heard := 0; ; heard++ {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("wait for the mark: %v", err)
			}
			if notification.Channel == mark {
				return heard
			}
		}
	}
}

func readStored(t *testing.T, database *Store, what, sql string, arguments ...any) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(testwait.Context(t), sql, arguments...).Scan(&text); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return text
}

// A server of the release before closes every open document when a change of the block types is
// announced. The migrations after it announce none, one that is added later included, and leave the
// types that their own texts write. The announcing function stays closed to everybody but its owner.
func TestTheMigrationsAfterTheReleaseBeforeAnnounceNoChangedType(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const types = `select jsonb_agg(jsonb_build_array(kind, id, supertag, visibility, state, attributes) order by kind, id)::text
		from graph_nodes where kind in ('supertag', 'attribute')`
	before := migrationBefore(t, quietTypeMigrations[0])
	database, announcing := openMigratedTestStore(t, before), openMigratedTestStore(t, before)
	function := readStored(t, database, "the announcing function", announcingFunction)
	heard, heardFromTheTexts := typeAnnouncements(t, database), typeAnnouncements(t, announcing)

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if announced := heard(); announced != 0 {
		t.Errorf("the migrations announced %d changes of the block types, want none. At an announcement each server that still runs reads the types again, and it closes its open documents where a number that it serves has changed, so whoever types is cut off. "+
			"Let the new migration leave alone each number that a running release serves, and name it in quietTypeMigrations if it writes a block type at all", announced)
	}
	for _, migration := range shippedMigrations(t) {
		if !slices.Contains(quietTypeMigrations, migration.Version) {
			continue
		}
		if err := announcing.MigrateThrough(ctx, migrationBefore(t, migration.Version)); err != nil {
			t.Fatalf("apply the prerequisites of %s: %v", migration.Name, err)
		}
		if announced := heardFromTheTexts(); announced != 0 {
			t.Errorf("the prerequisites of %s announced %d schema changes, want none", migration.Name, announced)
		}
		if err := pgx.BeginFunc(ctx, announcing.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
			return pgmigrate.Record(ctx, tx, versionTable, migration)
		}); err != nil {
			t.Fatalf("run and record the text of %s: %v", migration.Name, err)
		}
		if heardFromTheTexts() == 0 {
			t.Errorf("the text of %s announces no change by itself, so it needs no place in quietTypeMigrations", migration.Name)
		}
	}
	if err := announcing.Migrate(ctx); err != nil {
		t.Fatalf("apply the migrations after the raw control: %v", err)
	}
	if got, want := readStored(t, database, "the migrated types", types), readStored(t, announcing, "the texts' types", types); got != want {
		t.Errorf("the migrated store holds the types\n%s\nwant those that the texts write\n%s", got, want)
	}
	if after := readStored(t, database, "the announcing function", announcingFunction); after != function {
		t.Errorf("after the migrations the announcing function is\n%s\nwant it as it was\n%s", after, function)
	}
	if open := readStored(t, database, "who may run the announcing function", `select has_function_privilege('public', 'block_schema_changed()', 'execute')::text`); open != "false" {
		t.Error("after the migrations everybody may run the announcing function, want its owner alone")
	}
	execFixture(t, ctx, database, "change a type", touchAType)
	if announced := heard(); announced != 1 {
		t.Errorf("a change of a type after the migrations was announced %d times, want once", announced)
	}
}

// A migrate that ends in the middle of a quiet migration leaves the announcing function as it was,
// so a change of a type is still announced, and the next migrate runs the migration quietly.
func TestAMigrateKilledInAQuietMigrationLeavesTheAnnouncement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	version := quietTypeMigrations[0]
	database := openMigratedTestStore(t, migrationBefore(t, version))
	function := readStored(t, database, "the announcing function", announcingFunction)
	heard := typeAnnouncements(t, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, addTheSupersessionType); err != nil {
		t.Fatalf("hold the key of the type that the migration adds: %v", err)
	}
	migrated := make(chan error, 1)
	go func() { migrated <- database.MigrateThrough(ctx, version) }()
	var killed int
	testwait.Eventually(t, "the migration to wait for the held type, and its session to end", func() bool {
		if err := database.Pool.QueryRow(ctx, `select count(*) filter (where pg_terminate_backend(pid)) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%graph_nodes%' and pid <> pg_backend_pid()`).Scan(&killed); err != nil {
			t.Fatalf("end the migration's session: %v", err)
		}
		return killed > 0
	})
	if err := testwait.Receive(t, "the killed migrate to end", migrated); err == nil {
		t.Fatal("the migrate whose session was ended answered success")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if recorded := readStored(t, database, "the record of the killed migration", `select count(*)::text from schema_migrations where version = $1`, version); recorded != "0" {
		t.Errorf("the killed migration is recorded %s times, want none", recorded)
	}
	if after := readStored(t, database, "the announcing function", announcingFunction); after != function {
		t.Errorf("after a killed migrate the announcing function is\n%s\nwant it as it was\n%s", after, function)
	}
	execFixture(t, ctx, database, "change a type", touchAType)
	if announced := heard(); announced != 1 {
		t.Errorf("a change of a type after a killed migrate was announced %d times, want once", announced)
	}
	if err := database.MigrateThrough(ctx, version); err != nil {
		t.Fatalf("migrate again: %v", err)
	}
	if announced := heard(); announced != 0 {
		t.Errorf("the migrate after the killed one announced %d changes of the block types, want none", announced)
	}
}
