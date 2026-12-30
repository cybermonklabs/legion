package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestEachReplicaReadsItsOwnWorkflowPlanAndRatedRun(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "WFC", 1)
	const (
		planID   = "126904ab-c3d4-4567-89ab-cdef01234567"
		stepID   = "236904ab-c3d4-4567-89ab-cdef01234567"
		reportID = "346904ab-c3d4-4567-89ab-cdef01234567"
		globalID = "456904ab-c3d4-4567-89ab-cdef01234567"
	)
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'WFC-1' and is_primary`).Scan(&artifactID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into handoffs (id, issue_key, phase, version, body, author)
		values ($1::uuid, 'WFC-1', 'retro', 1, 'Workflow report', '{"kind":"session","id":"legion-daemon:WFC"}')`, reportID); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	actor := model.Actor{Kind: "session", ID: "legion-daemon:WFC"}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: planID, Issue: "WFC-1", Project: new("WFC"), Source: new(workflowstore.PlanSourceOwner), Generation: new(int64(1)),
		Document: workflowstore.PlanDocument{ArtifactID: artifactID, Version: 1},
		Tasks:    []workflowstore.PlanTask{{ID: "default", Steps: []string{"tester"}}},
	}, actor, at); err != nil {
		t.Fatal(err)
	}
	if _, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
		ID: stepID, Issue: "WFC-1", Project: new("WFC"), Task: new("default"), Kind: new(workflowstore.StepKindRetro),
		Place: new(0), Role: new("retro"), Generation: new(int64(1)), Report: new(reportID),
		Rating: &workflowstore.StepRating{Rating: 4, Reason: "Verified dispatch://WFC-1"},
	}, actor, at); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('definition', $1, 'definition', 'project', 'live', '{"name":"deployment-wide"}', now(), '{"kind":"system","id":"catalogue"}', 0)`, globalID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('definition', $1, 'name', 'value', 'deployment-wide', now(), '{"kind":"system","id":"catalogue"}', 0)`, globalID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var sourceTuples, sourceNodes, allSourceTuples int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from workflow_tuples where from_id in ($1, $2)),
		(select count(*) from workflow_nodes), (select count(*) from workflow_tuples)`, planID, stepID).Scan(&sourceTuples, &sourceNodes, &allSourceTuples); err != nil {
		t.Fatal(err)
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	censusKinds := map[string]bool{}
	for _, count := range rec.Kinds {
		censusKinds[count.Kind] = true
		switch count.Kind {
		case copyKindWorkflowNodes:
			if count.Clone != int64(sourceNodes) || count.Copy != int64(sourceNodes+4) {
				t.Errorf("workflow node census = %+v, want %d source nodes and %d copied nodes", count, sourceNodes, sourceNodes+4)
			}
		case copyKindWorkflowTuples:
			if count.Clone != int64(allSourceTuples) || count.Copy != int64(allSourceTuples+2*sourceTuples) {
				t.Errorf("workflow tuple census = %+v, want %d source and %d copied tuples", count, allSourceTuples, allSourceTuples+2*sourceTuples)
			}
		}
	}
	for _, kind := range []string{copyKindWorkflowNodes, copyKindWorkflowTuples} {
		if !censusKinds[kind] {
			t.Errorf("the copy census has no count for %s", kind)
		}
	}
	idOf := func(id string, replica int) string {
		if replica == 0 {
			return id
		}
		return copyReplicaUUID(id, replica)
	}
	for replica := range 3 {
		key := fmt.Sprintf("WFC-%d", replica+1)
		plan, err := workflowstore.NewestPlan(ctx, database.Pool, key)
		if err != nil {
			t.Fatalf("read replica %d's plan: %v", replica, err)
		}
		if plan == nil || plan.ID != idOf(planID, replica) || plan.Issue != key || plan.Document == nil || plan.Document.ArtifactID != idOf(artifactID, replica) || plan.Document.Version != 1 || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "default" {
			t.Fatalf("replica %d's plan = %+v, want its own node, issue, document and source tasks", replica, plan)
		}
		runs, err := workflowstore.IssuesSteps(ctx, database.Pool, []string{key})
		if err != nil {
			t.Fatal(err)
		}
		if len(runs[key].Steps) != 1 {
			t.Fatalf("replica %d reads %d runs, want its one rated retro", replica, len(runs[key].Steps))
		}
		run := runs[key].Steps[0]
		if run.ID != idOf(stepID, replica) || run.Issue != key || run.Report != idOf(reportID, replica) || run.Rating == nil || run.Rating.Rating != 4 || run.Rating.Reason != "Verified dispatch://"+key {
			t.Errorf("replica %d's run = %+v, want its own issue, report and rating", replica, run)
		}
		var held, matched int
		if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where
			(v.kind <> 'issue' or v.to_id = $3) and
			(v.kind <> 'artifact_id' or v.to_id = $4) and
			(v.kind <> 'report' or v.to_id = $5))
			from workflow_tuples v where v.from_id in ($1, $2)`, idOf(planID, replica), idOf(stepID, replica), key, idOf(artifactID, replica), idOf(reportID, replica)).Scan(&held, &matched); err != nil {
			t.Fatal(err)
		}
		if held != sourceTuples || matched != held {
			t.Errorf("replica %d has %d workflow tuples (%d with its own JSON identifiers), want all %d source tuples remapped", replica, held, matched, sourceTuples)
		}
	}
	var globals, globalTuples int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from workflow_nodes where kind = 'definition'),
		(select count(*) from workflow_tuples where from_kind = 'definition')`).Scan(&globals, &globalTuples); err != nil {
		t.Fatal(err)
	}
	if globals != 1 || globalTuples != 1 {
		t.Errorf("deployment-wide workflow definitions = %d nodes, %d tuples, want each once", globals, globalTuples)
	}
	for replica := 1; replica < 3; replica++ {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _, wrong := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{ID: idOf(stepID, replica), Issue: "WFC-1"}, actor, at)
		_ = tx.Rollback(ctx)
		if !errors.Is(wrong, workflowstore.ErrStepOtherIssue) {
			t.Errorf("replica %d's existing run under the source issue returned %v, want ErrStepOtherIssue", replica, wrong)
		}
	}
}

// TestEachReplicaHoldsItsOwnTaskWorkflow copies at multiple 2 a public and a private issue that each
// hold a row or more in every workflow table of the newer server. The copy holds each table's rows
// twice, once or not at all, as its rule says. In each of the four issues every row names the issue's
// own attempts, launch, reports, waits, plan, ask, results and events; a run's newest report is its
// source's; its runs are ordered and counted once; and its document's room state names the version the
// room stands at. No row of any table holds the private issue's words, its import's session is a
// made-up word, and its tasks keep the role and the type the server reads.
func TestEachReplicaHoldsItsOwnTaskWorkflow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const privateWord = "quillfeather"
	read := func(sql string) string {
		t.Helper()
		var found string
		if err := database.Pool.QueryRow(ctx, sql).Scan(&found); err != nil {
			t.Fatalf("%s: %v", firstLine(sql), err)
		}
		return found
	}
	for project, word := range map[string]string{"OPEN": "plainword", "SHUT": privateWord} {
		writeSmallCopySource(t, database, project, 1)
		writeTaskWorkflow(t, database, project, word)
	}
	if _, err := database.Pool.Exec(ctx, `update artifact_version_pass_sweep set after_artifact = 'ffffffff-ffff-ffff-ffff-ffffffffffff'`); err != nil {
		t.Fatal(err)
	}
	times := map[string]int64{
		"artifact_version_pass_owed": 2, "check_result_supersessions": 2, "issue_close_requests": 2, "issue_list_times": 2, "workflow_people_waits": 2,
		"workflow_plan_cancellation_answers": 2, "workflow_run_launches": 2, "workflow_run_reports": 2, "workflow_step_counts": 2, "workflow_step_groups": 2,
		"workflow_step_order": 2, "workflow_task_attempt_inputs": 2, "workflow_task_attempts": 2, "workflow_task_carried_heads": 2, "workflow_task_ci_failures": 2,
		"workflow_task_defects": 2, "workflow_task_failure_rounds": 2, "workflow_task_import_continuations": 2, "workflow_task_imports": 2, "workflow_task_slots": 2,
		"workflow_task_take_requests": 2, "workflow_task_waits": 2,

		"artifact_version_pass_sweep": 1, "merge_window_passes": 1, "project_repository_ids": 1, "qualified_need_activation": 1, "qualified_need_legacy_instances": 1,
		"repository_default_branch_read_retries": 1, "repository_default_branches": 1, "workflow_step_fill": 1, "workflow_task_github_readiness_owed": 1,
		"workflow_task_pull_requests": 1, "workflow_task_readiness_base_tips": 1, "workflow_task_readiness_repositories": 1,

		"check_state_pull_scope_owed": 0, "delivery_rank_order_wakes": 0, "issue_continuation_keys": 0, "issue_continuations": 0,
		"workflow_run_report_acceptances": 0, "workflow_run_report_refusals": 0,
	}
	held := map[string]int64{}
	for table := range times {
		if held[table] = countTable(t, ctx, database.Pool, table); held[table] == 0 {
			t.Fatalf("the source holds no row of %s, so the test reads nothing of it", table)
		}
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{"SHUT"}, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	for table, multiple := range times {
		if n := countTable(t, ctx, database.Pool, table); n != multiple*held[table] {
			t.Errorf("%s holds %d rows after the copy, want %d times its source's %d", table, n, multiple, held[table])
		}
	}
	const attempt = `workflow_task_slots s join workflow_task_attempts a on (a.issue_key, a.id) = (s.issue_key, s.attempt)
		join workflow_task_attempts p on (p.issue_key, p.id) = (a.issue_key, a.previous_attempt) and p.id = s.result_attempt
		join workflow_run_launches l on (l.issue_key, l.run_id) = (a.issue_key, a.id) and l.task = a.id::text and l.readiness_revision = 3
		join workflow_run_reports r1 on r1.issue_key = a.issue_key and r1.id = s.fixes_defect
		join workflow_run_reports r2 on (r2.issue_key, r2.run_id, r2.after_receipt) = (a.issue_key, a.id, r1.id)`
	for _, check := range []struct{ what, from string }{
		{"the slot's attempts, launch and reports", attempt},
		{"its own import, attempts, bindings and requests", attempt + ` join workflow_task_imports m on m.issue_key = a.issue_key join workflow_task_take_requests q on (q.issue_key, q.attempt) = (a.issue_key, a.id)
			where not exists (select from workflow_task_imports o where o.import_id = m.import_id and o.issue_key <> m.issue_key)
			and not exists (select from workflow_task_attempts o where o.id = a.id and o.issue_key <> a.issue_key)
			and not exists (select from workflow_run_launches o where o.binding_id = l.binding_id and o.issue_key <> a.issue_key)
			and not exists (select from workflow_task_take_requests o where o.request_id = q.request_id and o.issue_key <> a.issue_key)`},
		{"the newest report last", attempt + ` where r2.seq > r1.seq and r1.state = 'returned' and r2.state = 'accepted' and r2.failed_tasks = '{build}'`},
		{"the team's event at the launch and the launch's session", attempt + ` where l.team_lifecycle_event_id = (select min(e.id) from events e where e.issue_key = a.issue_key) and l.scope_end->>'session' = l.session`},
		{"the failure round, its CI failure and its defect", attempt + ` join workflow_task_failure_rounds f on (f.issue_key, f.id) = (a.issue_key, a.failure_round) and f.members = array[p.id] and f.reports = array[r1.id]
			join workflow_task_ci_failures c on (c.issue_key, c.round, c.source, c.fix) = (a.issue_key, f.id, p.id, a.id)
			join workflow_task_defects d on (d.issue_key, d.attempt, d.receipt) = (a.issue_key, p.id, r1.id)
			join workflow_task_attempt_inputs i on (i.issue_key, i.attempt, i.input_attempt) = (a.issue_key, a.id, p.id)`},
		{"the task's wait", attempt + ` join workflow_task_waits w on (w.issue_key, w.attempt, w.session) = (a.issue_key, a.id, l.session)`},
		{"the people's wait, its ask and its events", `workflow_people_waits w join asks k on (k.issue_key, k.id) = (w.issue_key, w.ask_id)
			join events d on (d.issue_key, d.id) = (w.issue_key, w.declaration_event)
			join events e on (e.issue_key, e.id) = (w.issue_key, w.acknowledged_event) and e.payload->>'wait_id' = w.id::text and e.payload->>'deadline_event_id' = d.id::text`},
		{"the import's attempt and event", attempt + ` join workflow_people_waits w on w.issue_key = a.issue_key join workflow_task_imports m on m.issue_key = a.issue_key
			and m.plan_id::text = a.plan_id and m.contents->>'import_id' = m.import_id::text and m.contents #>> '{attempts,0,id}' = a.id::text and m.contents #>> '{attempts,0,team_run}' = a.team_run::text
			and m.contents #>> '{waits,0,source_event_id}' = w.declaration_event::text
			join workflow_task_import_continuations c on (c.issue_key, c.run_id) = (a.issue_key, a.id) and c.contents->>'id' = a.id::text`},
		{"the carried head and the inclusion of its report", attempt + ` join workflow_task_carried_heads c on (c.issue_key, c.receipt_id) = (a.issue_key, r2.id)
			join workflow_merge_inclusions g on (g.accepted_attempt, g.accepted_report) = (a.id, r2.id)`},
		{"the plan's cancellation and its events", attempt + ` join workflow_tuples o on o.from_id = a.plan_id and (o.kind, o.to_id) = ('part_of', a.issue_key)
			join workflow_plan_cancellation_answers c on c.plan_id = a.plan_id and c.event_id = c.event_ids[1]
			and c.event_ids = (select array[min(e.id), max(e.id)] from events e where e.issue_key = a.issue_key)`},
		{"the task's role, type and team", attempt + ` where a.task->>'role' = 'tester' and a.task->>'type' = 'testing' and a.task->>'team_issue' = a.issue_key and split_part(a.issue_key, '-', 1) = a.team_project`},
		{"both runs counted once, the first run first", `workflow_step_groups g join workflow_step_counts c on c.issue = g.issue and (g.runs, c.runs) = (2, 2)
			join workflow_nodes n on n.id = g.id and n.attributes->>'started_at' = '2026-12-01T00:00:00Z' join workflow_tuples o on o.from_id = n.id and (o.kind, o.to_id) = ('part_of', g.issue)`},
		{"the superseded result", `check_result_supersessions s join check_results l on l.id = s.later_result_id join check_results e on e.id = s.earlier_result_id and e.issue_key = l.issue_key`},
		{"the close request's children", `issue_close_requests c where c.children = jsonb_build_array(c.issue_key)`},
		{"the version its room stands at", `doc_room_state s join artifacts a on a.id = s.artifact_id and a.is_primary where s.generation = 1 and s.head = coalesce(
			(select c.ceiling from doc_checkpoints c where c.artifact_id = a.id), (select max(u.version) from doc_updates u where u.artifact_id = a.id), 0)`},
		{"the times its list is ordered by", `issues i join issue_list_times l on l.key = i.key and l.updated_at = i.updated_at and l.closed_at is not distinct from i.closed_at`},
	} {
		if n := read(`select count(*)::text from ` + check.from); n != "4" {
			t.Errorf("%s of the 4 issues hold %s, want each", n, check.what)
		}
	}
	for what, sql := range map[string]string{
		"the removed documents' room states":     `select (count(*) = 2)::text from doc_room_state where removed`,
		"the legacy inclusions":                  `select (count(*) = 2)::text from workflow_merge_inclusions where accepted_attempt = '00000000-0000-0000-0000-000000000000'`,
		"the version pass's sweep":               `select (after_artifact is null)::text from artifact_version_pass_sweep`,
		"the merge window's missing facts":       `select (count(missing_facts) = 0)::text from merge_window_passes`,
		"the branches of a bound pull request":   `select bool_and(b.original_branch = h.head_ref and h.base_sha_ref = h.base_ref)::text from workflow_task_pull_requests b join pull_request_heads h using (repo, number)`,
		"the repository of a bound pull request": `select (count(*) = 2)::text from workflow_task_pull_requests b join project_repository_ids r using (repo) join workflow_task_carried_heads c on c.repository = b.repo and c.issue_key = b.issue_key`,
		"the sessions of the public imports": `select (count(*) = 2)::text from workflow_task_imports m join workflow_run_launches l using (issue_key) join workflow_task_import_continuations c using (issue_key)
			where split_part(issue_key, '-', 1) = 'OPEN' and m.contents #>> '{attempts,0,launches,0,session}' = l.session and c.contents #>> '{launches,0,session}' = l.session`,
	} {
		if got := read(sql); got != "true" {
			t.Errorf("%s are not as the copy leaves them: %s", what, firstLine(sql))
		}
	}
	rows, err := database.Pool.Query(ctx, `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and not relispartition order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if n := read(fmt.Sprintf(`select count(*)::text from public.%s t where t::text ilike '%%%s%%'`, quoteIdent(table), privateWord)); n != "0" {
			t.Errorf("%s rows of %s hold the private issue's word", n, table)
		}
	}
}
