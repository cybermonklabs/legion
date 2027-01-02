//go:build testhooks

package workflow_test

import (
	"cmp"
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
		renamed            string
		reusedOldName      bool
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
		{name: "plan-and-report-hidden", verified: true, bound: true, hidden: true, state: "open", want: 1},
		{name: "plan-before-first-report", verified: true, bound: true, cancelBeforeReport: true, state: "open", want: 1},
		{name: "renamed-plan-and-report", renamed: "acme/renamed-widgets", verified: true, bound: true, state: "open", want: 1},
		{name: "renamed-report-only", renamed: "acme/renamed-widgets", verified: true, state: "open", want: 1},
		{name: "renamed-closed-report-with-reused-old-name", renamed: "acme/renamed-widgets", reusedOldName: true, verified: true, state: "closed"},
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
			currentRepo := cmp.Or(tc.renamed, apitest.DispositionRepo)
			repositoryID, pullID := apitest.TestPullIDs(apitest.DispositionRepo, pull)
			pullURL := fmt.Sprintf("https://github.com/%s/pull/%d", currentRepo, pull)
			told := "pull request " + pullURL + " is still open"
			if tc.hidden {
				told = "Task `obsolete` was cancelled. Its pull request is still open on GitHub for its owner to close. " +
					"Dispatch does not name it here, because not everyone who can read this issue may see it. Reason: " + reason
			}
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
			if tc.renamed != "" && !tc.bound {
				apitest.SeedExec(t, rig.Database, "bind provider identity to the report-only observation", `
					update pull_request_heads set pull_repository_id = $3, pull_request_id = $4
					where repo = $1 and number = $2`, apitest.DispositionRepo, pull, repositoryID, pullID)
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
			if tc.renamed != "" && !tc.bound {
				facts.PullRequest.RepositoryID, facts.PullRequest.PullID = repositoryID, pullID
			}
			if !tc.cancelBeforeReport {
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the worker's named pull request",
					rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
				if receipt.Status != report.Accepted || receipt.PullRequest == nil || *receipt.PullRequest != *facts.PullRequest {
					t.Fatalf("the report did not record the named pull request: %+v", receipt)
				}
			}
			if tc.state != "open" && tc.renamed == "" {
				apitest.WriteHead(t, rig.Database, apitest.DispositionRepo, pull, apitest.TaskWorkflowHead, tc.state, rig.Issue.Key)
				if tc.verified {
					apitest.VerifyFixturePullRepository(t, rig.Database, apitest.DispositionRepo, pull)
				}
			}
			if tc.renamed != "" {
				apitest.WriteHead(t, rig.Database, currentRepo, pull, apitest.TaskWorkflowHead, tc.state, rig.Issue.Key)
				apitest.SeedExec(t, rig.Database, "record the original pull under the provider's current name", `
					update pull_request_heads set pull_repository_id = $3, pull_request_id = $4, attribution_complete = true,
						event_at = clock_timestamp(), checked_at = null where repo = $1 and number = $2`,
					currentRepo, pull, repositoryID, pullID)
				apitest.VerifyFixturePullRepository(t, rig.Database, currentRepo, pull)
			}
			if tc.reusedOldName {
				apitest.SeedExec(t, rig.Database, "attribute the replacement without linking it to the issue", `
					update pull_request_heads set pull_repository_id = $3, pull_request_id = $4, issue_key = null
					where repo = $1 and number = $2`, apitest.DispositionRepo, pull, repositoryID+1, pullID+1)
				apitest.VerifyFixturePullRepository(t, rig.Database, apitest.DispositionRepo, pull)
				replacement, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, apitest.DispositionRepo, pull)
				if err != nil || replacement.RepositoryID != repositoryID+1 || replacement.PullRequestID != pullID+1 ||
					replacement.State != "open" || replacement.Issue != "" || !replacement.AttributionComplete ||
					replacement.InRepository == nil || !*replacement.InRepository {
					t.Fatalf("old name does not identify the open replacement pull: %+v (%v)", replacement, err)
				}
			}
			head, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, currentRepo, pull)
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
					       count(*) filter (where strpos(c.body, $4) > 0 and exists (
					         select 1 from comment_mentions m where m.comment_id = c.id and m.target = $2)),
					       (select count(*) from events e where e.type = 'comment.created' and e.issue_key = $1
					        and exists (select 1 from comment_mentions m where m.comment_id::text = e.payload->>'id' and m.target = $2)
					        and strpos(e.payload->>'body', $4) > 0),
					       (select count(distinct d.id) from delivery_intents i join comments d on d.id = i.post_id
					        where i.post_kind = 'comment' and i.target = $2
					          and d.author->>'id' = 'dispatch-task-workflow' and strpos(d.body, $4) > 0)
					from comments c where c.issue_key = $1 and c.author->>'id' = 'dispatch-task-workflow'
					  and strpos(c.body, $3) > 0 and strpos(c.body, 'is still open ') > 0`,
					rig.Issue.Key, target, reason, told).Scan(&comments, &addressed, &issueEvents, &intents)
				if err != nil || comments != want || addressed != want || issueEvents != want || intents != want {
					t.Fatalf("%s: obsolete pull notices total=%d, to %s=%d, on the issue feed=%d, queued for delivery=%d; want %d each (%v)",
						label, comments, target, addressed, issueEvents, intents, want, err)
				}
			}
			closes := new(atomic.Int32)
			rig.Github.Answer(http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", currentRepo, pull), func(w http.ResponseWriter, _ *http.Request) {
				closes.Add(1)
				fmt.Fprintf(w, `{"number":%d,"state":"closed"}`, pull)
			})
			assertNotices("before cancellation", 0)
			if tc.hidden {
				linkPull(t, rig, concealedIssue(t, rig), pullURL)
			}
			const tag = "cancelled-pull-notice-archive"
			serveTaskArchiveTagForID(t, rig, currentRepo, tag, apitest.TaskWorkflowHead, repositoryID)
			if tc.bound {
				serveTaskArchivePullHead(rig, currentRepo, pull, repositoryID, pullID, head.Head)
			}
			amendment := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []map[string]any{keeper},
				"cancellations":         []map[string]string{{"task": "obsolete", "reason": reason}},
				"archives":              []workflowstore.TaskArchive{{Task: slot.Key, Repository: currentRepo, Tag: tag, Commit: apitest.TaskWorkflowHead}},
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
				after, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, currentRepo, pull)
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

func TestCancelledTaskPullNoticesKeepDistinctRepositoriesAcrossARename(t *testing.T) {
	t.Parallel()
	t.Run("identified-replacement", func(t *testing.T) {
		testCancelledTaskPullNoticeAcrossARename(t, false)
	})
	t.Run("legacy-reference", func(t *testing.T) {
		testCancelledTaskPullNoticeAcrossARename(t, true)
	})
}

func testCancelledTaskPullNoticeAcrossARename(t *testing.T, legacy bool) {
	t.Helper()
	const (
		pull        = 73
		oldRepo     = apitest.DispositionRepo
		renamedRepo = "acme/renamed-widgets"
		original    = "original"
		replacement = "replacement"
		architect   = "session-current-pull-architect"
		originalTag = "cancelled-original"
		newTag      = "cancelled-replacement"
	)
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeTaskPullIdentity(oldRepo, pull)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), oldRepo)
	repositoryID, pullID := apitest.TestPullIDs(oldRepo, pull)
	newRepositoryID, newPullID := repositoryID+1, pullID+1
	originalTask := map[string]any{"id": original, "role": "implementer", "repository": oldRepo, "pull_request": pull, "merges": false}
	replacementTask := map[string]any{"id": replacement, "role": "implementer", "repository": oldRepo, "merges": false}
	keeper := map[string]any{"id": "keeper", "role": "reviewer"}
	const keep = ":::plan_task{#keeper}\nReview the remaining work.\n:::\n"
	doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#original}\nImplement the original work.\n:::\n\n"+
			":::plan_task{#replacement workspace=\"worktree\"}\nImplement separate work.\n:::\n\n"+keep, keep)
	path := "/plans/" + uuid.NewString()
	apitest.WriteHead(t, rig.Database, oldRepo, pull, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, rig.Database, oldRepo, pull)
	apitest.WantStatus(t, "select the two producing tasks", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1, "tasks": []map[string]any{originalTask, replacementTask, keeper},
	}), http.StatusOK)
	workflow := readTaskWorkflowOf(t, rig)
	originalSlot := apitest.TaskSlotIn(t, *workflow, original)
	replacementSlot := apitest.TaskSlotIn(t, *workflow, replacement)
	architectCaller := rig.Worker(t, architect)
	apitest.WantStatus(t, "record the issue architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": architectCaller.Token}}}), http.StatusOK)

	// The original pull closes under the new name. The old name and number now
	// identify a separate open pull reported by the second task.
	apitest.WriteHead(t, rig.Database, renamedRepo, pull, apitest.TaskWorkflowHead, "closed", rig.Issue.Key)
	apitest.SeedExec(t, rig.Database, "identify original and replacement pulls", `
		update pull_request_heads
		set pull_repository_id = case when repo = $1 then $4::bigint else $6::bigint end,
		    pull_request_id = case when repo = $1 then $5::bigint else $7::bigint end,
		    attribution_complete = true, event_at = clock_timestamp(), checked_at = null
		where repo in ($1, $2) and number = $3`,
		renamedRepo, oldRepo, pull, repositoryID, pullID, newRepositoryID, newPullID)
	apitest.VerifyFixturePullRepository(t, rig.Database, renamedRepo, pull)
	apitest.VerifyFixturePullRepository(t, rig.Database, oldRepo, pull)
	for _, subject := range []struct {
		repository, state    string
		repositoryID, pullID int64
	}{
		{renamedRepo, "closed", repositoryID, pullID},
		{oldRepo, "open", newRepositoryID, newPullID},
	} {
		head, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, oldRepo, pull, subject.repositoryID, subject.pullID)
		if err != nil || head.State != subject.state || head.Repository != subject.repository || head.Issue != rig.Issue.Key ||
			!head.AttributionComplete || head.InRepository == nil || !*head.InRepository {
			t.Fatalf("pull %s#%d is %+v (%v), want %s with repository %d and pull %d",
				subject.repository, pull, head, err, subject.state, subject.repositoryID, subject.pullID)
		}
	}
	rig.Github.Answer(http.MethodGet, "/repos/"+oldRepo, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, newRepositoryID, oldRepo)
	})
	rig.Github.Answer(http.MethodGet, "/repos/"+oldRepo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, apitest.TaskWorkflowHead)
	})
	team, binding := uuid.NewString(), uuid.NewString()
	attempt := testserver.TakeDispositionTask(t, rig, replacementSlot, team)
	worker := rig.Worker(t, "session-replacement-pull-worker")
	launch := report.Binding{TeamRun: team, Session: worker.Token, BindingID: binding,
		Repository: oldRepo, ReadinessRevision: rig.LaunchRevision(t, attempt)}
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the replacement worker",
		rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, launch), http.StatusOK))
	if confirmed.Placement == nil || confirmed.Placement.RepositoryID != newRepositoryID ||
		confirmed.Placement.PullRequest != 0 || confirmed.Placement.PullID != 0 {
		t.Fatalf("the replacement launch must bind repository %d without a pull: %+v", newRepositoryID, confirmed.Placement)
	}
	facts := report.Facts{Summary: "The replacement has an open pull.", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: oldRepo, Number: pull, RepositoryID: newRepositoryID, PullID: newPullID}}
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the replacement's result pull",
		rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if receipt.Status != report.Accepted || receipt.PullRequest == nil || *receipt.PullRequest != *facts.PullRequest {
		t.Fatalf("the signed report did not preserve the replacement's identity: %+v", receipt)
	}
	if legacy {
		apitest.SeedExec(t, rig.Database, "retain the historical named result without provider IDs", `
			update workflow_run_reports
			set result_pull_request = jsonb_build_object('repository', $3::text, 'number', $4::int),
			    pull_repository_id = null, pull_request_id = null, pull_identity_checked = false
			where issue_key = $1 and id = $2::uuid`, rig.Issue.Key, receipt.ID, oldRepo, pull)
		historical := readTaskWorkflowOf(t, rig)
		prior := historical.RecordedResultPull(historical.Attempt(attempt))
		if prior == nil || prior.RepositoryID != 0 || prior.PullID != 0 || prior.Repository != oldRepo || prior.Number != pull {
			t.Fatalf("the historical result must hold only the old name and number: %+v", prior)
		}
	}

	const reason = "Cancel the two independent implementations."
	serveTaskArchiveTagForInstallation(t, rig, renamedRepo, originalTag, apitest.TaskWorkflowHead, repositoryID, 78)
	serveTaskArchivePullHead(rig, renamedRepo, pull, repositoryID, pullID, apitest.TaskWorkflowHead)
	serveTaskArchiveTagForID(t, rig, oldRepo, newTag, apitest.TaskWorkflowHead, newRepositoryID)
	amendment := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []map[string]any{keeper},
		"cancellations": []map[string]string{{"task": original, "reason": reason}, {"task": replacement, "reason": reason}},
		"archives": []workflowstore.TaskArchive{
			{Task: originalSlot.Key, Repository: renamedRepo, Tag: originalTag, Commit: apitest.TaskWorkflowHead},
			{Task: replacementSlot.Key, Repository: oldRepo, Tag: newTag, Commit: apitest.TaskWorkflowHead},
		},
	}
	reply := apitest.WantStatus(t, "cancel both independent tasks", rig.Call(t, http.MethodPut, path, rig.Daemon, amendment), http.StatusOK).Body.String()
	replay := apitest.WantStatus(t, "replay both cancellations", rig.Call(t, http.MethodPut, path, rig.Daemon, amendment), http.StatusOK).Body.String()
	if replay != reply {
		t.Fatalf("cancellation replay answered %s, want %s", replay, reply)
	}
	var notices, forReplacement int
	want := 1
	if legacy {
		want = 0
	}
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where strpos(c.body, $4) > 0 and strpos(c.body, $5) > 0 and exists (
		  select 1 from comment_mentions m where m.comment_id = c.id and m.target = $3))
		from comments c where c.issue_key = $1 and c.author->>'id' = 'dispatch-task-workflow'
		  and strpos(c.body, $2) > 0 and strpos(c.body, 'is still open for its owner') > 0`,
		rig.Issue.Key, reason, "session:"+architect, "`replacement`", fmt.Sprintf("https://github.com/%s/pull/%d", oldRepo, pull),
	).Scan(&notices, &forReplacement); err != nil || notices != want || forReplacement != want {
		t.Fatalf("after cancellation and replay the architect has %d open-pull notices, %d for the replacement, want %d (%v)",
			notices, forReplacement, want, err)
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
