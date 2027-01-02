//go:build testhooks

package legion_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestDirectReviewVerdict(t *testing.T) {
	t.Parallel()
	t.Run("pass_restart_and_same_commit", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		first := launch.loseReplyAndReplay(t, f)
		requireReviewDecision(t, f, launch, first, report.TaskPass)
		next := replaceDirectReview(t, f, launch, f.Worker(t, "session-replacement-reviewer"))
		launch.replay(t, f, first)
		requirePendingReview(t, f, next)
		second := next.loseReplyAndReplay(t, f)
		if got := apitest.TaskAttemptIn(t, f.Workflow(t), launch.attempt); got.Report == nil || got.Report.ID != first.ID || got.PassStands {
			t.Fatalf("replacing the review lost or revived its previous receipt: %+v", got)
		}
		if first.ID == second.ID {
			t.Fatalf("two review launches at %s shared receipt %s", launch.input.Commit, first.ID)
		}
		requireReviewDecision(t, f, next, second, report.TaskPass)
	})
	t.Run("failed_review_returns_work", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		launch.input.Verdict = "fail"
		first := launch.loseReplyAndReplay(t, f)
		requireReviewDecision(t, f, launch, first, report.TaskFail)
		recordDirectReviewGitHubReview(t, f, "approved")
		observeDirectReviewGitHubApproval(t, f)
		requireDirectReviewReadiness(t, f, report.GitHubReadinessYes, false)
		launch.replay(t, f, first)
		join := apitest.TaskSlotIn(t, f.Workflow(t), "join").Attempt
		produced := apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
		f.TaskWorkflowRig.TakeReturned(t, "join", "", *produced, []string{first.ID})
		workflow := f.Workflow(t)
		returned := apitest.TaskAttemptIn(t, workflow, apitest.TaskSlotIn(t, workflow, "join").Attempt)
		if returned.ID == join || !slices.Equal(returned.Findings, []string{first.ID}) {
			t.Fatalf("failed review did not return the work with one finding from %s: %+v", first.ID, returned)
		}
		launch.replay(t, f, first)
		if got := apitest.TaskSlotIn(t, f.Workflow(t), "join").Attempt; got != returned.ID {
			t.Fatalf("replaying a failure returned the work again: %s, want %s", got, returned.ID)
		}
	})
	t.Run("new_commit_needs_a_new_verdict", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		launch.input.Verdict = "fail"
		first := launch.loseReplyAndReplay(t, f)
		join := apitest.TaskSlotIn(t, f.Workflow(t), "join").Attempt
		produced := apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
		returned := f.TaskWorkflowRig.TakeReturned(t, "join", "", *produced, []string{first.ID})
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
		joiner := f.Worker(t, "session-joiner-of-correction")
		f.ReportFor(t, returned, f.ConfirmAt(t, returned, joiner, apitest.LifecycleNextHead), joiner,
			report.Facts{Summary: "Joined the correction", Verdict: "pass", Commit: apitest.LifecycleNextHead})
		next := takeDirectReview(t, f, f.Worker(t, "session-reviewer-of-correction"), apitest.LifecycleNextHead)
		launch.replay(t, f, first)
		requirePendingReview(t, f, next)
		second := next.loseReplyAndReplay(t, f)
		requireReviewDecision(t, f, next, second, report.TaskPass)
	})
	t.Run("merge_only_checks_pending", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		observeDirectReviewReadiness(t, f, 0, `["Dispatch verification","merge-window"]`,
			`[{"name":"Dispatch verification","run":1,"state":"QUEUED"},{"name":"merge-window","run":2,"state":"IN_PROGRESS"}]`)
		ci := cieventstest.New(t, f.Database.Pool)
		ci.Runs(
			cieventstest.Run{Repo: apitest.SettlementRepo, SHA: apitest.TaskWorkflowHead, Name: "Dispatch verification", ID: 1, SuiteID: 11, Status: "queued"},
			cieventstest.Run{Repo: apitest.SettlementRepo, SHA: apitest.TaskWorkflowHead, Name: "merge-window", ID: 2, SuiteID: 12, Status: "in_progress"},
		)
		first := launch.loseReplyAndReplay(t, f)
		requireReviewDecision(t, f, launch, first, report.TaskPass)
		requireDirectReviewReadiness(t, f, report.GitHubReadinessYes, true)
		a := apitest.TaskAttemptIn(t, f.Workflow(t), launch.attempt)
		if len(a.ReviewChecks) != 1 || a.ReviewChecks[0].Head != launch.input.Commit || a.ReviewChecks[0].Number != apitest.SettlementPull ||
			a.ReviewChecks[0].Reason != "merge_checks_pending" || !slices.Equal(a.ReviewChecks[0].Checks, []string{"Dispatch verification", "merge-window"}) {
			t.Fatalf("review check read = %+v, want the two pending merge-only checks at the reviewed pull and commit", a.ReviewChecks)
		}
		reviewAgain(t, f, launch, first)
	})
	t.Run("open_review_request", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		observeDirectReviewReadiness(t, f, 1, `[]`, `[]`)
		first := launch.loseReplyAndReplay(t, f)
		requireReviewDecision(t, f, launch, first, report.TaskPass)
		requireDirectReviewReadiness(t, f, report.GitHubReadinessNo, false)
		reviewAgain(t, f, launch, first)
		requireDirectReviewReadiness(t, f, report.GitHubReadinessNo, false)
	})
	t.Run("different_github_reviewer", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		observeDirectReviewReadiness(t, f, 0, `[]`, `[]`)
		recordDirectReviewGitHubReview(t, f, "changes_requested")
		requirePendingReview(t, f, launch)
		accepted := launch.loseReplyAndReplay(t, f)
		requireReviewDecision(t, f, launch, accepted, report.TaskPass)
		recordDirectReviewGitHubReview(t, f, "approved")
		observeDirectReviewGitHubApproval(t, f)
		launch.replay(t, f, accepted)
		requireReviewDecision(t, f, launch, accepted, report.TaskPass)
		requireDirectReviewReadiness(t, f, report.GitHubReadinessYes, true)
		reviewAgain(t, f, launch, accepted)
	})
	t.Run("old_launch_decides_new", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		first := launch.loseReplyAndReplay(t, f)
		next := replaceDirectReview(t, f, launch, launch.worker)
		apitest.SeedExec(t, f.Database, "expire the original report request key",
			`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, launch.key)
		if err := platform.SweepRequestKeysForTest(t.Context(), f.Database.Pool); err != nil {
			t.Fatal(err)
		}
		if got := apitest.CountRows(t, f.Database, `select count(*) from request_keys where idempotency_key = $1`, launch.key); got != 0 {
			t.Fatalf("ordinary request-key sweep left %d copies of the old key", got)
		}
		launch.replay(t, f, first)
		wrongKey := next
		wrongKey.key = launch.key
		oldKey := f.Serve(wrongKey.request(t, f.TaskWorkflowRig))
		apitest.RequireRefused(t, oldKey, http.StatusUnprocessableEntity, "KEY_REUSED")
		if apitest.Replayed(oldKey) {
			t.Fatal("the first launch's receipt replayed on the replacement review")
		}
		wrong := f.Serve(f.ReportRequest(t, next.attempt, launch.worker, launch.input, uuid.NewString()))
		apitest.RequireRefused(t, wrong, http.StatusConflict, "RUN_REPORT_CONFLICT")
		requirePendingReview(t, f, next)
		requireReviewReportCount(t, f, launch, 1)
		t.Logf("old verdict %s replayed only for %s; using its key on %s returned 422 and left that launch undecided", first.ID, launch.attempt, next.attempt)
	})
	t.Run("second_daemon_verdict", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		first := launch.loseReplyAndReplay(t, f)
		forwarded := launch.input
		forwarded.Session, forwarded.Verdict = launch.worker.Token, "fail"
		apitest.RequireRefused(t, f.Serve(f.ReportRequest(t, launch.attempt, f.Daemon, forwarded, uuid.NewString())),
			http.StatusConflict, "RUN_REPORT_CONFLICT")
		requireReviewDecision(t, f, launch, first, report.TaskPass)
		t.Logf("daemon's second, failing verdict returned 409; only %s was stored", first.ID)
	})
	t.Run("duplicate_verdict_accepted", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		first := launch.loseReplyAndReplay(t, f)
		duplicate := launch
		duplicate.key = uuid.NewString()
		answer := apitest.WantStatus(t, "resolve an identical verdict under a fresh key",
			f.Serve(duplicate.request(t, f.TaskWorkflowRig)), http.StatusOK)
		requireOriginalReviewReceipt(t, answer, first)
		duplicate.input.Verdict, duplicate.key = "fail", uuid.NewString()
		apitest.RequireRefused(t, f.Serve(duplicate.request(t, f.TaskWorkflowRig)), http.StatusConflict, "RUN_REPORT_CONFLICT")
		requireReviewDecision(t, f, launch, first, report.TaskPass)
		t.Logf("a fresh key replayed %s and a competing verdict returned 409", first.ID)
	})
	t.Run("github_approval_substitutes", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		recordDirectReviewGitHubReview(t, f, "approved")
		observeDirectReviewGitHubApproval(t, f)
		requireDirectReviewReadiness(t, f, report.GitHubReadinessYes, false)
		requirePendingReview(t, f, launch)
		t.Log("GitHub approval left the bound review undecided and stored zero verdicts")
	})
	t.Run("invent_architect_acceptance", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		accepted := launch.loseReplyAndReplay(t, f)
		requireReviewDecision(t, f, launch, accepted, report.TaskPass)
		if acceptance := apitest.TaskSlotIn(t, f.Workflow(t), "accept"); !acceptance.Ready || acceptance.Attempt != "" {
			t.Fatalf("the reviewer did not leave readiness for a separate architect decision: %+v", acceptance)
		}
		owner := f.Worker(t, "session-architect")
		publication := testserver.RoleHolderPublication(f.Issue, []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}})
		apitest.WantStatus(t, "assign the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon, publication.Body), http.StatusOK)
		acceptance := f.Take(t, "accept", f.Team)
		binding := f.ConfirmAt(t, acceptance, owner, launch.input.Commit)
		facts := report.Facts{Summary: "Accept the reviewed change", Verdict: "pass", Commit: launch.input.Commit}
		apitest.RequireRefused(t, f.Submit(t, acceptance, binding, launch.worker, facts), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
		if got := apitest.TaskAttemptIn(t, f.Workflow(t), acceptance); got.Report != nil || got.Decision != "" {
			t.Fatalf("the reviewer wrote an architect's acceptance: %+v", got)
		}
		decision := f.ReportFor(t, acceptance, binding, owner, facts)
		if got := apitest.TaskAttemptIn(t, f.Workflow(t), acceptance); got.Report == nil || got.Report.ID != decision.ID || !got.PassStands {
			t.Fatalf("only the architect's own report should settle acceptance: %+v", got)
		}
		t.Logf("reviewer %s could not grant acceptance; architect's separate receipt %s counted", launch.worker.Token, decision.ID)
	})
	t.Run("pass_applies_to_wrong_commit", func(t *testing.T) {
		t.Parallel()
		f, launch := startDirectReview(t)
		wrong := launch
		wrong.input.Commit = apitest.LifecycleNextHead
		apitest.RequireRefused(t, f.Serve(wrong.request(t, f.TaskWorkflowRig)), http.StatusBadRequest, "RUN_REPORT_INPUT")
		requirePendingReview(t, f, launch)
		apitest.RequireRefused(t, f.Serve(launch.request(t, f.TaskWorkflowRig)), http.StatusUnprocessableEntity, "KEY_REUSED")
		wrongReply := f.Serve(wrong.request(t, f.TaskWorkflowRig))
		apitest.RequireRefused(t, wrongReply, http.StatusBadRequest, "RUN_REPORT_INPUT")
		if !apitest.Replayed(wrongReply) {
			t.Fatal("the original wrong-commit refusal was not replayed")
		}
		launch.key = uuid.NewString()
		correct := launch.loseReplyAndReplay(t, f)
		requireReviewDecision(t, f, launch, correct, report.TaskPass)
		t.Logf("pass at %s returned 400 and kept that refusal; only a fresh submission at %s recorded a verdict", wrong.input.Commit, launch.input.Commit)
	})
}

type directReviewLaunch struct {
	attempt string
	worker  testserver.TourCaller
	input   report.Submission
	key     string
}

func directReviewAcceptance() map[string]any {
	return map[string]any{"id": "accept", "role": "acceptance", "agent": "owner", "needs": []string{"review"}}
}

type directReviewFixture struct {
	testserver.TaskSettlementFixture
	stop func()
}

func (f *directReviewFixture) restart(t *testing.T, servedOrigins ...string) {
	t.Helper()
	if f.stop != nil {
		f.stop()
	}
	ctx, stop := context.WithCancel(t.Context())
	mux := http.NewServeMux()
	deps := *api.ServerDepsForTest(f.Served)
	deps.Events = events.NewBroker()
	if len(servedOrigins) != 0 {
		deps.Origins = text.ServerOrigins(apitest.TestServerURL, servedOrigins, nil)
		deps.BrokerTokens = apitest.StubBrokerTokens(t, f.BrokerTokens, func(options *ciphertoken.Options) {
			options.Origins = append([]string{apitest.TestServerURL}, servedOrigins...)
		})(f.Database)
	}
	restarted := api.RegisterForTest(mux, ctx, deps)
	f.RouteTour.Handler, f.RouteTour.Served = mux, restarted
	f.stop = sync.OnceFunc(func() {
		stop()
		testserver.WaitBackgroundOf(t, restarted)
	})
	t.Cleanup(f.stop)
}

func startDirectReview(t *testing.T) (*directReviewFixture, directReviewLaunch) {
	t.Helper()
	f := &directReviewFixture{TaskSettlementFixture: testserver.NewTaskSettlementFixture(t,
		apitest.JoinedTask(), apitest.ReviewOfJoin("review"), directReviewAcceptance())}
	f.restart(t)
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	return f, takeDirectReview(t, f, f.Worker(t, "session-first-reviewer"), apitest.TaskWorkflowHead)
}

func takeDirectReview(t *testing.T, f *directReviewFixture, worker testserver.TourCaller, head string) directReviewLaunch {
	t.Helper()
	attempt := f.Take(t, "review", f.Team)
	return directReviewLaunch{
		attempt: attempt,
		worker:  worker,
		input: report.Submission{Launch: 1, BindingID: f.ConfirmAt(t, attempt, worker, head), Facts: report.Facts{
			Summary: "Reviewed the assigned commit", Verdict: "pass", Commit: head, Body: "{}",
		}},
		key: uuid.NewString(),
	}
}

func replaceDirectReview(t *testing.T, f *directReviewFixture, original directReviewLaunch, worker testserver.TourCaller) directReviewLaunch {
	t.Helper()
	testserver.CloseReportedTask(t, f.TaskSettlementFixture, "review", original.attempt)
	selectPlan := func(tasks ...map[string]any) {
		t.Helper()
		apitest.WantStatus(t, "select the next task plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": tasks,
		}), http.StatusOK)
	}
	selectPlan(apitest.JoinedTask())
	apitest.WantStatus(t, "record the previous reviewer's exact launch end", f.Call(t, http.MethodPut,
		"/runs/"+original.attempt+"/launches/1/execution", f.Daemon, report.LaunchExecution{
			TeamRun: f.Team, BindingID: original.input.BindingID, EndedAt: new(time.Now().UTC()),
		}), http.StatusOK)
	selectPlan(apitest.JoinedTask(), apitest.ReviewOfJoin("review"), directReviewAcceptance())
	next := takeDirectReview(t, f, worker, original.input.Commit)
	if next.attempt == original.attempt {
		t.Fatalf("reauthorizing the review at %s reused attempt %s", original.input.Commit, original.attempt)
	}
	return next
}

func reviewAgain(t *testing.T, f *directReviewFixture, original directReviewLaunch, receipt report.Receipt) {
	t.Helper()
	next := replaceDirectReview(t, f, original, f.Worker(t, "session-replacement-reviewer"))
	original.replay(t, f, receipt)
	requirePendingReview(t, f, next)
	nextReceipt := next.loseReplyAndReplay(t, f)
	requireReviewDecision(t, f, next, nextReceipt, report.TaskPass)
}

func (r directReviewLaunch) request(t *testing.T, rig testserver.TaskWorkflowRig) *http.Request {
	t.Helper()
	return rig.ReportRequest(t, r.attempt, r.worker, r.input, r.key)
}

func (r directReviewLaunch) loseReplyAndReplay(t *testing.T, f *directReviewFixture) report.Receipt {
	t.Helper()
	first := apitest.WantStatus(t, "commit the direct reviewer report before dropping its reply",
		loseReportAnswer(t, f.Handler, r.request(t, f.TaskWorkflowRig), func() {}), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, first)
	f.restart(t)
	answer := apitest.WantStatus(t, "retry the saved report after restarting the Dispatch API",
		f.Serve(r.request(t, f.TaskWorkflowRig)), http.StatusOK)
	if !apitest.Replayed(answer) || answer.Body.String() != first.Body.String() {
		t.Fatalf("restart replay returned %s (replayed=%t), want original %s", answer.Body.String(), apitest.Replayed(answer), first.Body.String())
	}
	if receipt.ID == "" || !receipt.ForLaunch(f.Issue.Key, r.attempt, r.input.Launch, r.worker.Token) ||
		receipt.Commit != r.input.Commit || receipt.Verdict != r.input.Verdict {
		t.Fatalf("initial receipt does not identify the assigned review and its verdict: %+v", receipt)
	}
	return receipt
}

func (r directReviewLaunch) replay(t *testing.T, f *directReviewFixture, original report.Receipt) {
	t.Helper()
	response := apitest.WantStatus(t, "replay the original review verdict", f.Serve(r.request(t, f.TaskWorkflowRig)), http.StatusOK)
	if !apitest.Replayed(response) {
		t.Fatal("the original key did not replay its stored decision")
	}
	requireOriginalReviewReceipt(t, response, original)
}

func requireOriginalReviewReceipt(t *testing.T, response *httptest.ResponseRecorder, original report.Receipt) {
	t.Helper()
	if replay := apitest.DecodeBody[report.Receipt](t, response); replay.ID != original.ID || replay.Run != original.Run ||
		replay.Launch != original.Launch || replay.Session != original.Session || replay.Verdict != original.Verdict ||
		replay.Commit != original.Commit || replay.Status != original.Status {
		t.Fatalf("review replay = %+v, want the original receipt %+v", replay, original)
	}
}

func requirePendingReview(t *testing.T, f *directReviewFixture, r directReviewLaunch) {
	t.Helper()
	workflow := f.Workflow(t)
	a := apitest.TaskAttemptIn(t, workflow, r.attempt)
	if !a.Current || a.Report != nil || a.Decision != "" || a.PassStands || apitest.TaskSlotIn(t, workflow, "accept").Ready {
		t.Fatalf("review or architect acceptance was decided before the assigned reviewer reported: %+v", a)
	}
	requireReviewReportCount(t, f, r, 0)
}

func requireReviewDecision(t *testing.T, f *directReviewFixture, r directReviewLaunch, receipt report.Receipt, decision report.TaskDecision) {
	t.Helper()
	workflow := f.Workflow(t)
	a := apitest.TaskAttemptIn(t, workflow, r.attempt)
	pull := workflow.Pull(apitest.SettlementRepo, apitest.SettlementPull)
	if a.Report == nil || a.Report.ID != receipt.ID || a.Decision != decision || a.Report.Commit != r.input.Commit || a.Report.Verdict != r.input.Verdict {
		t.Fatalf("review decision at %s = %+v, want %s using receipt %s", r.input.Commit, a, decision, receipt.ID)
	}
	if pull == nil || pull.Head != r.input.Commit || pull.State != "open" {
		t.Fatalf("verdict did not leave the assigned pull at %s open: %+v", r.input.Commit, pull)
	}
	path := "/runs/" + r.attempt + "/reports/" + receipt.ID
	stored := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the committed reviewer report",
		f.Call(t, http.MethodGet, path, r.worker, nil), http.StatusOK))
	if stored.ID != receipt.ID || stored.Commit != r.input.Commit || stored.Verdict != r.input.Verdict || stored.Session != r.worker.Token {
		t.Fatalf("stored reviewer report = %+v, want exact verdict from receipt %+v", stored, receipt)
	}
	requireReviewReportCount(t, f, r, 1)
}

func requireReviewReportCount(t *testing.T, f *directReviewFixture, r directReviewLaunch, want int64) {
	t.Helper()
	const query = `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`
	if count := apitest.CountRows(t, f.Database, query, f.Issue.Key, r.attempt); count != want {
		t.Fatalf("review attempt %s has %d stored verdicts, want %d", r.attempt, count, want)
	}
	const events = `select count(*) from events where issue_key = $1 and type = $2 and payload->>'run' = $3`
	if count := apitest.CountRows(t, f.Database, events, f.Issue.Key, report.Event, r.attempt); count != want {
		t.Fatalf("review attempt %s has %d acceptance events, want %d", r.attempt, count, want)
	}
}

func recordDirectReviewGitHubReview(t *testing.T, f *directReviewFixture, state string) {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":%q,"number":"%d","review_id":"1","state":%q,"author":"different-github-user","commit_id":%q,"head_sha":%q,"submitted_at":%q}`,
		apitest.SettlementRepo, apitest.SettlementPull, state, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead, time.Now().UTC().Format(time.RFC3339Nano))
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), f.Database.Pool, []string{apitest.SettlementRepo}, payload); err != nil || !wrote {
		t.Fatalf("record GitHub %s by another reviewer: wrote=%t, err=%v", state, wrote, err)
	}
}

func observeDirectReviewGitHubApproval(t *testing.T, f *directReviewFixture) {
	t.Helper()
	observeDirectReviewReadiness(t, f, 0, `[]`, `[]`)
	apitest.SeedExec(t, f.Database, "observe the current GitHub approval and repository review policy", `
		update pull_request_window_facts
		set github_readiness = jsonb_set(github_readiness || '{"review":"APPROVED","head_approvals":1}'::jsonb,
			'{rules,reviews,approvals}', '1'::jsonb)
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
}

func observeDirectReviewReadiness(t *testing.T, f *directReviewFixture, requests int, required, contexts string) {
	t.Helper()
	const base = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	apitest.SeedExec(t, f.Database, "enable readiness for the assigned pull's repository", `
		insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, repo)
	apitest.SeedExec(t, f.Database, "observe the assigned pull's base tip", `
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
		values ($1, 'main', $2, now()) on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`,
		repo, base)
	apitest.SeedExec(t, f.Database, "observe the exact pull readiness and policy from GitHub", `
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main', 'base', $4::text,
		    'conflict', 'MERGEABLE', 'review', 'NONE', 'open_review_requests', $7::int, 'read_at', clock_timestamp(),
		    'repository_id', $5::bigint, 'pull_id', $6::bigint,
		    'rules', jsonb_build_object('ref', 'main', 'required', $8::jsonb, 'checks', jsonb_build_object('read', true),
		        'reviews', jsonb_build_object('approvals', 0), 'read_at', clock_timestamp()),
		    'head_checks', jsonb_build_object('commit', $3::text, 'contexts', $9::jsonb)))
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
		repo, number, head, base, repositoryID, pullID, requests, required, contexts)
}

func requireDirectReviewReadiness(t *testing.T, f *directReviewFixture, state string, acceptanceReady bool) {
	t.Helper()
	w := f.Workflow(t)
	pull := w.Pull(apitest.SettlementRepo, apitest.SettlementPull)
	if pull == nil || pull.GitHubReadiness == nil || pull.GitHubReadiness.Head != apitest.TaskWorkflowHead ||
		pull.GitHubReadiness.State != state {
		t.Fatalf("assigned pull = %+v, want GitHub readiness %s at %s", pull, state, apitest.TaskWorkflowHead)
	}
	acceptance := apitest.TaskSlotIn(t, w, "accept")
	if acceptance.Ready != acceptanceReady || acceptance.Attempt != "" {
		t.Fatalf("acceptance slot = %+v, want ready=%t with no verdict yet", acceptance, acceptanceReady)
	}
}
