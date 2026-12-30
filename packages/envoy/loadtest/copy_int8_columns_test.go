package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryInt8ColumnOfAReplicateTableIsAnEventIDOrNot classifies each int8 column of each
// replicate table, read from this branch's schema and from the target server's own, as an event's
// id or not: an event id is in its rule's EventIDCols, which the copy maps through its event map; a
// column holds none where it is its table's own serial (pg_get_serial_sequence names a sequence it
// owns, not events'), where a foreign key names another table's column with it, or where its rule's
// NoEventIDCols says what it holds instead. A foreign key to events makes a column an event id. It
// fails naming each int8 column none of these classify, a launch's team_lifecycle_event_id aside,
// which the server's own trigger writes at each insert, each column two of them classify, and each
// NoEventIDCols entry that names no int8 column of a table that either schema holds. A column that
// holds event ids and that a rule calls something else is caught by what the server stores
// (TestEveryEventIDColumnIsKeyedAgainByTheCopy).
func TestEveryInt8ColumnOfAReplicateTableIsAnEventIDOrNot(t *testing.T) {
	t.Parallel()
	int8Cols := map[string]map[string]bool{}
	for _, schema := range []struct {
		name     string
		database *store.Store
	}{{"this branch", storetest.Open(t)}, {"f860341", openFillCompatibilityDatabase(t, "f860341")}} {
		t.Run(schema.name, func(t *testing.T) { classifyInt8Columns(t, schema.database, int8Cols) })
	}
	for _, name := range slices.Sorted(maps.Keys(copyRules)) {
		if int8Cols[name] == nil {
			continue
		}
		for _, c := range slices.Sorted(maps.Keys(copyRules[name].NoEventIDCols)) {
			if !int8Cols[name][c] {
				t.Errorf("the copy rule of %s names %s in NoEventIDCols, which is no int8 column of it", name, c)
			}
		}
	}
}

func classifyInt8Columns(t *testing.T, database *store.Store, int8Cols map[string]map[string]bool) {
	t.Helper()
	meta, err := loadCopyTableMeta(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for table := range meta {
		if int8Cols[table] == nil {
			int8Cols[table] = map[string]bool{}
		}
	}
	rows, err := database.Pool.Query(t.Context(), `
		select c.table_name::text, c.column_name::text,
			coalesce(pg_get_serial_sequence(quote_ident(c.table_name), c.column_name), ''),
			coalesce((select string_agg(distinct f.confrelid::regclass::text, ',')
				from pg_constraint f
				join pg_attribute a on a.attrelid = f.conrelid and a.attnum = any(f.conkey)
				where f.contype = 'f' and f.conrelid = quote_ident(c.table_name)::regclass and a.attname = c.column_name), '')
		from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE' and c.udt_name = 'int8'
		order by 1, 2`)
	if err != nil {
		t.Fatalf("list the int8 columns: %v", err)
	}
	var table, col, serial, refs string
	var classified int
	if _, err := pgx.ForEachRow(rows, []any{&table, &col, &serial, &refs}, func() error {
		int8Cols[table][col] = true
		rule, ok := copyRules[table]
		if !ok || rule.Table != copyRuleReplicate {
			return nil
		}
		event := slices.Contains(rule.EventIDCols, col)
		_, stated := rule.NoEventIDCols[col]
		var derived []string
		if serial != "" && serial != "public.events_id_seq" {
			derived = append(derived, "its own serial "+serial)
		}
		refsEvents := false
		for _, ref := range strings.Split(refs, ",") {
			switch ref {
			case "":
			case "events":
				refsEvents = true
			default:
				derived = append(derived, "a foreign key to "+ref)
			}
		}
		switch {
		case refsEvents && !event:
			t.Errorf("%s.%s names events by a foreign key, and its copy rule does not name it among EventIDCols", table, col)
		case event && (stated || len(derived) > 0):
			t.Errorf("%s.%s is in EventIDCols, and holds no event's id by NoEventIDCols or %v", table, col, derived)
		case stated && len(derived) > 0:
			t.Errorf("%s.%s is in NoEventIDCols, and %s already says it holds no event's id: drop the entry", table, col, strings.Join(derived, " and "))
		case table == "workflow_run_launches" && col == "team_lifecycle_event_id":
			classified++
		case !event && !stated && len(derived) == 0:
			t.Errorf("%s.%s is an int8 column of a replicate table that nothing classifies: name it in its copy rule's EventIDCols, which the copy maps through its event map, or in NoEventIDCols with what it holds", table, col)
		default:
			classified++
		}
		return nil
	}); err != nil {
		t.Fatalf("list the int8 columns: %v", err)
	}
	if classified == 0 {
		t.Fatal("no int8 column of a replicate table was classified, so the test reads nothing")
	}
}
