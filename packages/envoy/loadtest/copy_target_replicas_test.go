package main

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const copyReplicaIssueRows = `
insert into projects (key, name, default_assignee, visibility) values ('WORK', 'Work project', 'fixture@example.invalid', 'public');
insert into issues (key, project_key, number, title, created_by, rank)
select 'WORK-' || n, 'WORK', n, 'Fixture issue', '{"kind":"user","id":"fixture@example.invalid"}', lpad(n::text, 8, '0') from unnest(array[1, 9]) n;`

// openReplicas restores the target server's own database, writes the two public issues WORK-1 and
// WORK-9 and the given rows, and prepares the tables' replicas up to the first one. The replicas
// of WORK-1 are WORK-10 and WORK-19, and those of WORK-9 are WORK-18 and WORK-27.
func openReplicas(t *testing.T, multiple int, rows string, tables ...string) *copyMultiplier {
	t.Helper()
	ctx := t.Context()
	target := openFillCompatibilityDatabase(t, "f860341")
	if _, err := target.Pool.Exec(ctx, copyReplicaIssueRows+rows, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("write the source rows: %v", err)
	}
	meta, err := loadCopyTableMeta(ctx, target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	progress := copyProgress{pool: target.Pool, copyID: "target-replicas"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	order, deferred := copyReplicatedTables(meta)
	order = slices.DeleteFunc(order, func(table string) bool { return !slices.Contains(tables, table) })
	if len(order) != len(tables) {
		t.Fatalf("the copy replicates %v of the tables %v", order, tables)
	}
	mp := &copyMultiplier{db: target, progress: progress, rec: &copyRecord{Multiple: multiple}, meta: meta, deferred: deferred, writeWorkers: 1}
	if err := mp.maps(ctx, order); err != nil {
		t.Fatalf("map the replicas' keys: %v", err)
	}
	if err := mp.writeTexts(ctx, newLogger("copy"), copyOptions{}, order); err != nil {
		t.Fatalf("write the replicas' texts: %v", err)
	}
	return mp
}

func writeReplicas(t *testing.T, mp *copyMultiplier, tables ...string) {
	t.Helper()
	for r := 1; r < mp.rec.Multiple; r++ {
		for _, table := range tables {
			if err := mp.replicate(t.Context(), newLogger("copy"), table, r); err != nil {
				t.Fatalf("write replica %d of %s: %v", r, table, err)
			}
		}
	}
}

func wantReplicas(t *testing.T, mp *copyMultiplier, query string, want ...string) {
	t.Helper()
	rows, err := mp.db.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s\nreads  %q\nwanted %q", query, got, want)
	}
}

// TestTheTargetServerTakesEachReplicasRows writes at multiple 3 the rows whose constraints a plain
// copy of the source's columns breaks: a pull-scope mark, whose transaction id has no default, a
// task import, whose id is unique by itself, and a rating's reason of the most characters the
// server takes, which grows with its replica's longer issue key.
func TestTheTargetServerTakesEachReplicasRows(t *testing.T) {
	t.Parallel()
	mp := openReplicas(t, 3, `
insert into check_state_pull_scope_owed (issue_key, generation) values ('WORK-1', '7');
insert into workflow_task_imports (issue_key, import_id, contents) values ('WORK-1', '20000000-0000-4000-8000-000000000001', '{}');
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
values ('WORK-1', '20000000-0000-4000-8000-000000000002', 1, 'task-1', 'retro', 0, 1, 'fixture-session', '20000000-0000-4000-8000-000000000003');
insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, rating, rating_reason)
values ('WORK-1', '20000000-0000-4000-8000-000000000002', 1, 'Report', '', '', '{}', 5, repeat('x', 1993) || ' WORK-9');`,
		"issues", "check_state_pull_scope_owed", "workflow_task_imports", "workflow_run_launches", "workflow_run_reports")
	writeReplicas(t, mp, "issues", "workflow_run_launches")
	t.Run("pull-scope mark", func(t *testing.T) {
		writeReplicas(t, mp, "check_state_pull_scope_owed")
		wantReplicas(t, mp, `select issue_key || ' ' || generation::text from check_state_pull_scope_owed where generation = '7' order by length(issue_key), issue_key`,
			"WORK-1 7", "WORK-10 7", "WORK-19 7")
	})
	t.Run("task import", func(t *testing.T) {
		writeReplicas(t, mp, "workflow_task_imports")
		wantReplicas(t, mp, `select i.issue_key || ' ' || (i.import_id = case r.n when 0 then s.id else md5(s.id::text || ':' || r.n)::uuid end)::text
			from workflow_task_imports i join (values (0, 'WORK-1'), (1, 'WORK-10'), (2, 'WORK-19')) r (n, key) on r.key = i.issue_key
			cross join (values ('20000000-0000-4000-8000-000000000001'::uuid)) s (id) order by r.n`,
			"WORK-1 true", "WORK-10 true", "WORK-19 true")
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
