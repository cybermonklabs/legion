package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// rowsBeforeStart is each table's rows without the values that differ between any two copies: the ids
// of transactions, the order numbers that the parallel writes of graph_tuples drew, the random client
// and block ids inside a rewritten document's updates, and each time from start on, which a copy wrote
// by its own clock. The text of those documents stands in artifact_versions, which is compared.
func rowsBeforeStart(t *testing.T, database *store.Store, start time.Time) map[string]string {
	t.Helper()
	ctx := t.Context()
	byChance := map[string][]string{
		"graph_tuples": {"seq"}, "search_coverage_issues": {"inputs"}, "search_term_totals": {"snapshot"}, "doc_updates": {"update"},
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{}
	for _, table := range slices.Sorted(maps.Keys(meta)) {
		if slices.Contains(copyOwnTables, table) {
			continue
		}
		left, times := []string{}, []string{"'{}'::jsonb"}
		for _, column := range meta[table].Columns {
			name := column.Name
			switch {
			case column.TimeTZ:
				times = append(times, fmt.Sprintf("case when t.%s < $2 then jsonb_build_object(%s, t.%s) else '{}' end", quoteIdent(name), store.QuoteLiteral(name), quoteIdent(name)))
				left = append(left, name)
			case column.UDT == "xid8", slices.Contains(byChance[table], name):
				left = append(left, name)
			}
		}
		var held string
		if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(row, e'\n' order by row), '') from (
			select ((to_jsonb(t) - $1::text[]) || `+strings.Join(times, " || ")+`)::text as row from public.`+quoteIdent(table)+` t where $2::timestamptz is not null) rows`,
			left, start).Scan(&held); err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		rows[table] = held
	}
	return rows
}

// columnsHolding names each column of every schema, as schema.table.column, in which a row holds marker,
// in any case, as text or as bytes.
func columnsHolding(t *testing.T, ctx context.Context, pool *store.Pool, marker string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select format('select %L || c from (select unnest(array[%s]) as c from %s t) held where c is not null group by c',
			n.nspname || '.' || c.relname || '.',
			string_agg(format('case when strpos(lower(%s), lower($1)) > 0 then %L end',
				case when a.atttypid = 'bytea'::regtype then format('encode(t.%I, ''escape'')', a.attname) else format('t.%I::text', a.attname) end, a.attname), ', '),
			c.oid::regclass)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relkind = 'r' and n.nspname <> 'information_schema' and n.nspname not like 'pg\_%'
		group by n.nspname, c.relname, c.oid`)
	if err != nil {
		t.Fatalf("list the columns: %v", err)
	}
	searches, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the columns: %v", err)
	}
	var held []string
	for _, search := range searches {
		rows, err := pool.Query(ctx, search, marker)
		if err != nil {
			t.Fatalf("%s: %v", search, err)
		}
		columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", search, err)
		}
		held = append(held, columns...)
	}
	slices.Sort(held)
	return held
}

// copyCase is a database that a test takes through the runs of one copy.
type copyCase struct {
	*testing.T
	database *store.Store
	opts     copyOptions
}

func (c copyCase) exec(sql string, args ...any) {
	c.Helper()
	if _, err := c.database.Pool.Exec(c.Context(), sql, args...); err != nil {
		c.Fatalf("%s: %v", sql, err)
	}
}

// run goes on with the copy up to a multiple, or ends it after its scrub where the multiple is 0.
func (c copyCase) run(multiple int) (*copyRecord, error) {
	c.Helper()
	opts := c.opts
	opts.ScrubOnly, opts.Multiple = multiple == 0, multiple
	opts.Probe = ownServerProbe{pgCopyProbe{pool: c.database.Pool}, nil}
	return copyDatabase(c.Context(), newStoreTestCopyTarget(c.T, c.database), opts)
}

func (c copyCase) mustRun(multiple int) *copyRecord {
	c.Helper()
	rec, err := c.run(multiple)
	if err != nil {
		c.Fatalf("the copy with the multiple %d: %v", multiple, err)
	}
	return rec
}

func (c copyCase) read(sql string) string {
	c.Helper()
	var text string
	if err := c.database.Pool.QueryRow(c.Context(), sql).Scan(&text); err != nil {
		c.Fatalf("%s: %v", sql, err)
	}
	return text
}

// chooseMultiple gives a copy that ended after its scrub its multiple and the start of its multiply, as
// the run that multiplies it does.
func (c copyCase) chooseMultiple(rec *copyRecord, multiple int) {
	c.Helper()
	if err := rec.multiplyScrubbed(copyOptions{Multiple: multiple}, copyTargetInfo{Instance: rec.Clone.Instance, Tier: rec.Clone.Tier, PostgresVersion: rec.Clone.PostgresVersion}); err != nil {
		c.Fatal(err)
	}
	c.mark(rec)
}

func (c copyCase) mark(rec *copyRecord) {
	c.Helper()
	if err := (copyProgress{pool: c.database.Pool, copyID: c.opts.CopyID}).mark(c.Context(), c.database.Pool, copyStepCensus, "", 0, rec); err != nil {
		c.Fatal(err)
	}
}
