package graphstore

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const oldNamesSQL = `select string_agg(relname || '=' || relkind::text, ' ' order by relname) from pg_class
	where relnamespace = 'public'::regnamespace and relname in ('priority_nodes', 'priority_tuples', 'workflow_nodes', 'workflow_tuples')`

func storeWithProvedCopy(t *testing.T) *store.Store {
	t.Helper()
	database := storeWithOldRecords(t)
	copyRun(t, database, `select workflow_sync_step(id) from workflow_nodes where kind = 'step'`)
	testCopy(database, noLog).run(t.Context())
	if !copyProved(t, database) {
		t.Fatal("the copy is not proved")
	}
	return database
}

func wantMigrateRefused(t *testing.T, database *store.Store, says string) {
	t.Helper()
	if err := database.Migrate(testwait.Context(t)); err == nil || !strings.Contains(err.Error(), says) {
		t.Errorf("the migrations answer %v, want a refusal that says %q", err, says)
	}
}

func TestTheOldTablesStayWithoutTheProofOfTheirCopy(t *testing.T) {
	t.Parallel()
	database := storeWithOldRecords(t)
	wantMigrateRefused(t, database, "workflow_nodes holds rows that the graph is not proved to hold")
	copyRun(t, database, `delete from workflow_tuples`, `delete from workflow_nodes`)
	wantMigrateRefused(t, database, "priority_nodes holds rows that the graph is not proved to hold")
	if names := copyOne[string](t, database, oldNamesSQL); names != "priority_nodes=r priority_tuples=r workflow_nodes=r workflow_tuples=r" {
		t.Errorf("after the refusals the old names are %s", names)
	}
}

func TestAnEmptyDatabaseTakesTheWritesOfAnOlderServerBetweenTheMigrations(t *testing.T) {
	t.Parallel()
	database := storetest.OpenThrough(t, storetest.MigrationBefore(t, 20270102070000))
	ctx := testwait.Context(t)
	if _, err := database.MigrateLoaded(ctx, store.EmbeddedMigrations, pgmigrate.Through(20270102070200)); err != nil {
		t.Fatal(err)
	}
	copyIssues(t, database)
	copyRun(t, database, oldRecords[2:4]...)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("after the writes of an older server the migrations answer %v", err)
	}
	if steps := copyOne[string](t, database, `select string_agg(issue || '/' || id, ' ' order by id) from workflow_step_order`); steps != "CORE-1/s1 CORE-1/s2 CORE-1/s3" {
		t.Errorf("the order holds the steps %q", steps)
	}
}

func TestAnOldTableWhoseNodeDiffersFromTheGraphStays(t *testing.T) {
	t.Parallel()
	database := storeWithProvedCopy(t)
	storetest.PastTheTriggers(t, database, "change a node past the copy's trigger", `update workflow_nodes set attributes = attributes || '{"role": "another"}' where id = 's1'`)
	wantMigrateRefused(t, database, "1 nodes of workflow_nodes differ from the graph")
	if names := copyOne[string](t, database, oldNamesSQL); names != "priority_nodes=v priority_tuples=v workflow_nodes=r workflow_tuples=r" {
		t.Errorf("after the refusal the old names are %s", names)
	}
}

func TestAnAnswerThatOnlyTheOldColumnHoldsKeepsTheOldTable(t *testing.T) {
	t.Parallel()
	database := storeWithProvedCopy(t)
	storetest.PastTheTriggers(t, database, "store an answer as an older build did",
		`update workflow_nodes set plan_cancellation_answers = '{"3": {"body": {"version": 3}, "record": {"id": "plan1"}, "event_id": 1}}' where id = 'plan1'`)
	wantMigrateRefused(t, database, "1 plans hold an answer in workflow_nodes.plan_cancellation_answers")
	copyRun(t, database, `insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id) values ('plan1', 3, '{"version": 3}', '{"id": "another"}', 1)`)
	wantMigrateRefused(t, database, "1 plans hold an answer in workflow_nodes.plan_cancellation_answers")
	copyRun(t, database, `update workflow_plan_cancellation_answers set answer = '{"id": "plan1"}'`)
	if err := database.Migrate(testwait.Context(t)); err != nil {
		t.Errorf("with the answer in its own table the migrations answer %v", err)
	}
}

func TestTheChangeSignalsEachStepWrittenWithinTheLastMinute(t *testing.T) {
	t.Parallel()
	database := storeWithProvedCopy(t)
	ctx := testwait.Context(t)
	copyRun(t, database,
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('step', 's1', 'model', 'value', 'now', now(), `+copyMaker+`, 0), ('step', 's1', 'role', 'value', 'now', now(), `+copyMaker+`, 0),
			('plan', 'plan1', 'version', 'value', '9', now(), `+copyMaker+`, 0)`,
		`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('step', 's4', 'step', 'project', 'live', '{"issue": "CORE-2"}', '2026-12-02Z', `+copyMaker+`, 0)`,
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'step', 's4', 'part_of', 'issue', 'CORE-2', '2026-12-02Z'::timestamptz, `+copyMaker+`, 0
			union all select 'step', 's4', 'model', 'value', 'late ' || n, '2026-12-02Z', `+copyMaker+`, 0 from generate_series(1, 20) n`)

	listener, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close(ctx) }()
	if _, err := listener.Exec(ctx, `listen dispatch_workflow_runs`); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	copyRun(t, database, `select pg_notify('dispatch_workflow_runs', 'the end')`)
	var heard []string
	for {
		signal, err := listener.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("after %v: %v", heard, err)
		}
		if signal.Payload == "the end" {
			break
		}
		heard = append(heard, signal.Payload)
	}
	newest := copyOne[string](t, database, `select seq::text from graph_tuples where from_id = 's1' and kind = 'role' and to_id = 'now'`)
	if !slices.Equal(heard, []string{newest}) {
		t.Fatalf("the change signals %q, want %s alone, the number of the newest fact of the one step", heard, newest)
	}
	if issue := copyOne[string](t, database, `select distinct part.to_id from workflow_tuples signalled
		join workflow_tuples part on part.from_kind = signalled.from_kind and part.from_id = signalled.from_id
		where signalled.seq = `+heard[0]+` and part.kind = 'part_of' and part.to_kind = 'issue' and part.asserted`); issue != "CORE-1" {
		t.Errorf("the release before reads the issue %s from the signal, want CORE-1", issue)
	}
}

func TestTheSignalsOfTheChangeReadFewFacts(t *testing.T) {
	t.Parallel()
	database := storeWithProvedCopy(t)
	ctx := testwait.Context(t)
	storetest.PastTheTriggers(t, database, "store facts of steps in one range of numbers, and ten times as many others outside it",
		`insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select case when n <= 3000 then 1500001000000 else 2000001000000 end + n, case when n <= 3000 then 'step' else 'comment' end,
				'many ' || n, 'model', 'value', 'one', '2026-12-02Z', `+copyMaker+`, 0
			from generate_series(1, 33000) n order by md5(n::text)`,
		`analyze graph_tuples`)
	if _, err := database.MigrateLoaded(ctx, store.EmbeddedMigrations, pgmigrate.Through(storetest.MigrationBefore(t, 20270102070500))); err != nil {
		t.Fatal(err)
	}
	change, err := fs.ReadFile(store.Migrations(), "migrations/20270102070500_workflow_tuples_view.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	runner, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runner.Close(ctx) }()
	var read int
	if err := pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, string(change)); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select sum(pg_stat_get_xact_tuples_returned(relation))::int from (
			select 'graph_tuples'::regclass::oid union all select indexrelid from pg_index where indrelid = 'graph_tuples'::regclass) read(relation)`).Scan(&read)
	}); err != nil {
		t.Fatal(err)
	}
	if read < 100 || read > 300 {
		t.Errorf("the change reads %d facts of graph_tuples or entries of its indexes, want the 100 newest and few more", read)
	}
}

func TestTheViewsGiveEachOldRowAndTakeTheWritesOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	database := storeWithProvedCopy(t)
	ctx := testwait.Context(t)
	const nodes, facts = oldNodesSQL + ` order by 1, 2`, oldTuplesSQL + ` order by 1`
	const viewedFacts = `select seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted from priority_tuples
		union all select seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted from workflow_tuples order by 1`
	const order = `select id, issue, task, generation, started, writer_projects from workflow_step_order order by 1`
	rows := func(query string) []string {
		t.Helper()
		return copyOne[[]string](t, database, `select coalesce(array_agg(r::text order by r::text), '{}') from (`+query+`) r`)
	}
	oldNodes, oldFacts, oldOrder := rows(nodes), rows(facts), rows(order)
	if len(oldOrder) != 3 {
		t.Fatalf("the order of the steps holds %v before the change, want the three steps of CORE-1", oldOrder)
	}

	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if names := copyOne[string](t, database, oldNamesSQL); names != "priority_nodes=v priority_tuples=v workflow_nodes=v workflow_tuples=v" {
		t.Fatalf("the old names are %s", names)
	}
	for what, sides := range map[string][2][]string{"nodes": {rows(nodes), oldNodes}, "facts": {rows(viewedFacts), oldFacts}, "the order of the steps": {rows(order), oldOrder}} {
		if !slices.Equal(sides[0], sides[1]) {
			t.Errorf("%s through the views:\n%s\nwant\n%s", what, strings.Join(sides[0], "\n"), strings.Join(sides[1], "\n"))
		}
	}
	if open := copyOne[int](t, database, `select count(*)::int from unnest(array['priority_nodes', 'priority_tuples', 'workflow_nodes', 'workflow_tuples']) old(name)
		where not exists (select from key_fills where table_name = old.name and done_at is not null)`); open != 0 {
		t.Errorf("the key fill still has %d of the old tables to walk", open)
	}

	const withoutLink = `select count(*)::int from workflow_step_order o where not exists (select from graph_tuples l where l.seq = o.edge
		and l.from_kind = 'step' and l.from_id = o.id and l.kind = 'part_of' and l.to_id = o.issue)`
	if left := copyOne[int](t, database, withoutLink); left != 3 {
		t.Errorf("before the fill %d steps have their old number, want 3", left)
	}
	if err := database.FillWorkflowStepOrder(ctx); err != nil {
		t.Fatal(err)
	}
	if left, again := copyOne[int](t, database, withoutLink), rows(order); left != 0 || !slices.Equal(again, oldOrder) {
		t.Errorf("after the fill %d steps have no link of their number, and the order holds\n%s\nwant\n%s", left, strings.Join(again, "\n"), strings.Join(oldOrder, "\n"))
	}

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('step', 's9', 'step', 'project', 'live', '{}', '2027-01-01Z', ` + copyMaker + `, 0) on conflict (kind, id) do nothing`,
			`select from workflow_nodes where kind = 'step' and id = 's9' for update`,
			`update workflow_nodes set attributes = attributes || '{"issue": "CORE-2", "task": "one"}' where kind = 'step' and id = 's9'`,
			`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('step', 's9', 'part_of', 'issue', 'CORE-2', '2027-01-01Z', ` + copyMaker + `, 0), ('step', 's9', 'task', 'value', 'one', '2027-01-01Z', ` + copyMaker + `, 0)`,
			`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('issue', 'CORE-3', 'advances', 'priority', 'p1', '2027-01-01Z', ` + copyMaker + `, 0)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write as the release before does: %v", err)
	}
	if written := copyOne[string](t, database, `select concat_ws(' ', (select project_key || '/' || (attributes->>'task') from graph_nodes where kind = 'step' and id = 's9'),
		(select count(*) from graph_tuples where from_id = 's9' and asserted and seq > 2000000000000),
		(select issue || '/' || task from workflow_step_order where id = 's9'),
		(select own from priority_members where issue_key = 'CORE-3' and priority_id = 'p1'))`); written != "CORE/one 2 CORE-2/one t" {
		t.Errorf("the writes of the release before left %q in the graph and its projections, want %q", written, "CORE/one 2 CORE-2/one t")
	}
}
