package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const accountingFixture = "20261211190000_direct.up.sql"
const accountingFinish = "select graph_tx_seal(); set constraints graph_transactions_close immediate;"
const accountingTupleCounter = "pg_stat_get_xact_tuples_inserted('public.graph_tuples'::regclass)"
const accountingHeadCounter = "pg_stat_get_xact_tuples_updated('public.graph_node_heads'::regclass)"

// Reuse the bound fixture's own marker and the existing migration-set helper. Only the
// fixture's statements change; Store.MigrateSet still owns execution, rollback and recording.
// The adversarial statements deliberately bypass the static migration reader: these tests
// hold the protocol functions to their runtime contract, not the reader to its separate one.
func accountingSet(t *testing.T, body string) fs.FS {
	t.Helper()
	set := graphMigrationSet(t, "testdata/graph_migration", accountingFixture).(fstest.MapFS)
	statements := pgmigrate.Statements(string(set["migrations/"+accountingFixture].Data))
	if len(statements) == 0 {
		t.Fatal("the bound graph fixture has no migration marker")
	}
	set["migrations/"+accountingFixture] = &fstest.MapFile{Data: []byte(statements[0] + ";\n" + body)}
	return set
}

func accountingStore(t *testing.T) *Store {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("migration accounting proof requires DISPATCH_TEST_DATABASE_URL; a skipped database test is not a semantic refusal")
	}
	db := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			t.Logf("PostgreSQL notice: %s", notice.Message)
		}
	})
	// Both hooks see the real applying backend inside the runner's transaction. The
	// queries are printed with their answers; no PostgreSQL output fixture is invented.
	db.beforeMigrationStatement = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
		if m.Name == accountingFixture {
			return accountingEvidence(t, ctx, conn, "runner before SQL")
		}
		return nil
	}
	db.afterMigrationStatement = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
		if m.Name == accountingFixture {
			return accountingEvidence(t, ctx, conn, "runner after SQL, before version record")
		}
		return nil
	}
	return db
}

const accountingEvidenceQuery = `select jsonb_build_object(
	'server_version_num', current_setting('server_version_num'),
	'track_counts', current_setting('track_counts'), 'pid', pg_backend_pid(),
	't', pg_stat_get_xact_tuples_inserted('public.graph_tuples'::regclass),
	'h', pg_stat_get_xact_tuples_updated('public.graph_node_heads'::regclass),
	'head_inserts', pg_stat_get_xact_tuples_inserted('public.graph_node_heads'::regclass),
	'head_deletes', pg_stat_get_xact_tuples_deleted('public.graph_node_heads'::regclass),
	'tuple_deletes', pg_stat_get_xact_tuples_deleted('public.graph_tuples'::regclass),
	'tuple_pk_fetches', pg_stat_get_xact_tuples_fetched('public.graph_tuples'::regclass),
	'tuple_seq_scans', pg_stat_get_xact_numscans('public.graph_tuples'::regclass),
	'identity', (select to_jsonb(t) from graph_transactions t where xid = pg_current_xact_id()),
	'noted', current_setting('dispatch.graph_noted_seqs', true),
	'held', current_setting('dispatch.graph_held_nodes', true),
	'floor_columns', (select jsonb_agg(jsonb_build_array(attname, atttypid::regtype::text, attnotnull) order by attnum)
		from pg_attribute where attrelid = 'public.graph_transactions'::regclass
		and attname in ('tuples_inserted_floor', 'heads_updated_floor') and not attisdropped),
	'checks', (select jsonb_agg(pg_get_constraintdef(oid) order by conname) from pg_constraint
		where conrelid = 'public.graph_transactions'::regclass and contype = 'c'),
	'locks', (select jsonb_agg(jsonb_build_array(c.relname, l.mode, l.granted) order by c.relname, l.mode, l.granted)
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.locktype = 'relation'
		and l.database = (select oid from pg_database where datname = current_database())
		and c.relnamespace = 'public'::regnamespace))::text`

func accountingEvidence(t *testing.T, ctx context.Context, q Queryer, label string) error {
	t.Helper()
	var answer string
	if err := q.QueryRow(ctx, accountingEvidenceQuery).Scan(&answer); err != nil {
		return err
	}
	t.Logf("%s\nSQL: %s\nPostgreSQL: %s", label, accountingEvidenceQuery, answer)
	return nil
}

func accountingRun(t *testing.T, db *Store, body, code, function string) {
	t.Helper()
	err := db.MigrateSet(context.Background(), accountingSet(t, body))
	if code == "" {
		if err != nil {
			t.Fatalf("Store.MigrateSet refused the accounting positive control: %v", err)
		}
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != code || (function != "" && !strings.Contains(pgErr.Where, function)) {
			t.Fatalf("Store.MigrateSet accounting refusal = %v; want %s in %s", err, code, function)
		}
		t.Logf("Store.MigrateSet semantic refusal: code=%s message=%s where=%s", pgErr.Code, pgErr.Message, pgErr.Where)
	}
	var recorded bool
	if err := db.Pool.QueryRow(context.Background(), `select exists (select from schema_migrations where name = $1)`, accountingFixture).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != (code == "") {
		t.Fatalf("accounting fixture version recorded=%v, want %v", recorded, code == "")
	}
	if code != "" {
		var identities, heads, tuples int
		if err := db.Pool.QueryRow(context.Background(), `select
			(select count(*) from graph_transactions where service = 'migration:' || $1),
			(select count(*) from graph_node_heads where id like 'accounting%'),
			(select count(*) from graph_tuples where from_id like 'accounting%')`, accountingFixture).Scan(&identities, &heads, &tuples); err != nil {
			t.Fatal(err)
		}
		if identities != 0 || heads != 0 || tuples != 0 {
			t.Fatalf("refused migration left identities=%d heads=%d tuples=%d", identities, heads, tuples)
		}
	}
}

func accountingLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func accountingArray(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = accountingLiteral(value)
	}
	return "array[" + strings.Join(quoted, ",") + "]::text[]"
}

func accountingRepeat(value string, count int) []string {
	values := make([]string, count)
	for i := range values {
		values[i] = value
	}
	return values
}

func accountingKeys(start, count int) []string {
	keys := make([]string, count)
	for i := range keys {
		keys[i] = fmt.Sprintf("accounting#%04d", start+i)
	}
	return keys
}

func accountingOpen(documents, kinds, ids []string) string {
	return fmt.Sprintf(`select graph_tx_open('{"kind":"migration","service":"migration:%s"}', %s, %s, %s, %s);`,
		accountingFixture, accountingArray(documents), accountingArray(accountingRepeat("exclusive", len(documents))), accountingArray(kinds), accountingArray(ids))
}

func accountingOpenHeads(ids ...string) string {
	return accountingOpen([]string{"accounting"}, accountingRepeat("block", len(ids)), ids)
}

func accountingLock(ids []string) string {
	return fmt.Sprintf("select graph_tx_lock_nodes(%s, %s);", accountingArray(accountingRepeat("block", len(ids))), accountingArray(ids))
}

func accountingAppend(from string, count int) string {
	return fmt.Sprintf("select graph_tx_append_tuples(%s, %s, %s, %s, %s, array[%s]::boolean[]);",
		accountingArray(accountingRepeat("block", count)), accountingArray(accountingRepeat(from, count)),
		accountingArray(accountingRepeat("title", count)), accountingArray(accountingRepeat("value", count)),
		accountingArray(accountingKeys(0, count)), strings.TrimSuffix(strings.Repeat("true,", count), ","))
}

// No EXCEPTION clause: an admitted operation must remain a top-level write, not a
// savepoint write introduced by a test's assertion machinery.
func accountingAssert(condition, diagnostic string) string {
	return fmt.Sprintf("do $assert$ begin if not coalesce((%s), false) then raise exception '%%', %s; end if; end $assert$;\n", condition, accountingLiteral(diagnostic))
}

func accountingSaveCounters(label string) string {
	return fmt.Sprintf("select set_config('accounting.%s', jsonb_build_array(%s, %s)::text, true);", label, accountingTupleCounter, accountingHeadCounter)
}

func accountingCountersEqual(label string) string {
	return fmt.Sprintf("jsonb_build_array(%s, %s) = current_setting('accounting.%s')::jsonb", accountingTupleCounter, accountingHeadCounter, label)
}

// This supplemental arm measures a refusal's effects. The independent fault arm
// runs without a savepoint, so a GX004 check cannot mask a missing budget guard.
func accountingRefusalWithoutEffects(statement, code string) string {
	statement = strings.ReplaceAll(statement, "select graph_tx_", "perform graph_tx_")
	return accountingSaveCounters("before_refusal") + fmt.Sprintf(`do $refusal$
	declare refused boolean := false;
	begin
		begin
			%s
		exception when sqlstate '%s' then refused := true;
		end;
		if not refused then raise exception 'operation passed its pre-effect guard'; end if;
		if not (%s) then raise exception 'refused operation changed tuple/head counters'; end if;
	end $refusal$;`, statement, code, accountingCountersEqual("before_refusal"))
}

func accountingNoteAllOwnTuples() string {
	return `select set_config('dispatch.graph_noted_seqs', (select coalesce(jsonb_agg(seq order by seq), '[]')::text
		from graph_tuples where xmin::text::bigint = pg_current_xact_id()::text::bigint % 4294967296), true);`
}

func accountingRawTuple(who, source, from string) string {
	return fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('block', %s, 'title', 'value', 'raw', now(), %s::jsonb, %s);`, accountingLiteral(from), who, source)
}

func accountingOwnWho() string {
	return accountingLiteral(`{"kind":"migration","id":"migration:` + accountingFixture + `"}`)
}

// Check the catalog before a test names a new SQL field. A baseline failure is a
// named schema assertion, never an undefined-column/setup error or a skipped row.
func accountingRequireFloors(t *testing.T, db *Store) {
	t.Helper()
	const query = `select count(*) from pg_attribute where attrelid = 'graph_transactions'::regclass
		and attname in ('tuples_inserted_floor', 'heads_updated_floor')
		and atttypid = 'bigint'::regtype and not attnotnull and not attisdropped`
	var count int
	if err := db.Pool.QueryRow(context.Background(), query).Scan(&count); err != nil {
		t.Fatal(err)
	}
	t.Logf("SQL: %s\nPostgreSQL nullable bigint floor columns: %d", query, count)
	if count != 2 {
		t.Fatalf("migration accounting catalog: found %d of the two nullable bigint INSERT-event floors", count)
	}
}
