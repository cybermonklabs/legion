//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

// TestAStopAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueResumes holds a native task's bound
// launch across a person's stop and resume of its issue, on both ways a local team gets its work:
// a selected plan with no plan grant, at todo, and a plan grant the team took first, at in_progress.
// While the issue is stopped, its pull request merges into the protected default branch: Dispatch
// holds that merge before the resume, the issue stays stopped and no attempt starts. After the
// resume, the issue's last lifecycle event no longer stops work, the binding keeps its cutoff and
// the team check passes as it did before the stop. Only the stop that came after the binding is left
// to refuse the launch, and it does: neither the bound worker nor its daemon's first-assignment
// check can receive that launch, and the refusals change no slot, attempt or launch row. The next
// architect reads the merge.
func TestAStopAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueResumes(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name    string
		grant   bool
		confirm bool
		resumed []string
	}{
		{name: "a selected local plan at todo", resumed: []string{"todo"}},
		{name: "an explicit plan grant at in_progress", grant: true, resumed: []string{"todo", "in_progress"}},
		{name: "the person confirms Todo after a session write", confirm: true},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			ctx, pool, issue := t.Context(), rig.Database.Pool, rig.Issue.Key
			if route.confirm {
				apitest.WantStatus(t, "label the stopped-root confirmation fixture",
					rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"labels_add": []string{"legion"}}), http.StatusOK)
				apitest.SetIssueStatus(t, rig.Handler, issue, "todo")
			}
			team := uuid.NewString()
			repo, number := apitest.SettlementRepo, apitest.SettlementPull
			rig.HoldSettlementRepository(t)
			apitest.SeedExec(t, rig.Database, "record the repository's protected default branch", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, apitest.TaskWorkflowHead)
			apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", issue)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
			mergeRead := func(as testserver.TourCaller) bool {
				t.Helper()
				return slices.ContainsFunc(apitest.DecodeBody[apitest.OriginalPullWorkflow](t, apitest.WantStatus(t, "read the issue's merges",
					rig.Call(t, http.MethodGet, "/workflow", as, nil), http.StatusOK)).PullRequests, func(pull apitest.OriginalPullSnapshot) bool {
					return pull.Repository == repo && pull.Number == number && pull.Protected && pull.Merge != ""
				})
			}
			if route.grant {
				testserver.ActivateTaskTeamRun(t, rig, team)
				custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the team's plan grant",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
				if custody == nil || custody.Attempt == "" {
					t.Fatalf("premise: the team holds no plan grant: %+v", custody)
				}
				apitest.WantStatus(t, "select the architect's plan under the team's grant", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
					map[string]any{"source": "default", "generation": 1, "plan_attempt": custody.Attempt, "architect_session": "session-architect",
						"tasks": []map[string]any{{"id": "work", "role": "implementer"}, apitest.GraphTester("check", "work")}}), http.StatusOK)
			} else {
				rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			}
			worker := rig.Worker(t, "session-0123456789abcdef")
			attempt := rig.Take(t, "work", team)
			binding := uuid.NewString()
			apitest.WantStatus(t, "confirm the launch on the issue's pull request", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
				"repository": repo, "pull_request": number, "revision": apitest.TaskWorkflowHead, "readiness_revision": rig.LaunchRevision(t, attempt),
			}), http.StatusOK)
			path := "/runs/" + attempt + "/launches/1?task=work"
			asDaemon := func() *httptest.ResponseRecorder {
				request := rig.RequestFor(t, http.MethodGet, path, rig.Daemon, nil)
				request.Header.Set("X-Dispatch-Task-Session", worker.Token)
				request.Header.Set("X-Dispatch-Task-Team", team)
				request.Header.Set("X-Dispatch-Task-Binding", binding)
				return rig.Serve(request)
			}
			apitest.WantStatus(t, "the bound worker receives its launch before the stop", rig.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)
			apitest.WantStatus(t, "the daemon's first-assignment check passes before the stop", asDaemon(), http.StatusOK)

			var teamIssue string
			if err := pool.QueryRow(ctx, `select coalesce(task->>'team_issue', '') from workflow_task_attempts
				where issue_key = $1 and id = $2::uuid`, issue, attempt).Scan(&teamIssue); err != nil {
				t.Fatalf("read the attempt's team issue: %v", err)
			}
			if want := map[bool]string{true: issue, false: ""}[route.grant]; teamIssue != want {
				t.Fatalf("premise: the attempt names team issue %q, want %q", teamIssue, want)
			}

			if route.confirm {
				var prior string
				if err := pool.QueryRow(ctx, "select status from issues where key = $1", issue).Scan(&prior); err != nil || prior != "todo" {
					t.Fatalf("premise: the bound issue stands in Todo before the stop, got %q (%v)", prior, err)
				}
			}
			apitest.SetIssueStatus(t, rig.Handler, issue, "backlog")
			stopSeq := apitest.LastIssueSeq(t, rig.Database, issue)
			apitest.RecordMerge(t, rig.Database, repo, number, issue, "main")
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
			var status string
			var started int
			if err := pool.QueryRow(ctx, `select status, (select count(*) from workflow_task_attempts a where a.issue_key = $1 and a.task_key <> '@plan')
				from issues where key = $1`, issue).Scan(&status, &started); err != nil {
				t.Fatalf("read the stopped issue: %v", err)
			}
			if !mergeRead(testserver.TourPerson("alice")) || status != "backlog" || started != 1 {
				t.Fatalf("before the resume Dispatch holds the protected merge %t, the issue is %s with %d work attempts; want the merge, backlog and the one attempt",
					mergeRead(testserver.TourPerson("alice")), status, started)
			}
			if route.confirm {
				apitest.WantStatus(t, "the session sets the displayed status to Todo",
					rig.Call(t, http.MethodPatch, "", worker, map[string]any{"status": "todo",
						"actor": map[string]string{"kind": "session", "id": worker.Token}}), http.StatusOK)
				apitest.WantStatus(t, "the old launch is held after only a session Todo", asDaemon(), http.StatusConflict)
				apitest.WantStatus(t, "the person confirms the stopped root's Todo",
					rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"status": "todo"}), http.StatusOK)
				var seq, provedStop int
				var eventID int64
				var actorKind, actorID, provedStatus string
				var statusChanged bool
				if err := pool.QueryRow(ctx, `select id, seq, actor->>'kind', actor->>'id', payload->>'status',
					coalesce((payload->>'todo_after_stop')::integer, 0), coalesce(payload->'changed' ? 'status', false)
					from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`,
					issue).Scan(&eventID, &seq, &actorKind, &actorID, &provedStatus, &provedStop, &statusChanged); err != nil ||
					seq <= stopSeq || actorKind != "user" || actorID != "alice" || provedStatus != "todo" || provedStop != stopSeq || statusChanged {
					t.Fatalf("the committed confirmation at %d is %s:%s %s with stop %d and status changed %t (%v), want user:alice Todo naming stop %d",
						seq, actorKind, actorID, provedStatus, provedStop, statusChanged, err, stopSeq)
				}
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, core.RunReportTarget{Issue: issue, Run: attempt}, 2, issue); err != nil {
					t.Fatalf("the real person Todo must allow a fresh launch: %v", err)
				}
				var newCutoff *int64
				if err := tx.QueryRow(ctx, `insert into workflow_run_launches
					(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
					values ($1, $2, 2, $2::uuid::text, 'task', 0, 2, 'replacement', gen_random_uuid())
					returning team_lifecycle_event_id`, issue, attempt).Scan(&newCutoff); err != nil ||
					newCutoff == nil || *newCutoff != eventID {
					t.Fatalf("a fresh binding's cutoff %v must name the committed person Todo event id %d: %v", newCutoff, eventID, err)
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("discard the probe's new launch: %v", err)
				}
			} else {
				for _, status := range route.resumed {
					apitest.SetIssueStatus(t, rig.Handler, issue, status)
				}
			}

			var cutoff *int64
			var stoppedAfter, resumed bool
			if err := pool.QueryRow(ctx, `select l.team_lifecycle_event_id,
					exists (select 1 from workflow_task_issue_lifecycle e
						where e.issue_key = $1 and e.stops_work and e.id > l.team_lifecycle_event_id),
					coalesce((select not e.stops_work from workflow_task_issue_lifecycle e
						where e.issue_key = $1 order by e.seq desc limit 1), false)
				from workflow_run_launches l where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1`,
				issue, attempt).Scan(&cutoff, &stoppedAfter, &resumed); err != nil {
				t.Fatalf("read the launch's lifecycle cutoff: %v", err)
			}
			if cutoff == nil || !stoppedAfter || !resumed {
				t.Fatalf("premise: cutoff %v, a stop after it %t, the last lifecycle event resumes work %t; want a cutoff, a stop after it and a resume",
					cutoff, stoppedAfter, resumed)
			}
			var held, open, grantHeld bool
			var attempts, launches int
			if err := pool.QueryRow(ctx, `select s.closed_at is null and not s.cancelled,
					(select not l.retired from workflow_run_launches l where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1),
					(select count(*) from workflow_task_attempts a where a.issue_key = $1 and a.task_key <> '@plan'),
					(select count(*) from workflow_run_launches l where l.issue_key = $1),
					exists (select 1 from workflow_task_slots p where p.issue_key = $1 and p.task_key = '@plan'
						and p.attempt is not null and p.closed_at is null and not p.cancelled)
				from workflow_task_slots s where s.issue_key = $1 and s.attempt = $2::uuid`, issue, attempt).Scan(&held, &open, &attempts, &launches, &grantHeld); err != nil ||
				!held || !open || attempts != 1 || launches != 1 || grantHeld != route.grant {
				t.Fatalf("premise: after the stop and resume the slot is held %t, the launch is open %t, %d work attempts, %d launches, the plan grant held %t (%v); "+
					"want the one held attempt, its one open launch and the plan grant held %t", held, open, attempts, launches, grantHeld, err, route.grant)
			}

			before := issueTaskRows(t, rig)
			for _, refused := range []*httptest.ResponseRecorder{
				apitest.WantStatus(t, "the bound worker cannot receive a launch its issue stopped after binding",
					rig.Call(t, http.MethodGet, path, worker, nil), http.StatusConflict),
				apitest.WantStatus(t, "the daemon's first-assignment check refuses a launch its issue stopped after binding",
					asDaemon(), http.StatusConflict),
			} {
				if code, _ := testserver.RefusalOf(t, refused); code != apicode.RunReportConflict.Name() {
					t.Fatalf("the launch after the stop was refused with %q, want %s", code, apicode.RunReportConflict.Name())
				}
			}
			if after := issueTaskRows(t, rig); after != before {
				t.Fatalf("the refused launch changed task rows:\nbefore %v\nafter  %v", before, after)
			}
			apitest.WantStatus(t, "publish the next architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
				"holders": []map[string]any{{"role": "architect", "session": "session-architect-next"}},
			}), http.StatusOK)
			if !mergeRead(rig.Worker(t, "session-architect-next")) {
				t.Fatal("the next architect does not read the merge that landed while the issue was stopped")
			}
		})
	}
}

// TestACancelledCloseAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueReopens holds a native
// task's bound launch across a cancelled close of its issue and a reopen. The managing parent's
// architect closes the issue with a reason, a cancellation that is no fold, so the attempt is not
// revoked and the slot keeps it. A person then reopens the issue to testing, a move that writes no
// lifecycle row. After the reopen the issue is open, no lifecycle row but the cancelled close stops
// work, the binding keeps its cutoff below that close, and the attempt names no team issue. Only
// the cancelled close that came after the binding is left to refuse the launch, and it does: the
// bound worker cannot receive that launch, and the refusal changes no slot, attempt or launch row.
func TestACancelledCloseAfterALaunchIsBoundRefusesThatLaunchAfterTheIssueReopens(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	ctx, pool, issue := t.Context(), rig.Database.Pool, rig.Issue.Key
	apitest.WantStatus(t, "move the issue to testing", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"status": "testing"}), http.StatusOK)
	_, cancel, reopen := cancelThroughParent(t, rig, "testing")

	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-cancelled-close-worker")
	attempt := rig.Take(t, "work", team)
	rig.Confirm(t, attempt, team, worker)
	path := "/runs/" + attempt + "/launches/1?task=work"
	apitest.WantStatus(t, "the bound worker receives its launch before the close", rig.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)
	var teamIssue string
	if err := pool.QueryRow(ctx, `select coalesce(task->>'team_issue', '') from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, issue, attempt).Scan(&teamIssue); err != nil || teamIssue != "" {
		t.Fatalf("the native attempt names team issue %q (%v), want none: the team check would then read the team's own status", teamIssue, err)
	}

	cancel()
	reopen()

	var cutoff *int64
	var open, cancelledAfter, otherStopAfter, unstopped bool
	if err := pool.QueryRow(ctx, `with lifecycle as (
			select id, seq, stops_work from workflow_task_issue_lifecycle where issue_key = $1
			union all
			select id, seq, true from events where issue_key = $1 and type = 'issue.stopped'
		)
		select l.team_lifecycle_event_id,
			(select i.closed_at is null from issues i where i.key = $1),
			exists (select 1 from events e where e.issue_key = $1 and e.type = 'issue.closed'
				and e.payload #>> '{close,disposition}' = 'cancelled' and e.id > l.team_lifecycle_event_id),
			exists (select 1 from lifecycle where stops_work and id > l.team_lifecycle_event_id),
			coalesce((select not stops_work from lifecycle order by seq desc limit 1), true)
		from workflow_run_launches l where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1`,
		issue, attempt).Scan(&cutoff, &open, &cancelledAfter, &otherStopAfter, &unstopped); err != nil {
		t.Fatalf("read the launch's lifecycle cutoff: %v", err)
	}
	if cutoff == nil || !open || !cancelledAfter || otherStopAfter || !unstopped {
		t.Fatalf("premise: cutoff %v, the issue open %t, a cancelled close after the cutoff %t, another stop after it %t, "+
			"no lifecycle row but the cancelled close stops work %t; want a cutoff, an open issue, the cancelled close after the cutoff, "+
			"no other stop after it and no other row that stops work", cutoff, open, cancelledAfter, otherStopAfter, unstopped)
	}
	var held, launchOpen, revoked bool
	var attempts, launches int
	if err := pool.QueryRow(ctx, `select s.closed_at is null and not s.cancelled,
			(select not l.retired from workflow_run_launches l where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = 1),
			(select a.task->'revoked_by_fold' is not distinct from 'true'::jsonb from workflow_task_attempts a
				where a.issue_key = $1 and a.id = $2::uuid),
			(select count(*) from workflow_task_attempts a where a.issue_key = $1),
			(select count(*) from workflow_run_launches l where l.issue_key = $1)
		from workflow_task_slots s where s.issue_key = $1 and s.attempt = $2::uuid`, issue, attempt).Scan(&held, &launchOpen, &revoked, &attempts, &launches); err != nil ||
		!held || !launchOpen || revoked || attempts != 1 || launches != 1 {
		t.Fatalf("premise: after the cancelled close and reopen the slot is held %t, the launch is open %t, the attempt is revoked %t, "+
			"%d attempts and %d launches (%v); want the one held, unrevoked attempt and its one open launch", held, launchOpen, revoked, attempts, launches, err)
	}

	before := issueTaskRows(t, rig)
	refused := apitest.WantStatus(t, "the bound worker cannot receive a launch its issue cancelled after binding",
		rig.Call(t, http.MethodGet, path, worker, nil), http.StatusConflict)
	if code, _ := testserver.RefusalOf(t, refused); code != apicode.RunReportConflict.Name() {
		t.Fatalf("the launch after the cancelled close was refused with %q, want %s", code, apicode.RunReportConflict.Name())
	}
	if after := issueTaskRows(t, rig); after != before {
		t.Fatalf("the refused launch changed task rows:\nbefore %v\nafter  %v", before, after)
	}
}

func issueTaskRows(t *testing.T, rig testserver.TaskWorkflowRig) [3]string {
	t.Helper()
	var got [3]string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		coalesce((select jsonb_agg(to_jsonb(s) order by to_jsonb(s)::text) from workflow_task_slots s where s.issue_key = $1), '[]')::text,
		coalesce((select jsonb_agg(to_jsonb(a) order by to_jsonb(a)::text) from workflow_task_attempts a where a.issue_key = $1), '[]')::text,
		coalesce((select jsonb_agg(to_jsonb(l) order by to_jsonb(l)::text) from workflow_run_launches l where l.issue_key = $1), '[]')::text`,
		rig.Issue.Key).Scan(&got[0], &got[1], &got[2]); err != nil {
		t.Fatalf("read the issue's slot, attempt and launch rows: %v", err)
	}
	return got
}
