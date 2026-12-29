package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskReportsDoNotChooseTheJoinedReturn(t *testing.T) {
	for _, name := range []string{"tester-first", "reviewer-first", "join-only-refuses-a"} {
		t.Run(name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			const repo, pull = mergewindowtest.Repo, 70
			rig.serveTaskPullIdentity(repo, pull)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			h := mergewindowtest.NewHarness(t, rig.database)
			work := h.Origin.Clone(t)
			base := h.Origin.SHA("main")
			aHead := h.Origin.Commit(t, work, base, "Contribute A", map[string]string{"a.txt": "a\n"})
			bHead := h.Origin.Commit(t, work, base, "Contribute B", map[string]string{"b.txt": "b\n"})
			h.Origin.Git(t, work, "checkout", "--quiet", "--detach", aHead)
			h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "-m", "Join A and B", bHead)
			joined := h.Origin.Git(t, work, "rev-parse", "HEAD")
			h.Origin.Git(t, work, "push", "--quiet", "origin", joined+":refs/heads/joined")
			h.Open(pull, rig.issue.Key, joined, "joined", "main")
			verifyFixturePullRepository(t, rig.database, repo, pull)
			transport := &joinedContentGitTransport{dir: work, env: h.Origin.Environment(), compared: make(map[[2]string]int)}
			deps := rig.served.deps
			deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
			owner, repository, _ := strings.Cut(repo, "/")
			token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, repository)
			if err != nil {
				t.Fatal(err)
			}
			transport.contentsToken = token
			targets := []string{"a", "b", "j"}
			if name == "join-only-refuses-a" {
				targets = []string{"j"}
			}
			rig.setPlan(t,
				map[string]any{"id": "a", "role": "implementer", "merges": false},
				map[string]any{"id": "b", "role": "implementer", "merges": false},
				map[string]any{"id": "j", "role": "joiner", "needs": []string{"a", "b"}, "merges": true},
				map[string]any{"id": "t", "role": "tester", "needs": []string{"j"}, "attests": targets},
				map[string]any{"id": "r", "role": "reviewer", "needs": []string{"j"}, "attests": targets},
			)
			team := uuid.NewString()
			a, b := rig.take(t, "a", team), rig.take(t, "b", team)
			confirm := func(attempt, head, key string, pullNumber int) (tourCaller, string) {
				t.Helper()
				worker, binding := rig.worker(t, "session-"+key), uuid.NewString()
				wantStatus(t, "confirm "+key+" on its bound revision", rig.call(t, http.MethodPut,
					"/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
						"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": key,
						"repository": repo, "revision": head, "pull_request": pullNumber,
						"readiness_revision": rig.launchRevision(t, attempt),
					}), http.StatusOK)
				return worker, binding
			}
			aWorker, aBinding := confirm(a, aHead, "author-a", 0)
			bWorker, bBinding := confirm(b, bHead, "author-b", 0)
			wantStatus(t, "record A", rig.submit(t, a, aBinding, aWorker, report.Facts{Summary: "A is complete", Commit: aHead, Body: "{}"}), http.StatusOK)
			wantStatus(t, "record B", rig.submit(t, b, bBinding, bWorker, report.Facts{Summary: "B is complete", Commit: bHead, Body: "{}"}), http.StatusOK)
			j := rig.take(t, "j", team)
			jWorker, jBinding := confirm(j, joined, "author-j", pull)
			wantStatus(t, "record the join at its named pull", rig.submit(t, j, jBinding, jWorker, report.Facts{
				Summary: "A and B are joined", Commit: joined, Verdict: "pass",
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: pull},
			}), http.StatusOK)
			tester, reviewer := rig.take(t, "t", team), rig.take(t, "r", team)
			tWorker, tBinding := confirm(tester, joined, "tester", pull)
			rWorker, rBinding := confirm(reviewer, joined, "reviewer", pull)
			before := rig.snapshot(t)
			if len(before.Attempts) != 5 {
				t.Fatalf("wanted five initial attempts for A/B/J/T/R, got %d", len(before.Attempts))
			}
			tFacts := report.Facts{Summary: "Testing found a defect in A", Commit: joined, FailedTasks: []string{"a"}, Body: "{}"}
			rFacts := report.Facts{Summary: "Review found a separate defect in A", Commit: joined, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"}
			if name == "join-only-refuses-a" {
				wantStatus(t, "refuse a review that names an unattested contributor",
					rig.submit(t, reviewer, rBinding, rWorker, rFacts), http.StatusBadRequest)
				requireRefused(t, rig.submit(t, tester, tBinding, tWorker, tFacts),
					http.StatusBadRequest, apicode.RunReportInput.Name())
				if got := rig.snapshot(t); len(got.Attempts) != len(before.Attempts) || len(got.Rounds) != 0 {
					t.Fatalf("refused finding changed workflow: %+v", got)
				}
				return
			}
			submit := func(attempt, binding string, worker tourCaller, facts report.Facts) report.Receipt {
				t.Helper()
				receipt := decodeBody[report.Receipt](t, wantStatus(t, facts.Summary,
					rig.submit(t, attempt, binding, worker, facts), http.StatusOK))
				if !receipt.ForLaunch(rig.issue.Key, attempt, 1, worker.Token) || receipt.Status != report.Accepted {
					t.Fatalf("expected a durable report for attempt %s, got %+v", attempt, receipt)
				}
				return receipt
			}
			checks := taskSettlementFixture{rig, newCheckStatesSettler(rig.served.deps, nil, checkStatesTestSchedule, checkStatesHooks{}), team}
			publishProof := func(reason string) {
				t.Helper()
				const id = "joined-proof"
				publishTesterHeads(t, checks, headStates{
					repo: repo, head: joined, pullRequests: []int{pull}, checks: []string{id},
					states: []checkStateAt{{check: id, state: "no", reason: reason, version: 1}},
				})
			}
			publishProof("no_result")
			var testReceipt string
			first := func() report.Receipt {
				receipt := submit(tester, tBinding, tWorker, tFacts)
				if testReceipt == "" {
					testReceipt = receipt.ID
					checks.requireStoredDecision(t, receipt.ID, "waiting")
					publishProof("fail")
				}
				checks.requireStoredDecision(t, receipt.ID, "fail")
				return receipt
			}
			last := func() report.Receipt { return submit(reviewer, rBinding, rWorker, rFacts) }
			if name == "reviewer-first" {
				first, last = last, first
			}
			firstReport := first()
			if got := rig.snapshot(t); len(got.Attempts) != 5 || len(got.Rounds) != 1 || len(got.Rounds[0].Members) != 2 ||
				!slices.Contains(got.Rounds[0].Members, tester) || !slices.Contains(got.Rounds[0].Members, reviewer) {
				t.Fatalf("first receipt %s did not retain the two confirmed checker attempts: %+v", firstReport.ID, got)
			}
			lastReport := last()
			if replay := last(); replay.ID != lastReport.ID {
				t.Fatalf("last report replay got %s, want %s", replay.ID, lastReport.ID)
			}
			got := rig.snapshot(t)
			selected := make(map[string]string)
			for _, slot := range got.Tasks {
				selected[slot.ID] = slot.Attempt
			}
			t.Logf("joined head %s, first report %s, last report %s, original A=%s B=%s J=%s T=%s R=%s, selected %v", joined,
				firstReport.ID, lastReport.ID, a, b, j, tester, reviewer, selected)
			if len(got.Attempts) != 5 || selected["a"] != a || selected["b"] != b || selected["j"] != j {
				t.Fatalf("Dispatch chose a replacement during the daemon outage: %d attempts, selected %v", len(got.Attempts), selected)
			}
			testTaskRetryReceipts(t, checks, a, b, j, firstReport.ID, lastReport.ID)
		})
	}
}

func testTaskRetryReceipts(t *testing.T, f taskSettlementFixture, a, b, j, first, last string) {
	t.Helper()
	architect := f.worker(t, "session-original-architect")
	replacement := f.worker(t, "session-replacement-architect")
	setArchitect := func(worker tourCaller) {
		t.Helper()
		wantStatus(t, "record the proven current architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
			map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: worker.Token}}}), http.StatusOK)
	}
	setArchitect(replacement)
	view := f.workflow(t)
	if len(view.FailureRounds) != 1 || !slices.Equal(view.FailureRounds[0].Failed, []string{a}) {
		t.Fatalf("expected one frozen round for A, got %+v", view.FailureRounds)
	}
	receipts := []string{first, last}
	slices.Sort(receipts)
	makeTake := func(actor string) report.TaskTake {
		t.Helper()
		current := f.workflow(t)
		return report.TaskTake{TeamRun: f.team, ArchitectSession: actor, RequestID: uuid.NewString(),
			ReadinessRevision: taskSlotIn(t, current, "a").ReadinessRevision, Retry: &report.TaskRetry{
				Attempt: a, ExpectedRevision: current.Revision, Round: view.FailureRounds[0].ID,
				Reports: receipts, Inputs: []report.AttemptInput{},
			}}
	}
	send := func(input report.TaskTake) *httptest.ResponseRecorder {
		t.Helper()
		request := f.requestFor(t, http.MethodPost, "/tasks/a/take", f.daemon, input)
		request.Header.Set(contracts.IdempotencyKeyHeader, input.RequestID)
		return f.serve(request)
	}
	replay := func(input report.TaskTake, prior *httptest.ResponseRecorder) {
		t.Helper()
		repeated := send(input)
		if repeated.Code != prior.Code || repeated.Body.String() != prior.Body.String() || !replayed(repeated) {
			t.Fatalf("retry of %s got %d %s, want the original %d %s", input.RequestID,
				repeated.Code, repeated.Body, prior.Code, prior.Body)
		}
	}
	staleArchitect := makeTake(architect.Token)
	refusedArchitect := send(staleArchitect)
	requireRefused(t, refusedArchitect, http.StatusForbidden, apicode.RunReportForbidden.Name())
	if !strings.Contains(refusedArchitect.Body.String(), "current team architect") {
		t.Fatalf("the stale architect refusal cited the wrong authority: %s", refusedArchitect.Body)
	}
	setArchitect(architect)
	replay(staleArchitect, refusedArchitect)

	staleInputs := makeTake(architect.Token)
	staleInputs.Retry.Inputs = []report.AttemptInput{{Attempt: b}}
	refusedInputs := send(staleInputs)
	requireRefused(t, refusedInputs, http.StatusConflict, apicode.RunReportConflict.Name())
	setArchitect(replacement)
	replay(staleInputs, refusedInputs)
	if got := f.workflow(t); len(got.Attempts) != 5 {
		t.Fatalf("refused requests selected a replacement: %+v", got.Attempts)
	}

	current := makeTake(replacement.Token)
	committed := wantStatus(t, "select exactly one retry of A", send(current), http.StatusOK)
	grant := decodeBody[report.TaskGrant](t, committed)
	after := f.workflow(t)
	retry := taskAttemptIn(t, after, grant.Attempt)
	if len(after.Attempts) != 6 || retry.Previous != a || !retry.Current ||
		taskSlotIn(t, after, "b").Attempt != b || taskSlotIn(t, after, "j").Attempt != j ||
		!slices.Contains(retry.Findings, first) || !slices.Contains(retry.Findings, last) {
		t.Fatalf("the retry did not preserve B and carry both findings to A: %+v", after)
	}
	wantStatus(t, "release the selected retry before recovering the lost reply",
		f.call(t, http.MethodPost, "/tasks/a/release/close", f.daemon, map[string]string{
			"team_run": f.team, "attempt": grant.Attempt,
		}), http.StatusOK)
	replay(current, committed)
	if got := f.workflow(t); len(got.Attempts) != 6 {
		t.Fatalf("recovered retry changed attempts: %+v", got.Attempts)
	}
}

func (f taskSettlementFixture) retryAt(t *testing.T, task, architect string, view workflowstore.TaskWorkflow, basis report.TaskRetry) *httptest.ResponseRecorder {
	t.Helper()
	previous := taskAttemptIn(t, view, basis.Attempt)
	basis.ExpectedRevision = view.Revision
	basis.Inputs = append([]report.AttemptInput{}, previous.Inputs...)
	take := report.TaskTake{TeamRun: f.team, ArchitectSession: architect, RequestID: uuid.NewString(),
		ReadinessRevision: taskSlotIn(t, view, task).ReadinessRevision, Retry: &basis}
	request := f.requestFor(t, http.MethodPost, "/tasks/"+task+"/take", f.daemon, take)
	request.Header.Set(contracts.IdempotencyKeyHeader, take.RequestID)
	return f.serve(request)
}

func TestCIFailureIntakeDoesNotTakeARepair(t *testing.T) {
	for _, scenario := range []string{"after-producer-report", "before-first-attempt", "confirmed-checker-finishes-during-repair", "green-before-retry"} {
		t.Run(scenario, func(t *testing.T) { testDaemonTakesOneCIRepair(t, scenario) })
	}
}

func testDaemonTakesOneCIRepair(t *testing.T, scenario string) {
	t.Helper()
	beforeFirstAttempt := scenario == "before-first-attempt"
	withChecker := scenario == "confirmed-checker-finishes-during-repair"
	greenBeforeRetry := scenario == "green-before-retry"
	f := newTaskSettlementFixture(t)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	seedExec(t, f.database, "attribute the fixture's known pull before any task is taken", `
		update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key)
	tasks := []map[string]any{{"id": "j", "role": "joiner", "merges": true,
		"repository": settlementRepo, "pull_request": settlementPull}}
	if withChecker || greenBeforeRetry {
		tasks = append(tasks, map[string]any{"id": "t", "role": "tester", "attests": []string{"j"}})
	}
	if withChecker {
		tasks = append(tasks, map[string]any{"id": "pending", "role": "tester", "attests": []string{"j"}})
	}
	f.setPlan(t, tasks...)
	document := createIssueDocument(t, f.handler, f.issue.Key, "verification.md",
		checkStatesBlock("build", ciCheckOrdinary+` ci_check="build"`, "Build the bound source.")+"\n"+
			checkStatesBlock("test", ciCheckOrdinary+` ci_check="test"`, "Run the bound tests.")+"\n"+
			checkStatesBlock("proof", ciCheckOrdinary, "Confirm the joined contribution."))
	states := map[string]checkStateAt{
		"build": {check: "build", state: "yes", ciCase: "success", version: 1},
		"test":  {check: "test", state: "yes", ciCase: "success", version: 1},
	}
	publish := func(check string, failure bool, version int) {
		t.Helper()
		state := checkStateAt{check: check, state: "yes", ciCase: "success", version: version}
		if failure {
			state.state, state.reason, state.ciCase = "no", "fail", "failure"
		}
		states[check] = state
		if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0, checkStatesComputed{
			artifact: &document.ID, pullScopeOwed: f.scopeMarks(t),
			heads: []headStates{{repo: settlementRepo, head: taskWorkflowHead, pullRequests: []int{settlementPull},
				verificationVersion: 1, checks: []string{"build", "test", "proof"},
				pullChecks: []workflowstore.PullCheckScope{{Repository: settlementRepo, Number: settlementPull,
					Branch: "legion/work", Checks: []string{"build", "test", "proof"}}},
				states: []checkStateAt{states["build"], states["test"], {check: "proof", state: "yes", version: 1}}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	checkMerge := func(want bool) {
		t.Helper()
		state, err := workflowstore.ReadTaskWorkflow(t.Context(), f.database.Pool, f.issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		pull := state.Pull(settlementRepo, settlementPull)
		if pull == nil || pull.Head != taskWorkflowHead || state.PullChecksAllowMerge(pull) != want {
			t.Fatalf("protected merge checks at %s = %+v, want allowed=%t", taskWorkflowHead, pull, want)
		}
	}
	publish("build", false, 1)
	checkMerge(true)
	if beforeFirstAttempt {
		publish("build", true, 2)
		checkMerge(false)
		before := f.workflow(t)
		if len(before.Attempts) != 0 || len(before.CIFailures) != 0 || taskSlotIn(t, before, "j").Attempt != "" {
			t.Fatalf("a check on the bound pull before task assignment allocated work: %+v", before)
		}
	}
	j := f.take(t, "j", f.team)
	worker := f.worker(t, "session-joiner")
	first := f.reportFor(t, j, f.confirmAt(t, j, worker, taskWorkflowHead), worker, report.Facts{
		Summary: "J is complete", Commit: taskWorkflowHead, Verdict: "pass",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	initialCount := 1
	var checker, checkerBinding string
	var checkerWorker tourCaller
	if withChecker {
		checker, initialCount = f.take(t, "t", f.team), 3
		checkerWorker = f.worker(t, "session-ci-tester")
		checkerBinding = f.confirmAt(t, checker, checkerWorker, taskWorkflowHead)
		f.take(t, "pending", f.team)
	}
	if !beforeFirstAttempt {
		publish("build", true, 2)
	}
	checkMerge(false)
	view := f.workflow(t)
	keptCheck := false
	for _, set := range view.Checks {
		if set.Repository == settlementRepo && set.Head == taskWorkflowHead {
			keptCheck = slices.ContainsFunc(set.Checks, func(check report.TaskCheck) bool {
				return check.ID == "build" && check.Reason == "fail" && check.CI == "failure" && check.Cursor != 0
			})
		}
	}
	if !keptCheck {
		t.Fatalf("no settled failing build at %s: %+v", taskWorkflowHead, view.Checks)
	}
	if got := taskAttemptIn(t, view, j); got.Report == nil || got.Report.ID != first.ID {
		t.Fatalf("the failed build lost the producer's report %s: %+v", first.ID, got)
	}
	if got := taskSlotIn(t, view, "j").Attempt; len(view.Attempts) != initialCount || got != j {
		t.Fatalf("Dispatch took a CI fix during the daemon outage: before %s, after %s, attempts %d", j, got, len(view.Attempts))
	}
	if greenBeforeRetry {
		if len(view.FailureRounds) != 1 || len(view.CIObservations) != 1 || taskSlotIn(t, view, "t").Ready {
			t.Fatalf("the red observation did not hold the new checker: %+v", view)
		}
		publish("build", false, 3)
		checkMerge(true)
		green := f.workflow(t)
		if len(green.FailureRounds) != 0 || len(green.CIObservations) != 0 || len(green.Attempts) != 1 ||
			!taskSlotIn(t, green, "t").Ready {
			t.Fatalf("the replaced observation left the checker's grant held: %+v", green)
		}
		f.take(t, "t", f.team)
		return
	}
	architect := f.worker(t, "session-ci-architect")
	wantStatus(t, "publish the current architect before selecting the retry",
		f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
			map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	sendRaw := func(take report.TaskTake) *httptest.ResponseRecorder {
		t.Helper()
		req := f.requestFor(t, http.MethodPost, "/tasks/j/take", f.daemon, take)
		req.Header.Set(contracts.IdempotencyKeyHeader, take.RequestID)
		return f.serve(req)
	}
	send := func(take report.TaskTake, prior *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		result := wantStatus(t, "submit the authenticated CI retry", sendRaw(take), http.StatusOK)
		if prior != nil && (!replayed(result) || prior.Body.String() != result.Body.String()) {
			t.Fatalf("the recovered repair grant changed: first %s, replay %s", prior.Body, result.Body)
		}
		return result
	}
	retry := func(held, check string) report.TaskTake {
		t.Helper()
		view := f.workflow(t)
		if len(view.CIObservations) != 1 || view.CIObservations[0].Attempt != held ||
			!slices.Equal(view.CIObservations[0].Failure.Checks, []string{check}) {
			t.Fatalf("expected one %s failure bound to %s: %+v", check, held, view.CIObservations)
		}
		observation := view.CIObservations[0]
		basis := observation.Failure
		if held == j {
			members := []string{j}
			if checker != "" {
				members = append(members, checker)
			}
			if observation.Round == "" || len(view.FailureRounds) != 1 ||
				view.FailureRounds[0].ID != observation.Round || !slices.Equal(view.FailureRounds[0].Members, members) {
				t.Fatalf("publication did not retain the exact original CI group: observation %+v, rounds %+v", observation, view.FailureRounds)
			}
		}
		var reports []string
		if observation.Round != "" {
			reports = []string{first.ID}
		}
		return report.TaskTake{TeamRun: f.team, RequestID: uuid.NewString(), ArchitectSession: architect.Token,
			ReadinessRevision: taskSlotIn(t, view, "j").ReadinessRevision, Retry: &report.TaskRetry{
				Attempt: held, ExpectedRevision: view.Revision, Inputs: []report.AttemptInput{}, CI: &basis,
				Round: observation.Round, Reports: reports,
			}}
	}
	if withChecker {
		stale := retry(j, "build")
		stale.Retry.Reports = []string{uuid.NewString()}
		requireRefused(t, sendRaw(stale), http.StatusConflict, apicode.RunReportConflict.Name())
	}
	take := retry(j, "build")
	result := send(take, nil)
	fix := decodeBody[report.TaskGrant](t, result).Attempt
	if after := f.workflow(t); len(after.Attempts) != initialCount+1 || len(after.CIFailures) != 1 || after.CIFailures[0].Fix != fix ||
		after.CIFailures[0].Source != j || taskSlotIn(t, after, "j").Attempt != fix {
		t.Fatalf("the daemon did not select exactly one repair of %s: %+v", j, after)
	}
	if withChecker {
		receipt := f.reportFor(t, checker, checkerBinding, checkerWorker, report.Facts{
			Summary: "The tester finished beside the CI repair", Commit: taskWorkflowHead, Body: "{}"})
		f.requireStoredDecision(t, receipt.ID, "pass")
		if held := f.workflow(t); len(held.Attempts) != initialCount+1 || taskSlotIn(t, held, "j").Attempt != fix ||
			len(held.FailureRounds) != 1 || !slices.Contains(held.FailureRounds[0].Reports, receipt.ID) {
			t.Fatalf("the tester's receipt must join the current repair's round: %+v", held)
		}
	}
	publish("test", true, 2)
	beforeLater := f.workflow(t)
	if len(beforeLater.Attempts) != initialCount+1 || len(beforeLater.CIFailures) != 1 || taskSlotIn(t, beforeLater, "j").Attempt != fix {
		t.Fatalf("check publication changed the current repair grant: %+v", beforeLater)
	}
	send(take, result)
	later := retry(fix, "test")
	laterResult := send(later, nil)
	send(later, laterResult)
	after := f.workflow(t)
	if len(after.Attempts) != initialCount+1 || len(after.CIFailures) != 2 || taskSlotIn(t, after, "j").Attempt != fix ||
		!slices.ContainsFunc(after.CIFailures, func(failure report.TaskCIFailure) bool {
			return failure.Check == "test" && failure.Source == j && failure.Fix == fix
		}) {
		t.Fatalf("later check findings did not join the original repair once: %+v", after)
	}
	checkMerge(false)
}

func TestFailedContributionHoldsAnOrdinaryNeedsEdgeUntilRepair(t *testing.T) {
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "merges": false},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"a"}},
		map[string]any{"id": "join", "role": "joiner", "needs": []string{"a", "b"}, "merges": false})
	reportAt := func(id, session, head, verdict string) report.Receipt {
		t.Helper()
		worker := f.worker(t, session)
		binding := f.confirm(t, id, f.team, worker)
		return f.reportFor(t, id, binding, worker, report.Facts{Summary: session, Commit: head, Verdict: verdict, Body: "{}"})
	}
	a, b := f.take(t, "a", f.team), f.take(t, "b", f.team)
	reportAt(a, "session-original-a", taskWorkflowHead, "pass")
	reportAt(b, "session-original-b", lifecycleNextHead, "pass")
	if before := f.workflow(t); !taskSlotIn(t, before, "join").Ready {
		t.Fatalf("both original results should release the ordinary join: %+v", before)
	}
	bad := reportAt(f.take(t, "review", f.team), "session-independent-review", taskWorkflowHead, "fail")
	held := f.workflow(t)
	join := taskSlotIn(t, held, "join")
	if len(held.FailureRounds) != 1 || !slices.Equal(held.FailureRounds[0].Failed, []string{a}) ||
		join.Ready || taskSlotIn(t, held, "a").Attempt != a {
		t.Fatalf("a kept failure should hold a new consumer before any repair: %+v", held)
	}
	requireRefused(t, f.call(t, http.MethodPost, "/tasks/join/take", f.daemon, report.TaskTake{
		TeamRun: f.team, RequestID: uuid.NewString(), ReadinessRevision: join.ReadinessRevision,
	}), http.StatusConflict, apicode.RunReportConflict.Name())

	architect := f.worker(t, "session-exact-repair-architect")
	wantStatus(t, "register the architect for the explicit retry", f.call(t, http.MethodPut, "/role-holder-session-set",
		f.daemon, map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	held = f.workflow(t)
	take := report.TaskTake{TeamRun: f.team, RequestID: uuid.NewString(), ArchitectSession: architect.Token,
		ReadinessRevision: taskSlotIn(t, held, "a").ReadinessRevision,
		Retry: &report.TaskRetry{Attempt: a, ExpectedRevision: held.Revision, Round: held.FailureRounds[0].ID,
			Reports: []string{bad.ID}, Inputs: []report.AttemptInput{}}}
	request := f.requestFor(t, http.MethodPost, "/tasks/a/take", f.daemon, take)
	request.Header.Set(contracts.IdempotencyKeyHeader, take.RequestID)
	repair := decodeBody[report.TaskGrant](t, wantStatus(t, "take A's repair", f.serve(request), http.StatusOK))
	reportAt(repair.Attempt, "session-repaired-a", lifecycleNextHead, "pass")
	joined := f.take(t, "join", f.team)
	after := f.workflow(t)
	if got := taskAttemptIn(t, after, joined).Inputs; len(got) != 2 ||
		!slices.Contains(got, report.AttemptInput{Attempt: repair.Attempt}) ||
		!slices.Contains(got, report.AttemptInput{Attempt: b}) {
		t.Fatalf("the released join has %+v, want repaired A %s and original B %s", got, repair.Attempt, b)
	}
}
