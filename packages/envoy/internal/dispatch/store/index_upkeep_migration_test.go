package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

// indexUpkeepVersion is the migration that creates the index upkeep's record.
const indexUpkeepVersion = 20261221014600

// indexUpkeepTables are the tables indexUpkeepVersion creates.
var indexUpkeepTables = []string{"index_upkeep", "index_upkeep_tables", "index_upkeep_wants", "index_upkeep_state"}

// indexUpkeepColumns are the columns of each table indexUpkeepVersion creates, in order.
var indexUpkeepColumns = map[string][]string{
	"index_upkeep": {"index_name", "table_name", "index_oid", "size_bytes", "population", "tup_upd", "tup_del", "due_now",
		"baseline_at", "rebuild_started_at", "rebuild_instance_start", "rebuild_backend", "rebuild_backend_start",
		"rebuild_workers", "rebuild_readings", "rebuild_horizon", "rebuild_filenode", "rebuild_seconds"},
	"index_upkeep_tables": {"table_name", "option_owned", "first_seen_option_off", "cycle_due_at", "held", "rebuilt",
		"last_rebuild_at", "cleanup_started_at", "cleanup_instance_start", "cleanup_backend", "cleanup_backend_start",
		"cleanup_readings", "cleanup_vacuum_count", "cleanup_phase", "cleanup_index_scans", "cleanup_sampled_at", "statement_ended_at",
		"cleanup_seconds", "named_at"},
	"index_upkeep_wants": {"table_name", "wanted_xid", "wanted_at", "held_at"},
	"index_upkeep_state": {"singleton", "gauge", "gauge_first_pass_at", "gauge_good_at", "gauge_error", "paused", "cycle_turn"},
}

// indexUpkeepColumnTypes are the columns of indexUpkeepVersion that hold a full transaction ID or a
// relation's file node, by their type: an index's rebuild horizon and the file node that rebuild
// produced, and a want's transaction.
var indexUpkeepColumnTypes = map[string]string{"index_upkeep.rebuild_horizon": "xid8", "index_upkeep.rebuild_filenode": "oid",
	"index_upkeep_wants.wanted_xid": "xid8"}

// TestTheIndexUpkeepMigrationCreatesItsTablesAndOneStateRow: none of the four tables is there
// before the migration; after it each is, with exactly its columns, so no record of a leftover owed,
// a build mode, an overrun or the freeze's vacuums is kept; a cleanup vacuum's cutoff and the
// freeze's count of its vacuums have no column, since no cleanup vacuum gives the clean horizon and
// a dead cleanup is found from the table's vacuum_count alone. An index's rebuild horizon and a
// want's transaction are each an xid8, a full transaction ID that wraps never, and a want is keyed by
// its table and its transaction. The state row is the one row of index_upkeep_state, unpaused, with
// no gauge and the turn a want's, and a second state row is refused. Its down migration, run as an
// operator runs it, leaves none of the four and no record of the version, and the next migrate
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
	for _, table := range indexUpkeepTables {
		if !tableExists(t, store, table) {
			t.Errorf("%s is not there after the migration", table)
		}
	}
	var created []string
	if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(c.relname::text order by c.relname), '{}')
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relname like 'index\_upkeep%'`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if want := []string{"index_upkeep", "index_upkeep_pkey", "index_upkeep_state", "index_upkeep_state_pkey",
		"index_upkeep_tables", "index_upkeep_tables_pkey", "index_upkeep_wants", "index_upkeep_wants_pkey"}; !slices.Equal(created, want) {
		t.Errorf("the migration created the relations %q, want %q: the four tables and their keys alone", created, want)
	}
	for table, want := range indexUpkeepColumns {
		var columns []string
		if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(attname::text order by attnum), '{}') from pg_catalog.pg_attribute
			where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped`, table).Scan(&columns); err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
		if !slices.Equal(columns, want) {
			t.Errorf("%s has the columns %q, want %q", table, columns, want)
		}
	}
	for column, want := range indexUpkeepColumnTypes {
		table, name, _ := strings.Cut(column, ".")
		var typ string
		if err := store.Pool.QueryRow(ctx, `select format_type(atttypid, atttypmod) from pg_catalog.pg_attribute
			where attrelid = ('public.' || $1)::regclass and attname = $2 and not attisdropped`, table, name).Scan(&typ); err != nil {
			t.Fatalf("read the type of %s: %v", column, err)
		}
		if typ != want {
			t.Errorf("%s is a %s, want %s", column, typ, want)
		}
	}
	var key []string
	if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(a.attname::text order by array_position(i.indkey::int2[], a.attnum)), '{}')
		from pg_catalog.pg_index i join pg_catalog.pg_attribute a on a.attrelid = i.indrelid and a.attnum = any(i.indkey)
		where i.indrelid = 'public.index_upkeep_wants'::regclass and i.indisprimary`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(key, []string{"table_name", "wanted_xid"}) {
		t.Errorf("index_upkeep_wants is keyed by %q, want its table and its transaction", key)
	}
	var rows int
	var paused, cycleTurn bool
	var gauge string
	if err := store.Pool.QueryRow(ctx, `select count(*), bool_or(paused), bool_or(cycle_turn), string_agg(gauge, ',') from index_upkeep_state`).
		Scan(&rows, &paused, &cycleTurn, &gauge); err != nil {
		t.Fatalf("read index_upkeep_state: %v", err)
	}
	if rows != 1 || paused || cycleTurn || gauge != "" {
		t.Errorf("index_upkeep_state holds %d row(s), paused %t, cycle_turn %t, gauge %q, want one row, unpaused, a want's turn, with no gauge",
			rows, paused, cycleTurn, gauge)
	}
	if _, err := store.Pool.Exec(ctx, `insert into index_upkeep_state (singleton) values (false)`); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("a second state row: %v, want SQLSTATE %s from the singleton check", err, pgerrcode.CheckViolation)
	}
	if _, err := store.Pool.Exec(ctx, `insert into index_upkeep_state default values`); !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Errorf("a second default state row: %v, want SQLSTATE %s from the singleton key", err, pgerrcode.UniqueViolation)
	}

	down, err := migrationFiles.ReadFile("migrations/20261221014600_index_upkeep.down.sql")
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
