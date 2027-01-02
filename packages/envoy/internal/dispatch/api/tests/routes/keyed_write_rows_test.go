//go:build testhooks

package routes_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	keyedSlots    = "search_upkeep_window_slots"
	keyedSlotRows = `(select to_jsonb(s) as written from search_upkeep_window_slots s where s.touched <> 0
		union all select jsonb_build_object('slots', count(*)) from search_upkeep_window_slots) t`
)

type keyedReads struct {
	database *store.Store
	tables   []string
	marks    map[string]string
	rows     map[string][]string
	digests  map[string]string
	parsed   map[string]map[string]json.RawMessage
	serials  map[keyedColumn]keyedColumn
	xids     map[keyedColumn]bool
}

func (reads *keyedReads) refresh(t *testing.T) {
	t.Helper()
	if reads.tables == nil {
		reads.open(t)
	}
	marks := reads.mark(t)
	var parts []string
	for _, table := range reads.tables {
		if reads.marks[table] == marks[table] {
			continue
		}
		from, value := apitest.DatabaseFingerprintRows(table)
		if table == keyedSlots {
			from, value = keyedSlotRows, "t.written"
		}
		parts = append(parts, "select '"+table+"'::text, coalesce(array_agg(("+value+")::text order by ("+value+")::text), '{}'::text[]) from "+from)
	}
	if len(parts) == 0 {
		return
	}
	rows, err := reads.database.Pool.Query(t.Context(), strings.Join(parts, " union all "))
	if err != nil {
		t.Fatalf("snapshot rows for the keyed comparison: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var table string
		var values []string
		if err := rows.Scan(&table, &values); err != nil {
			t.Fatalf("read rows for the keyed comparison: %v", err)
		}
		reads.rows[table] = values
		reads.digests[table] = fmt.Sprintf("%d:%x", len(values), sha256.Sum256([]byte(strings.Join(values, "\n"))))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read rows for the keyed comparison: %v", err)
	}
	reads.marks = marks
}

func (reads *keyedReads) mark(t *testing.T) map[string]string {
	t.Helper()
	rows, err := reads.database.Pool.Query(t.Context(), `
		select relname::text from pg_class where relnamespace = 'public'::regnamespace and relname::text = any($1)
		and (relkind = 'p' or pg_relation_size(oid) > 0) order by 1`, reads.tables)
	if err != nil {
		t.Fatalf("list the tables with pages for the keyed comparison: %v", err)
	}
	paged, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(paged) == 0 {
		t.Fatalf("read the tables with pages for the keyed comparison: %v", err)
	}
	marks := map[string]string{}
	for _, table := range reads.tables {
		marks[table] = "0 0"
	}
	parts := make([]string, len(paged))
	for index, table := range paged {
		read := ""
		if table == keyedSlots {
			read = " filter (where t.touched <> 0)"
		}
		parts[index] = "select '" + table + "'::text, count(*) || ' ' || coalesce(sum(hashtextextended(concat_ws(' ', t.tableoid, t.ctid, t.xmin), 0))" + read + ", 0) from " +
			pgx.Identifier{table}.Sanitize() + " t"
	}
	rows, err = reads.database.Pool.Query(t.Context(), strings.Join(parts, " union all "))
	if err != nil {
		t.Fatalf("mark the tables for the keyed comparison: %v", err)
	}
	var table, mark string
	if _, err := pgx.ForEachRow(rows, []any{&table, &mark}, func() error {
		marks[table] = mark
		return nil
	}); err != nil {
		t.Fatalf("mark the tables for the keyed comparison: %v", err)
	}
	return marks
}

func (reads *keyedReads) open(t *testing.T) {
	t.Helper()
	rows, err := reads.database.Pool.Query(t.Context(), `
		select tablename from pg_tables where schemaname = 'public'
		and tablename not in ('duty_holds', 'duty_lease_generations', 'event_delivery_rollout',
			'event_delivery_queue', 'event_delivery_publications') order by tablename`)
	if err != nil {
		t.Fatalf("list tables for the keyed comparison: %v", err)
	}
	reads.tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(reads.tables) == 0 {
		t.Fatalf("read table names for the keyed comparison: %v", err)
	}
	reads.rows, reads.digests, reads.parsed = map[string][]string{}, map[string]string{}, map[string]map[string]json.RawMessage{}
	reads.serials, reads.xids = keyedColumns(t, reads.database)
}

func (reads *keyedReads) members(row string) map[string]json.RawMessage {
	members, read := reads.parsed[row]
	if !read {
		if json.Unmarshal([]byte(row), &members) != nil {
			members = nil
		}
		reads.parsed[row] = members
	}
	return members
}

func keyedRowDifference(before, after []string) (removed, added []string) {
	counts := map[string]int{}
	for _, row := range before {
		counts[row]--
	}
	for _, row := range after {
		counts[row]++
	}
	for _, row := range slices.Sorted(maps.Keys(counts)) {
		for count := counts[row]; count < 0; count++ {
			removed = append(removed, row)
		}
		for count := counts[row]; count > 0; count-- {
			added = append(added, row)
		}
	}
	return removed, added
}
