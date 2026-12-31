package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const textVersionsUnwrittenMainQuery = `
select n.near,
       case when n.near then (select min(e.created_at) from public.events e where e.id > $1 and e.id <= $1 + $2) end
  from (select coalesce(max(id), 0) between $1 and $1 + $2 as near from public.events) n`

type textVersionsUnwrittenRow struct {
	near   bool
	oldest *time.Time
}

func (r textVersionsUnwrittenRow) String() string {
	if r.oldest == nil {
		return fmt.Sprintf("(near %v, oldest null)", r.near)
	}
	return fmt.Sprintf("(near %v, oldest %s)", r.near, r.oldest.UTC().Format(textVersionsTestLayout))
}

func (r textVersionsUnwrittenRow) equal(other textVersionsUnwrittenRow) bool {
	if r.near != other.near || (r.oldest == nil) != (other.oldest == nil) {
		return false
	}
	return r.oldest == nil || r.oldest.Equal(*other.oldest)
}

func readTextVersionsUnwritten(t *testing.T, ctx context.Context, store *Store, query string, cursor int64) textVersionsUnwrittenRow {
	t.Helper()
	var row textVersionsUnwrittenRow
	if err := store.Pool.QueryRow(ctx, query, cursor, textVersionsFillWindow).Scan(&row.near, &row.oldest); err != nil {
		t.Fatalf("read the events past the cursor %d: %v", cursor, err)
	}
	return row
}

func seedTextVersionsEvents(t *testing.T, ctx context.Context, store *Store, count int, createdAt string) {
	t.Helper()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write of %d events: %v", count, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatalf("turn the triggers off: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into events (project_key, seq, type, actor, payload, notify, created_at, published_at)
		select 'CORE', n, 'project.created', '{"kind":"user","id":"alice"}', '{}', false, a.at, a.at
		  from generate_series(1, $1::int) as n,
		       lateral (select `+createdAt+` as at) a
		 order by n`, count); err != nil {
		t.Fatalf("write %d events: %v", count, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %d events: %v", count, err)
	}
}

func TestTextVersionsUnwrittenQueryMatchesMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)

	type unwrittenCase struct {
		name   string
		cursor int64
		near   bool
	}
	compare := func(cases []unwrittenCase) []textVersionsUnwrittenRow {
		t.Helper()
		answers := make([]textVersionsUnwrittenRow, 0, len(cases))
		for _, c := range cases {
			want := readTextVersionsUnwritten(t, ctx, store, textVersionsUnwrittenMainQuery, c.cursor)
			got := readTextVersionsUnwritten(t, ctx, store, textVersionsUnwrittenQuery, c.cursor)
			if want.near != c.near {
				t.Errorf("%s (cursor %d): main's statement answers %s, want near %v", c.name, c.cursor, want, c.near)
			}
			if !got.equal(want) {
				t.Errorf("%s (cursor %d): textVersionsUnwrittenQuery answers %s, and main's statement %s", c.name, c.cursor, got, want)
			}
			answers = append(answers, got)
		}
		return answers
	}

	var events int
	if err := store.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&events); err != nil {
		t.Fatalf("count the events of a migrated database: %v", err)
	}
	if events != 0 {
		t.Fatalf("a migrated database holds %d events, want none for the empty table's cases", events)
	}
	compare([]unwrittenCase{
		{"an empty table at cursor 0", 0, true},
		{"an empty table at cursor 5", 5, false},
	})

	seedCoreWithADefaultAssignee(t, store)
	seedTextVersionsEvents(t, ctx, store, 25000,
		`timestamptz '2026-11-01 00:00:00+00' + case when n % 997 = 0 then -n else n end * interval '1 second'`)
	var newest int64
	if err := store.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	cases := []unwrittenCase{
		{"inside the window, one id behind", newest - 1, true},
		{"inside the window, 2,500 ids behind", newest - 2500, true},
		{"at the newest event", newest, true},
		{"at the window's far edge", newest - textVersionsFillWindow, true},
		{"one id past the window's far edge", newest - textVersionsFillWindow - 1, false},
		{"past the newest event", newest + 1, false},
		{"far behind", newest - 20000, false},
	}
	answers := compare(cases)

	differs := 0
	for i, c := range cases {
		var first *time.Time
		if err := store.Pool.QueryRow(ctx,
			`select (select created_at from events where id > $1 order by id limit 1)`, c.cursor).Scan(&first); err != nil {
			t.Fatalf("read the created_at of the first event above %d: %v", c.cursor, err)
		}
		if oldest := answers[i].oldest; oldest != nil && first != nil && !oldest.Equal(*first) {
			differs++
		}
	}
	if differs == 0 {
		t.Errorf("no case answers an oldest created_at other than that of the first id above its cursor, so the comparison cannot tell min(created_at) from the first id's: %v", answers)
	}
}

const textVersionsUnwrittenPlanEvents = 25000

func TestTextVersionsUnwrittenQueryReadsEventsThroughItsPrimaryKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	seedTextVersionsEvents(t, ctx, store, textVersionsUnwrittenPlanEvents,
		`timestamptz '2026-11-01 00:00:00+00' + n * interval '1 second'`)
	if err := testdb.ExecSetupMaintenance(ctx, store.Pool, `vacuum analyze public.events`); err != nil {
		t.Fatalf("vacuum the events: %v", err)
	}
	var newest int64
	if err := store.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	connection, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	parameters := []string{"bigint", "bigint"}
	keys := explaintest.NewIndexKeys(store.Pool)

	for _, query := range []struct {
		name, sql string
	}{
		{"textVersionsUnwrittenQuery", textVersionsUnwrittenQuery},
		{"textVersionsStartQuery", textVersionsStartQuery},
	} {
		for _, pos := range []struct {
			label  string
			cursor int64
		}{
			{"near", newest - 10},
			{"far behind", newest - textVersionsUnwrittenPlanEvents/2},
		} {
			literals := []string{strconv.FormatInt(pos.cursor, 10), strconv.Itoa(textVersionsFillWindow)}
			valued := explaintest.AnalyzedPlanUnder(t, ctx, store.Pool, query.sql, nil, pos.cursor, textVersionsFillWindow)
			prepared := strings.ReplaceAll(strings.ToLower(query.name+"_"+pos.label), " ", "_")
			generic := explaintest.AnalyzedGenericPlan(t, ctx, connection, prepared, query.sql, parameters, literals)
			explaintest.LogPlan(t, query.name+" ("+pos.label+") with its values", valued)
			explaintest.LogPlan(t, query.name+" ("+pos.label+") under the generic plan", generic)
			requireTextVersionsUnwrittenBounded(t, keys, valued, query.name+" ("+pos.label+") with its values")
			requireTextVersionsUnwrittenBounded(t, keys, generic, query.name+" ("+pos.label+") under the generic plan")
		}
	}

	cursor := newest - 10
	literals := []string{strconv.FormatInt(cursor, 10), strconv.Itoa(textVersionsFillWindow)}
	mainValued := explaintest.AnalyzedPlanUnder(t, ctx, store.Pool, textVersionsUnwrittenMainQuery, nil, cursor, textVersionsFillWindow)
	mainGeneric := explaintest.AnalyzedGenericPlan(t, ctx, connection, "text_versions_unwritten_main", textVersionsUnwrittenMainQuery, parameters, literals)
	explaintest.LogPlan(t, "main's statement at 6fe28d84be with its values", mainValued)
	explaintest.LogPlan(t, "main's statement at 6fe28d84be under the generic plan", mainGeneric)
	explaintest.RequireControlFails(t, "main's statement at 6fe28d84be under the generic plan", "the control",
		"a read of events_created_at from its start from a bounded read of events_pkey", mainGeneric,
		func(tb testing.TB) {
			requireTextVersionsUnwrittenBounded(tb, keys, mainGeneric, "main's statement at 6fe28d84be under the generic plan")
		})

	unbounded := strings.Replace(textVersionsUnwrittenQuery, " order by e.id limit $2 + 1", "", 1)
	unboundedPlan := explaintest.AnalyzedPlanUnder(t, ctx, store.Pool, unbounded, nil, newest-textVersionsUnwrittenPlanEvents/2, textVersionsFillWindow)
	explaintest.RequireControlFails(t, "textVersionsUnwrittenQuery without its ordered limit", "the control",
		"a full backlog read from a window-bounded primary-key read", unboundedPlan,
		func(tb testing.TB) {
			requireTextVersionsUnwrittenBounded(tb, keys, unboundedPlan, "textVersionsUnwrittenQuery without its ordered limit")
		})
}

func requireTextVersionsUnwrittenBounded(t testing.TB, keys *explaintest.IndexKeys, plan json.RawMessage, subject string) {
	t.Helper()
	outline := explaintest.Outline(t, plan)
	nodes := explaintest.Nodes(t, plan)
	newest := map[string]int{}
	for _, node := range nodes {
		if node.Index == "events_created_at" {
			t.Errorf("%s reads events_created_at (%s under %q):\n%s", subject, node, node.IndexCond, outline)
		}
		if readsTheNewestID(nodes, node) {
			newest[node.String()]++
		}
	}
	for _, scan := range explaintest.ScansWithoutIndexCond(t, plan) {
		if newest[scan] > 0 {
			newest[scan]--
			continue
		}
		t.Errorf("%s reads %s with no index condition:\n%s", subject, scan, outline)
	}

	firstKey := keys.FirstKey(t, "events_pkey")
	heaps := explaintest.BitmapHeapScans(t, plan, "events")
	ranged := false
	for _, node := range nodes {
		if node.Relation != "events" || readsTheNewestID(nodes, node) {
			continue
		}
		reads := []explaintest.Node{node}
		if node.Type == "Bitmap Heap Scan" {
			reads, heaps = heaps[0].BitmapIndexScans, heaps[1:]
		}
		for _, read := range reads {
			if read.Index != "events_pkey" || !explaintest.CondNamesFirstKey(read.IndexCond, firstKey) {
				t.Errorf("%s reads events by %s under %q, not by events_pkey under a condition on %s:\n%s",
					subject, read, read.IndexCond, firstKey, outline)
			}
			if strings.Contains(read.IndexCond, "id > ") {
				ranged = true
				if node.Loops == 0 {
					t.Errorf("%s never ran %s, its read of the ids above the cursor, so its rows say nothing:\n%s",
						subject, node, outline)
				}
			}
		}
		if rows := node.Loops * node.Rows; rows > textVersionsFillWindow+1 {
			t.Errorf("%s reads %.0f rows of events by %s, more than the window plus one (%d):\n%s",
				subject, rows, node, textVersionsFillWindow+1, outline)
		}
	}
	if !ranged {
		t.Errorf("%s reads the ids above the cursor under no primary-key range condition:\n%s", subject, outline)
	}
}

func readsTheNewestID(nodes []explaintest.Node, node explaintest.Node) bool {
	return node.Relation == "events" && node.Index == "events_pkey" && node.IndexCond == "" && node.Filter == "" &&
		node.Parent >= 0 && nodes[node.Parent].Type == "Limit" && node.Rows <= 1
}

func TestTheReadOfOpenWritersReadsTheLockListOnceForAllConnections(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, latestVersion)
	const idle = 8
	for range idle {
		connectForTest(t, ctx, store)
	}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, store.Pool, textVersionsOpenWritersQuery, nil, "INSERT")
	var reads float64
	for _, node := range explaintest.Nodes(t, plan) {
		if node.FunctionName == "pg_lock_status" {
			reads += node.Loops
		}
	}
	if reads != 1 {
		t.Errorf("beside %d idle connections the read of the open writers reads the lock list %.0f times, want once:\n%s", idle, reads, explaintest.Outline(t, plan))
	}
}
