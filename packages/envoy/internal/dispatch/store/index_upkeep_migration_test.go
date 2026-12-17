package store

import (
	"context"
	"testing"
	"time"
)

// indexUpkeepVersion is the migration that creates the index upkeep's record.
const indexUpkeepVersion = 20261217050530

// indexUpkeepTables are the tables indexUpkeepVersion creates.
var indexUpkeepTables = []string{
	"index_upkeep", "index_upkeep_tables", "index_upkeep_runs",
	"index_upkeep_cutoffs", "index_upkeep_freeze_vacuums", "index_upkeep_state",
}

// TestTheIndexUpkeepMigrationCreatesItsTablesAndOneStateRow: none of the six tables is there before
// the migration; after it each is, the state row is the one row of index_upkeep_state, unpaused and
// with no gauge, and a second state row is refused; a table's build mode takes parallel or serial
// alone; a table's row starts with no deadline passed and no overruns, and a negative count of
// overruns is refused; and the runs' index of undecided ends is there. Its down migration, run as an
// operator runs it, leaves none of the six and no record of the version, and the next migrate
// applies it again.
func TestTheIndexUpkeepMigrationCreatesItsTablesAndOneStateRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, indexUpkeepVersion-1)
	for _, table := range indexUpkeepTables {
		if tableExists(t, store, table) {
			t.Fatalf("%s exists at %d, before its migration", table, indexUpkeepVersion-1)
		}
	}
	if err := store.migrate(ctx, migrationsThrough(t, indexUpkeepVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", indexUpkeepVersion, err)
	}
	for _, table := range append(indexUpkeepTables, "index_upkeep_runs_undecided") {
		if !tableExists(t, store, table) {
			t.Errorf("%s is not there after the migration", table)
		}
	}
	var rows int
	var paused bool
	var gauge string
	if err := store.Pool.QueryRow(ctx, `select count(*), bool_or(paused), string_agg(gauge, ',') from index_upkeep_state`).Scan(&rows, &paused, &gauge); err != nil {
		t.Fatalf("read index_upkeep_state: %v", err)
	}
	if rows != 1 || paused || gauge != "" {
		t.Errorf("index_upkeep_state holds %d row(s), paused %t, gauge %q, want one row, unpaused, with no gauge", rows, paused, gauge)
	}
	if _, err := store.Pool.Exec(ctx, `insert into index_upkeep_state (singleton) values (false)`); !isSQLState(err, "23514") {
		t.Errorf("a second state row: %v, want SQLSTATE 23514 from the singleton check", err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into index_upkeep_state default values`); !isSQLState(err, "23505") {
		t.Errorf("a second default state row: %v, want SQLSTATE 23505 from the singleton key", err)
	}
	for mode, code := range map[string]string{"parallel": "", "serial": "", "other": "23514"} {
		_, err := store.Pool.Exec(ctx, `insert into index_upkeep_tables (table_name, first_seen_option_off, build_mode) values ($1, false, $2)`, "public.t_"+mode, mode)
		if code == "" && err != nil {
			t.Errorf("build mode %s: %v, want it taken", mode, err)
		}
		if code != "" && !isSQLState(err, code) {
			t.Errorf("build mode %s: %v, want SQLSTATE %s from the build mode check", mode, err, code)
		}
	}
	var overranAt *time.Time
	var overruns int
	if err := store.Pool.QueryRow(ctx, `select cycle_overran_at, cycle_overruns from index_upkeep_tables where table_name = 'public.t_parallel'`).
		Scan(&overranAt, &overruns); err != nil {
		t.Fatalf("read a table's overruns: %v", err)
	}
	if overranAt != nil || overruns != 0 {
		t.Errorf("a new table's row has cycle_overran_at %v and cycle_overruns %d, want null and 0", overranAt, overruns)
	}
	if _, err := store.Pool.Exec(ctx, `update index_upkeep_tables set cycle_overruns = -1 where table_name = 'public.t_parallel'`); !isSQLState(err, "23514") {
		t.Errorf("a negative count of overruns: %v, want SQLSTATE 23514 from its check", err)
	}

	down, err := migrationFiles.ReadFile("migrations/20261217050530_index_upkeep.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, string(down)); err != nil {
		t.Fatalf("run the down migration: %v", err)
	}
	for _, table := range indexUpkeepTables {
		if tableExists(t, store, table) {
			t.Errorf("%s is still there after the down migration", table)
		}
	}
	var recorded bool
	if err := store.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, indexUpkeepVersion).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded {
		t.Errorf("schema_migrations still records %d after the down migration", indexUpkeepVersion)
	}
	if err := store.migrate(ctx, migrationsThrough(t, indexUpkeepVersion)); err != nil {
		t.Fatalf("migrate to %d again: %v", indexUpkeepVersion, err)
	}
	if !tableExists(t, store, "index_upkeep_state") {
		t.Error("index_upkeep_state is not there after the migration applied again")
	}
}

// TestARunRecordsWhatHeldIt: a CleanupVacuum call's row keeps what ended it from outside, a JSON
// hold such as the near-limit cancel's, and gives it back as written; a row with no hold reads null.
func TestARunRecordsWhatHeldIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, indexUpkeepVersion)
	const hold = `{"at": "2026-12-17T05:00:00Z", "to": "freezing public.t age 175000001", "reason": "freezing"}`
	var held, unheld int64
	for _, row := range []struct {
		id   *int64
		hold any
	}{{&held, hold}, {&unheld, nil}} {
		if err := store.Pool.QueryRow(ctx, `insert into index_upkeep_runs (table_name, started_at, instance_start, backend, backend_start, readings, held)
			values ('public.t', now(), pg_postmaster_start_time(), pg_backend_pid(), now(), '{}', $1::jsonb) returning id`, row.hold).Scan(row.id); err != nil {
			t.Fatalf("record a run: %v", err)
		}
	}
	var reason, to string
	var same bool
	if err := store.Pool.QueryRow(ctx, `select held->>'reason', held->>'to', held = $2::jsonb from index_upkeep_runs where id = $1`, held, hold).Scan(&reason, &to, &same); err != nil {
		t.Fatalf("read the run's hold: %v", err)
	}
	if reason != "freezing" || to != "freezing public.t age 175000001" || !same {
		t.Errorf("the run's hold reads reason %q, to %q, equal to what was written %t, want freezing, its target and true", reason, to, same)
	}
	var none bool
	if err := store.Pool.QueryRow(ctx, `select held is null from index_upkeep_runs where id = $1`, unheld).Scan(&none); err != nil || !none {
		t.Errorf("a run with no hold reads held null = %t, %v, want true", none, err)
	}
}
