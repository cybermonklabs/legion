package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheTargetServerTakesEachReplicasRows writes at multiple 3 the rows whose constraints a plain
// copy of the source's columns breaks: a pull-scope mark, whose transaction id has no default, a
// task import, whose id is unique by itself, and a rating's reason of the most characters the
// server takes, which grows with its replica's longer issue key.
func TestTheTargetServerTakesEachReplicasRows(t *testing.T) {
	t.Parallel()
	mp := openReplicas(t, 3, `
insert into check_state_pull_scope_owed (issue_key, generation) values ('WORK-1', '7');
insert into workflow_task_imports (issue_key, import_id, contents) values ('WORK-1', '20000000-0000-4000-8000-000000000001', '{"import_id":"20000000-0000-4000-8000-000000000001"}');
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
values ('WORK-1', '20000000-0000-4000-8000-000000000002', 1, 'task-1', 'retro', 0, 1, 'fixture-session', '20000000-0000-4000-8000-000000000003');
insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, rating, rating_reason)
values ('WORK-1', '20000000-0000-4000-8000-000000000002', 1, 'Report', '', '', '{}', 5, repeat('x', 1993) || ' WORK-9');`,
		"issues", "check_state_pull_scope_owed", "workflow_task_imports", "workflow_run_launches", "workflow_run_reports")
	writeReplicas(t, mp, "issues", "workflow_run_launches")
	t.Run("pull-scope mark", func(t *testing.T) {
		writeReplicas(t, mp, "check_state_pull_scope_owed")
		wantReplicas(t, mp, `select issue_key || ' ' || generation::text from check_state_pull_scope_owed where issue_key like 'WORK-%' order by length(issue_key), issue_key`,
			"WORK-1 7", "WORK-10 7", "WORK-19 7")
	})
	t.Run("task import", func(t *testing.T) {
		writeReplicas(t, mp, "workflow_task_imports")
		wantReplicas(t, mp, `select concat_ws(' ', i.issue_key, i.import_id = case r.n when 0 then s.id else md5(s.id::text || ':' || r.n)::uuid end, i.contents->>'import_id' = i.import_id::text)
			from workflow_task_imports i join (values (0, 'WORK-1'), (1, 'WORK-10'), (2, 'WORK-19')) r (n, key) on r.key = i.issue_key
			cross join (values ('20000000-0000-4000-8000-000000000001'::uuid)) s (id) order by r.n`,
			"WORK-1 t t", "WORK-10 t t", "WORK-19 t t")
	})
	t.Run("rating reason", func(t *testing.T) {
		writeReplicas(t, mp, "workflow_run_reports")
		wantReplicas(t, mp, `select issue_key || ' ' || char_length(rating_reason) || ltrim(rating_reason, 'x')
			from workflow_run_reports order by length(issue_key), issue_key`,
			"WORK-1 2000 WORK-9", "WORK-10 2000 WORK-18", "WORK-19 2000 WORK-27")
	})
}

const copyReplicaReportRows = `
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
values ('WORK-1', '30000000-0000-4000-8000-000000000001', 1, 'task-1', 'implement', 0, 1, 'fixture-session', '30000000-0000-4000-8000-000000000002');
insert into workflow_run_reports (id, issue_key, run_id, launch, after_receipt, summary, verdict, commit_id, failed_tasks, state, reason) values
	('3b000000-0000-4000-8000-000000000001', 'WORK-1', '30000000-0000-4000-8000-000000000001', 1, null, 'First', '', '', '{build,WORK-9/build}', 'returned', 'Again'),
	('3a000000-0000-4000-8000-000000000002', 'WORK-1', '30000000-0000-4000-8000-000000000001', 1, '3b000000-0000-4000-8000-000000000001', 'Second', '', '', '{}', 'accepted', '');
update workflow_run_reports set reason = 'Once more' where summary = 'First';
insert into workflow_run_report_acceptances (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
select case summary when 'First' then 'fixture@example.invalid' else 'delegation:"fixture-session":"fixture-acting"' end,
       'forward-report-' || repeat('a', 64), 'digest', 'fixture-session', id, convert_to('{}', 'UTF8') from workflow_run_reports;
insert into workflow_run_report_refusals (key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason)
select owner, 'forward-report-' || repeat('b', 64), 'digest', 'WORK-1', '30000000-0000-4000-8000-000000000001', 1, 'fixture-session', 409, 'RUN_REPORT_CONFLICT', 'Held'
from unnest(array['fixture@example.invalid', 'delegation:"fixture-session":"fixture\x01acting"']) owner;`

// TestEachReplicaKeepsItsOwnReportAnswers writes at multiple 3 a run's returned report, its
// correction, and the answers the server kept for them under the key a Legion daemon sends, which
// names no issue. The older report lies after the newer one in its table. Each replica holds its own
// answers beside its source's, each naming that replica's report and sessions, its newest report by
// seq is its source's newest, and the next report of the server follows them all. Reports written a
// second time change nothing. An owner that Go quoted with an escape keeps its sessions as they are.
func TestEachReplicaKeepsItsOwnReportAnswers(t *testing.T) {
	t.Parallel()
	tables := []string{"issues", "workflow_run_launches", "workflow_run_reports", "workflow_run_report_acceptances", "workflow_run_report_refusals"}
	mp := openReplicas(t, 3, copyReplicaReportRows, tables...)
	writeReplicas(t, mp, tables...)
	mp.progress.copyID = "target-replicas-again"
	writeReplicas(t, mp, "workflow_run_reports")
	wantReplicas(t, mp, `select concat_ws(' ', r.issue_key, a.key_owner, replace(a.request_key, repeat('a', 64), '#'), a.submitter_session, r.summary)
		from workflow_run_report_acceptances a join workflow_run_reports r on r.id = a.receipt_id order by length(r.issue_key), r.issue_key, r.summary`,
		`WORK-1 fixture@example.invalid forward-report-# fixture-session First`,
		`WORK-1 delegation:"fixture-session":"fixture-acting" forward-report-# fixture-session Second`,
		`WORK-10 fixture@example.invalid forward-report-#-r1 fixture-session-r1 First`,
		`WORK-10 delegation:"fixture-session-r1":"fixture-acting-r1" forward-report-#-r1 fixture-session-r1 Second`,
		`WORK-19 fixture@example.invalid forward-report-#-r2 fixture-session-r2 First`,
		`WORK-19 delegation:"fixture-session-r2":"fixture-acting-r2" forward-report-#-r2 fixture-session-r2 Second`)
	wantReplicas(t, mp, `select concat_ws(' ', issue_key, key_owner, replace(request_key, repeat('b', 64), '#'), submitter_session)
		from workflow_run_report_refusals order by length(issue_key), issue_key, key_owner desc`,
		`WORK-1 fixture@example.invalid forward-report-# fixture-session`,
		`WORK-1 delegation:"fixture-session":"fixture\x01acting" forward-report-# fixture-session`,
		`WORK-10 fixture@example.invalid forward-report-#-r1 fixture-session-r1`,
		`WORK-10 delegation:"fixture-session":"fixture\x01acting" forward-report-#-r1 fixture-session-r1`,
		`WORK-19 fixture@example.invalid forward-report-#-r2 fixture-session-r2`,
		`WORK-19 delegation:"fixture-session":"fixture\x01acting" forward-report-#-r2 fixture-session-r2`)
	wantReplicas(t, mp, `select concat_ws(' ', issue_key, string_agg(summary, ' ' order by seq), max(seq) < nextval('workflow_run_reports_seq_seq'),
			array_to_string(max(failed_tasks), ' '))
		from workflow_run_reports group by issue_key order by length(issue_key), issue_key`,
		"WORK-1 First Second t build WORK-9/build", "WORK-10 First Second t build WORK-18/build", "WORK-19 First Second t build WORK-27/build")
}

const copyReplicaAttemptRows = `
insert into workflow_task_slots (issue_key, task_key, task_id, attempt, release_id)
values ('WORK-1', 'default/build', 'build', '40000000-0000-4000-8000-000000000001', '40000000-0000-4000-8000-000000000002');
insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
values ('WORK-1', '40000000-0000-4000-8000-000000000001', 'default/build', 'build', '40000000-0000-4000-8000-000000000003', 'WORK', 'plan', 1, '{"id":"build"}');
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
select issue_key, id, 1, id::text, 'task', 0, 1, 'fixture-session', '40000000-0000-4000-8000-000000000004' from workflow_task_attempts;
insert into workflow_task_failure_rounds (issue_key, id, inputs, members, failed, reports)
select issue_key, '40000000-0000-4000-8000-000000000005', '{}', array[id], array[id], '{}' from workflow_task_attempts;
insert into workflow_task_waits (issue_key, id, attempt, launch, session, waiting_on, wake_at, declared_at)
select issue_key, '40000000-0000-4000-8000-000000000006', id, 1, 'fixture-session', 'A build', now(), now() from workflow_task_attempts;
insert into workflow_task_take_requests (issue_key, request_id, task_key, team_run, team_project, readiness_revision, attempt)
select issue_key, '40000000-0000-4000-8000-000000000007', task_key, team_run, team_project, 1, id from workflow_task_attempts;
insert into workflow_people_waits (issue_key, id, ask_id, ask_revision, declaration_event)
values ('WORK-1', '40000000-0000-4000-8000-000000000008', gen_random_uuid(), 1, 9001);
insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, reason, revision)
values ('WORK-1', '40000000-0000-4000-8000-000000000009', 1, '{"kind":"user","id":"fixture@example.invalid"}', 'closed', 'Done', 2);`

// TestEachReplicaHoldsItsOwnTaskWork writes at multiple 3 a task's attempt with its launch, failure
// round, wait, take request and release, and its issue's people wait and close request. The keys of
// these tables hold the issue beside the id, so nothing in the schema refuses an id that two
// replicas share. Each replica names its own of each, wherever a row names one.
func TestEachReplicaHoldsItsOwnTaskWork(t *testing.T) {
	t.Parallel()
	tables := []string{"issues", "workflow_task_slots", "workflow_task_attempts", "workflow_run_launches", "workflow_task_failure_rounds",
		"workflow_task_waits", "workflow_task_take_requests", "workflow_people_waits", "issue_close_requests"}
	mp := openReplicas(t, 3, copyReplicaAttemptRows, tables...)
	writeReplicas(t, mp, tables...)
	wantReplicas(t, mp, `with held (name, key, id) as (
			select 'attempt', issue_key, id::text from workflow_task_attempts
			union all select 'close request', issue_key, request_id::text from issue_close_requests
			union all select 'launch run', issue_key, run_id::text from workflow_run_launches
			union all select 'launch task', issue_key, task from workflow_run_launches
			union all select 'people wait', issue_key, id::text from workflow_people_waits
			union all select 'round', issue_key, id::text from workflow_task_failure_rounds
			union all select 'round member', issue_key, unnest(members)::text from workflow_task_failure_rounds
			union all select 'slot attempt', issue_key, attempt::text from workflow_task_slots
			union all select 'slot release', issue_key, release_id::text from workflow_task_slots
			union all select 'take request', issue_key, request_id::text from workflow_task_take_requests
			union all select 'taken attempt', issue_key, attempt::text from workflow_task_take_requests
			union all select 'task wait', issue_key, id::text from workflow_task_waits
			union all select 'waiting attempt', issue_key, attempt::text from workflow_task_waits)
		select h.name || ' ' || count(*) filter (where h.id = case r.n when 0 then s.id else md5(s.id || ':' || r.n)::uuid::text end)
		from held h join (values (0, 'WORK-1'), (1, 'WORK-10'), (2, 'WORK-19')) r (n, key) on r.key = h.key
		join held s on s.name = h.name and s.key = 'WORK-1'
		group by h.name order by h.name collate "C"`,
		"attempt 3", "close request 3", "launch run 3", "launch task 3", "people wait 3", "round 3", "round member 3",
		"slot attempt 3", "slot release 3", "take request 3", "taken attempt 3", "task wait 3", "waiting attempt 3")
}

// TestEachReplicasAttemptHasItsKey writes at multiple 3 a task's attempt on the server's newest schema,
// which keeps beside each attempt the columns by which an issue list picks one. The copy leaves that
// table to the server's triggers, and they write there what each replica's own attempt holds.
func TestEachReplicasAttemptHasItsKey(t *testing.T) {
	t.Parallel()
	target := storetest.Open(t)
	if _, err := target.Pool.Exec(t.Context(), copyReplicaIssueRows+`
insert into workflow_task_slots (issue_key, task_key, task_id, attempt)
values ('WORK-1', 'default/build', 'build', '40000000-0000-4000-8000-000000000001');
insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
values ('WORK-1', '40000000-0000-4000-8000-000000000001', 'default/build', 'build', '40000000-0000-4000-8000-000000000003', 'WORK', 'plan', 1, '{"id":"build"}');`,
		pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("write the source rows: %v", err)
	}
	tables := []string{"issues", "workflow_task_slots", "workflow_task_attempts"}
	mp := prepareReplicas(t, target, 3, tables...)
	writeReplicas(t, mp, tables...)
	wantReplicas(t, mp, `select issue_key || ' ' || ((k.task_id, k.task_key, k.started_at, k.plan_id, k.team_project)
			is not distinct from (a.task_id, a.task_key, a.started_at, a.plan_id, a.team_project))
		from workflow_task_attempts a full join workflow_task_attempt_keys k using (issue_key, id) order by length(issue_key), issue_key`,
		"WORK-1 true", "WORK-10 true", "WORK-19 true")
}

// TestEachReplicaNamesItsOwnCancellationEvents writes at multiple 3 a plan's cancellation answer,
// which names the events of its write in an array beside its first. The fixture holds the events
// 9001 and 9002.
func TestEachReplicaNamesItsOwnCancellationEvents(t *testing.T) {
	t.Parallel()
	tables := []string{"issues", "workflow_nodes", "workflow_tuples", "workflow_plan_cancellation_answers"}
	mp := openReplicas(t, 3, `
insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
values ('plan', '50000000-0000-4000-8000-000000000001', 'plan', 'project', 'live', now(), '{"kind":"session","id":"fixture-session"}', 0);
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
values ('plan', '50000000-0000-4000-8000-000000000001', 'part_of', 'issue', 'WORK-1', now(), '{"kind":"session","id":"fixture-session"}', 0);
insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id, event_ids)
values ('50000000-0000-4000-8000-000000000001', 1, '{}', '{}', 9001, '{9002,9001}');`, tables...)
	writeReplicas(t, mp, tables...)
	wantReplicas(t, mp, `select n || ' ' || (a.event_id = f.new_id) || ' ' || (a.event_ids = array[s.new_id, f.new_id]) || ' ' || (f.new_id <> 9001)
		from generate_series(1, 2) n
		join workflow_plan_cancellation_answers a on a.plan_id = md5('50000000-0000-4000-8000-000000000001:' || n)::uuid::text
		join loadtest_copy.event_map f on f.old_id = 9001 and f.r = n join loadtest_copy.event_map s on s.old_id = 9002 and s.r = n order by n`,
		"1 true true true", "2 true true true")
}

const copyNewestTupleRows = `
insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select r.seq + t.n, 'issue', r.issue, t.kind, t.to_kind, case t.kind when 'state' then r.said else 'other' end,
	case when r.said = 'newer' and t.kind <> 'cites' then timestamptz '2020-01-01 01:00Z' else timestamptz '2020-01-01 00:00Z' end,
	'{"kind":"user","id":"fixture@example.invalid"}', 0, r.said = 'older' or t.kind = 'state'
from (values (1, 10000, 'WORK-1', 'older'), (3, 20000, 'WORK-1', 'newer'), (4, 20020, 'WORK-9', 'newer'), (5, 20010, 'WORK-9', 'older')
	union all select 2, 10000 + 10 * n, 'between', 'older' from generate_series(1, 100) n) r (stored, seq, issue, said)
cross join (values (1, 'state', 'value'), (2, 'mentions', 'page'), (3, 'cites', 'page')) t (n, kind, to_kind)
order by r.stored, r.seq, t.n;`

// TestEachReplicasNewestTupleIsItsSources writes at multiple 3 an older and a newer tuple of a
// value, of a relation the newer one ends, and of such a relation whose tuples share one time. The
// newer ones of WORK-1 lie in a later part of graph_tuples than the older ones, and that part is
// written first, as one of the connections that share the parts can do. Those of WORK-9 lie before
// the older ones in one part, and a hash join reads them in that order. The server takes the newest
// by seq, so each replica answers as its source does. The key is then as small as one built at once.
func TestEachReplicasNewestTupleIsItsSources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mp := openReplicas(t, 3, copyNewestTupleRows, "issues", "graph_tuples")
	var newer int64
	if err := mp.db.Pool.QueryRow(ctx, `select min((ctid::text::point)[0])::bigint from loadtest_copy.src_graph_tuples where seq between 20001 and 20003`).Scan(&newer); err != nil {
		t.Fatal(err)
	}
	if _, err := mp.runStep(ctx, copyStepReplicate+" shards", "", 0, func(tx pgx.Tx) error {
		if err := mp.cutShards(ctx, tx, copyStepReplicate, "graph_tuples", newer); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update loadtest_copy.shards set number = -number where use = 'replicate' and table_name = 'graph_tuples'`)
		return err
	}); err != nil {
		t.Fatalf("cut graph_tuples into parts, the last one first: %v", err)
	}
	wantReplicas(t, mp, `with placed as (
			select t.from_id, t.kind, t.seq, s.ctid as place, p.number as part
			from graph_tuples t join loadtest_copy.src_graph_tuples s on s.seq = t.seq
			join loadtest_copy.shards p on p.use = 'replicate' and p.table_name = 'graph_tuples'
				and (s.ctid::text::point)[0] >= p.from_block and (s.ctid::text::point)[0] < p.upto_block
			where t.from_id in ('WORK-1', 'WORK-9'))
		select concat_ws(' ', o.from_id, count(*), 'newer part first', bool_and(n.part < o.part), 'newer row first in one part', bool_and(n.part = o.part and n.place < o.place))
		from placed o join placed n on n.from_id = o.from_id and n.kind = o.kind and n.seq > o.seq group by o.from_id order by o.from_id`,
		"WORK-1 3 newer part first t newer row first in one part f", "WORK-9 3 newer part first f newer row first in one part t")
	if _, err := mp.db.Pool.Exec(ctx, `do $$ begin
		execute format('alter database %I set enable_mergejoin = off', current_database());
		execute format('alter database %I set enable_nestloop = off', current_database());
	end $$`); err != nil {
		t.Fatal(err)
	}
	mp.db.Pool.Reset()
	writeReplicas(t, mp, "issues", "graph_tuples")
	for _, issue := range []string{"WORK-1", "WORK-9", "WORK-10", "WORK-18", "WORK-19", "WORK-27"} {
		state, _, err := graphstoretest.CurrentValue(ctx, mp.db.Pool, "issue", issue, "state")
		if err != nil {
			t.Fatal(err)
		}
		mentions, err := graphstore.CurrentOut(ctx, mp.db.Pool, "issue", issue, []string{"mentions"})
		if err != nil {
			t.Fatal(err)
		}
		var cites int
		if err := mp.db.Pool.QueryRow(ctx, `select count(*) from (
				select distinct on (to_kind, to_id) asserted from graph_tuples
				where from_kind = 'issue' and from_id = $1 and kind = 'cites' and at <= now()
				order by to_kind, to_id, at desc, seq desc) newest
			where asserted`, issue).Scan(&cites); err != nil {
			t.Fatal(err)
		}
		if state != "newer" || len(mentions) != 0 || cites != 0 {
			t.Errorf("%s answers the state %q, %d mentions and %d cites, want its newer state and neither relation", issue, state, len(mentions), cites)
		}
	}
	wantReplicas(t, mp, `select concat_ws(' ', count(*) filter (where s.seq is null), max(t.seq) = 3 * min(n.span), max(t.seq) < nextval('graph_tuples_seq_seq'))
		from graph_tuples t cross join loadtest_copy.number_spans n
		left join loadtest_copy.src_graph_tuples s on s.seq = (t.seq - 1) % n.span + 1
		where n.table_name = 'graph_tuples'`, "0 t t")
	if _, err := mp.db.Pool.Exec(ctx, `create unique index loadtest_built_at_once on graph_tuples (seq)`); err != nil {
		t.Fatal(err)
	}
	const larger = `select (pg_relation_size('graph_tuples_pkey') > pg_relation_size('loadtest_built_at_once'))::text`
	wantReplicas(t, mp, larger, "true")
	tuples, _ := copyIndexSets(copyOptions{})
	if err := mp.rebuildNumberKeys(ctx, newLogger("copy"), tuples); err != nil {
		t.Fatal(err)
	}
	wantReplicas(t, mp, larger, "false")
}

// TestEachNumberOfAReplicaFollowsItsSources spans each replicated table of a target server. A column
// that a sequence of its own numbers has a span, which the insert of a replica adds to the source's
// number, so no table is left to the order its rows are written in. events alone has none, since
// its map numbers each replica's events. A sequence that belongs to no column is refused, and so is
// a copy that holds some of a table's replicas, whose rows an earlier build numbered as it wrote them.
func TestEachNumberOfAReplicaFollowsItsSources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	target := openFillCompatibilityDatabase(t, "f860341")
	meta, err := loadCopyTableMeta(ctx, target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	mp := &copyMultiplier{db: target, progress: copyProgress{pool: target.Pool, copyID: "numbers"}, rec: &copyRecord{Multiple: 3}, meta: meta}
	if err := mp.progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	tables, _ := copyReplicatedTables(meta)
	if err := mp.maps(ctx, tables); err != nil {
		t.Fatalf("map the replicated tables: %v", err)
	}
	for _, tc := range []struct{ do, undo, refusal string }{
		{`alter sequence graph_tuples_seq_seq owned by none`, `alter sequence graph_tuples_seq_seq owned by graph_tuples.seq`,
			"graph_tuples.seq takes its numbers from a sequence that is not its own"},
		{`insert into loadtest_copy_progress (copy_id, step, table_name, replica) values ('numbers', 'replicate shard', 'graph_tuples#0', 1)`,
			`delete from loadtest_copy_progress where step = 'replicate shard'`, "some of the replicas of graph_tuples, not all"},
	} {
		if _, err := target.Pool.Exec(ctx, tc.do); err != nil {
			t.Fatal(err)
		}
		if err := mp.reserveNumbers(ctx, tables); err == nil || !strings.Contains(err.Error(), tc.refusal) {
			t.Fatalf("after %s the spans of the replicas' numbers ended with %v, want a refusal saying %q", tc.do, err, tc.refusal)
		}
		if _, err := target.Pool.Exec(ctx, tc.undo); err != nil {
			t.Fatal(err)
		}
	}
	if err := mp.reserveNumbers(ctx, tables); err != nil {
		t.Fatalf("span the replicas' numbers: %v", err)
	}
	var numbered []string
	for _, table := range tables {
		for _, c := range meta[table].Columns {
			if !c.Serial || table == "events" {
				continue
			}
			numbered = append(numbered, table+"."+c.Name)
			if expr, _ := columnExpr(table, copyRules[table], c); !strings.Contains(expr, "loadtest_copy.number_spans") {
				t.Errorf("a replica's insert writes %s.%s as %q, which adds no span", table, c.Name, expr)
			}
		}
	}
	if !slices.Contains(numbered, "graph_tuples.seq") {
		t.Fatalf("the replicated tables' numbered columns are %v, want graph_tuples.seq among them", numbered)
	}
	slices.Sort(numbered)
	wantReplicas(t, mp, `select table_name || '.' || column_name from loadtest_copy.number_spans order by (table_name || '.' || column_name) collate "C"`, numbered...)
}
