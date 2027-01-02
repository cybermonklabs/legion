//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// R12 and v-work-disposition: when the owner cancels a task whose pull request
// is still open, Dispatch tells the issue's current architect once, through the
// real plan cancellation route, and leaves the close to the owner. A replay of
// the same cancellation sends nothing more. A closed or merged pull request is
// not obsolete work, so it gets no notice.
func TestCancelledTaskOpenPullNoticeGoesOnceToTheCurrentArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		verified           bool
		bound              bool
		cancelBeforeReport bool
		state              string
		want               int
	}{
		{name: "report-only-verified", verified: true, state: "open", want: 1},
		{name: "report-only-unverified", state: "open"},
		{name: "plan-and-report", verified: true, bound: true, state: "open", want: 1},
		{name: "plan-before-first-report", verified: true, bound: true, cancelBeforeReport: true, state: "open", want: 1},
		{name: "report-only-closed", verified: true, state: "closed"},
		{name: "report-only-merged", verified: true, state: "merged"},
		{name: "plan-and-report-closed", verified: true, bound: true, state: "closed"},
		{name: "plan-and-report-merged", verified: true, bound: true, state: "merged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const pull = 73
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeTaskPullIdentity(apitest.DispositionRepo, pull)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.DispositionRepo)
			const prior = ":::plan_task{#obsolete}\nImplement the original work.\n:::\n\n"
			const keep = ":::plan_task{#keeper}\nReview the remaining work.\n:::\n"
			const reason = "A different implementation supersedes this work."
			pullURL := fmt.Sprintf("https://github.com/%s/pull/%d", apitest.DispositionRepo, pull)
			doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", prior+keep, keep)
			plan := "/plans/" + uuid.NewString()
			obsolete := map[string]any{"id": "obsolete", "role": "implementer", "repository": apitest.DispositionRepo, "merges": false}
			keeper := map[string]any{"id": "keeper", "role": "reviewer"}
			apitest.WriteHead(t, rig.Database, apitest.DispositionRepo, pull, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
			apitest.SeedExec(t, rig.Database, "attribute the open pull to the issue", `
				update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, apitest.DispositionRepo, pull, rig.Issue.Key)
			if tc.verified {
				apitest.VerifyFixturePullRepository(t, rig.Database, apitest.DispositionRepo, pull)
			}
			if tc.bound {
				obsolete["pull_request"] = pull
			}
			apitest.WantStatus(t, "select the original work", rig.Call(t, http.MethodPut, plan, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 1, "tasks": []map[string]any{obsolete, keeper},
			}), http.StatusOK)

			// The architect of the original work is replaced before the owner cancels it.
			setArchitect := func(name string) {
				t.Helper()
				architect := rig.Worker(t, name)
				apitest.WantStatus(t, "record the issue's architect "+name, rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
					map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect.Token}}}), http.StatusOK)
			}
			setArchitect("session-former-pull-architect")

			before, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			slot := apitest.TaskSlotIn(t, *before, "obsolete")
			var bound bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select exists (select from workflow_task_pull_requests
				where issue_key = $1 and task_key = $2 and repo = $3 and number = $4)`,
				rig.Issue.Key, slot.Key, apitest.DispositionRepo, pull).Scan(&bound); err != nil || bound != tc.bound {
				t.Fatalf("plan bound the pull request: got %t, want %t (%v)", bound, tc.bound, err)
			}
			team := uuid.NewString()
			attempt := testserver.TakeDispositionTask(t, rig, slot, team)
			worker := rig.Worker(t, "session-obsolete-pull-worker")
			binding := uuid.NewString()
			launch := report.Binding{TeamRun: team, Session: worker.Token, BindingID: binding,
				Repository: apitest.DispositionRepo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: rig.LaunchRevision(t, attempt)}
			if tc.bound {
				launch.PullRequest = pull
			}
			confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the producing worker",
				rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, launch), http.StatusOK))
			if tc.bound {
				placement := confirmed.Placement
				if placement == nil || placement.Repository != apitest.DispositionRepo || placement.PullRequest != pull || placement.Revision != apitest.TaskWorkflowHead {
					t.Fatalf("the confirmed launch has placement %+v, want %s#%d at %s", placement, apitest.DispositionRepo, pull, apitest.TaskWorkflowHead)
				}
			}
			facts := report.Facts{Summary: "The implementation has an open pull request.", Verdict: "pass", Commit: apitest.TaskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: apitest.DispositionRepo, Number: pull}, Body: "{}"}
			if !tc.cancelBeforeReport {
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the worker's named pull request",
					rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
				if receipt.Status != report.Accepted || receipt.PullRequest == nil || *receipt.PullRequest != *facts.PullRequest {
					t.Fatalf("the report did not record the named pull request: %+v", receipt)
				}
			}
			if tc.state != "open" {
				apitest.WriteHead(t, rig.Database, apitest.DispositionRepo, pull, apitest.TaskWorkflowHead, tc.state, rig.Issue.Key)
				if tc.verified {
					apitest.VerifyFixturePullRepository(t, rig.Database, apitest.DispositionRepo, pull)
				}
			}
			head, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, apitest.DispositionRepo, pull)
			if err != nil || head.State != tc.state || head.Issue != rig.Issue.Key || !head.AttributionComplete ||
				head.Head != apitest.TaskWorkflowHead || (head.InRepository != nil && *head.InRepository) != tc.verified {
				t.Fatalf("the pull request has the wrong state or repository evidence: %+v (%v)", head, err)
			}
			const current = "session-current-pull-architect"
			setArchitect(current)

			const target = "session:" + current
			assertNotices := func(label string, want int) {
				t.Helper()
				var comments, addressed, issueEvents, intents int
				err := rig.Database.Pool.QueryRow(t.Context(), `
					select count(*),
					       count(*) filter (where c.issue_key = $1 and strpos(c.body, $3) > 0 and exists (
					         select 1 from comment_mentions m where m.comment_id = c.id and m.target = $2)),
					       (select count(*) from events e where e.type = 'comment.created' and e.issue_key = $1
					        and exists (select 1 from comment_mentions m where m.comment_id::text = e.payload->>'id' and m.target = $2)
					        and strpos(e.payload->>'body', $4) > 0),
					       (select count(distinct d.id) from delivery_intents i join comments d on d.id = i.post_id
					        where i.post_kind = 'comment' and i.target = $2
					          and d.author->>'id' = 'dispatch-task-workflow' and strpos(d.body, $4) > 0)
					from comments c where c.author->>'id' = 'dispatch-task-workflow' and strpos(c.body, $4) > 0`,
					rig.Issue.Key, target, reason, pullURL).Scan(&comments, &addressed, &issueEvents, &intents)
				if err != nil || comments != want || addressed != want || issueEvents != want || intents != want {
					t.Fatalf("%s: obsolete pull notices total=%d, to %s=%d, on the issue feed=%d, queued for delivery=%d; want %d each (%v)",
						label, comments, target, addressed, issueEvents, intents, want, err)
				}
			}
			closes := new(atomic.Int32)
			rig.Github.Answer(http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", apitest.DispositionRepo, pull), func(w http.ResponseWriter, _ *http.Request) {
				closes.Add(1)
				fmt.Fprintf(w, `{"number":%d,"state":"closed"}`, pull)
			})
			assertNotices("before cancellation", 0)
			const tag = "cancelled-pull-notice-archive"
			serveTaskArchiveTag(t, rig, apitest.DispositionRepo, tag, apitest.TaskWorkflowHead)
			amendment := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []map[string]any{keeper},
				"cancellations":         []map[string]string{{"task": "obsolete", "reason": reason}},
				"archives":              []workflowstore.TaskArchive{{Task: slot.Key, Repository: apitest.DispositionRepo, Tag: tag, Commit: apitest.TaskWorkflowHead}},
				"production_check_role": "tester",
			}
			first := apitest.WantStatus(t, "cancel the original work", rig.Call(t, http.MethodPut, plan, rig.Daemon, amendment), http.StatusOK).Body.String()
			if strings.Contains(first, "production_check_role") {
				t.Fatalf("the cancellation answer echoed the retired role: %s", first)
			}
			var legacyRole *string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select request_body->>'production_check_role'
				from workflow_plan_cancellation_answers where plan_id = $1 and plan_version = 2`,
				strings.TrimPrefix(plan, "/plans/")).Scan(&legacyRole); err != nil || legacyRole != nil {
				t.Fatalf("the cancellation stored the retired role: %v, %v", legacyRole, err)
			}
			apitest.SeedExec(t, rig.Database, "load the recorded body of a pre-upgrade cancellation", `update workflow_plan_cancellation_answers
				set request_body = jsonb_set(request_body, '{production_check_role}', '"tester"') where plan_id = $1 and plan_version = 2`,
				strings.TrimPrefix(plan, "/plans/"))
			if cancelled := apitest.TaskSlotIn(t, *readTaskWorkflowOf(t, rig), "obsolete"); !cancelled.Cancelled || cancelled.Key != slot.Key ||
				cancelled.CancelReason == nil || *cancelled.CancelReason != reason {
				t.Fatalf("the original task was not cancelled with its reason: %+v", cancelled)
			}
			if tc.cancelBeforeReport {
				archived := apitest.TaskSlotIn(t, *readTaskWorkflowOf(t, rig), "obsolete").Archive
				if archived == nil || archived.Tag != tag || archived.Commit != apitest.TaskWorkflowHead || archived.Repository != apitest.DispositionRepo {
					t.Fatalf("the cancelled launch lost its verified remote archive: %+v", archived)
				}
				assertNotices("after archived cancellation and before the first report", tc.want)
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep the cancelled launch's first report only as history",
					rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
				if receipt.Status != report.Historical || !receipt.Facts.SameAs(facts) {
					t.Fatalf("the cancelled launch's report changed standing or lost facts: %+v", receipt)
				}
			}
			for _, label := range []string{"cancel the original work", "replay the same cancellation", "replay it again"} {
				if label != "cancel the original work" {
					if again := apitest.WantStatus(t, label, rig.Call(t, http.MethodPut, plan, rig.Daemon, amendment), http.StatusOK).Body.String(); again != first {
						t.Fatalf("%s answered %s, want the original answer %s", label, again, first)
					}
					delete(amendment, "production_check_role")
				}
				assertNotices(label, tc.want)
				after, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, apitest.DispositionRepo, pull)
				if err != nil || after.State != tc.state || after.Head != apitest.TaskWorkflowHead || closes.Load() != 0 {
					t.Fatalf("%s changed the pull request instead of leaving it to its owner: %+v, %d pull writes (%v)",
						label, after, closes.Load(), err)
				}
			}
			changed := apitest.WithFields(amendment, map[string]any{"cancellations": []map[string]string{{"task": "obsolete", "reason": "A different reason"}}})
			apitest.WantStatus(t, "refuse a replay that changes the cancellation reason",
				rig.Call(t, http.MethodPut, plan, rig.Daemon, changed), http.StatusBadRequest)
		})
	}
}

func readTaskWorkflowOf(t *testing.T, rig testserver.TaskWorkflowRig) *workflowstore.TaskWorkflow {
	t.Helper()
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	return workflow
}
