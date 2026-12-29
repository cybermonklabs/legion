package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestFoldedIssueKeepsConfirmedGeneratedRetroReportOnlyAsHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, disposition, receiptState string
		wantAuthority                   int
		reopen, resume                  bool
	}{
		{"ordinary close", model.IssueCloseOrdinary, report.Accepted, http.StatusOK, false, false},
		{"folded close", model.IssueCloseCancelled, report.Historical, http.StatusConflict, false, false},
		{"reopened before release", model.IssueCloseCancelled, report.Historical, http.StatusConflict, true, false},
		{"DIAG reopened to todo before release", model.IssueCloseCancelled, report.Historical, http.StatusConflict, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
			project := legionProjectOf(f.issue.Key)
			parent := decodeBody[tourIssue](t, wantStatus(t, "create the Legion parent",
				dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "title": "The parent takes over the work", "labels": []string{"legion"}, "force": true,
				}, "alice"), http.StatusCreated))
			person := tourPerson("alice")
			wantStatus(t, "attach the verifying child to its parent", f.call(t, http.MethodPatch, "", person,
				map[string]any{"parent": parent.Key, "status": "testing"}), http.StatusOK)
			architect := f.worker(t, "session-parent-fold-architect")
			parentRig := f.taskWorkflowRig
			parentRig.issue = parent
			wantStatus(t, "the daemon publishes the parent's proven architect",
				parentRig.call(t, http.MethodPut, "/role-holder-session-set", f.daemon, map[string]any{
					"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}},
				}), http.StatusOK)
			setDefaultRepository(t, f.handler, project, settlementRepo)
			seedExec(t, f.database, "attribute the source pull to the child", `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key)
			verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)

			join := f.take(t, "join", f.team)
			f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-fold-retro-reviewer")
			f.reportReview(t, review, f.confirmAt(t, review, reviewer, taskWorkflowHead), reviewer, "pass")
			generated := generatedRoleSlots(f.workflow(t), "join", "review")
			index := slices.IndexFunc(generated, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" && slot.Ready })
			if index < 0 {
				t.Fatalf("the reviewed source produced no ready generated retro: %+v", generated)
			}
			slot := generated[index]
			takePath := "/tasks/" + url.PathEscape(slot.Key) + "/take"
			take := takeTaskBody(f.team, uuid.NewString(), slot.ReadinessRevision)
			grant := decodeBody[workflowstore.TaskGrant](t, wantStatus(t, "take the generated retro",
				f.call(t, http.MethodPost, takePath, f.daemon, take), http.StatusOK))
			if grant.Attempt == "" || grant.Task != slot.Key || grant.TeamRun != f.team {
				t.Fatalf("take granted %+v, want the generated retro %s for %s", grant, slot.Key, f.team)
			}
			worker := f.worker(t, "session-fold-retro-worker")
			binding := f.confirmAt(t, grant.Attempt, worker, taskWorkflowHead)
			before := f.workflow(t)
			confirmed := taskAttemptIn(t, before, grant.Attempt)
			if launch := confirmed.LatestLaunch(); !before.Open || !confirmed.Current || confirmed.Report != nil ||
				launch == nil || launch.Session != worker.Token || launch.Retired || len(confirmed.Launches) != 1 {
				t.Fatalf("before close, want the open child's bound generated retro: %+v", confirmed)
			}
			runPath := "/runs/" + grant.Attempt
			launchEligibility := func() *httptest.ResponseRecorder {
				request := f.requestFor(t, http.MethodGet, runPath+"/launches/1?task="+url.QueryEscape(slot.Key), f.daemon, nil)
				request.Header.Set("X-Dispatch-Task-Session", worker.Token)
				request.Header.Set("X-Dispatch-Task-Team", f.team)
				request.Header.Set("X-Dispatch-Task-Binding", binding)
				return f.serve(request)
			}
			wantStatus(t, "the confirmed launch is eligible before close", launchEligibility(), http.StatusOK)

			if tc.disposition == model.IssueCloseCancelled {
				wantStatus(t, "the proven parent architect folds the child", f.call(t, http.MethodPatch, "", architect, map[string]any{
					"status": "done", "folded_into": parent.Key, "fold_reason": "The parent takes over the work.", "expected_sequence": before.Revision,
				}), http.StatusOK)
			} else {
				wantStatus(t, "a person closes the child ordinarily", f.call(t, http.MethodPatch, "", person,
					map[string]any{"status": "done"}), http.StatusOK)
			}
			state := decodeBody[issueCloseState](t, wantStatus(t, "read the actual close disposition",
				f.call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
			if state.State != "closed" || state.Disposition == nil || *state.Disposition != tc.disposition {
				t.Fatalf("close receipt = %+v, want closed with disposition %s", state, tc.disposition)
			}

			if tc.reopen {
				reopenTo := "testing"
				if tc.resume {
					reopenTo = "todo"
				}
				wantStatus(t, "reopen the folded child before releasing its retro", f.call(t, http.MethodPatch, "", person,
					map[string]any{"status": reopenTo}), http.StatusOK)
			}
			workflow := f.workflow(t)
			held := taskSlotIn(t, workflow, slot.ID)
			if tc.reopen {
				attempt := taskAttemptIn(t, workflow, grant.Attempt)
				if !workflow.Open || held.Attempt != grant.Attempt || held.ClosedAt != nil || held.Cancelled ||
					!reflect.DeepEqual(attempt.LatestLaunch(), confirmed.LatestLaunch()) {
					t.Fatalf("reopen must leave the original unreleased retro and launch in place: slot=%+v attempt=%+v", held, attempt)
				}
			}
			if held.Attempt != grant.Attempt || held.LaunchReady != (tc.wantAuthority == http.StatusOK) {
				t.Errorf("after %s, the original retro has launch_ready=%t, want %t with the same attempt: %+v",
					tc.name, held.LaunchReady, tc.wantAuthority == http.StatusOK, held)
			}
			if held.ReleaseRequired != (tc.disposition == model.IssueCloseCancelled) {
				t.Errorf("after %s, release_required = %t for the original retro", tc.name, held.ReleaseRequired)
			}
			if !taskAttemptIn(t, workflow, join).PassStands || !taskAttemptIn(t, workflow, review).PassStands {
				t.Errorf("after %s, the source or reviewer lost its previously earned pass", tc.name)
			}
			renewed := f.call(t, http.MethodPost, takePath, f.daemon, take)
			if renewed.Code != tc.wantAuthority || tc.wantAuthority == http.StatusConflict && responseCode(t, renewed) != "RUN_REPORT_CONFLICT" {
				t.Errorf("after %s, replay of the original take answered %d %s, want %d", tc.name, renewed.Code, renewed.Body, tc.wantAuthority)
			} else if tc.wantAuthority == http.StatusOK && decodeBody[workflowstore.TaskGrant](t, renewed) != grant {
				t.Errorf("ordinary close changed the replayed grant: %s", renewed.Body)
			}
			if eligibility := launchEligibility(); eligibility.Code != tc.wantAuthority ||
				tc.wantAuthority == http.StatusConflict && responseCode(t, eligibility) != "RUN_REPORT_CONFLICT" {
				t.Errorf("after %s, the confirmed launch's eligibility answered %d %s, want %d", tc.name, eligibility.Code, eligibility.Body, tc.wantAuthority)
			}
			if tc.reopen {
				wantStatus(t, "reject the old worker's direct launch eligibility lookup",
					f.call(t, http.MethodGet, runPath+"/launches/1?task="+url.QueryEscape(slot.Key), worker, nil), http.StatusConflict)
				wantStatus(t, "reject confirmation of the old exact launch", f.call(t, http.MethodPut, runPath+"/launches/1",
					f.daemon, report.Binding{TeamRun: f.team, Session: worker.Token, BindingID: binding, AgentKey: worker.Token,
						Repository: settlementRepo, PullRequest: settlementPull, Revision: taskWorkflowHead, ReadinessRevision: held.ReadinessRevision}),
					http.StatusConflict)
				wantStatus(t, "require release before another take of the same task", f.call(t, http.MethodPost, takePath,
					f.daemon, takeTaskBody(f.team, uuid.NewString(), held.ReadinessRevision)), http.StatusConflict)
			}

			rating, reason := 4, "The plan covered the remaining work."
			facts := report.Facts{Summary: "Retro finished after the child closed", Verdict: "pass", Rating: &rating, RatingReason: &reason}
			accepted := f.eventCount(t, f.issue.Key, report.Event)
			first := decodeBody[report.Receipt](t, wantStatus(t, "record the exact late retro report",
				f.submit(t, grant.Attempt, binding, worker, facts), http.StatusOK))
			if first.Status != tc.receiptState || first.ID == "" || first.Run != grant.Attempt || first.Launch != 1 ||
				first.Session != worker.Token || !first.Facts.SameAs(facts) {
				t.Errorf("after %s, the exact report returned %+v, want a %s receipt with its original facts", tc.name, first, tc.receiptState)
			}
			attempt := taskAttemptIn(t, f.workflow(t), grant.Attempt)
			if tc.receiptState == report.Accepted {
				if attempt.Report == nil || attempt.Report.ID != first.ID || !attempt.PassStands {
					t.Errorf("ordinary close lost the retro's accepted passing report: %+v", attempt)
				}
				return
			}
			if attempt.Report != nil || attempt.PassStands || attempt.Decision != "" {
				t.Errorf("folded retro acquired a current report or decision: %+v", attempt)
			}
			for _, response := range []*httptest.ResponseRecorder{
				f.submit(t, grant.Attempt, binding, worker, facts),
				f.call(t, http.MethodGet, runPath+"/reports/"+first.ID, worker, nil),
			} {
				receipt := decodeBody[report.Receipt](t, wantStatus(t, "replay or reload the late receipt", response, http.StatusOK))
				if !reflect.DeepEqual(receipt, first) {
					t.Errorf("reading the late receipt changed it from %+v to %+v", first, receipt)
				}
			}
			changed := facts
			changed.Summary = "A different report from the same launch"
			wantStatus(t, "refuse a changed historical retry", f.submit(t, grant.Attempt, binding, worker, changed), http.StatusConflict)
			if n := countRows(t, f.database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, f.issue.Key, grant.Attempt); n != 1 {
				t.Errorf("the historical submission and exact replay wrote %d receipts, want one", n)
			}
			if got := f.eventCount(t, f.issue.Key, report.Event); got != accepted {
				t.Errorf("the historical submission and exact replay emitted %d current report events, want zero", got-accepted)
			}
			if tc.reopen {
				releasePath := "/tasks/" + url.PathEscape(slot.Key) + "/release"
				release := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the exact old retro grant",
					f.call(t, http.MethodPost, releasePath+"/close", f.daemon,
						map[string]string{"team_run": f.team, "attempt": grant.Attempt}), http.StatusOK))
				if release.Task != slot.Key || release.ClosedAt == nil || release.ReleaseID == "" ||
					!slices.Equal(release.Launches, []workflowstore.LaunchEnd{{Attempt: grant.Attempt, Number: 1}}) {
					t.Fatalf("release closed %+v, want the original confirmed launch", release)
				}
				waiting := taskSlotIn(t, f.workflow(t), slot.ID)
				if waiting.Attempt != grant.Attempt || !waiting.ReleaseRequired || waiting.ClosedAt == nil {
					t.Fatalf("release close must keep the original attempt visible until open: %+v", waiting)
				}
				wantStatus(t, "open the grant after proving its old process ended", f.call(t, http.MethodPost,
					releasePath+"/open", person, map[string]any{
						"team_run": f.team, "release_id": release.ReleaseID, "ended": release.Launches, "verified_team_stop": true,
					}), http.StatusOK)
				ready := taskSlotIn(t, f.workflow(t), slot.ID)
				if ready.Attempt != "" || ready.ReleaseRequired || !ready.Ready {
					t.Fatalf("the released slot must accept a replacement: %+v", ready)
				}
				replacement := decodeBody[workflowstore.TaskGrant](t, wantStatus(t, "take a replacement for the same retro",
					f.call(t, http.MethodPost, takePath, f.daemon, takeTaskBody(f.team, uuid.NewString(), ready.ReadinessRevision)), http.StatusOK))
				if replacement.Attempt == "" || replacement.Attempt == grant.Attempt || replacement.Task != grant.Task {
					t.Fatalf("replacement = %+v, want a new attempt for the same task as %+v", replacement, grant)
				}
				replacementWorker := f.worker(t, "session-replacement-fold-retro")
				diagFoldRetroState(t, f, replacement.Attempt)
				replacementBinding := f.confirmAt(t, replacement.Attempt, replacementWorker, taskWorkflowHead)
				f.reportFor(t, replacement.Attempt, replacementBinding, replacementWorker, facts)
				if after := taskAttemptIn(t, f.workflow(t), replacement.Attempt); !after.PassStands {
					t.Fatalf("replacement retro could not earn a standing pass: %+v", after)
				}
				replayed := decodeBody[report.Receipt](t, wantStatus(t, "replay the old historical report after replacement",
					f.submit(t, grant.Attempt, binding, worker, facts), http.StatusOK))
				if !reflect.DeepEqual(replayed, first) {
					t.Fatalf("replacement changed the old historical receipt from %+v to %+v", first, replayed)
				}
			}
		})
	}
}

// diagFoldRetroState logs, before the replacement confirm, the two conditions that could refuse
// it: requireUnstoppedTaskLaunch's eligibility, and the verified-repository proof of the pull.
func diagFoldRetroState(t *testing.T, f taskSettlementFixture, attempt string) {
	t.Helper()
	ctx := t.Context()
	pool := f.database.Pool
	var teamIssue string
	if err := pool.QueryRow(ctx, `select coalesce(nullif(task->>'team_issue', ''), issue_key) from workflow_task_attempts
		where issue_key = $1 and id = $2::uuid`, f.issue.Key, attempt).Scan(&teamIssue); err != nil {
		t.Logf("DIAG team issue: %v", err)
		return
	}
	var eligible bool
	if err := pool.QueryRow(ctx, `
		with lifecycle as (
			select id, seq, stops_work from workflow_task_issue_lifecycle where issue_key = $4
			union all
			select id, seq, true from events where issue_key = $4 and
				(type = 'issue.stopped' or type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled')
		)
		select (team.closed_at is not null or coalesce((select not stops_work from lifecycle order by seq desc limit 1), true))
			and (l.launch is null or (l.team_lifecycle_event_id is not null
				and not exists (select 1 from lifecycle where stops_work and id > l.team_lifecycle_event_id)))
		from issues team left join workflow_run_launches l on l.issue_key = $1 and l.run_id = $2::uuid and l.launch = $3
		where team.key = $4`, f.issue.Key, attempt, 1, teamIssue).Scan(&eligible); err != nil {
		t.Logf("DIAG eligibility: %v", err)
	}
	var status string
	var closed bool
	if err := pool.QueryRow(ctx, `select status, closed_at is not null from issues where key = $1`, teamIssue).Scan(&status, &closed); err != nil {
		t.Logf("DIAG team status: %v", err)
	}
	t.Logf("DIAG team issue %s status=%s closed=%t requireUnstoppedTaskLaunch-eligible=%t", teamIssue, status, closed, eligible)
	rows, err := pool.Query(ctx, `
		select 'lifecycle view', id, seq, stops_work from workflow_task_issue_lifecycle where issue_key = $1
		union all
		select type, id, seq, true from events where issue_key = $1 and
			(type = 'issue.stopped' or type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled')
		order by 3 desc limit 4`, teamIssue)
	if err != nil {
		t.Logf("DIAG lifecycle: %v", err)
	} else {
		for rows.Next() {
			var source string
			var id, seq int64
			var stops bool
			if err := rows.Scan(&source, &id, &seq, &stops); err != nil {
				t.Logf("DIAG lifecycle row: %v", err)
				break
			}
			t.Logf("DIAG lifecycle %s id=%d seq=%d stops_work=%t", source, id, seq, stops)
		}
		rows.Close()
	}
	var headSHA, verifiedRepo, verifiedSHA string
	var sameSHA, sameAt, inRepo bool
	if err := pool.QueryRow(ctx, `select head_sha, coalesce(verified_head_repository, ''), coalesce(verified_repository_head_sha, ''),
			coalesce(verified_repository_head_sha = head_sha, false), coalesce(verified_repository_event_at = event_at, false),
			coalesce(lower(verified_head_repository) = lower(repo), false)
		from pull_request_heads where repo = $1 and number = $2`, settlementRepo, settlementPull).
		Scan(&headSHA, &verifiedRepo, &verifiedSHA, &sameSHA, &sameAt, &inRepo); err != nil {
		t.Logf("DIAG pull head: %v", err)
	}
	t.Logf("DIAG pull %s#%d head=%s verified_repo=%q verified_sha=%s same_sha=%t same_event_at=%t in_repo=%t",
		settlementRepo, settlementPull, headSHA, verifiedRepo, verifiedSHA, sameSHA, sameAt, inRepo)
}
