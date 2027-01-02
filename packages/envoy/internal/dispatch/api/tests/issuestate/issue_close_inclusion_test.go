//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	inclusionTask = "ship"
	inclusionPull = 70
)

type inclusionCloseRig struct {
	testserver.CloseRig
	compares      atomic.Int32
	answer        atomic.Value
	finalizedHead atomic.Value
}

func newInclusionCloseRig(t *testing.T) *inclusionCloseRig {
	t.Helper()
	return newInclusionCloseRigWithCompare(t, nil)
}

func newInclusionCloseRigWithCompare(t *testing.T, compare func(base, head string) (int, string), routes ...apitest.GitHubRoute) *inclusionCloseRig {
	t.Helper()
	rig, _ := newCountedInclusionCloseRig(t, nil, compare, routes...)
	return rig
}

func newCountedInclusionCloseRig(t *testing.T, worker *conflicts.Client, compare func(base, head string) (int, string), routes ...apitest.GitHubRoute) (*inclusionCloseRig, *githubtest.Counter) {
	t.Helper()
	rig := &inclusionCloseRig{}
	rig.answer.Store("behind")
	broker := ciphertokentest.NewStubBroker(t)
	options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseRepo: true, apitest.InclusionRepo: true}, nil, "main", func(base, head string) (int, string) {
		rig.compares.Add(1)
		if compare != nil {
			return compare(base, head)
		}
		if head != apitest.HeadCommit {
			t.Errorf("GitHub compare head = %s, want the reported commit %s", head, apitest.HeadCommit)
		}
		if base != rig.finalizedHead.Load() {
			return http.StatusOK, "diverged"
		}
		if answer := rig.answer.Load().(string); answer != "" {
			return http.StatusOK, answer
		}
		return http.StatusServiceUnavailable, ""
	}, routes...)
	options.ConflictWorker = worker
	options.BrokerTokens = apitest.StubBrokerTokens(t, broker)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	project := "VCINC"
	apitest.WantStatus(t, "create the project", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": project, "name": "Merge inclusion"}, "alice"), http.StatusCreated)
	testserver.SetDefaultRepository(t, handler, project, apitest.CloseRepo)
	tour := &testserver.RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
	caller := testserver.NewBrokerCaller(t)
	token := "a-close-daemon-token-" + project
	tour.BrokerSays(token, testserver.LiveDaemonTokenOf(caller.Jkt, project))
	rig.CloseRig = testserver.CloseRig{RouteTour: tour, Project: project, Daemon: testserver.TourCaller{Token: token, Broker: caller}}
	return rig, counter
}

func (rig *inclusionCloseRig) Setup(t *testing.T, repo, head, merge string, number int) string {
	t.Helper()
	return rig.setupReport(t, repo, apitest.HeadCommit, head, merge, number)
}

func (rig *inclusionCloseRig) setupReport(t *testing.T, repo, reported, head, merge string, number int) string {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": rig.Project, "title": fmt.Sprintf("Deliver pull request %d", number), "spec": "A spec\n", "force": true}, "alice")
	rig.Issue = apitest.DecodeBody[struct{ Key string }](t, apitest.WantStatus(t, "create the issue", response, http.StatusCreated)).Key
	apitest.SeedExec(t, rig.Database, "record the repository's default branch",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, repo)
	plan := map[string]any{"tasks": []any{apitest.CloseTask(inclusionTask, map[string]any{"merges": true})}}
	apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
	apitest.WriteHeadOnBase(t, rig.Database, repo, number, reported, "open", rig.Issue, "main")
	attempt, receipt := uuid.NewString(), uuid.NewString()
	rig.SeedAttempt(t, inclusionTask, attempt, receipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, repo, number))
	if reported != apitest.HeadCommit {
		apitest.SeedExec(t, rig.Database, "accept the exact earlier report before the pull request finalizes",
			`update workflow_run_reports set commit_id = $2 where id = $1`, receipt, reported)
	}
	apitest.WriteKnownMergeOnBase(t, rig.Database, repo, number, head, rig.Issue, "main", merge)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
	rig.finalizedHead.Store(head)
	rig.setRepositoryID(t, repo, map[string]int64{apitest.CloseRepo: apitest.InclusionRepoID, apitest.InclusionRepo: apitest.InclusionRepoID + 1}[repo])
	return attempt
}

func (rig *inclusionCloseRig) setRepositoryID(t *testing.T, repo string, id int64) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "observe pull identities in the repository",
		`update pull_request_heads set pull_repository_id = $2, pull_request_id = $2::bigint * 1000000000 + number
		where repo = $1`, repo, id)
}

func (rig *inclusionCloseRig) requestClose(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
}

func (rig *inclusionCloseRig) requireDelivered(t *testing.T, attempt string, want bool) {
	t.Helper()
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if got := workflow.Attempt(attempt); got == nil || got.Delivered != want {
		t.Fatalf("attempt %s = %+v, want delivered %t", attempt, got, want)
	}
}

func (rig *inclusionCloseRig) requireCompares(t *testing.T, want int32) {
	t.Helper()
	if got := rig.compares.Load(); got != want {
		t.Fatalf("GitHub compares = %d, want %d", got, want)
	}
}

func TestAVerifiedCloseAcceptsAnEarlierCommitOfTheMergedPullRequest(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 1)
}

func TestAVerifiedCloseChecksAReviewDeliveredByTheSameRequest(t *testing.T) {
	t.Parallel()
	const (
		reviewTask, failedTask, owedTask = "review", "failed-review", "owed-review"
		reviewPull                       = inclusionPull + 1
		workHead, workMerge              = apitest.NearHeadCommit, apitest.MergeCommit
		reviewHead, reviewMerge          = apitest.NewHeadCommit, apitest.IntegrationCommit
		check                            = "delivered"
	)
	var inclusionReads atomic.Int32
	rig := testserver.NewCloseRigWithComparison(t, "VCINCR", func(base, head string) (int, string) {
		switch {
		case base == workHead && head == apitest.HeadCommit:
			inclusionReads.Add(1)
			return http.StatusOK, "behind"
		case base == "main" && (head == workMerge || head == reviewMerge), base == reviewMerge && head == workMerge:
			return http.StatusOK, "behind"
		default:
			return http.StatusOK, "diverged"
		}
	})
	work := apitest.CloseTask(inclusionTask, map[string]any{"merges": true})
	review := apitest.CloseTask(reviewTask, map[string]any{
		"role": "reviewer", "needs": []string{inclusionTask}, "merges": true,
		"repository": apitest.CloseRepo, "pull_request": reviewPull,
	})
	attester := func(task string) map[string]any {
		return apitest.CloseTask(task, map[string]any{"role": "reviewer", "attests": []string{inclusionTask}, "merges": false})
	}
	failedReview, owedReview := attester(failedTask), attester(owedTask)
	apitest.WriteHeadOnBase(t, rig.Database, apitest.CloseRepo, reviewPull, reviewHead, "open", rig.Issue, "main")
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, reviewPull)
	planID := uuid.NewString()
	apitest.WantStatus(t, "register the separately merging work and review", rig.PutPlan(t, planID,
		map[string]any{"tasks": []any{work, review, failedReview, owedReview}}), http.StatusOK)
	rig.ProtectedMergeAt(t, inclusionPull, workHead, workMerge)
	rig.ProtectedMergeAt(t, reviewPull, reviewHead, reviewMerge)
	apitest.SeedExec(t, rig.Database, "order the two protected merges", `update pull_request_heads
		set merged_at = merged_at - interval '1 hour' where repo = $1 and number = $2`, apitest.CloseRepo, inclusionPull)
	rig.ApproveVerification(t, apitest.CiCheckBlock(check, `when="after_merge"`))
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", workMerge)
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", reviewMerge)

	seed := func(task map[string]any, commit, pull string) (string, string) {
		attempt, receipt := uuid.NewString(), uuid.NewString()
		rig.SeedAttemptAt(t, task["id"].(string), attempt, receipt, pull, commit)
		apitest.SeedExec(t, rig.Database, "record the task definition at take", `update workflow_task_attempts
			set plan_id = $3, task = $4::jsonb where issue_key = $1 and id = $2`, rig.Issue, attempt, planID, task)
		return attempt, receipt
	}
	workRun, workReceipt := seed(work, apitest.HeadCommit, fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, inclusionPull))
	reviewRun, reviewReceipt := seed(review, reviewHead, `null`)
	failedRun, failedReceipt := seed(failedReview, "", `null`)
	owedRun, owedReceipt := seed(owedReview, "", `null`)
	apitest.SeedExec(t, rig.Database, "retain the accepted passes", `update workflow_run_reports set task_decision = 'pass'
		where id in ($1, $2)`, workReceipt, reviewReceipt)
	apitest.SeedExec(t, rig.Database, "restore the review receipt from before it recorded pull identities", `update workflow_run_reports
		set result_pull_request = null, pull_repository_id = null, pull_request_id = null where id = $1`, reviewReceipt)
	apitest.SeedExec(t, rig.Database, "record the review's exact legacy launch placement", `update workflow_run_launches
		set placement = $3::jsonb where issue_key = $1 and run_id = $2`, rig.Issue, reviewRun,
		report.Placement{Workspace: "worktree", Repository: apitest.CloseRepo, PullRequest: reviewPull, Revision: reviewHead})
	apitest.SeedExec(t, rig.Database, "capture the review and attesters' input", `insert into workflow_task_attempt_inputs
		(issue_key, attempt, input_attempt, attests) values ($1, $2, $5, false), ($1, $3, $5, true), ($1, $4, $5, true)`,
		rig.Issue, reviewRun, failedRun, owedRun, workRun)
	apitest.SeedExec(t, rig.Database, "close the work's custody with its result still selected", `update workflow_task_slots
		set closed_at = now(), release_id = gen_random_uuid() where issue_key = $1 and attempt = $2`, rig.Issue, workRun)
	apitest.SeedExec(t, rig.Database, "record one attester's failure", `update workflow_run_reports
		set verdict = 'fail', task_decision = 'fail', failed_tasks = array[$2::text], result_pull_request = null,
			pull_repository_id = null, pull_request_id = null where id = $1`, failedReceipt, inclusionTask)
	apitest.SeedExec(t, rig.Database, "leave the second attester owing a report", `delete from workflow_run_reports
		where id = $1`, owedReceipt)
	apitest.SeedExec(t, rig.Database, "record the failure round while the work is closed", `insert into workflow_task_failure_rounds
		(issue_key, inputs, members, failed, reports)
		values ($1, array[$2::uuid], array[$3::uuid, $4::uuid], array[$2::uuid], array[$5::uuid])`,
		rig.Issue, workRun, failedRun, owedRun, failedReceipt)

	ctx := t.Context()
	read := func() *workflowstore.TaskWorkflow {
		t.Helper()
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, rig.Database.Pool, rig.Issue)
		if err != nil {
			t.Fatal(err)
		}
		return workflow
	}
	before := read()
	workSlot, reviewSlot := before.Slot("default/"+inclusionTask), before.Slot("default/"+reviewTask)
	workAttempt, reviewAttempt := before.TaskResultAttempt(workSlot), before.TaskResultAttempt(reviewSlot)
	if workAttempt == nil || workAttempt.ID != workRun || workSlot.ClosedAt == nil || workAttempt.Current ||
		workAttempt.Report == nil || workAttempt.Report.ID != workReceipt || workAttempt.Decision != report.TaskPass ||
		workAttempt.PassStands || workAttempt.Delivered || before.TaskCloseMerge(workSlot) != "" {
		t.Fatalf("want the selected closed work with its accepted pass blocked by the failure round, got %+v", workAttempt)
	}
	if reviewAttempt == nil || reviewAttempt.ID != reviewRun || reviewAttempt.Report == nil ||
		reviewAttempt.Report.ID != reviewReceipt || reviewAttempt.Decision != report.TaskPass ||
		len(reviewAttempt.Inputs) != 1 || reviewAttempt.Inputs[0].Attempt != workRun ||
		reviewAttempt.PassStands || reviewAttempt.Delivered || before.TaskCloseMerge(reviewSlot) != "" {
		t.Fatalf("want the selected review's accepted pass blocked by its undelivered input, got %+v", reviewAttempt)
	}
	if pull := before.DeliveryPull(reviewAttempt); pull == nil || !pull.Protected || pull.State != "merged" ||
		pull.Repository != apitest.CloseRepo || pull.Number != reviewPull || pull.Head != reviewHead || pull.Merge != reviewMerge {
		t.Fatalf("want the review's original protected pull identified before its input counts, got %+v", pull)
	}
	repoID, pullID := apitest.TestPullIDs(apitest.CloseRepo, inclusionPull)
	inclusion := workflowstore.MergeInclusion{
		Repository: apitest.CloseRepo, Reported: apitest.HeadCommit, Head: workHead, Merge: workMerge,
		AcceptedAttempt: workRun, AcceptedReport: workReceipt, RepositoryID: repoID, PullNumber: inclusionPull, PullRequestID: pullID,
	}
	if key, included, known := before.ReportMergeInclusion(workAttempt); key != inclusion || !key.CanCompare() || included || known {
		t.Fatalf("work inclusion = %+v, included=%t known=%t, want unknown for %+v", key, included, known, inclusion)
	}

	wantDeliveries := func(workflow *workflowstore.TaskWorkflow) {
		t.Helper()
		work := workflow.TaskCloseMerge(workflow.Slot(workSlot.Key))
		review := workflow.TaskCloseMerge(workflow.Slot(reviewSlot.Key))
		if work != workMerge || review != reviewMerge || !workflow.Attempt(reviewRun).PassStands {
			t.Fatalf("after the exact inclusion, got work merge %q and review merge %q, want %q and %q with a standing review pass",
				work, review, workMerge, reviewMerge)
		}
	}
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	withInclusion, err := workflowstore.ReadTaskWorkflowForClose(ctx, tx, rig.Issue, map[workflowstore.MergeInclusion]bool{inclusion: true})
	if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	wantDeliveries(withInclusion)

	response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
	if got := inclusionReads.Load(); got != 1 {
		t.Errorf("compared the work's final head with its reported commit %d times, want 1", got)
	}
	if response.Code != http.StatusOK {
		t.Logf("before inclusion, preflight selected work merge %q and review merge %q",
			before.DeliveryMerge(before.ExpectedTaskCloseDelivery(workSlot)), before.DeliveryMerge(before.ExpectedTaskCloseDelivery(reviewSlot)))
	}
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	after := read()
	wantDeliveries(after)
	if key, included, known := after.ReportMergeInclusion(after.Attempt(workRun)); key != inclusion || !included || !known {
		t.Fatalf("Close did not record the exact positive inclusion: key=%+v included=%t known=%t", key, included, known)
	}
}

func TestAVerifiedCloseRequiresTheAssignedReviewPull(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	const (
		reviewTask = "review"
		reviewPull = inclusionPull + 1
		head       = apitest.NewHeadCommit
		merge      = apitest.MergeCommit
		check      = "delivered"
	)
	for _, tc := range []struct {
		name, evidence, alias             string
		aliasHead, aliasMerge             string
		aliasClosed, onlyAlias, wantClose bool
		wantReason                        string
	}{
		{name: "report and launch identify the original", evidence: "report", wantClose: true},
		{name: "the original binding identifies a retained report", evidence: "binding", wantClose: true},
		{name: "replacement at the same name number and head", evidence: "replacement"},
		{name: "conflicting launch cannot substitute for the assigned pull", evidence: "other launch"},
		{name: "same identity under an earlier sort name", evidence: "checked binding", alias: "acme/aaa", wantClose: true},
		{name: "same identity under a later sort name", evidence: "checked binding", alias: "acme/zzz", wantClose: true},
		{name: "only the renamed observation remains", evidence: "checked binding", alias: "acme/aaa", onlyAlias: true, wantClose: true},
		{name: "the checked receipt has only original launch IDs", evidence: "checked launch", alias: "acme/aaa", onlyAlias: true, wantClose: true},
		{name: "the two names disagree about the protected merge", evidence: "binding", alias: "acme/aaa", aliasMerge: apitest.IntegrationCommit},
		{name: "the two names disagree about the merged head", evidence: "binding", alias: "acme/aaa", aliasHead: apitest.HeadCommit},
		{name: "a later closure contradicts the merged observation", evidence: "binding", alias: "acme/aaa", aliasClosed: true},
		{name: "one identified pull merged a different reviewed head", evidence: "checked binding", alias: "acme/aaa",
			aliasHead: apitest.HeadCommit, onlyAlias: true, wantReason: "does not match the reviewed commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var branches map[string]string
			var identity testserver.RepositoryIdentity
			if tc.alias != "" {
				branches = map[string]string{tc.alias: "main"}
				identity = testserver.RenamedRepository(apitest.CloseRepo, tc.alias)
			}
			rig := testserver.NewCloseRigServingAs(t, "VCREV", branches, identity)
			review := apitest.CloseTask(reviewTask, map[string]any{
				"role": "reviewer", "merges": true, "repository": apitest.CloseRepo, "pull_request": reviewPull,
			})
			apitest.WriteHeadOnBase(t, rig.Database, apitest.CloseRepo, reviewPull, head, "open", rig.Issue, "main")
			apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, reviewPull)
			planID := uuid.NewString()
			apitest.WantStatus(t, "register the separately merging review", rig.PutPlan(t, planID,
				map[string]any{"tasks": []any{review}}), http.StatusOK)
			rig.ProtectedMergeAt(t, reviewPull, head, merge)
			repoID, pullID := apitest.TestPullIDs(apitest.CloseRepo, reviewPull)
			if tc.alias != "" {
				aliasHead, aliasMerge := head, merge
				if tc.aliasHead != "" {
					aliasHead = tc.aliasHead
				}
				if tc.aliasMerge != "" {
					aliasMerge = tc.aliasMerge
				}
				apitest.SeedExec(t, rig.Database, "record the renamed repository's default branch",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					 values ($1, 'main', 'base', '{}', now())`, tc.alias)
				apitest.WriteKnownMergeOnBase(t, rig.Database, tc.alias, reviewPull, aliasHead, rig.Issue, "main", aliasMerge)
				apitest.SeedExec(t, rig.Database, "retain the immutable pull identity on the renamed observation",
					`update pull_request_heads set pull_repository_id = $3, pull_request_id = $4
					 where repo = $1 and number = $2`, tc.alias, reviewPull, repoID, pullID)
				apitest.VerifyFixturePullRepository(t, rig.Database, tc.alias, reviewPull)
				if tc.aliasClosed {
					apitest.SeedExec(t, rig.Database, "observe a later closure of the same pull under its new name",
						`update pull_request_heads set state = 'closed', merged_at = null, merge_commit_sha = ''
						 where repo = $1 and number = $2`, tc.alias, reviewPull)
				}
				if tc.onlyAlias {
					apitest.SeedExec(t, rig.Database, "retain only the observed merge under the new name",
						`delete from pull_request_heads where repo = $1 and number = $2`, apitest.CloseRepo, reviewPull)
				}
			}
			verification := rig.Verification(t, apitest.CiCheckBlock(check, `when="after_merge"`))
			apitest.ApproveVersion(t, rig.Handler, verification, "alice", 1)
			pending := tc.onlyAlias && tc.wantClose && tc.evidence == "checked binding"
			if !pending {
				result := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", merge)
				if tc.onlyAlias {
					apitest.SeedExec(t, rig.Database, "record which repository the merged result tested",
						`update check_results set commit_repo = $2 where id = $1::uuid`, result, tc.alias)
				}
			}

			attempt, receipt := uuid.NewString(), uuid.NewString()
			rig.SeedAttemptAt(t, reviewTask, attempt, receipt, `null`, head)
			apitest.SeedExec(t, rig.Database, "record the review definition at take", `update workflow_task_attempts
				set plan_id = $3, task = $4::jsonb where issue_key = $1 and id = $2`, rig.Issue, attempt, planID, review)
			identityChecked := tc.evidence == "report" || tc.evidence == "checked binding" || tc.evidence == "checked launch"
			placement := report.Placement{Workspace: "worktree", Repository: apitest.CloseRepo, PullRequest: reviewPull, Revision: head}
			originalRepositoryID, originalPullID := repoID, pullID
			switch tc.evidence {
			case "report", "checked launch":
				placement.RepositoryID, placement.PullID = repoID, pullID
			case "other launch":
				placement.RepositoryID, placement.PullID = repoID+100, pullID+100
			}
			if tc.evidence != "report" {
				repoID, pullID = 0, 0
			}
			apitest.SeedExec(t, rig.Database, "record the review's launch placement", `update workflow_run_launches
				set placement = $3::jsonb where issue_key = $1 and run_id = $2`, rig.Issue, attempt, placement)
			apitest.SeedExec(t, rig.Database, "retain the accepted review pass", `update workflow_run_reports
				set task_decision = 'pass', pull_identity_checked = $4,
				    pull_repository_id = nullif($2::bigint, 0), pull_request_id = nullif($3::bigint, 0)
				where id = $1`, receipt, repoID, pullID, identityChecked)
			if tc.evidence == "replacement" || tc.evidence == "checked launch" {
				apitest.SeedExec(t, rig.Database, "restore the plan binding from before it recorded pull identities",
					`update workflow_task_pull_requests set original_repository_id = null, original_pull_request_id = null
					where issue_key = $1 and task_key = $2`, rig.Issue, "default/"+reviewTask)
			}
			if tc.evidence == "replacement" {
				apitest.SeedExec(t, rig.Database, "replace the pull under its previous name and number",
					`update pull_request_heads set pull_repository_id = pull_repository_id + 100, pull_request_id = pull_request_id + 100
					where repo = $1 and number = $2`, apitest.CloseRepo, reviewPull)
				apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, reviewPull)
			}

			if pending || tc.aliasMerge != "" {
				apitest.ActivateQualifiedNeedFixture(t, rig.Database)
				waiter := testserver.DefaultDependencyIssue(t, rig.RouteTour)
				ref := "dispatch://" + rig.Issue
				waiter.SetPlan(t, apitest.GraphTask("qualified", ref+"/tasks/default/"+reviewTask), apitest.GraphTask("whole", ref))
				checkInputs := func(ready bool) {
					t.Helper()
					workflow := testserver.ReadDependencyWorkflow(t, waiter).TaskWorkflow
					for _, name := range []string{"qualified", "whole"} {
						slot := apitest.TaskSlotIn(t, *workflow, name)
						if slot.Ready != ready {
							t.Errorf("%s dependency ready = %t, want %t: %+v", name, slot.Ready, ready, slot)
						}
						inputs := slot.DependencyInputs
						if !ready {
							if len(inputs) != 0 {
								t.Errorf("%s holds unproved input: %+v", name, inputs)
							}
							continue
						}
						if len(inputs) != 1 || inputs[0].Issue != rig.Issue || inputs[0].TaskKey != "default/"+reviewTask ||
							inputs[0].Attempt != attempt || inputs[0].Repository != tc.alias || inputs[0].Revision != merge ||
							name == "whole" && inputs[0].Evidence == "" {
							t.Errorf("%s did not receive the original attempt at the exact renamed merge: %+v", name, inputs)
						}
					}
				}
				finalizedRepo := apitest.CloseRepo
				if pending {
					finalizedRepo = tc.alias
				}
				tx, err := rig.Database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				event := core.OwnerEventForTest(core.IssueOwnerForTest(rig.Issue), delivery.FinalizedEventType,
					delivery.FinalizedEventActor, model.PullRequestFinalizedEventPayload{
						Repository: finalizedRepo, Number: reviewPull, Head: head, Merge: merge,
						State: "merged", Base: "main", Protected: true,
					})
				_, err = api.ServerDepsForTest(rig.Served).Events.Append(t.Context(), tx, event)
				if err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if !pending {
					checkInputs(false)
				} else {
					binding := func(repositoryID, pullID int64) {
						t.Helper()
						apitest.SeedExec(t, rig.Database, "change retained protected pull attribution", `update workflow_task_pull_requests
							set original_repository_id = nullif($3::bigint, 0), original_pull_request_id = nullif($4::bigint, 0)
							where issue_key = $1 and task_key = $2`, rig.Issue, "default/"+reviewTask, repositoryID, pullID)
					}
					binding(0, 0)
					checkInputs(false)
					requestID, revision := uuid.NewString(), rig.Revision(t)
					first := rig.Close(t, rig.Daemon, requestID, revision)
					testserver.WantCloseRefused(t, first, apicode.CloseDeliveryMissing, reviewTask)
					binding(originalRepositoryID, originalPullID)
					checkInputs(true)
					state := rig.CloseState(t, rig.Daemon)
					if state.Revision != int64(revision) || len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckPending.Name() {
						t.Fatalf("the architect's current blockers are %+v at revision %d, want only the pending check at %d",
							state.Blockers, state.Revision, revision)
					}
					checks := state.Blockers[0].Checks
					if len(checks) != 1 || checks[0].Check != check || checks[0].MergeCommit != merge ||
						checks[0].Repository != tc.alias || checks[0].PullRequest != reviewPull {
						t.Fatalf("the pending check did not name the original pull's renamed delivery: %+v", checks)
					}
					testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), revision), apicode.CloseCheckPending, check)
					if repeated := rig.Close(t, rig.Daemon, requestID, revision); !sameCloseRecord(repeated, first) || rig.Events(t, "issue.closed") != 0 {
						t.Fatalf("the refused request did not replay its original answer: %d %s", repeated.Code, repeated.Body)
					}
					apitest.SeedExec(t, rig.Database, "make the exact verification pass stand without advancing the issue revision", `
						insert into check_results
							(issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
							 role, commit_sha, verdict, actor, commit_repo)
						select $1, $1, b.artifact_id, b.block_id, b.changed_version, b.text_sha256,
							'tester', $2, 'pass', '{"kind":"user","id":"alice"}', $3
						from document_blocks b where b.artifact_id = $4::uuid and b.block_id = $5`,
						rig.Issue, merge, tc.alias, verification, check)
					closed := rig.Close(t, rig.Daemon, requestID, revision)
					testserver.WantClosed(t, closed, core.CloseOutcomeClosedForTest)
					if repeated := rig.Close(t, rig.Daemon, requestID, revision); !sameCloseRecord(repeated, closed) || rig.Events(t, "issue.closed") != 1 {
						t.Fatalf("the successful request did not replay once: %d %s", repeated.Code, repeated.Body)
					}
					return
				}
			}

			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if tc.wantClose {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			} else {
				reasons := []string{reviewTask}
				if tc.wantReason != "" {
					reasons = append(reasons, tc.wantReason)
				}
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, reasons...)
				if got := rig.Status(t); got == "done" {
					t.Fatal("Close marked the issue done without proof of the assigned review's delivery")
				}
			}
		})
	}
}

func TestAHeadThatIsNotAGitHubCommitIsNotComparedForClose(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRigWithCompare(t, func(_, _ string) (int, string) {
		return http.StatusOK, "behind"
	})
	attempt := rig.setupReport(t, apitest.CloseRepo, "main~1", apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	response := rig.requestClose(t)
	if got := rig.compares.Load(); got != 0 {
		t.Errorf("compared a stored revision that is not a commit: %d GitHub calls", got)
	}
	testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask)
	rig.requireDelivered(t, attempt, false)
}

func TestAVerifiedCloseWaitsForTheReportedCommitsInclusion(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("")
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	requestID, revision := uuid.NewString(), rig.Revision(t)
	first := rig.Close(t, rig.Daemon, requestID, revision)
	refusal := testserver.WantCloseRefused(t, first, apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit,
		"finalized pull request head "+apitest.NearHeadCommit, "The protected merge is "+apitest.MergeCommit, "not yet known")
	if strings.Contains(refusal.Reason, "no delivered pull request") {
		t.Fatalf("pending inclusion was described as absent: %q", refusal.Reason)
	}
	rig.requireDelivered(t, attempt, false)
	rig.requireCompares(t, 1)
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
	if err != nil {
		t.Fatal(err)
	}
	key, _, known := workflow.ReportMergeInclusion(workflow.Attempt(attempt))
	if known || !key.CanCompare() || key.Head != apitest.NearHeadCommit {
		t.Fatalf("the refused delivery has inclusion %+v, known %t, want the unread finalized head", key, known)
	}
	apitest.SeedExec(t, rig.Database, "record a pass for the earlier pull head",
		`insert into workflow_merge_inclusions
			(repo, reported_sha, head_sha, merge_sha, accepted_attempt, repository_id, pull_number, accepted_report, pull_request_id, included)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, true)`,
		key.Repository, key.Reported, apitest.HeadCommit, key.Merge, key.AcceptedAttempt,
		key.RepositoryID, key.PullNumber, key.AcceptedReport, key.PullRequestID)
	for range 2 {
		if replay := rig.Close(t, rig.Daemon, requestID, revision); !sameCloseRecord(replay, first) {
			t.Fatalf("a pass for the earlier head changed the close to %d %s, want %d %s",
				replay.Code, replay.Body, first.Code, first.Body)
		}
		rig.requireDelivered(t, attempt, false)
	}
	if moved := rig.Revision(t); moved != revision {
		t.Fatalf("the issue moved from revision %d to %d before the repeat", revision, moved)
	}
	rig.answer.Store("behind")
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, requestID, revision), core.CloseOutcomeClosedForTest)
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 4)
	t.Log("the two repeats with only the earlier-head receipt stayed refused; the same request closed with the finalized-head answer")
}

//nolint:paralleltest // it swaps the default logger (CaptureLog).
func TestAVerifiedClosesFailedComparisonLogsItsFieldsAndNotItsText(t *testing.T) {
	const message = "dispatch: could not read a reported commit's inclusion in its merge"
	canary := apitest.PlantedCanary()
	logged := apitest.CaptureLog(t)
	rig := newInclusionCloseRigWithCompare(t, nil, apitest.GitHubRoute{
		Pattern: "GET /repos/" + apitest.CloseRepo + "/compare/{basehead}",
		Handler: func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"message": canary})
		},
	})
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	response := rig.requestClose(t)
	testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask, "not yet known")
	rig.requireDelivered(t, attempt, false)
	if strings.Contains(response.Body.String(), canary) || strings.Contains(logged.String(), canary) {
		t.Errorf("the answer or a log line of the close holds GitHub's text: %s\n%s", response.Body, logged.Lines(canary))
	}
	if line := logged.Lines(message); !strings.Contains(line, "error_types=") || !strings.Contains(line, "site=") {
		t.Errorf("the failed comparison was not logged with its error's fields: %q", line)
	}
}

func TestAVerifiedCloseRefusesAReportedCommitOutsideTheMerge(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("diverged")
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit,
		"not part of the history of finalized pull request head "+apitest.NearHeadCommit, "The protected merge is "+apitest.MergeCommit)
	rig.requireDelivered(t, attempt, false)
	rig.answer.Store("behind")
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit,
		"not part of the history of finalized pull request head "+apitest.NearHeadCommit, "The protected merge is "+apitest.MergeCommit)
	rig.requireCompares(t, 1)
}

func TestAVerifiedCloseNeedsNoCompareForTheReportedHead(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.HeadCommit, apitest.MergeCommit, inclusionPull)
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 0)
}

func TestAVerifiedCloseScopesInclusionToTheRepositoryHeadAndMerge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, repo, head, merge string }{
		{"repository", apitest.InclusionRepo, apitest.NearHeadCommit, apitest.MergeCommit},
		{"head", apitest.CloseRepo, apitest.IntegrationCommit, apitest.MergeCommit},
		{"merge", apitest.CloseRepo, apitest.NearHeadCommit, apitest.IntegrationCommit},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			first := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
			testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
			rig.requireDelivered(t, first, true)
			rig.answer.Store("")
			attempt := rig.Setup(t, test.repo, test.head, test.merge, inclusionPull+1)
			testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit,
				"finalized pull request head "+test.head, "The protected merge is "+test.merge, "not yet known")
			rig.requireDelivered(t, attempt, false)
			rig.requireCompares(t, 2)
		})
	}
}

func TestAVerifiedCloseUsesFinalPullHeadInclusionAndTheExactSquashForProduction(t *testing.T) {
	t.Parallel()
	const (
		passed    = "8f0ecfb8a1ee42b3e6378561532842befd2946a3"
		finalHead = "d093ac43495aed0f012614d6bc6462a6df7a01fc"
		squash    = "4e9a0da6ec134ccbb4fac2b2b2ef657c36b32a4a"
		check     = "c-replacement"
	)
	var finalComparisons, squashComparisons atomic.Int32
	rig := newInclusionCloseRigWithCompare(t, func(base, head string) (int, string) {
		switch {
		case base == finalHead && head == passed:
			finalComparisons.Add(1)
			return http.StatusOK, "behind"
		case base == squash && head == passed:
			squashComparisons.Add(1)
			return http.StatusOK, "diverged"
		case base == "main" && head == squash:
			return http.StatusOK, "behind"
		default:
			return http.StatusOK, "diverged"
		}
	})
	attempt := rig.setupReport(t, apitest.CloseRepo, passed, finalHead, squash, inclusionPull)
	rig.ApproveVerification(t, apitest.CiCheckBlock(check, `when="after_merge"`))
	initial := rig.requestClose(t)
	if finalComparisons.Load() != 1 || squashComparisons.Load() != 0 {
		t.Errorf("the earlier report was compared with the final pull head %d times and the squash %d times, want 1 and 0",
			finalComparisons.Load(), squashComparisons.Load())
	}
	testserver.WantCloseRefused(t, initial, apicode.CloseCheckPending, check)
	rig.requireDelivered(t, attempt, true)
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", finalHead)
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseCheckPending, check)
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", squash)
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
}

// TestAVerifiedCloseJudgesALaterBuildAtTheMergeItLearns closes in one request: that request itself learns that the
// merge includes the reported commit. The only pass is of a build after that merge, and after a newer merge of no task.
func TestAVerifiedCloseJudgesALaterBuildAtTheMergeItLearns(t *testing.T) {
	t.Parallel()
	const check, newer = "c-later", inclusionPull + 1
	later, newest := strings.Repeat("e2", 20), strings.Repeat("e3", 20)
	rig := newInclusionCloseRigWithCompare(t, func(base, head string) (int, string) {
		if base == "main" || base == apitest.NearHeadCommit && head == apitest.HeadCommit || base == later {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	rig.ProtectedMergeAt(t, newer, apitest.IntegrationCommit, newest)
	apitest.SeedExec(t, rig.Database, "a pull request of no task merged last", `update pull_request_heads set merged_at = merged_at + interval '1 hour'
		where repo = $1 and number = $2`, apitest.CloseRepo, newer)
	rig.ApproveVerification(t, apitest.CiCheckBlock(check, `when="after_merge"`))
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", later)
	rig.requireDelivered(t, attempt, false)
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
	rig.requireDelivered(t, attempt, true)
}

func TestAVerifiedCloseDoesNotReuseAnotherPullRequestsInclusion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, head string
		number     int
		reusedName bool
	}{
		{name: "a different pull request with the same Git objects", head: apitest.NearHeadCommit, number: inclusionPull + 1},
		{name: "the finalized head changed", head: apitest.IntegrationCommit, number: inclusionPull + 1},
		{name: "the earlier repository name was assigned again", head: apitest.NearHeadCommit, number: inclusionPull, reusedName: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			first := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
			testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
			rig.requireDelivered(t, first, true)
			if test.reusedName {
				apitest.SeedExec(t, rig.Database, "the previous protected pull request moved to a new repository name",
					`update pull_request_heads set repo = $3 where repo = $1 and number = $2`, apitest.CloseRepo, inclusionPull, apitest.InclusionRepo)
			}
			rig.answer.Store("")
			attempt := rig.Setup(t, apitest.CloseRepo, test.head, apitest.MergeCommit, test.number)
			if test.reusedName {
				rig.setRepositoryID(t, apitest.CloseRepo, apitest.InclusionRepoID+2)
			}
			testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask)
			rig.requireDelivered(t, attempt, false)
		})
	}
}

func TestAVerifiedCloseScopesInclusionToTheAcceptedAttempt(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	first := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	child := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "A child spec\n")
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseChildOpen, child.Key)
	rig.requireDelivered(t, first, true)
	rig.requireCompares(t, 1)
	apitest.CloseIssue(t, rig.Handler, child.Key)

	second := uuid.NewString()
	rig.SeedAttempt(t, inclusionTask, second, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, inclusionPull))
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue)
	if err != nil {
		t.Fatal(err)
	}
	prior, current := workflow.Attempt(first), workflow.Attempt(second)
	if prior == nil || prior.Current || current == nil || !current.Current {
		t.Fatalf("want attempt %s superseded and attempt %s current for the same slot", first, second)
	}
	if current.Delivered {
		t.Fatal("the current attempt was delivered by the superseded attempt's inclusion evidence")
	}
	rig.answer.Store("")
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit, apitest.MergeCommit, "not yet known")
	rig.requireCompares(t, 2)

	rig.answer.Store("behind")
	testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
	rig.requireDelivered(t, second, true)
	rig.requireCompares(t, 3)
}

func TestAVerifiedCloseIgnoresInclusionWithoutAnAcceptedAttempt(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("")
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	apitest.SeedExec(t, rig.Database, "an answer written by the earlier build",
		`insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included)
		values ($1, $2, $3, $4, true) on conflict do nothing`, apitest.CloseRepo, apitest.HeadCommit, apitest.NearHeadCommit, apitest.MergeCommit)
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, apitest.HeadCommit, apitest.MergeCommit, "not yet known")
	rig.requireDelivered(t, attempt, false)
	rig.requireCompares(t, 1)
}

func TestAVerifiedCloseRecordsInclusionOnlyForTheLockedPull(t *testing.T) {
	t.Parallel()
	for _, which := range []string{"repository id", "pull number"} {
		t.Run(which, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
			(*api.ServerAfterIssueLoadForTest(rig.Served)) = func(_ context.Context, key string) {
				if key != rig.Issue {
					return
				}
				switch which {
				case "repository id":
					rig.setRepositoryID(t, apitest.CloseRepo, apitest.InclusionRepoID+2)
				case "pull number":
					apitest.SeedExec(t, rig.Database, "replace the pull request before the locked reread",
						`update pull_request_heads set number = $3, pull_request_id = $4 where repo = $1 and number = $2`,
						apitest.CloseRepo, inclusionPull, inclusionPull+1, apitest.TestPullID(apitest.InclusionRepoID, inclusionPull+1))
					apitest.SeedExec(t, rig.Database, "retarget the report before the locked reread",
						`update workflow_run_reports set result_pull_request = jsonb_build_object('repository', $2::text, 'number', $3::int)
						where run_id = $1`, attempt, apitest.CloseRepo, inclusionPull+1)
				}
			}
			response := rig.requestClose(t)
			rig.requireCompares(t, 1)
			var recorded bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from workflow_merge_inclusions
				where accepted_attempt = $1)`, attempt).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded {
				t.Error("saved an answer for a pull occurrence that changed before the locked reread")
			}
			testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask, "not yet known")
		})
	}
}

func TestAVerifiedCloseWaitsForAnImmutableRepositoryID(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
	apitest.SeedExec(t, rig.Database, "invalidate the observed pull request identity",
		`update pull_request_heads set pull_repository_id = null, pull_request_id = null where repo = $1`, apitest.CloseRepo)
	testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, "not yet known")
	rig.requireDelivered(t, attempt, false)
	rig.requireCompares(t, 0)
}
