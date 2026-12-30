package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const copyEventIDFloor = 1_000_000_000_000

func writeEventIDFixture(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `select setval('events_id_seq', $1)`, copyEventIDFloor); err != nil {
		t.Fatalf("move the events id sequence: %v", err)
	}
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"EVA","name":"Event ids A"}`)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"EVB","name":"Event ids B"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"EVB","title":"Harbour crane calibration","spec":"# Spec\n\nThe target.\n"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"EVA","title":"Glacier survey logistics","spec":"# Spec\n\nBuilds on EVB-1 and dispatch://EVB-1.\n"}`)
		copyTestPost(t, handler, "/api/v1/issues/EVA-1/comments", `{"body":"This comment names EVB-1."}`)
		copyTestPost(t, handler, "/api/v1/issues/EVA-1/messages", `{"body":"This message names EVB-1."}`)
		copyTestPost(t, handler, "/api/v1/issues/EVA-1/asks", `{"question":"Does EVB-1 ship first?","urgency":"low","options":[{"label":"Yes","description":"After EVB-1"}]}`)
		copyTestPost(t, handler, "/api/v1/projects/EVA/artifacts", `{"name":"charter.md","content":"# Charter\n\nThe charter names EVB-1.\n"}`)
	})
	if _, err := refs.RebuildAll(ctx, database.Pool, text.Origins{}); err != nil {
		t.Fatalf("the server's reference rebuild: %v", err)
	}
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("the server's graph backfill: %v", err)
	}
}

func eventIDColumns(t *testing.T, ctx context.Context, database *store.Store) []string {
	t.Helper()
	found := map[string]bool{}
	rows, err := database.Pool.Query(ctx, `
		select c.conrelid::regclass::text || '.' || a.attname
		from pg_constraint c
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = any(c.conkey)
		where c.contype = 'f' and c.confrelid = 'public.events'::regclass`)
	if err != nil {
		t.Fatalf("read the foreign keys to events: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		found[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err = database.Pool.Query(ctx, `
		select c.table_name, c.column_name
		from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE' and c.udt_name = 'int8'
		order by 1, 2`)
	if err != nil {
		t.Fatalf("list the int8 columns: %v", err)
	}
	var cols [][2]string
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, [2]string{table, col})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, c := range cols {
		if c[0] == "events" {
			continue
		}
		var held, events int64
		var low *int64
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf(`
			select count(v), count(e.id), min(v)
			from (select %[1]s as v from %[2]s where %[1]s is not null and %[1]s <> 0) x
			left join events e on e.id = x.v`, quoteIdent(c[1]), quoteIdent(c[0]))).Scan(&held, &events, &low); err != nil {
			t.Fatalf("read %s.%s: %v", c[0], c[1], err)
		}
		if held > 0 && events == held && *low > copyEventIDFloor {
			found[c[0]+"."+c[1]] = true
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// TestEveryEventIDColumnIsKeyedAgainByTheCopy reads the columns that hold an event's id from the
// schema's foreign keys to events and from what the server stores (eventIDColumns), which is the
// cross-check of TestEveryInt8ColumnOfAReplicateTableIsAnEventIDOrNot's classes. A replica of a
// row the copy multiplies names the replica of its event, so each such column of a replicate
// table is among its rule's EventIDCols, which the copy maps through its event map, or, where it is
// an order boundary rather than a name, among its EventBoundaryCols, and none of its NoEventIDCols;
// a table kept once, or emptied, keeps the clone's ids beside the clone's events. It fails naming
// each column that holds event ids and that no rule maps.
func TestEveryEventIDColumnIsKeyedAgainByTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeEventIDFixture(t, ctx, database)
	found := eventIDColumns(t, ctx, database)
	t.Logf("columns holding event ids: %s", strings.Join(found, ", "))
	for _, name := range found {
		table, col, _ := strings.Cut(name, ".")
		rule, ok := copyRules[table]
		if !ok {
			t.Errorf("%s holds event ids, and %s has no copy rule", name, table)
			continue
		}
		if why, ok := rule.NoEventIDCols[col]; ok {
			t.Errorf("%s holds event ids, and its copy rule says it holds none (NoEventIDCols: %q)", name, why)
		}
		if rule.replicated() && !slices.Contains(rule.EventIDCols, col) && !slices.Contains(rule.EventBoundaryCols, col) {
			t.Errorf("%s holds event ids, and its copy rule names it neither among EventIDCols nor among EventBoundaryCols: each replica would keep its source's event", name)
		}
	}
}

func int8ColumnFailure(table, col, serial, refs string, rule copyTableRule) string {
	event, bound := slices.Contains(rule.EventIDCols, col), slices.Contains(rule.EventBoundaryCols, col)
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
		return fmt.Sprintf("%s.%s names events by a foreign key, and its copy rule does not name it among EventIDCols", table, col)
	case bound && (event || stated || len(derived) > 0):
		return fmt.Sprintf("%s.%s is in EventBoundaryCols, and EventIDCols, NoEventIDCols or %v classifies it too", table, col, derived)
	case event && (stated || len(derived) > 0):
		return fmt.Sprintf("%s.%s is in EventIDCols, and holds no event's id by NoEventIDCols or %v", table, col, derived)
	case stated && len(derived) > 0:
		return fmt.Sprintf("%s.%s is in NoEventIDCols, and %s already says it holds no event's id: drop the entry", table, col, strings.Join(derived, " and "))
	case !event && !bound && !stated && len(derived) == 0:
		return fmt.Sprintf("%s.%s is an int8 column of a replicate table that nothing classifies: name it in its copy rule's EventIDCols, which the copy maps through its event map, in EventBoundaryCols where it only bounds an order of events, or in NoEventIDCols with what it holds", table, col)
	}
	return ""
}

// TestAnOrderBoundaryIsAClassOfItsOwn holds int8ColumnFailure to one class for each column: an order
// boundary (EventBoundaryCols) is classified, and one that a rule or the schema also calls an
// event's id, or a number that is none, is named. It then holds to that each boundary of copyRules,
// whether or not this branch's schema has its column.
func TestAnOrderBoundaryIsAClassOfItsOwn(t *testing.T) {
	t.Parallel()
	bound := []string{"bound"}
	for _, c := range []struct {
		name, serial, refs string
		rule               copyTableRule
		want               string
	}{
		{"a boundary alone", "", "", copyTableRule{EventBoundaryCols: bound}, ""},
		{"no class", "", "", copyTableRule{}, "nothing classifies"},
		{"an event id too", "", "", copyTableRule{EventBoundaryCols: bound, EventIDCols: bound}, "is in EventBoundaryCols"},
		{"a number that is no event id too", "", "", copyTableRule{EventBoundaryCols: bound, NoEventIDCols: map[string]string{"bound": "a count"}}, "is in EventBoundaryCols"},
		{"its table's serial too", "public.t_bound_seq", "", copyTableRule{EventBoundaryCols: bound}, "is in EventBoundaryCols"},
		{"a foreign key to another table", "", "issues", copyTableRule{EventBoundaryCols: bound}, "is in EventBoundaryCols"},
		{"a foreign key to events", "", "events", copyTableRule{EventBoundaryCols: bound}, "names events by a foreign key"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := int8ColumnFailure("t", "bound", c.serial, c.refs, c.rule)
			if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
				t.Errorf("the column's failure is %q, want one that says %q", got, c.want)
			}
		})
	}
	for table, rule := range copyRules {
		for _, col := range rule.EventBoundaryCols {
			if failure := int8ColumnFailure(table, col, "", "", rule); failure != "" {
				t.Error(failure)
			}
		}
	}
}

// TestEveryInt8ColumnOfAReplicateTableIsAnEventIDOrNot classifies each int8 column of each
// replicate table, read from the schema, as an event's id or not: an event id is in its rule's
// EventIDCols, which the copy maps through its event map; a bound on the order of events, which may
// be no event's id, is in its EventBoundaryCols; a column holds none where it is its table's own
// serial (pg_get_serial_sequence names a sequence it owns, not events'), where a foreign key names
// another table's column with it, or where its rule's NoEventIDCols says what it holds instead. A
// foreign key to events makes a column an event id. It fails naming each int8 column none of these
// classify, each column two of them classify, each NoEventIDCols entry that names no int8 column of
// a table this schema holds, and each EventBoundaryCols entry that names a column of another type. A
// column that holds event ids and that a rule calls something else is caught by what the server
// stores (TestEveryEventIDColumnIsKeyedAgainByTheCopy).
func TestEveryInt8ColumnOfAReplicateTableIsAnEventIDOrNot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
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
	int8Cols := map[string]map[string]bool{}
	var table, col, serial, refs string
	var classified int
	if _, err := pgx.ForEachRow(rows, []any{&table, &col, &serial, &refs}, func() error {
		if int8Cols[table] == nil {
			int8Cols[table] = map[string]bool{}
		}
		int8Cols[table][col] = true
		rule, ok := copyRules[table]
		if !ok || rule.Table != copyRuleReplicate {
			return nil
		}
		if failure := int8ColumnFailure(table, col, serial, refs, rule); failure != "" {
			t.Error(failure)
		} else {
			classified++
		}
		return nil
	}); err != nil {
		t.Fatalf("list the int8 columns: %v", err)
	}
	if classified == 0 {
		t.Fatal("no int8 column of a replicate table was classified, so the test reads nothing")
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(copyRules)) {
		if meta[name] == nil {
			continue
		}
		for _, c := range slices.Sorted(maps.Keys(copyRules[name].NoEventIDCols)) {
			if !int8Cols[name][c] {
				t.Errorf("the copy rule of %s names %s in NoEventIDCols, which is no int8 column of it", name, c)
			}
		}
		for _, c := range copyRules[name].EventBoundaryCols {
			if column := meta[name].column(c); column.Name != "" && column.UDT != "int8" {
				t.Errorf("the copy rule of %s names %s in EventBoundaryCols, and it is %s, not int8", name, c, column.UDT)
			}
		}
	}
}

// TestEachReplicaNamesItsOwnEvents copies the event-id fixture at multiple 3 and reads, in each
// column that holds event ids on a table the copy multiplies, the rows that name an event: no
// more rows name a clone event than the clone held, and the replicas add at least twice as many
// naming events the copy wrote, so a replica's mention stands at its own event for since, after
// and before rather than at its source's. A row whose key the copy does not map (a graph node of
// no issue or document) is kept once, its event the last replica's.
func TestEachReplicaNamesItsOwnEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeEventIDFixture(t, ctx, database)
	var cloneEvents int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&cloneEvents); err != nil {
		t.Fatal(err)
	}
	type column struct {
		name, table, col string
		named            int64
	}
	var cols []column
	for _, name := range eventIDColumns(t, ctx, database) {
		table, col, _ := strings.Cut(name, ".")
		if rule := copyRules[table]; !rule.replicated() {
			continue
		}
		c := column{name: name, table: table, col: col}
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf(`select count(*) from %s where %s is not null and %s <> 0`, quoteIdent(table), quoteIdent(col), quoteIdent(col))).Scan(&c.named); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	if len(cols) == 0 {
		t.Fatal("no column of a multiplied table holds an event id, so the test reads nothing")
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	for _, c := range cols {
		var clone, replica, unknown int64
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf(`
			select count(*) filter (where x.v <= $1), count(*) filter (where x.v > $1), count(*) filter (where e.id is null)
			from (select %[1]s as v from %[2]s where %[1]s is not null and %[1]s <> 0) x
			left join events e on e.id = x.v`, quoteIdent(c.col), quoteIdent(c.table)), cloneEvents).Scan(&clone, &replica, &unknown); err != nil {
			t.Fatalf("read %s: %v", c.name, err)
		}
		if clone > c.named || replica < 2*clone || unknown != 0 {
			t.Errorf("%s: %d rows name a clone event and %d a replica's, %d no event; want at most the clone's %d naming a clone event, at least twice as many naming the replicas' events, none naming no event", c.name, clone, replica, unknown, c.named)
		}
	}
}
