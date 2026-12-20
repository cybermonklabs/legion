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

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// copyEventIDFloor is where the event-id census moves the events id sequence before the server
// writes its fixture: every id an event takes is above it, and no count, number or per-owner
// sequence of so small a fixture reaches it, so a column whose values all stand above it, each
// the id of an event, holds event ids.
const copyEventIDFloor = 1_000_000_000_000

// writeEventIDFixture writes, through the server, issues of two projects whose specs, comments,
// asks, messages and a project document each mention an issue, then runs the server's own
// reference rebuild (refs.RebuildAll) and graph backfill (graphcensus.Backfill), so each writer
// that stores an event's id beside a row has stored one.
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

// eventIDColumns are the int8 columns of public's base tables that hold event ids: each a foreign
// key names to events(id), and each whose values, on database, all stand above copyEventIDFloor,
// each the id of an event. Each is "table.column".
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
// schema's foreign keys to events and from what the server stores (eventIDColumns). A replica
// of a row the copy multiplies names the replica of its event, so each such column of a replicate
// table is among its rule's EventIDCols, which the copy maps through its event map; a table kept
// once, or emptied, keeps the clone's ids beside the clone's events. It fails naming each column
// that holds event ids and that no rule maps.
func TestEveryEventIDColumnIsKeyedAgainByTheCopy(t *testing.T) {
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
		if rule.Table == copyRuleReplicate && rule.KeptBy == "" && !slices.Contains(rule.EventIDCols, col) {
			t.Errorf("%s holds event ids, and its copy rule does not name it among EventIDCols: each replica would keep its source's event", name)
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
		if rule := copyRules[table]; rule.Table != copyRuleReplicate || rule.KeptBy != "" {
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
