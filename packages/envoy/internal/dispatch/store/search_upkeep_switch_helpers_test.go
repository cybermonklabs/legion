package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	activateUpkeep       = `update search_upkeep_state set marking = true, activated_at = now() where id`
	registerOlderProcess = `insert into server_processes (instance, commit, owner_lock_protocol) values (gen_random_uuid(), 'earlier', 1)`

	upkeepSwitched    = `select public.search_upkeep_has_switched()::text`
	keptTriggersStand = `select public.search_upkeep_kept_triggers_stand()::text`
	upkeepSwitchState = `select 'marking=' || marking || ' active=' || (activated_at is not null) || ' older_seen=' || (older_seen_at is not null)
		from search_upkeep_state where id`
)

type switchQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
}

func switchExec(t *testing.T, q switchQuerier, sql string, arguments ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), sql, arguments...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func requireSwitchText(t *testing.T, q switchQuerier, what, want, sql string, arguments ...any) {
	t.Helper()
	var got string
	if err := q.QueryRow(context.Background(), sql, arguments...).Scan(&got); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	if got != want {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func beginSwitchTx(t *testing.T, store *Store) pgx.Tx {
	t.Helper()
	tx, err := store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func seedSwitchProject(t *testing.T, store *Store) {
	t.Helper()
	switchExec(t, store.Pool, `insert into projects (key, name, default_assignee, next_number) values ('SWIT', 'Switch', 'alice', 9)`)
}

func insertSwitchIssue(t *testing.T, q switchQuerier, number int, title string) {
	t.Helper()
	switchExec(t, q, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('SWIT-' || $1::int, 'SWIT', $1::int, $2, '{"kind":"user","id":"alice"}', 'U' || $1::int)`, number, title)
}

type switchMigrationCase struct {
	name           string
	before         []string
	activationOpen bool
	switched       string
}

func requireSwitchRecordAfter(t *testing.T, version int, cases []switchMigrationCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openMigratedTestStore(t, migrationBefore(t, version))
			for _, statement := range tc.before {
				switchExec(t, store.Pool, statement)
			}
			set := migrationsThrough(t, version)
			migrated := make(chan error, 1)
			if !tc.activationOpen {
				migrated <- store.migrate(ctx, set)
			} else {
				activation := beginSwitchTx(t, store)
				switchExec(t, activation, activateUpkeep)
				go func() { migrated <- store.migrate(ctx, set) }()
				waitForQueuedLock(t, store, migrationLockKey, "search_upkeep_state", "ShareRowExclusiveLock")
				if err := activation.Commit(ctx); err != nil {
					t.Fatalf("commit the activation: %v", err)
				}
			}
			if err := testwait.Receive(t, "the migration to end", migrated); err != nil {
				t.Fatalf("migrate to %d: %v", version, err)
			}
			requireSwitchText(t, store.Pool, "the switch record", tc.switched, upkeepSwitched)
		})
	}
}

func requireSwitchDownRefused(t *testing.T, file string, err error) {
	t.Helper()
	if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Errorf("%s.down.sql returned %v, want SQLSTATE %s", file, err, pgerrcode.ObjectNotInPrerequisiteState)
	}
}

func requireSwitchDownChangesNothing(t *testing.T, file string, version int) {
	t.Helper()
	const schema = `select concat_ws(E'\n', to_regclass('public.search_upkeep_switched')::text,
		(select string_agg(version::text, ',' order by version) from schema_migrations where version >= 20261229073104),
		(select string_agg(tgname::text, ',' order by tgname) from pg_trigger where tgrelid = 'search_upkeep_state'::regclass),
		(select string_agg(oid::regprocedure::text || ' ' || md5(prosrc), E'\n' order by oid) from pg_proc where pronamespace = 'public'::regnamespace))`
	for _, run := range psqlRuns {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			store := openMigratedTestStore(t, version)
			switchExec(t, store.Pool, activateUpkeep)
			before := readText(t, store, schema)
			requireSwitchDownRefused(t, file, runDownScript(t, store, file, run))
			if after := readText(t, store, schema); after != before {
				t.Errorf("the refused %s.down.sql changed the schema from\n%s\nto\n%s", file, before, after)
			}
		})
	}
}

func requireSwitchDownRefusedAfterOpenActivation(t *testing.T, file string, version int) {
	t.Helper()
	ctx := context.Background()
	store := openMigratedTestStore(t, version)
	text, err := migrationFiles.ReadFile("migrations/" + file + ".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	// Without its lock_timeout the script waits for as long as the activation is open, however slow the machine.
	waits := strings.Replace(string(text), "set local lock_timeout = '500ms';", "", 1)
	if waits == string(text) {
		t.Fatalf("%s.down.sql sets no lock_timeout this test can take out", file)
	}
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	pid := conn.PgConn().PID()
	activation := beginSwitchTx(t, store)
	switchExec(t, activation, `update search_upkeep_state set marking = true where id`)
	ran := make(chan error, 1)
	go func() {
		err := runStatements(ctx, conn, waits, psqlStops)
		_ = conn.Close(ctx)
		ran <- err
	}()
	waitForPIDQueuedBehind(t, activation, int32(pid))
	switchExec(t, activation, activateUpkeep)
	if err := activation.Commit(ctx); err != nil {
		t.Fatalf("commit the activation: %v", err)
	}
	requireSwitchDownRefused(t, file, testwait.Receive(t, "the down file to end", ran))
	requireSwitchText(t, store.Pool, "the switch record", "true", upkeepSwitched)
}

func requireSwitchDownTimesOutDuringOpenActivation(t *testing.T, file string, version int) {
	t.Helper()
	ctx := testwait.Context(t)
	store := openMigratedTestStore(t, version)
	text, err := migrationFiles.ReadFile("migrations/" + file + ".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to run %s.down.sql: %v", file, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	switchExec(t, conn, `set lock_timeout = 0; set statement_timeout = '5s'`)
	before := readText(t, store, windowPreparationObjectsAndVersions)
	beforeState := readText(t, store, upkeepSwitchState)
	beforeRecord := readText(t, store, upkeepSwitched)
	activation := beginSwitchTx(t, store)
	switchExec(t, activation, activateUpkeep)
	err = runStatements(ctx, conn, string(text), psqlStops)
	if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("%s.down.sql while search_upkeep_state is held returned %v, want SQLSTATE %s",
			file, err, pgerrcode.LockNotAvailable)
	}
	if conn.PgConn().TxStatus() != 'I' {
		switchExec(t, conn, `rollback`)
	}
	requireSwitchText(t, store.Pool, "the public functions, state triggers, record table and preparation versions after the lock timeout",
		before, windowPreparationObjectsAndVersions)
	requireSwitchText(t, store.Pool, "the committed activation state after the lock timeout", beforeState, upkeepSwitchState)
	requireSwitchText(t, store.Pool, "the committed switch record after the lock timeout", beforeRecord, upkeepSwitched)
	requireSwitchText(t, store.Pool, "the down session's remaining relation locks", "0",
		`select count(*)::text from pg_locks where pid = $1 and locktype = 'relation'`, int32(conn.PgConn().PID()))
	requireSwitchText(t, activation, "the activation's still-uncommitted switch record", "true", upkeepSwitched)
	if err := activation.Commit(ctx); err != nil {
		t.Fatalf("commit the activation after the down file's lock timeout: %v", err)
	}
	requireSwitchText(t, store.Pool, "the switch record after the activation commits", "true", upkeepSwitched)
}
