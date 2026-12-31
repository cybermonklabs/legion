//go:build testhooks

package legion_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPlanChangeAndAPassThatEndsTheCreditOfItsPullRequestsBothFinish(t *testing.T) {
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var first, last int
	if err := database.Pool.QueryRow(ctx, `
		with pulls as (
			select number, hashtextextended('pull-request-link-read:acme/gadgets#' || number, 0) as place from generate_series(701, 740) number
		)
		select a.number, b.number from pulls a join pulls b on b.number > a.number + 1 and b.place < a.place
		order by a.number, b.number limit 1`).Scan(&first, &last); err != nil {
		t.Fatal(err)
	}
	exec(`insert into projects (key, name, default_assignee, default_repo) values ('GDGT', 'Gadgets', 'alice', 'acme/gadgets')`)
	exec(`insert into project_repository_ids (project, repo, repository_id) values ('GDGT', 'acme/gadgets', 41)`)
	const storeIssue = `insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'GDGT-' || number, 'GDGT', number, 'Work', 'todo', '{"kind":"system","id":"test"}', number::text from (values ($1::integer)) given(number)`
	exec(storeIssue, 1)
	exec(storeIssue, 90)
	exec(`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key, attribution_title_keys,
			attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys,
			attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		select 'acme/gadgets', number, 'Work', 'https://github.com/acme/gadgets/pull/' || number, 'octocat', now(), 'GDGT-90',
			'{}', '{}', '{}', '{}', '{}', '{}', '{}', 'acme/gadgets' from unnest($1::integer[]) number`, []int{first, last})
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	exec(`insert into workflow_task_slots (issue_key, task_key, task_id) values ('GDGT-1', 'default/join', 'join');
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ('GDGT-1', md5('attempt')::uuid, 'default/join', 'join', md5('team')::uuid, 'GDGT', 'plan', 1, '{"role":"joiner"}');
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ('GDGT-1', md5('attempt')::uuid, 1, 'join', 'joiner', 0, 1, 'worker', md5('binding')::uuid);
		insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision)
			values (md5('receipt')::uuid, 'GDGT-1', md5('attempt')::uuid, 1, 'done', 'pass', repeat('a', 40), '{}', 'waiting')`)
	exec(`insert into workflow_task_carried_heads
			(issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha, joined_scopes, joined_approvals)
		select 'GDGT-1', md5('receipt')::uuid, 'acme/gadgets', number, 'main', repeat('b', 40), repeat('a', 40), '{}', '[{"tree":"tree"}]'
		from unnest($1::integer[]) number`, []int{first, first + 1, last})

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select from workflow_task_carried_heads where pull_request = $1 for no key update`, first+1); err != nil {
		t.Fatal(err)
	}
	saver, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = saver.Rollback(ctx) }()
	saved := make(chan error, 1)
	go func() {
		err := store.LockOwners(ctx, saver, store.IssueOwner("GDGT-1"))
		if err == nil {
			err = api.EndChangedPlanApprovalsForTest(ctx, saver, "GDGT-1",
				&workflowstore.Plan{Tasks: []workflowstore.PlanTask{{ID: "join", Role: "joiner", Merges: new(true)}}}, &workflowstore.Plan{})
		}
		if err == nil {
			err = saver.Commit(ctx)
		} else {
			_ = saver.Rollback(ctx)
		}
		saved <- err
	}()
	saverPID := saver.Conn().PgConn().PID()
	if err, early := storetest.WaitForQueuedBehind(t, holder, saverPID, saved); early {
		t.Fatalf("the plan change answered %v before it reached the held pull request", err)
	}
	passed := make(chan error, 1)
	go func() {
		_, err := delivery.NewAttributor().AttributePullRequests(ctx, database.Pool, nil, 25)
		passed <- err
	}()
	testwait.Until(t, "the pass to wait for the plan change", func() (int, bool) {
		select {
		case err := <-passed:
			t.Fatalf("the pass ended with %v before it reached a pull request that the plan change holds", err)
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and $1::integer = any(pg_blocking_pids(pid))`, saverPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	saveErr := testwait.Receive(t, "the plan change", saved)
	passErr := testwait.Receive(t, "the pass", passed)
	if saveErr != nil || passErr != nil {
		t.Fatalf("the plan change ends with %v and the pass with %v, want both to finish", saveErr, passErr)
	}
	var ended, credited int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from workflow_task_carried_heads where joined_withdrawn),
			(select count(*) from delivery_pull_requests where issue_key is not null)`).Scan(&ended, &credited); err != nil {
		t.Fatal(err)
	}
	if ended != 3 || credited != 0 {
		t.Errorf("the plan change ended %d carried heads and the pass left %d pull requests their issue, want 3 and 0", ended, credited)
	}
}
