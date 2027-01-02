//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
		resumed []string
	}{
		{name: "a selected local plan at todo", resumed: []string{"todo"}},
		{name: "an explicit plan grant at in_progress", grant: true, resumed: []string{"todo", "in_progress"}},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			ctx, pool, issue := t.Context(), rig.Database.Pool, rig.Issue.Key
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

			apitest.SetIssueStatus(t, rig.Handler, issue, "backlog")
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
			for _, status := range route.resumed {
				apitest.SetIssueStatus(t, rig.Handler, issue, status)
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

func TestVerifiedReopenRefusesThePreviousTaskLaunch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	team := uuid.NewString()
	worker := rig.Worker(t, "session-before-verified-close")
	attempt := rig.Take(t, "work", team)
	binding := rig.Confirm(t, attempt, team, worker)
	run := "/runs/" + attempt + "/launches/"
	path := run + "1?task=work"
	asDaemon := func() *httptest.ResponseRecorder {
		request := rig.RequestFor(t, http.MethodGet, path, rig.Daemon, nil)
		request.Header.Set("X-Dispatch-Task-Session", worker.Token)
		request.Header.Set("X-Dispatch-Task-Team", team)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		return rig.Serve(request)
	}
	apitest.WantStatus(t, "the bound worker gets its launch before the close", rig.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)
	apitest.WantStatus(t, "the daemon can assign the original launch", asDaemon(), http.StatusOK)

	restoreTaskIssueClose(t, rig, model.IssueCloseVerified)
	apitest.WantStatus(t, "the person reopens the verified close in Todo", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"status": "todo"}), http.StatusOK)

	before := issueTaskRows(t, rig)
	responses := []struct {
		name     string
		response *httptest.ResponseRecorder
	}{
		{"worker", rig.Call(t, http.MethodGet, path, worker, nil)},
		{"daemon", asDaemon()},
	}
	for _, caller := range responses {
		if caller.response.Code != http.StatusConflict || apitest.ResponseCode(t, caller.response) != "RUN_REPORT_CONFLICT" {
			t.Errorf("%s's old launch answered HTTP %d %s, want RUN_REPORT_CONFLICT", caller.name, caller.response.Code, caller.response.Body)
		}
	}
	if after := issueTaskRows(t, rig); after != before {
		t.Fatalf("the refused lookups changed task rows:\nbefore %v\nafter  %v", before, after)
	}

	apitest.WantStatus(t, "retire the old binding after its process stops",
		rig.Call(t, http.MethodDelete, run+"1?cancel=true", rig.Daemon, nil), http.StatusOK)
	replacement := rig.Worker(t, "session-after-verified-reopen")
	apitest.WantStatus(t, "bind a fresh launch after the verified reopen",
		rig.Call(t, http.MethodPut, run+"2"+apitest.DurableReportBind, rig.Daemon, map[string]any{
			"team_run": team, "session": replacement.Token, "binding_id": uuid.NewString(), "agent_key": replacement.Token,
			"readiness_revision": rig.LaunchRevision(t, attempt),
		}), http.StatusOK)
	apitest.WantStatus(t, "the replacement worker gets its launch",
		rig.Call(t, http.MethodGet, run+"2?task=work", replacement, nil), http.StatusOK)
}

func TestAVerifiedReopenFencesARetrospectiveBoundWhileClosed(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{model.IssueCloseVerified, model.IssueCloseOrdinary} {
		t.Run(disposition, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
			join := f.Take(t, "join", f.Team)
			f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			review := f.Take(t, "review", f.Team)
			reviewer := f.Worker(t, "session-retro-launch-reviewer")
			f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
			slots := generatedRoleSlots(f.Workflow(t), "join", "review")
			index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" && slot.Ready })
			if index < 0 {
				t.Fatalf("the reviewed work did not yield a ready retrospective: %+v", slots)
			}
			slot := slots[index]
			attempt := testserver.TakeGeneratedRolesTask(t, f, slot)
			reopen := func() {
				t.Helper()
				apitest.WantStatus(t, "a person reopens the closed issue", f.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
					map[string]string{"status": "todo"}), http.StatusOK)
			}
			if disposition == model.IssueCloseOrdinary {
				restoreTaskIssueClose(t, f.TaskWorkflowRig, model.IssueCloseVerified)
				reopen()
			}
			restoreTaskIssueClose(t, f.TaskWorkflowRig, disposition)
			worker := f.Worker(t, "session-bound-while-closed")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			path := "/runs/" + attempt + "/launches/1?task=" + url.QueryEscape(slot.Key)
			asDaemon := func() *httptest.ResponseRecorder {
				request := f.RequestFor(t, http.MethodGet, path, f.Daemon, nil)
				request.Header.Set("X-Dispatch-Task-Session", worker.Token)
				request.Header.Set("X-Dispatch-Task-Team", f.Team)
				request.Header.Set("X-Dispatch-Task-Binding", binding)
				return f.Serve(request)
			}
			apitest.WantStatus(t, "the worker can read the retrospective bound while closed", f.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)
			apitest.WantStatus(t, "the daemon can assign the retrospective bound while closed", asDaemon(), http.StatusOK)
			reopen()
			before := issueTaskRows(t, f.TaskWorkflowRig)
			for _, result := range []struct {
				caller   string
				response *httptest.ResponseRecorder
			}{{"worker", f.Call(t, http.MethodGet, path, worker, nil)}, {"daemon", asDaemon()}} {
				if disposition == model.IssueCloseVerified {
					if result.response.Code != http.StatusConflict || apitest.ResponseCode(t, result.response) != apicode.RunReportConflict.Name() {
						t.Errorf("%s's launch after the verified reopen answered HTTP %d %s, want RUN_REPORT_CONFLICT",
							result.caller, result.response.Code, result.response.Body)
					}
				} else {
					apitest.WantStatus(t, result.caller+" can use a binding newer than the verified reopen", result.response, http.StatusOK)
				}
			}
			if after := issueTaskRows(t, f.TaskWorkflowRig); after != before {
				t.Fatalf("reading the retrospective launch changed task custody:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

func restoreTaskIssueClose(t *testing.T, rig testserver.TaskWorkflowRig, disposition string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "restore the issue's close", `with closed as (
		insert into events (issue_key, seq, type, actor, payload, notify)
		select key, last_seq + 1, 'issue.closed', jsonb_build_object('kind', 'session', 'id', $2::text),
			jsonb_build_object('key', key, 'status', 'done', 'closed_at', now(),
				'close', jsonb_build_object('disposition', $3::text, 'request_id', gen_random_uuid())), false
		from issues where key = $1 returning seq
	) update issues set status = 'done', closed_at = now(), last_seq = closed.seq from closed where key = $1`, rig.Issue.Key, rig.Daemon.Token, disposition)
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
