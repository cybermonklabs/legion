package graphstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lastWithOldTables is the newest migration under which the four old names are tables.
const lastWithOldTables = 20270102110100

const copyMaker = `'{"kind":"session","id":"maker"}'::jsonb`

var oldRecords = []string{
	`insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
	select 'priority', id, 'priority', 'project', state, attributes::jsonb, '2026-12-01Z', ` + copyMaker + `, 0 from (values
		('p1', 'live', '{"title": "One", "rank": "a"}'), ('p2', 'gone', '{"title": "Two", "rank": "b"}')) as held(id, state, attributes)`,
	`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
	select from_kind, from_id, kind, to_kind, to_id, '2026-12-02Z', ` + copyMaker + `, 0, asserted from (values
		('priority', 'p1', 'title', 'value', 'One', true), ('issue', 'CORE-1', 'advances', 'priority', 'p1', true),
		('priority', 'p1', 'rank', 'value', 'a', true), ('priority', 'p2', 'title', 'value', 'Two', true),
		('issue', 'CORE-1', 'advances', 'priority', 'p1', false), ('issue', 'CORE-2', 'advances', 'priority', 'p2', true),
		('priority', 'p1', 'title', 'value', 'Uno', true)) as held(from_kind, from_id, kind, to_kind, to_id, asserted)`,
	`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
	select kind, id, kind, 'project', 'live', attributes::jsonb, '2026-12-03Z', ` + copyMaker + `, 0 from (values
		('step', 's1', '{"issue": "CORE-1", "generation": 1}'), ('step', 's2', '{"issue": "CORE-1", "generation": 2}'),
		('step', 's3', '{"issue": "CORE-1"}'), ('plan', 'plan1', '{"issue": "CORE-1", "tasks": [{"id": "one"}]}'),
		('attestation', 'a1', '{"issue": "CORE-2"}'), ('attestation_run', 'r1', '{"issue": "CORE-2"}'),
		('pull_request_attestation', 'w1', '{"issue": "CORE-2"}'), ('step', 'without-an-issue', '{}'),
		('milestone', 'CORE-1/m1', '{"issue": "CORE-1", "name": "Again", "order": 0, "tasks": ["one"], "done_at": null, "due_date": null, "removed": false}')) as held(kind, id, attributes)`,
	`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
	select n.kind, n.id, 'part_of', 'issue', n.attributes->>'issue', '2026-12-03Z', ` + copyMaker + `, 0, true
	from workflow_nodes n where n.attributes ? 'issue' order by n.kind, n.id`,
	`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
	select n.kind, n.id, fact.name, 'value', coalesce(fact.value, 'null'), '2026-12-04Z', ` + copyMaker + `, 0, true
	from workflow_nodes n, jsonb_each_text(n.attributes || '{"role": "tester"}') as fact(name, value) order by n.kind, n.id, fact.name`,
	`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
	select 'milestone', 'CORE-1/m1', name, 'value', value, '2026-12-05Z', ` + copyMaker + `, 0, true from (values
		('name', 'Changed'), ('removed', 'true'), ('due_date', 'null'), ('removed', 'false'), ('name', 'Again')) as later(name, value)`,
	`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
	values ('step', 'without-a-node', 'role', 'value', 'tester', '2026-12-04Z', ` + copyMaker + `, 0, true)`,
}

const (
	oldNodeCount = 11
	oldNodesSQL  = `select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event from priority_nodes
		union all select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event from workflow_nodes`
	movedNodesSQL = `select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event from graph_nodes
		where kind in ('priority', 'step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation')`
	oldTuplesSQL = `select seq + 1000000000000, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted from priority_tuples
		union all select seq + 1500000000000, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted from workflow_tuples`
	movedTuplesSQL = `select seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted from graph_tuples
		where seq > 1000000000000 and seq < 2000000000000`
)

var anotherValue = map[string]string{
	"supertag": `'another'`, "visibility": `'author'`, "state": `'gone'`, "attributes": `'{"title": "Another"}'::jsonb`,
	"made_at": `made_at + interval '1 hour'`, "made_by": `'{"kind":"session","id":"another"}'::jsonb`, "source_event": `source_event + 1`,
	"project_key": `'OTHER'`, "from_kind": `'another'`, "from_id": `'another'`, "kind": `'another'`, "to_kind": `'another'`, "to_id": `'another'`,
	"at": `at + interval '1 hour'`, "who": `'{"kind":"session","id":"another"}'::jsonb`, "asserted": `not asserted`,
}

func withAnother(columns []string, column string) string {
	values := slices.Clone(columns)
	values[slices.Index(columns, column)] = anotherValue[column]
	return strings.Join(values, ", ")
}

func copyRun(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
	}
}

func copyOne[T any](t *testing.T, database *store.Store, query string, args ...any) T {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
	one, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[T])
	if err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
	return one
}

func copyIssues(t *testing.T, database *store.Store) {
	t.Helper()
	copyRun(t, database,
		`insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || number, 'CORE', number, 'An issue', '{"kind":"user","id":"alice"}', 'n' || number from generate_series(1, 3) as number`)
}

func storeWithOldRecords(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.OpenThrough(t, lastWithOldTables)
	copyIssues(t, database)
	storetest.PastTheTriggers(t, database, "write the old records", oldRecords...)
	return database
}

func wantTheGraphEqual(t *testing.T, database *store.Store, when string) {
	t.Helper()
	for what, sides := range map[string][2]string{"nodes": {oldNodesSQL, movedNodesSQL}, "facts": {oldTuplesSQL, movedTuplesSQL}} {
		for side, query := range map[string]string{
			"only in the old stores": `(` + sides[0] + `) except all (` + sides[1] + `)`,
			"only in the graph":      `(` + sides[1] + `) except all (` + sides[0] + `)`,
		} {
			if differ := copyOne[[]string](t, database, `select coalesce(array_agg(d::text), '{}') from (`+query+`) d`); len(differ) > 0 {
				t.Errorf("%s: %s %s: %v", when, what, side, differ)
			}
		}
	}
}

func testCopy(database *store.Store, logger *slog.Logger) storeCopy {
	const short = 2 * time.Millisecond
	return storeCopy{
		pool: database.Pool, logger: logger, sizes: storeCopySizes{nodes: 2, tuples: 3, window: 4}, stepHold: storeCopyHold, lockWait: storeCopyLockWait,
		waits: StoreCopyWaits{First: short, Busy: short, Failed: short, Difference: short, Older: short},
	}
}

var noLog = slog.New(slog.DiscardHandler)

type copyLog struct {
	mu    sync.Mutex
	lines bytes.Buffer
}

func (l *copyLog) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.Write(line)
}

func (l *copyLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.String()
}

func copyProved(t *testing.T, database *store.Store) bool {
	t.Helper()
	return copyOne[bool](t, database, `select proved_at is not null from table_copies where copy = 'graph_stores'`)
}

func stepsUntil(t *testing.T, database *store.Store, ends func(copyPlace, error) bool) (copyPlace, error) {
	t.Helper()
	for range 1000 {
		place, err := testCopy(database, noLog).step(t.Context())
		if ends(place, err) {
			return place, err
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("the copy takes more than 1000 steps")
	return copyPlace{}, nil
}

func atTheWait(place copyPlace, _ error) bool { return place.Phase == awaitOlder }

func TestTheCopyBringsEachOldRowIntoTheGraphOnceWhoeverTakesItsNextStep(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	place, err := stepsUntil(t, database, atTheWait)
	if err != nil {
		t.Fatal(err)
	}
	if copyProved(t, database) {
		t.Error("the copy is proved before it waited for the older transactions")
	}
	if err := testCopy(database, noLog).prove(t.Context(), place); err != nil {
		t.Fatal(err)
	}
	wantTheGraphEqual(t, database, "after the copy")
	if nodes := copyOne[int](t, database, `select count(*)::int from (`+movedNodesSQL+`) n`); nodes != oldNodeCount {
		t.Errorf("the graph holds %d of the %d old nodes", nodes, oldNodeCount)
	}
	if projects := copyOne[string](t, database, `select string_agg(kind || '/' || id || '=' || coalesce(project_key, '-'), ' ' order by kind, id) from graph_nodes
		where id in ('p1', 's1', 'a1', 'CORE-1/m1', 'without-an-issue')`); projects != "attestation/a1=CORE milestone/CORE-1/m1=CORE priority/p1=- step/s1=CORE step/without-an-issue=-" {
		t.Errorf("the projects of the copied nodes are %s", projects)
	}
	const record = `select concat_ws(' ', counts->>'nodes', counts->>'facts', counts->>'differences',
		copy_started_at < copied_at and copied_at < compare_started_at and compare_started_at < compared_at and compared_at < proved_at)
		from table_copies where copy = 'graph_stores'`
	facts := copyOne[int](t, database, `select count(*)::int from (`+oldTuplesSQL+`) f`)
	if held, want := copyOne[string](t, database, record), fmt.Sprintf("%d %d 0 t", oldNodeCount, facts); held != want {
		t.Errorf("the record of the copy holds %q, want %q", held, want)
	}
	for table, rows := range map[string]int{"graph_nodes": 0, "graph_tuples": 0} {
		rows = copyOne[int](t, database, `select count(*)::int from `+table)
		if known := copyOne[int](t, database, `select reltuples::int from pg_class where oid = $1::regclass`, table); known != rows {
			t.Errorf("the planner knows of %d rows of %s, and it holds %d", known, table, rows)
		}
	}

	written := copyOne[string](t, database, `select string_agg(xmin::text, ' ' order by seq) from graph_tuples`)
	testCopy(database, noLog).run(t.Context())
	if again := copyOne[string](t, database, `select string_agg(xmin::text, ' ' order by seq) from graph_tuples`); again != written {
		t.Error("a second run of a proved copy writes facts again")
	}
}

func TestAStepOfTheCopyReadsTheRowsOfItsIssueAlone(t *testing.T) {
	t.Parallel()
	database := storetest.OpenThrough(t, lastWithOldTables)
	const issues, factsOfAnIssue = 500, 11
	copyRun(t, database,
		`insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || number, 'CORE', number, 'An issue', '{"kind":"user","id":"alice"}', 'n' || number from generate_series(1, `+strconv.Itoa(issues)+`) as number`)
	storetest.PastTheTriggers(t, database, "change rows past the copy's triggers",
		`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'step', 's' || number, 'step', 'project', 'live', jsonb_build_object('issue', 'CORE-' || number), '2026-12-03Z', `+copyMaker+`, 0
		from generate_series(1, `+strconv.Itoa(issues)+`) as number`,
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'step', 's' || number, case fact when 1 then 'part_of' else 'role' end, case fact when 1 then 'issue' else 'value' end,
			case fact when 1 then 'CORE-' || number else 'role ' || fact end, '2026-12-03Z', `+copyMaker+`, 0, true
		from generate_series(1, `+strconv.Itoa(factsOfAnIssue)+`) as fact, generate_series(1, `+strconv.Itoa(issues)+`) as number`)
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `analyze workflow_nodes, workflow_tuples`); err != nil {
		t.Fatal(err)
	}

	job := testCopy(database, noLog)
	job.sizes = defaultStoreCopySizes
	held, read := store.TableCopy{Counts: map[string]int64{}}, map[string]int64{}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := job.copyItem(t.Context(), tx, &held, copyPlace{Phase: copyWorkflows}, "CORE-250"); err != nil {
			return err
		}
		rows, err := tx.Query(t.Context(), `select relname, seq_tup_read + coalesce(idx_tup_fetch, 0) from pg_stat_xact_user_tables
			where relname in ('workflow_nodes', 'workflow_tuples')`)
		if err != nil {
			return err
		}
		var table string
		var count int64
		_, err = pgx.ForEachRow(rows, []any{&table, &count}, func() error {
			read[table] = count
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if held.Counts["nodes"] != 1 || held.Counts["facts"] != factsOfAnIssue {
		t.Fatalf("the step copied %v, want 1 node and %d facts", held.Counts, factsOfAnIssue)
	}
	for _, table := range []string{"workflow_nodes", "workflow_tuples"} {
		if read[table] == 0 || read[table] > 10*factsOfAnIssue {
			t.Errorf("the step read %d rows of %s for an issue with 1 node and %d facts, among %d issues", read[table], table, factsOfAnIssue, issues)
		}
	}
}

func TestACopyWithNothingToCopyIsProvedAndLeavesTheStatisticsAlone(t *testing.T) {
	t.Parallel()
	database := storetest.OpenThrough(t, lastWithOldTables)
	const known = `select string_agg(relname || ' ' || reltuples, ', ' order by relname) from pg_class where oid in ('graph_nodes'::regclass, 'graph_tuples'::regclass)`
	before := copyOne[string](t, database, known)
	testCopy(database, noLog).run(t.Context())
	if !copyProved(t, database) {
		t.Error("the copy of empty stores is not proved")
	}
	if after := copyOne[string](t, database, known); after != before {
		t.Errorf("the planner knew %s, and after a copy of nothing it knows %s", before, after)
	}
}

func TestEachWriteOfAnOldStoreReachesTheGraphInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	testCopy(database, noLog).run(t.Context())
	project := func(id string) string {
		return copyOne[string](t, database, `select coalesce(project_key, '-') from graph_nodes where kind = 'step' and id = $1`, id)
	}
	type write struct{ name, statement string }
	writes := []write{
		{"a new node", `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('step', 'new', 'step', 'project', 'live', '{}', now(), ` + copyMaker + `, 0)`},
		{"its fields", `update workflow_nodes set attributes = attributes || '{"issue": "CORE-3", "task": "one"}' where kind = 'step' and id = 'new'`},
		{"its facts", `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('step', 'new', 'task', 'value', 'one', now(), ` + copyMaker + `, 0), ('step', 'new', 'part_of', 'issue', 'CORE-3', now(), ` + copyMaker + `, 0)`},
		{"a link taken back", `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('step', 'new', 'part_of', 'issue', 'CORE-3', now(), ` + copyMaker + `, 0, false)`},
		{"a field of a node that the job copied", `update workflow_nodes set attributes = attributes || '{"result": "passed"}' where id = 's1'`},
		{"a node that goes away", `delete from workflow_nodes where kind = 'step' and id = 'new'`},
		{"a priority", `insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('priority', 'p3', 'priority', 'project', 'live', '{"title": "Three"}', now(), ` + copyMaker + `, 0)`},
		{"its facts", `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('priority', 'p3', 'title', 'value', 'Three', now(), ` + copyMaker + `, 0), ('issue', 'CORE-3', 'advances', 'priority', 'p1', now(), ` + copyMaker + `, 0)`},
	}
	writes = append(writes, write{"a new milestone", `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('milestone', 'CORE-3/m2', 'milestone', 'project', 'live', '{}', now(), ` + copyMaker + `, 0)`})
	for _, change := range []struct{ name, fields string }{
		{"a milestone that is made", `{"issue": "CORE-3", "name": "First", "done_at": null, "removed": false}`},
		{"a milestone that changes", `{"name": "Second"}`},
		{"a milestone that is removed", `{"removed": true}`},
		{"a milestone that is made again", `{"name": "First", "done_at": null, "removed": false}`},
	} {
		writes = append(writes, write{change.name, `with changed as (update workflow_nodes set attributes = attributes || '` + change.fields + `' where id = 'CORE-3/m2')
			insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'milestone', 'CORE-3/m2', key, 'value', coalesce(value, 'null'), now(), ` + copyMaker + `, 0 from jsonb_each_text('` + change.fields + `')`})
	}
	for table, id := range map[string]string{"priority_nodes": "p1", "workflow_nodes": "s1"} {
		for _, column := range copiedNodeColumns[2:] {
			writes = append(writes, write{column + " of " + table + " alone", `update ` + table + ` set ` + column + ` = ` + anotherValue[column] + ` where id = '` + id + `'`})
		}
		writes = append(writes, write{"a row of " + table + " that goes away", `delete from ` + table + ` where id = '` + id + `'`})
	}
	for _, write := range writes {
		copyRun(t, database, write.statement)
		wantTheGraphEqual(t, database, write.name)
		if write.name == "its fields" && project("new") != "CORE" {
			t.Errorf("the node got its issue, and its project is %s", project("new"))
		}
	}
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update workflow_nodes set state = 'gone' where id = 's2'`); err != nil {
			return err
		}
		return errors.New("taken back")
	})
	if err == nil || err.Error() != "taken back" {
		t.Fatal(err)
	}
	wantTheGraphEqual(t, database, "a write that was rolled back")
	if newest := copyOne[int64](t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('comment', 'c1', 'body', 'value', 'text', now(), `+copyMaker+`, 0) returning seq`); newest < 2_000_000_000_000 {
		t.Errorf("a new fact of the graph has the number %d, which the moved facts can need", newest)
	}
}

func TestACopyBesideWritersAndASecondJobLosesNoRow(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	ctx := testwait.Context(t)
	var jobs sync.WaitGroup
	for range 2 {
		jobs.Go(func() { testCopy(database, noLog).run(ctx) })
	}
	done := make(chan struct{})
	go func() { jobs.Wait(); close(done) }()
	writes, during := 0, 0
	for open := true; open; writes++ {
		select {
		case <-done:
			open = false
		default:
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := store.LockOwner(ctx, tx, store.IssueOwner("CORE-1")); err != nil {
				return err
			}
			for _, statement := range []string{
				`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('step', $1, 'step', 'project', 'live', '{}', now(), ` + copyMaker + `, 0)`,
				`update workflow_nodes set attributes = attributes || jsonb_build_object('issue', 'CORE-1', 'task', $1::text) where id in ($1, 's2', 'plan1')`,
				`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
				('step', $1, 'part_of', 'issue', 'CORE-1', now(), ` + copyMaker + `, 0), ('step', 's2', 'task', 'value', $1, now(), ` + copyMaker + `, 0)`,
				`insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('priority', $1, 'priority', 'project', 'live', '{}', now(), ` + copyMaker + `, 0)`,
				`update priority_nodes set attributes = attributes || jsonb_build_object('title', $1::text) where id in ($1, 'p1')`,
				`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
				('priority', $1, 'title', 'value', $1, now(), ` + copyMaker + `, 0), ('priority', 'p1', 'title', 'value', $1, now(), ` + copyMaker + `, 0)`,
			} {
				if _, err := tx.Exec(ctx, statement, fmt.Sprintf("beside-%d", writes)); err != nil {
					return err
				}
			}
			var copying bool
			if err := tx.QueryRow(ctx, `select copy_started_at is not null and proved_at is null from table_copies where copy = 'graph_stores'`).Scan(&copying); err != nil {
				return err
			}
			if copying {
				during++
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if ctx.Err() != nil || !copyProved(t, database) {
		t.Fatalf("the copy is not proved after %d writes beside it (%v)", writes, ctx.Err())
	}
	if during == 0 {
		t.Errorf("none of the %d writes ran between the first step of the copy and its proof", writes)
	}
	wantTheGraphEqual(t, database, fmt.Sprintf("after a copy beside %d writes", writes))
}

func TestADifferenceIsNamedAndGivesNoProof(t *testing.T) {
	t.Parallel()
	var spoiledNodes, spoiledFacts, openNodes, openFacts []string
	nodeColumns, oldColumns := append(slices.Clone(copiedNodeColumns), "project_key"), strings.Join(copiedNodeColumns, ", ")
	for _, column := range nodeColumns[2:] {
		spoiledNodes = append(spoiledNodes,
			`insert into workflow_nodes (`+oldColumns+`) select kind, '`+column+`', `+strings.Join(copiedNodeColumns[2:], ", ")+` from workflow_nodes where id = 's1'`,
			`insert into graph_nodes (`+oldColumns+`, project_key) select `+withAnother(nodeColumns, column)+`
			from (select `+oldColumns+`, 'CORE' as project_key from workflow_nodes where id = '`+column+`') held`)
		openNodes = append(openNodes, "step "+column+" "+column)
	}
	for index, column := range copiedTupleColumns {
		seq := strconv.Itoa(index + 1)
		spoiledFacts = append(spoiledFacts, `insert into graph_tuples (seq, `+strings.Join(copiedTupleColumns, ", ")+`)
			select seq + 1500000000000, `+withAnother(copiedTupleColumns, column)+` from workflow_tuples where seq = `+seq)
		openFacts = append(openFacts, "workflow_tuples "+seq+" "+column)
	}
	for _, differs := range []struct {
		name   string
		change []string
		back   string
		open   []string
	}{
		{"a node that no old store holds", []string{`insert into graph_nodes (` + oldColumns + `) values ('plan', 'made-up', 'plan', 'project', 'live', '{}', '2026-12-03Z', ` + copyMaker + `, 0)`},
			`delete from graph_nodes where id = 'made-up'`, []string{"plan made-up only in the graph"}},
		{"a priority", []string{`insert into graph_nodes (` + oldColumns + `) select ` + withAnother(copiedNodeColumns, "state") + ` from priority_nodes where id = 'p1'`},
			`delete from graph_nodes where kind = 'priority'`, []string{"priority p1 state"}},
		{"a fact of a priority", []string{`insert into graph_tuples (seq, ` + strings.Join(copiedTupleColumns, ", ") + `)
			select seq + 1000000000000, ` + withAnother(copiedTupleColumns, "to_id") + ` from priority_tuples where seq = 1`},
			`delete from graph_tuples where seq < 1500000000000`, []string{"priority_tuples 1 to_id"}},
		{"each column of a node", spoiledNodes, `delete from graph_nodes where kind = 'step'`, openNodes},
		{"each column of a fact", spoiledFacts, `delete from graph_tuples where seq > 1500000000000`, openFacts},
	} {
		t.Run(differs.name, func(t *testing.T) {
			t.Parallel()
			database := storeWithOldRecords(t)
			storetest.PastTheTriggers(t, database, "change rows past the copy's triggers", differs.change...)
			if _, err := stepsUntil(t, database, func(_ copyPlace, err error) bool { return err != nil }); !errors.Is(err, errStoreCopyDiffers) {
				t.Fatalf("the comparison answers %v", err)
			}
			const open = `select coalesce(array_agg(concat_ws(' ', kind, id, detail)), '{}') from table_copy_open where copy = 'graph_stores' and why = 'differs'`
			if held := slices.Sorted(slices.Values(copyOne[[]string](t, database, open))); !slices.Equal(held, slices.Sorted(slices.Values(differs.open))) {
				t.Errorf("the open rows are %q, want %q", held, differs.open)
			}
			if copyOne[bool](t, database, `select compared_at is not null or proved_at is not null from table_copies where copy = 'graph_stores'`) {
				t.Error("a comparison that found a difference counts as done")
			}

			var lines bytes.Buffer
			storetest.PastTheTriggers(t, database, "change rows past the copy's triggers", differs.back)
			testCopy(database, slog.New(slog.NewTextHandler(&lines, &slog.HandlerOptions{Level: slog.LevelError}))).run(t.Context())
			if held := copyOne[[]string](t, database, open); len(held) > 0 || !copyProved(t, database) || lines.Len() > 0 {
				t.Errorf("after the repair the open rows are %q, and the log says %s", held, lines.String())
			}
			wantTheGraphEqual(t, database, "after the repair")
		})
	}
}

func TestARowThatTheGraphLacksIsNamedAndGivesNoProof(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	if _, err := stepsUntil(t, database, func(place copyPlace, _ error) bool { return place.Phase == compareNodes }); err != nil {
		t.Fatal(err)
	}
	storetest.PastTheTriggers(t, database, "change rows past the copy's triggers",
		`delete from graph_tuples where seq in (1000000000001, 1500000000001)`,
		`delete from graph_nodes where (kind, id) in (('priority', 'p1'), ('step', 's2'))`,
		`update graph_nodes set project_key = null where kind = 'step' and id = 's1'`)
	if _, err := stepsUntil(t, database, func(_ copyPlace, err error) bool { return err != nil }); !errors.Is(err, errStoreCopyDiffers) {
		t.Fatalf("the comparison answers %v", err)
	}
	held := slices.Sorted(slices.Values(copyOne[[]string](t, database, `select array_agg(concat_ws(' ', kind, id, detail)) from table_copy_open`)))
	want := []string{"priority p1 not in the graph", "priority_tuples 1 not in the graph", "step s1 project_key", "step s2 not in the graph", "workflow_tuples 1 not in the graph"}
	if !slices.Equal(held, want) || copyProved(t, database) {
		t.Errorf("the open rows are %q, want %q", held, want)
	}
}

func TestARunThatMeetsADifferenceLogsItAndLooksAgain(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	storetest.PastTheTriggers(t, database, "change rows past the copy's triggers", `update workflow_nodes set kind = 'of-no-type' where id = 's3'`)
	ctx, cancel := context.WithCancel(t.Context())
	var lines bytes.Buffer
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		testCopy(database, slog.New(slog.NewTextHandler(&lines, &slog.HandlerOptions{Level: slog.LevelError}))).run(ctx)
	}()
	testwait.Until(t, "the copy to compare a third time", func() (int, bool) {
		round := copyOne[int](t, database, `select coalesce((place->>'round')::int, 0) from table_copies where copy = 'graph_stores'`)
		return round, round >= 3
	})
	cancel()
	testwait.Receive(t, "the end of the copy", ended)
	if copyProved(t, database) || !strings.Contains(lines.String(), "the graph differs from the old stores") {
		t.Errorf("the copy is proved, or its log does not name the difference: %s", lines.String())
	}
	if held := copyOne[string](t, database, `select string_agg(concat_ws(' ', kind, id, detail), ', ') from table_copy_open`); held != "of-no-type s3 kind" {
		t.Errorf("the open rows are %q", held)
	}
}

func TestACopyWhoseOldNameIsAViewWritesNothing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"priority_nodes", "workflow_tuples"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storeWithOldRecords(t)
			copyRun(t, database, `alter table `+name+` rename to `+name+`_old`, `create view `+name+` as select * from `+name+`_old`)
			testCopy(database, noLog).run(t.Context())
			if rows := copyOne[int](t, database, `select count(*)::int from (`+movedNodesSQL+`) n`); rows != 0 || copyProved(t, database) {
				t.Errorf("the copy wrote %d nodes, or is proved", rows)
			}
			copyRun(t, database, `delete from table_copies`)
			testCopy(database, noLog).run(t.Context())
		})
	}
}

func TestACopyThatWaitsWhileItsOldTableBecomesAViewStoresNoFactAgain(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	ctx := testwait.Context(t)
	if _, err := stepsUntil(t, database, func(place copyPlace, _ error) bool { return place.Phase == copyLeftNodes }); err != nil {
		t.Fatal(err)
	}
	const facts = `select count(*)::int from graph_tuples where from_kind in ('step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation')`
	before := copyOne[int](t, database, facts)
	migration, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = migration.Rollback(context.WithoutCancel(ctx)) }()
	for _, statement := range []string{
		`drop table workflow_tuples`,
		`create view workflow_tuples as select * from graph_tuples where from_kind in ('step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation')`,
	} {
		if _, err := migration.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	waiting := testCopy(database, noLog)
	waiting.stepHold, waiting.lockWait = testwait.PastTheRun, testwait.PastTheRun
	done := make(chan error, 1)
	go func() {
		_, err := waiting.step(ctx)
		done <- err
	}()
	testwait.Until(t, "the copy to wait for the table", func() (bool, bool) {
		waits := copyOne[bool](t, database, `select exists (select from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock')`)
		return waits, waits
	})
	if err := migration.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the step that waited", done); !errors.Is(err, errStoreCopyNoTable) {
		t.Errorf("the step that waited answers %v, want %v", err, errStoreCopyNoTable)
	}
	if after := copyOne[int](t, database, facts); after != before || before == 0 {
		t.Errorf("the graph holds %d facts of the work records, and %d before the view", after, before)
	}
}

func TestAStepThatEndsInADeadlockIsTakenAgain(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	copyRun(t, database, `create sequence tries`,
		`create function deadlock_twice() returns trigger language plpgsql as $$ begin
			if nextval('tries') <= 2 then raise exception using errcode = '40P01', message = 'made by the test'; end if;
			return new;
		end $$`,
		`create trigger deadlock_twice before insert on graph_tuples for each row execute function deadlock_twice()`)
	var lines bytes.Buffer
	testCopy(database, slog.New(slog.NewTextHandler(&lines, &slog.HandlerOptions{Level: slog.LevelError}))).run(t.Context())
	if !copyProved(t, database) || lines.Len() > 0 {
		t.Fatalf("the copy is not proved, or its log holds a deadlock as an error: %s", lines.String())
	}
	wantTheGraphEqual(t, database, "after the deadlocks")
}

func TestAnIssueThatTakesTooLongIsCopiedInSmallerParts(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	copyRun(t, database, `create table parts (number int generated always as identity, facts int not null)`,
		`create function slow_when_large() returns trigger language plpgsql as $$
		declare facts int; begin
			select count(*) into facts from written where from_kind <> 'priority' and from_id in (select id from workflow_nodes where attributes ? 'issue');
			if facts > 4 and exists (select from written where from_id = 's1') then perform pg_sleep(60); end if;
			if facts > 0 then insert into parts (facts) values (facts); end if;
			return null;
		end $$`,
		`create trigger slow_when_large after insert on graph_tuples referencing new table as written
		for each statement execute function slow_when_large()`)
	var lines bytes.Buffer
	job := testCopy(database, slog.New(slog.NewTextHandler(&lines, nil)))
	job.sizes.nodes, job.sizes.tuples, job.stepHold = 1, 8, time.Second
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	job.run(ctx)
	if !copyProved(t, database) {
		t.Fatalf("the copy is not proved: %s", lines.String())
	}
	wantTheGraphEqual(t, database, "after the slow parts")
	if parts := copyOne[string](t, database, `select string_agg(facts::text, ' ' order by number) from parts`); parts != "4 4 4 4 4 4 4 1 8 1" {
		t.Errorf("the facts came in parts of %s, want the 29 of the slow issue in fours and the 9 of the next one in eights", parts)
	}
	if log := lines.String(); strings.Count(log, "kept its locks for its 1s") != 1 || strings.Contains(log, "level=ERROR") {
		t.Errorf("the log does not name the one step that was stopped, or calls it an error: %s", log)
	}
}

func TestTheProofWaitsForEachTransactionThatWasOpenBeforeTheLastStep(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	older, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = older.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := older.Exec(t.Context(), `select count(*) from graph_nodes`); err != nil {
		t.Fatal(err)
	}
	lines := &copyLog{}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		testCopy(database, slog.New(slog.NewTextHandler(lines, nil))).run(testwait.Context(t))
	}()
	testwait.Until(t, "the copy to wait for the older transaction", func() (string, bool) {
		return lines.String(), strings.Contains(lines.String(), "waits for older transactions")
	})
	if copyProved(t, database) {
		t.Error("the copy is proved while a transaction from before its last step is open")
	}
	later, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = later.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := later.Exec(t.Context(), `select count(*) from graph_nodes`); err != nil {
		t.Fatal(err)
	}
	if err := older.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the end of the copy", ended)
	if _, err := later.Exec(t.Context(), `select`); err != nil || !copyProved(t, database) {
		t.Errorf("the copy waits for a transaction that began after its last step (%v)", err)
	}
}

func TestTheCopyKnowsEachKindOfAWorkRecord(t *testing.T) {
	t.Parallel()
	var kinds []string
	for _, old := range oldStores {
		kinds = append(kinds, old.kinds...)
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, store.WorkRecordKinds[:]) {
		t.Errorf("the copy reads the kinds %v, and the work records have %v", kinds, store.WorkRecordKinds)
	}
}
