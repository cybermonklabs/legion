package store

import (
	"context"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

// thingsBase is a one-migration set that creates things.
var thingsBase = fstest.MapFS{
	"migrations/0001_things.up.sql": {Data: []byte("create table things (id integer, kind text)")},
}

// migratedToOne is a fresh database at version 1 of thingsBase, and its URL.
func migratedToOne(t *testing.T) (*Store, string) {
	t.Helper()
	store := openEmptyTestStore(t)
	if err := store.migrate(context.Background(), thingsBase); err != nil {
		t.Fatalf("migrate to 0001: %v", err)
	}
	return store, store.Pool.Config().ConnString()
}

func schemaVersion(t *testing.T, store *Store) int {
	t.Helper()
	var version int
	if err := store.Pool.QueryRow(context.Background(), "select coalesce(max(version), 0) from schema_migrations").Scan(&version); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return version
}

// After 0002 sets standard_conforming_strings off for the session, the runner still reads 0003
// with it on, so 0003 is one alter table and updates no row. The guard refuses a set of
// standard_conforming_strings at any size (pgmigrate.AnySizeRefusal), so the test applies the set
// below it (applyBelowGuard).
func TestRunnerPinsStringSyntaxAfterAnEarlierMigrationChangesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, url := migratedToOne(t)
	if _, err := store.Pool.Exec(ctx, "insert into things (id, kind) values (1, 'good'), (2, 'good'), (3, 'good')"); err != nil {
		t.Fatal(err)
	}
	note := &fstest.MapFile{Data: []byte(`alter table things add column note text default 'a\'';update things set id = -id;--'`)}
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_strings_off.up.sql": {Data: []byte("set standard_conforming_strings = off")},
		"migrations/0003_things_note.up.sql": note,
	}
	runner := storeWithPool(t, url, poolOf(1))
	applyBelowGuard(t, runner, set)
	var updated int
	if err := store.Pool.QueryRow(ctx, "select count(*) from things where id < 0").Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if updated != 0 {
		t.Errorf("the runner updated %d rows of things: it read 0003 with standard_conforming_strings off", updated)
	}
}

// storedCodeFixture adds stored code that calls set_config to change the session's search_path.
const storedCodeFixture = `
create type mood as enum ('calm', 'busy');
create schema sp_1792;
create domain sp_1792.mood as text check (value <> 'x');
create table sp_default (id int, sp text default set_config('search_path', 'sp_1792, public', false));
insert into sp_default (id, sp) values (0, 'given');
create table sp_check (id int, constraint sp_check_sets check (set_config('search_path', 'sp_1792, public', false) is not null));
create domain sp_domain as int check (set_config('search_path', 'sp_1792, public', false) is not null);
create table sp_domained (v sp_domain);
create domain sp_domdef as text default set_config('search_path', 'sp_1792, public', false);
create table sp_domdefed (id int, sp sp_domdef);
`

// Stored code that a migration runs can change the session that the runner applies the next
// migration on. The runner resets the session after each migration and pins session_authorization,
// role and search_path at the start of the next one, so 0003's mood is public.mood and Postgres
// does not rewrite things. The control applies 0002 alone and captures the changed setting.
func TestRunnerResolvesNamesAfterStoredCodeChangesTheSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// sessionUser is the role that the sixth row's default gives session_authorization. It is a
	// superuser, so that without the reset the runner goes on as that role and the column shows
	// the failure, not a refused privilege. Its name is random, since a role spans the cluster that
	// every test shares.
	sessionUser := "sa_" + randomDatabaseSuffix(t)
	const searchPathRead, searchPathChanged = "current_setting('search_path')", "sp_1792, public"
	for _, row := range []struct {
		name string
		// role, where it is not "", is a role the row creates before its databases and drops after.
		role string
		// fixture is SQL of the row's own that each database takes after storedCodeFixture.
		fixture string
		// write is 0002, which runs the stored code.
		write string
		// read is the scalar expression that reads the setting the stored code changes, and changed
		// is its value after 0002. The control captures read inside its own 0002, after the write.
		read, changed string
	}{
		{name: "an insert that runs a column default", write: "insert into sp_default (id) values (1)", read: searchPathRead, changed: searchPathChanged},
		{name: "an update that sets a column to its default", write: "update sp_default set sp = default", read: searchPathRead, changed: searchPathChanged},
		{name: "an insert that runs a check constraint", write: "insert into sp_check values (1)", read: searchPathRead, changed: searchPathChanged},
		{name: "an insert that runs a domain check", write: "insert into sp_domained values (1)", read: searchPathRead, changed: searchPathChanged},
		{name: "an insert that runs a domain default", write: "insert into sp_domdefed (id) values (1)", read: searchPathRead, changed: searchPathChanged},
		{
			name: "an insert that runs a column default that sets session_authorization",
			role: sessionUser,
			fixture: "create schema " + sessionUser + "; create domain " + sessionUser + ".mood as text check (value <> 'x'); " +
				"create table sp_session (id int, sp text default set_config('session_authorization', '" + sessionUser + "', false));",
			write: "insert into sp_session (id) values (1)", read: "session_user::text", changed: sessionUser,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := func() (*Store, string) {
				t.Helper()
				store, url := migratedToOne(t)
				if _, err := store.Pool.Exec(ctx, "insert into things (id, kind) values (1, 'good'), (2, 'good'), (3, 'good');"+storedCodeFixture+row.fixture); err != nil {
					t.Fatalf("load the fixture: %v", err)
				}
				return store, url
			}
			store, url := database()
			if row.role != "" {
				if _, err := store.Pool.Exec(ctx, "create role "+row.role+" nologin superuser"); err != nil {
					t.Fatal(err)
				}
				// Registered before any runner connects, so every runner's pool closes first.
				t.Cleanup(func() {
					if _, err := store.Pool.Exec(context.Background(), "drop role "+row.role); err != nil {
						t.Errorf("drop role %s: %v", row.role, err)
					}
				})
			}
			base := thingsBase["migrations/0001_things.up.sql"]
			write := &fstest.MapFile{Data: []byte(row.write)}
			set := fstest.MapFS{
				"migrations/0001_things.up.sql":      base,
				"migrations/0002_stored_code.up.sql": write,
				"migrations/0003_things_mood.up.sql": {Data: []byte("alter table things add column c mood default 'calm'")},
			}
			relfilenode := func() uint32 {
				t.Helper()
				var node uint32
				if err := store.Pool.QueryRow(ctx, "select relfilenode from pg_class where oid = 'public.things'::regclass").Scan(&node); err != nil {
					t.Fatalf("read the relfilenode of things: %v", err)
				}
				return node
			}
			before := relfilenode()

			if err := storeWithPool(t, url, poolOf(1)).migrate(ctx, set); err != nil {
				t.Fatalf("migrate the set: %v", err)
			}
			if version := schemaVersion(t, store); version != 3 {
				t.Fatalf("schema version %d after the runner, want 3", version)
			}
			var columnType string
			if err := store.Pool.QueryRow(ctx, `select format('%I.%I', n.nspname, t.typname) from pg_attribute a
				join pg_type t on t.oid = a.atttypid join pg_namespace n on n.oid = t.typnamespace
				where a.attrelid = 'public.things'::regclass and a.attname = 'c'`).Scan(&columnType); err != nil {
				t.Fatalf("read the type of things.c: %v", err)
			}
			if columnType != "public.mood" {
				t.Errorf("things.c has the type %s, want public.mood", columnType)
			}
			if after := relfilenode(); after != before {
				t.Errorf("the relfilenode of things went from %d to %d: Postgres rewrote the table", before, after)
			}

			// The control applies 0002 alone to a second database of the same fixture, on a pool of
			// one connection too. It cannot read the setting through the pool after migrate: the reset
			// the runner adds clears the connection's session before it goes back to the pool. So the
			// control's own 0002 captures the setting after the write, inside the transaction where
			// the stored code has already run, into a table of an explicit schema, and the control
			// reads that table after migrate. It still fails when the stored code changes nothing: the
			// capture would then read the pinned reset value, not changed.
			_, controlURL := database()
			control := storeWithPool(t, controlURL, poolOf(1))
			controlWrite := &fstest.MapFile{Data: []byte(
				"create table public.sp_capture (value text); " + row.write +
					"; insert into public.sp_capture (value) select " + row.read)}
			if err := control.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": base, "migrations/0002_stored_code.up.sql": controlWrite}); err != nil {
				t.Fatalf("control: migrate 0002 alone: %v", err)
			}
			var value string
			if err := control.Pool.QueryRow(ctx, "select value from public.sp_capture").Scan(&value); err != nil {
				t.Fatalf("control: read the captured setting: %v", err)
			}
			if value != row.changed {
				t.Errorf("control: 0002 captured %q, want %q: the stored code did not change the session, so the row proves nothing", value, row.changed)
			}
		})
	}
}

// migrationsThrough is the embedded set's files numbered up to version: what a binary built when
// version was the newest migration would carry.
func migrationsThrough(t testing.TB, version int) fstest.MapFS {
	t.Helper()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number > version {
			continue
		}
		data, err := migrationFiles.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	return set
}

// holdLock opens a connection of its own to store's database and takes mode on table in a
// transaction that lasts until the test ends, returning the holder's backend pid.
func holdLock(t *testing.T, store *Store, table, mode string) uint32 {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Rollback(context.Background()) })
	if _, err := held.Exec(ctx, "lock table "+table+" in "+mode+" mode"); err != nil {
		t.Fatal(err)
	}
	return holder.PgConn().PID()
}
