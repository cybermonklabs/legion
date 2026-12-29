package api

import (
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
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
		hidden             bool
		state              string
		want               int
	}{
		{name: "report-only-verified", verified: true, state: "open", want: 1},
		{name: "report-only-unverified", state: "open"},
		{name: "plan-and-report", verified: true, bound: true, state: "open", want: 1},
		{name: "report-only-hidden", verified: true, hidden: true, state: "open", want: 1},
		{name: "plan-and-report-hidden", verified: true, bound: true, hidden: true, state: "open", want: 1},
		{name: "plan-before-first-report", verified: true, bound: true, cancelBeforeReport: true, state: "open", want: 1},
		{name: "report-only-closed", verified: true, state: "closed"},
		{name: "report-only-merged", verified: true, state: "merged"},
		{name: "plan-and-report-closed", verified: true, bound: true, state: "closed"},
		{name: "plan-and-report-merged", verified: true, bound: true, state: "merged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const pull = 73
			rig := newTaskWorkflowRig(t)
			rig.serveTaskPullIdentity(dispositionRepo, pull)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), dispositionRepo)
			const prior = ":::plan_task{#obsolete}\nImplement the original work.\n:::\n\n"
			const keep = ":::plan_task{#keeper}\nReview the remaining work.\n:::\n"
			const reason = "A different implementation supersedes this work."
			body := "Task `obsolete` was cancelled. Its obsolete pull request https://github.com/acme/widgets/pull/73 is still open for its owner to close. Reason: " + reason
			sight := watchPullSight(t, rig.database)
			if tc.hidden {
				sight.hide(pullName(dispositionRepo, pull))
				body = "Task `obsolete` was cancelled. Its obsolete pull request is still open for its owner to close. Reason: " + reason
			}
			doc := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", prior+keep, keep)
			plan := "/plans/" + uuid.NewString()
			obsolete := map[string]any{"id": "obsolete", "role": "implementer", "repository": dispositionRepo, "merges": false}
			keeper := map[string]any{"id": "keeper", "role": "reviewer"}
			writeHead(t, rig.database, dispositionRepo, pull, taskWorkflowHead, "open", rig.issue.Key)
			seedExec(t, rig.database, "attribute the open pull to the issue", `
				update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, dispositionRepo, pull, rig.issue.Key)
			if tc.verified {
				verifyFixturePullRepository(t, rig.database, dispositionRepo, pull)
			}
			if tc.bound {
				obsolete["pull_request"] = pull
			}
			wantStatus(t, "select the original work", rig.call(t, http.MethodPut, plan, rig.daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 1, "tasks": []map[string]any{obsolete, keeper},
			}), http.StatusOK)

			// The architect of the original work is replaced before the owner cancels it.
			setArchitect := func(name string) {
				t.Helper()
				architect := rig.worker(t, name)
				wantStatus(t, "record the issue's architect "+name, rig.call(t, http.MethodPut, "/role-holder-session-set", rig.daemon,
					map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect.Token}}}), http.StatusOK)
			}
			setArchitect("session-former-pull-architect")

			before, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			slot := taskSlotIn(t, *before, "obsolete")
			var bound bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select exists (select from workflow_task_pull_requests
				where issue_key = $1 and task_key = $2 and repo = $3 and number = $4)`,
				rig.issue.Key, slot.Key, dispositionRepo, pull).Scan(&bound); err != nil || bound != tc.bound {
				t.Fatalf("plan bound the pull request: got %t, want %t (%v)", bound, tc.bound, err)
			}
			team := uuid.NewString()
			attempt := takeDispositionTask(t, rig, slot, team)
			worker := rig.worker(t, "session-obsolete-pull-worker")
			binding := uuid.NewString()
			launch := report.Binding{TeamRun: team, Session: worker.Token, BindingID: binding,
				Repository: dispositionRepo, Revision: taskWorkflowHead, ReadinessRevision: rig.launchRevision(t, attempt)}
			if tc.bound {
				launch.PullRequest = pull
			}
			confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the producing worker",
				rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, launch), http.StatusOK))
			if tc.bound {
				placement := confirmed.Placement
				if placement == nil || placement.Repository != dispositionRepo || placement.PullRequest != pull || placement.Revision != taskWorkflowHead {
					t.Fatalf("the confirmed launch has placement %+v, want %s#%d at %s", placement, dispositionRepo, pull, taskWorkflowHead)
				}
			}
			facts := report.Facts{Summary: "The implementation has an open pull request.", Verdict: "pass", Commit: taskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: dispositionRepo, Number: pull}, Body: "{}"}
			if !tc.cancelBeforeReport {
				receipt := decodeBody[report.Receipt](t, wantStatus(t, "record the worker's named pull request",
					rig.submit(t, attempt, binding, worker, facts), http.StatusOK))
				if receipt.Status != report.Accepted || receipt.PullRequest == nil || *receipt.PullRequest != *facts.PullRequest {
					t.Fatalf("the report did not record the named pull request: %+v", receipt)
				}
			}
			if tc.state != "open" {
				writeHead(t, rig.database, dispositionRepo, pull, taskWorkflowHead, tc.state, rig.issue.Key)
				if tc.verified {
					verifyFixturePullRepository(t, rig.database, dispositionRepo, pull)
				}
			}
			head, err := workflowstore.ReadTaskPullHead(t.Context(), rig.database.Pool, dispositionRepo, pull)
			if err != nil || head.State != tc.state || head.Issue != rig.issue.Key || !head.AttributionComplete ||
				head.Head != taskWorkflowHead || (head.InRepository != nil && *head.InRepository) != tc.verified {
				t.Fatalf("the pull request has the wrong state or repository evidence: %+v (%v)", head, err)
			}
			const current = "session-current-pull-architect"
			setArchitect(current)

			const target = "session:" + current
			assertNotices := func(label string, want int) {
				t.Helper()
				var messages, addressed, issueEvents, intents int
				err := rig.database.Pool.QueryRow(t.Context(), `
					select count(*),
					       count(*) filter (where m.issue_key = $1 and m.target = $2 and m.body = $3),
					       (select count(*) from events e where e.type = 'message.created' and e.issue_key = $1
					        and e.payload->>'target' = $2 and e.payload->>'body' = $3),
					       (select count(distinct d.id) from delivery_intents i join messages d on d.id = i.post_id
					        where i.post_kind = 'message' and i.target = $2
					          and d.author->>'id' = 'dispatch-task-workflow' and d.body = $3)
					from messages m where m.author->>'id' = 'dispatch-task-workflow' and strpos(m.body, 'obsolete pull request') > 0`,
					rig.issue.Key, target, body).Scan(&messages, &addressed, &issueEvents, &intents)
				if err != nil || messages != want || addressed != want || issueEvents != want || intents != want {
					t.Fatalf("%s: obsolete pull notices total=%d, to %s=%d, on the issue feed=%d, queued for delivery=%d; want %d each of %q (%v)",
						label, messages, target, addressed, issueEvents, intents, want, body, err)
				}
			}
			closes := new(atomic.Int32)
			rig.github.answer(http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", dispositionRepo, pull), func(w http.ResponseWriter, _ *http.Request) {
				closes.Add(1)
				fmt.Fprintf(w, `{"number":%d,"state":"closed"}`, pull)
			})
			assertNotices("before cancellation", 0)
			const tag = "cancelled-pull-notice-archive"
			serveTaskArchiveTag(t, rig, dispositionRepo, tag, taskWorkflowHead)
			amendment := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []map[string]any{keeper},
				"cancellations": []map[string]string{{"task": "obsolete", "reason": reason}},
				"archives":      []workflowstore.TaskArchive{{Task: slot.Key, Repository: dispositionRepo, Tag: tag, Commit: taskWorkflowHead}},
			}
			first := wantStatus(t, "cancel the original work", rig.call(t, http.MethodPut, plan, rig.daemon, amendment), http.StatusOK).Body.String()
			if cancelled := taskSlotIn(t, *readTaskWorkflowOf(t, rig), "obsolete"); !cancelled.Cancelled || cancelled.Key != slot.Key ||
				cancelled.CancelReason == nil || *cancelled.CancelReason != reason {
				t.Fatalf("the original task was not cancelled with its reason: %+v", cancelled)
			}
			if tc.cancelBeforeReport {
				archived := taskSlotIn(t, *readTaskWorkflowOf(t, rig), "obsolete").Archive
				if archived == nil || archived.Tag != tag || archived.Commit != taskWorkflowHead || archived.Repository != dispositionRepo {
					t.Fatalf("the cancelled launch lost its verified remote archive: %+v", archived)
				}
				assertNotices("after archived cancellation and before the first report", tc.want)
				receipt := decodeBody[report.Receipt](t, wantStatus(t, "keep the cancelled launch's first report only as history",
					rig.submit(t, attempt, binding, worker, facts), http.StatusOK))
				if receipt.Status != report.Historical || !receipt.Facts.SameAs(facts) {
					t.Fatalf("the cancelled launch's report changed standing or lost facts: %+v", receipt)
				}
			}
			for _, label := range []string{"cancel the original work", "replay the same cancellation", "replay it again"} {
				if label != "cancel the original work" {
					if again := wantStatus(t, label, rig.call(t, http.MethodPut, plan, rig.daemon, amendment), http.StatusOK).Body.String(); again != first {
						t.Fatalf("%s answered %s, want the original answer %s", label, again, first)
					}
				}
				assertNotices(label, tc.want)
				after, err := workflowstore.ReadTaskPullHead(t.Context(), rig.database.Pool, dispositionRepo, pull)
				if err != nil || after.State != tc.state || after.Head != taskWorkflowHead || closes.Load() != 0 {
					t.Fatalf("%s changed the pull request instead of leaving it to its owner: %+v, %d pull writes (%v)",
						label, after, closes.Load(), err)
				}
			}
			sight.requireAsked(t, slices.Repeat([]string{pullName(dispositionRepo, pull)}, tc.want)...)
		})
	}
}

func readTaskWorkflowOf(t *testing.T, rig taskWorkflowRig) *workflowstore.TaskWorkflow {
	t.Helper()
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	return workflow
}
