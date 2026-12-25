package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestEachBlocksFastPassAgreesWithItsFullRead compares each guard shortcut with the full catalog
// verdict in production and diagnostic modes at size boundaries and under changes to relation
// kind, inheritance, schema identity and session settings.
func TestEachBlocksFastPassAgreesWithItsFullRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	sizeOf := func(t *testing.T, tx pgx.Tx, relation string) int64 {
		t.Helper()
		var size int64
		if err := tx.QueryRow(ctx, "select pg_total_relation_size($1::regclass)", relation).Scan(&size); err != nil {
			t.Fatal(err)
		}
		return size
	}
	verdict := func(t *testing.T, tx pgx.Tx, block string) string {
		t.Helper()
		if _, err := tx.Exec(ctx, "savepoint dispatch_block"); err != nil {
			t.Fatal(err)
		}
		_, err := tx.Exec(ctx, block, pgx.QueryExecModeSimpleProtocol)
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			if _, err := tx.Exec(ctx, "release savepoint dispatch_block"); err != nil {
				t.Fatal(err)
			}
			return "passed"
		case errors.As(err, &pgErr) && pgErr.Code == measureSQLState:
			if _, err := tx.Exec(ctx, "rollback to savepoint dispatch_block"); err != nil {
				t.Fatal(err)
			}
			return "refused: " + pgErr.Message
		default:
			t.Fatalf("the block failed: %v", err)
			return ""
		}
	}
	for _, row := range []struct {
		name                 string
		setup                string
		measure              measure
		bound                func(t *testing.T, tx pgx.Tx) int64
		refused              bool
		preflight, unplanned bool
	}{
		{name: "no relation", measure: measure{relation: "ib_none"}},
		{name: "a small table", setup: "create table ib_t (c integer); insert into ib_t select generate_series(1, 10)", measure: measure{relation: "ib_t"}, preflight: true},
		{name: "the index of a small table", setup: "create table ib_t (c integer); insert into ib_t select generate_series(1, 10); create index ib_t_c on ib_t (c)", measure: measure{relation: "ib_t_c", byIndex: true}, preflight: true},
		{name: "a table at the bound", setup: "create table ib_t (c integer); insert into ib_t select generate_series(1, 20000)", measure: measure{relation: "ib_t"}, preflight: true,
			bound: func(t *testing.T, tx pgx.Tx) int64 { return sizeOf(t, tx, "ib_t") }},
		{name: "a table one byte over the bound, filled with no ANALYZE", setup: "create table ib_t (c integer); insert into ib_t select generate_series(1, 20000)", measure: measure{relation: "ib_t"},
			bound: func(t *testing.T, tx pgx.Tx) int64 {
				var pages int
				if err := tx.QueryRow(ctx, "select relpages from pg_class where oid = 'ib_t'::regclass").Scan(&pages); err != nil || pages != 0 {
					t.Fatalf("pg_class holds %d pages of ib_t (%v), want none before an ANALYZE", pages, err)
				}
				return sizeOf(t, tx, "ib_t") - 1
			}, refused: true},
		{name: "the index of a table one byte over the bound", setup: "create table ib_t (c integer); insert into ib_t select generate_series(1, 20000); create index ib_t_c on ib_t (c)", measure: measure{relation: "ib_t_c", byIndex: true},
			bound: func(t *testing.T, tx pgx.Tx) int64 { return sizeOf(t, tx, "ib_t") - 1 }, refused: true},
		{name: "a large table judged with a condition", setup: "create table ib_t (c integer); insert into ib_t select generate_series(1, 20000)", measure: measure{relation: "ib_t", condition: "'the entry''s condition holds'"},
			bound: func(t *testing.T, tx pgx.Tx) int64 { return sizeOf(t, tx, "ib_t") - 1 }, refused: true},
		{name: "a large table admitted by its condition", setup: "create table ib_t (c integer); insert into ib_t select generate_series(1, 20000)", measure: measure{relation: "ib_t", condition: "null::pg_catalog.text"},
			bound: func(t *testing.T, tx pgx.Tx) int64 { return sizeOf(t, tx, "ib_t") - 1 }, unplanned: true},
		{name: "a small table at any size", setup: "create table ib_t (c integer)", measure: measure{relation: "ib_t", anySize: true}, refused: true},
		{name: "a small partitioned table", setup: "create table ib_p (c integer) partition by range (c); create table ib_p1 partition of ib_p for values from (0) to (100); insert into ib_p select generate_series(0, 99)", measure: measure{relation: "ib_p"}},
		{name: "a partitioned table whose partition holds rows above the bound", setup: "create table ib_p (c integer) partition by range (c); create table ib_p1 partition of ib_p for values from (0) to (100000); insert into ib_p select generate_series(0, 19999)", measure: measure{relation: "ib_p"},
			bound: func(t *testing.T, tx pgx.Tx) int64 { return sizeOf(t, tx, "ib_p1") - 1 }, refused: true},
		{name: "an inheritance parent whose child holds rows above the bound, measured as its tree", setup: "create table ib_parent (c integer); create table ib_child () inherits (ib_parent); insert into ib_child select generate_series(1, 20000)", measure: measure{relation: "ib_parent", tree: true},
			bound: func(t *testing.T, tx pgx.Tx) int64 { return sizeOf(t, tx, "ib_child") - 1 }, refused: true},
		{name: "an inheritance parent whose child holds rows above the bound, measured alone", setup: "create table ib_parent (c integer); create table ib_child () inherits (ib_parent); insert into ib_child select generate_series(1, 20000)", measure: measure{relation: "ib_parent"},
			bound: func(t *testing.T, tx pgx.Tx) int64 { return sizeOf(t, tx, "ib_child") - 1 }},
		{name: "a view", setup: "create view ib_v as select 1 as c", measure: measure{relation: "ib_v"}},
		{name: "a small materialized view", setup: "create materialized view ib_m as select generate_series(1, 10) as c", measure: measure{relation: "ib_m"}, preflight: true},
		{name: "a materialized view over the bound", setup: "create materialized view ib_m as select generate_series(1, 20000) as c", measure: measure{relation: "ib_m"},
			bound: func(t *testing.T, tx pgx.Tx) int64 { return sizeOf(t, tx, "ib_m") - 1 }, refused: true},
		{name: "a quoted table", setup: `create table "Ib.\$""Table" (c integer); insert into "Ib.\$""Table" select generate_series(1, 10)`, measure: measure{relation: `Ib.\$"Table`}, preflight: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if row.setup != "" {
				if _, err := tx.Exec(ctx, row.setup); err != nil {
					t.Fatal(err)
				}
			}
			bound := int64(LargeTableBytes)
			if row.bound != nil {
				bound = row.bound(t, tx)
			}
			guards := []struct {
				name  string
				guard *runGuard
				reads int
			}{
				{"cross-check", newRunGuard(bound, guardFacts{}), 2},
				{"production", newRunGuard(bound, guardFacts{}), 1},
			}
			guards[0].guard.plan.crossChecked = true
			for _, mode := range guards {
				t.Run(mode.name, func(t *testing.T) {
					g := mode.guard
					g.atStep = []stepMeasure{{measure: row.measure}, {measure: row.measure}}
					small, err := g.smallStepRelations(ctx, tx, pgmigrate.Locking{}, "0001_block.up.sql")
					if err != nil {
						t.Fatal(err)
					}
					if got := small[row.measure.relation]; got != row.preflight {
						t.Errorf("preflight reads small=%v, want %v", got, row.preflight)
					}
					if row.preflight {
						g.plan.migrations[1] = measuredMigration{measures: []measure{row.measure}}
						g.atStep = []stepMeasure{{measure: row.measure, version: 1}}
						reads := &countingGuardReads{Querier: tx}
						refusals, err := g.stepRefusals(ctx, reads, pgmigrate.Locking{}, "0001_block.up.sql")
						if err != nil || len(refusals) != 0 {
							t.Fatalf("preflight of the small relation refused %v (%v)", refusals, err)
						}
						if reads.reads != mode.reads {
							t.Errorf("preflight of the small relation read %d queries, want %d", reads.reads, mode.reads)
						}
					}
					plain := row.measure
					plain.relation, plain.anySize, plain.condition = "ib_none", false, ""
					g.plan.migrations[1] = measuredMigration{measures: []measure{plain, row.measure}}
					g.atStep = []stepMeasure{{measure: plain, version: 1, number: 0}, {measure: row.measure, version: 1, number: 1}}
					refusals, err := g.stepRefusals(ctx, tx, pgmigrate.Locking{}, "0001_block.up.sql")
					if err != nil {
						t.Fatal(err)
					}
					if got := len(refusals) > 0; got != row.refused {
						t.Errorf("preflight refuses=%v, want %v", got, row.refused)
					}
					wantMeasures := 2
					if row.unplanned {
						wantMeasures--
					}
					if got := len(g.plan.migrations[1].measures); got != wantMeasures {
						t.Errorf("preflight retained %d measures, want %d", got, wantMeasures)
					}
					fast := verdict(t, tx, g.plan.measureBlock(7, row.measure))
					full := verdict(t, tx, measureBlockReading(7, row.measure, bound, false, false))
					if fast != full {
						t.Errorf("the block with its fast pass %s, and with its full read alone %s", fast, full)
					}
					if refused := full != "passed"; refused != row.refused {
						t.Errorf("the block's full read %s, want refused %v", full, row.refused)
					}
				})
			}
		})
	}
	for _, row := range []struct {
		name, before, after string
		refused             bool
	}{
		{name: "the settings as pinned"},
		{name: "a moved search_path", after: "select set_config('search_path', 'pg_temp, public', true)", refused: true},
		{name: "a moved strings setting", after: "select set_config('standard_conforming_strings', 'off', true)", refused: true},
		{name: "a temporary schema with a table of its own", after: "create temporary table ib_own (c integer) on commit drop"},
		{name: "a temporary table that shadows one of public", before: "create table public.ib_shadowed (c integer)",
			after: "create temporary table ib_shadowed (c integer) on commit drop", refused: true},
		{name: "a schema of the path dropped and made again", before: `create schema "IbAgain"; select set_config('search_path', '"$user", public, "IbAgain"', true)`,
			after: `drop schema "IbAgain"; create schema "IbAgain"`, refused: true},
		{name: "quoted schemas as pinned", before: `create schema "IbCase"; create schema "a\b"; create schema "a""b"; create schema "$x"; select set_config('search_path', '"$user", public, "IbCase", "a\b", "a""b", "$x"', true)`},
		{name: `a schema made for "$user"`, before: `select set_config('search_path', '"$user", public', true)`,
			after: "do $$ begin execute format('create schema %I', current_user); end $$", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if row.before != "" {
				if _, err := tx.Exec(ctx, row.before); err != nil {
					t.Fatal(err)
				}
			}
			var pinned guardSettings
			if err := tx.QueryRow(ctx, "select pg_catalog.current_setting('search_path'), "+resolvedGuardSchemas+", "+resolvedSchemaNames).Scan(&pinned.path, &pinned.schemas, &pinned.names); err != nil {
				t.Fatal(err)
			}
			if row.after != "" {
				if _, err := tx.Exec(ctx, row.after); err != nil {
					t.Fatal(err)
				}
			}
			for _, mode := range []struct {
				name string
				plan guardPlan
			}{
				{"cross-check", guardPlan{crossChecked: true}},
				{"production", guardPlan{}},
			} {
				t.Run(mode.name, func(t *testing.T) {
					fast := verdict(t, tx, mode.plan.settingsBlock(3, pinned))
					full := verdict(t, tx, settingsBlockReading(3, pinned, false, false))
					if fast != full {
						t.Errorf("the settings block with its fast pass %s, and with its full read alone %s", fast, full)
					}
					if refused := full != "passed"; refused != row.refused {
						t.Errorf("the settings block's full read %s, want refused %v", full, row.refused)
					}
				})
			}
		})
	}
}

type countingGuardReads struct {
	pgmigrate.Querier
	reads int
}

func (q *countingGuardReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.reads++
	return q.Querier.Query(ctx, sql, args...)
}
