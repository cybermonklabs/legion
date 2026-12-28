package projectowners

// Scratch only (INFRA-9347 measurement, never merged): shows that a clone of ownerlessAtHead
// holds the state each setting of TestTheBootNamesEveryProjectItCannotGiveAnOwner built itself
// before the cut, and that the compare sees a one-cell change.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const scratchCatalog = `
select coalesce(string_agg(line, E'\n' order by line), '') from (
	select format('column %s.%s %s %s %s %s', c.table_schema, c.table_name, c.column_name, c.data_type, c.is_nullable, coalesce(c.column_default, '')) as line
		from information_schema.columns c where c.table_schema not in ('pg_catalog', 'information_schema', 'pg_toast')
	union all select format('constraint %s %s %s', conrelid::regclass, conname, pg_get_constraintdef(oid))
		from pg_constraint where connamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace)
	union all select format('index %s %s', schemaname, indexdef)
		from pg_indexes where schemaname not in ('pg_catalog', 'information_schema')
	union all select format('trigger %s %s', tgrelid::regclass, pg_get_triggerdef(oid))
		from pg_trigger where not tgisinternal
	union all select format('function %s %s', p.oid::regprocedure, md5(p.prosrc))
		from pg_proc p where pronamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace)
	union all select format('view %s.%s %s', schemaname, viewname, md5(definition))
		from pg_views where schemaname not in ('pg_catalog', 'information_schema')
	union all select format('sequence %s.%s %s', schemaname, sequencename, coalesce(last_value, -1))
		from pg_sequences where schemaname not in ('pg_catalog', 'information_schema')
	union all select format('database setting %s', array_to_string(setconfig, ','))
		from pg_db_role_setting where setdatabase = (select oid from pg_database where datname = current_database())
	union all select format('extension %s %s', extname, extversion) from pg_extension
) s`

type scratchState struct {
	catalog string
	tables  map[string]string
	// stable is each table's digest with every timestamp, date, xid and xid8 column read as
	// whether it is null: the values two builds of one state draw from the clock or the
	// transaction counter.
	stable map[string]string
}

func scratchStateOf(t *testing.T, database *store.Store) scratchState {
	t.Helper()
	ctx := context.Background()
	state := scratchState{tables: map[string]string{}, stable: map[string]string{}}
	if err := database.Pool.QueryRow(ctx, scratchCatalog).Scan(&state.catalog); err != nil {
		t.Fatalf("read the catalog: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `select format('%I.%I', schemaname, tablename) from pg_tables
		where schemaname not in ('pg_catalog', 'information_schema') order by 1`)
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		var count int64
		var sum string
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf(`select count(*), coalesce(md5(string_agg(t::text, E'\n' order by t::text)), '') from %s t`, table)).Scan(&count, &sum); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		state.tables[table] = fmt.Sprintf("%d rows %s", count, sum)
		var stable string
		if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(case when data_type in ('timestamp with time zone', 'timestamp without time zone', 'date', 'xid', 'xid8') then format('(%I is null)', column_name) else format('%I::text', column_name) end, ', ' order by ordinal_position), 'null') from information_schema.columns where format('%I.%I', table_schema, table_name) = $1`, table).Scan(&stable); err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf(`select count(*), coalesce(md5(string_agg(r::text, E'\n' order by r::text)), '') from (select row(%s) as r from %s) s`, stable, table)).Scan(&count, &sum); err != nil {
			t.Fatalf("read %s without its clock and transaction-id columns: %v", table, err)
		}
		state.stable[table] = fmt.Sprintf("%d rows %s", count, sum)
	}
	return state
}

func scratchRows(t *testing.T, database *store.Store, table string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), fmt.Sprintf(`select t::text from %s t order by 1 limit 20`, table))
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	return out
}

func scratchDiffer(t *testing.T, label string, a, b scratchState, da, db *store.Store) int {
	t.Helper()
	differences := 0
	if a.catalog != b.catalog {
		differences++
		onlyA, onlyB := scratchLineDiff(a.catalog, b.catalog)
		t.Logf("%s: the catalogs differ:\n only built: %q\n only clone: %q", label, onlyA, onlyB)
	}
	names := make([]string, 0, len(a.tables))
	for name := range a.tables {
		names = append(names, name)
	}
	for name := range b.tables {
		if _, ok := a.tables[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if a.tables[name] != b.tables[name] && a.stable[name] == b.stable[name] {
			t.Logf("%s: table %s differs only in clock or transaction-id values", label, name)
		}
		if a.stable[name] != b.stable[name] {
			differences++
			t.Logf("%s: table %s: built %q, clone %q\n built rows: %q\n clone rows: %q", label, name, a.tables[name], b.tables[name], scratchRows(t, da, name), scratchRows(t, db, name))
		}
	}
	t.Logf("%s: %d tables compared, catalog of %d bytes, %d differences", label, len(names), len(a.catalog), differences)
	return differences
}

func TestScratchTheCloneHoldsTheStateEachSettingBuilt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// What each setting did before the cut, verbatim.
	built := openBeforeProjectAccess(t)
	if _, err := built.Pool.Exec(ctx, `
				insert into projects (key, name, default_assignee) values
					('STRAY', 'Stray', 'gone@example.com'),
					('LOST', 'Lost', 'left@example.com');
			`); err != nil {
		t.Fatalf("seed projects: %v", err)
	}
	if err := built.Migrate(ctx); err != nil {
		t.Fatalf("migrate to head: %v", err)
	}
	if _, err := built.Pool.Exec(ctx, `
				insert into people (email, member_kind) values ('outsider@other.example', 'restricted')
			`); err != nil {
		t.Fatalf("seed a restricted member: %v", err)
	}
	clone := storetest.OpenBuilt(t, ownerlessAtHead)
	builtState, cloneState := scratchStateOf(t, built), scratchStateOf(t, clone)
	if n := scratchDiffer(t, "built against clone", builtState, cloneState, built, clone); n != 0 {
		t.Errorf("the clone differs from the state a setting built in %d places (logged above)", n)
	}
	// Control: one cell changed in a second clone must show.
	changed := storetest.OpenBuilt(t, ownerlessAtHead)
	if _, err := changed.Pool.Exec(ctx, `update projects set name = 'Lost too' where key = 'LOST'`); err != nil {
		t.Fatal(err)
	}
	if n := scratchDiffer(t, "control: clone against a clone with one name changed", cloneState, scratchStateOf(t, changed), clone, changed); n != 1 {
		t.Errorf("the control found %d differences, want 1: the compare cannot see a changed cell", n)
	}
}

func scratchLineDiff(a, b string) (onlyA, onlyB []string) {
	inA, inB := map[string]bool{}, map[string]bool{}
	for _, line := range strings.Split(a, "\n") {
		inA[line] = true
	}
	for _, line := range strings.Split(b, "\n") {
		inB[line] = true
	}
	for line := range inA {
		if !inB[line] && len(onlyA) < 30 {
			onlyA = append(onlyA, line)
		}
	}
	for line := range inB {
		if !inA[line] && len(onlyB) < 30 {
			onlyB = append(onlyB, line)
		}
	}
	sort.Strings(onlyA)
	sort.Strings(onlyB)
	return onlyA, onlyB
}
