package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const settlementRepo = "acme/widgets"
const settlementPull = 70

type taskSettlementFixture struct {
	taskWorkflowRig
	settler *checkStatesSettler
	team    string
}

func newTaskSettlementFixture(t *testing.T, tasks ...map[string]any) taskSettlementFixture {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, tasks...)
	writeHead(t, rig.database, settlementRepo, settlementPull, taskWorkflowHead, "open", rig.issue.Key)
	return taskSettlementFixture{rig, newCheckStatesSettler(rig.served.deps, nil, checkStatesTestSchedule, checkStatesHooks{}), uuid.NewString()}
}

func (f taskSettlementFixture) confirmAt(t *testing.T, attempt string, worker tourCaller, head string) string {
	t.Helper()
	binding := uuid.NewString()
	wantStatus(t, "confirm the task's exact pull request and revision", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", f.daemon, map[string]any{
		"team_run": f.team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": settlementRepo, "pull_request": settlementPull, "revision": head, "readiness_revision": f.launchRevision(t, attempt),
	}), http.StatusOK)
	return binding
}

func (f taskSettlementFixture) publishAt(t *testing.T, head string, basis *string, states ...checkStateAt) []model.Event {
	t.Helper()
	set := headStates{repo: settlementRepo, head: head, pullRequests: []int{settlementPull}, states: states}
	for _, state := range states {
		set.checks = append(set.checks, state.check)
	}
	events, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0, checkStatesComputed{
		artifact: &f.issue.Document, basisOwed: basis, heads: []headStates{set},
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func (f taskSettlementFixture) workflow(t *testing.T) workflowstore.TaskWorkflow {
	t.Helper()
	return decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read the task workflow after settlement", f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
}

func (f taskSettlementFixture) reportFor(t *testing.T, attempt, binding string, worker tourCaller, facts report.Facts) report.Receipt {
	t.Helper()
	result := decodeBody[report.Receipt](t, wantStatus(t, "record the bound attempt's report", f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if result.ID == "" || result.Run != attempt || result.Status != report.Accepted {
		t.Fatalf("report receipt %+v, want an accepted receipt for %s", result, attempt)
	}
	return result
}

func (f taskSettlementFixture) requireStoredDecision(t *testing.T, receipt, want string) {
	t.Helper()
	var decision string
	var serial int64
	if err := f.database.Pool.QueryRow(t.Context(), `select task_decision, check_serial from workflow_run_reports where issue_key = $1 and id = $2`,
		f.issue.Key, receipt).Scan(&decision, &serial); err != nil || decision != want || serial <= 0 {
		t.Fatalf("receipt %s has stored decision %q at cursor %d, want %q at a positive cursor: %v", receipt, decision, serial, want, err)
	}
}

func TestTaskTesterKeepsOnlyThePassOfItsProtectedDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"exact delivery", "changed head", "different input", "replaced checks", "revoked tester", "unrelated merge", "unprotected merge",
		"after prune/changed head", "after prune/different input", "after prune/replaced checks", "after prune/revoked tester", "after prune/replaced launch"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			f := newTaskSettlementFixture(t, map[string]any{"id": "build", "role": "implementer", "merges": true},
				map[string]any{"id": "test", "role": "tester", "attests": []string{"build"}},
				map[string]any{"id": "other", "role": "implementer", "merges": false})
			ctx := t.Context()
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
			seedExec(t, f.database, "record the protected branch for both merge controls", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40))
			seedExec(t, f.database, "attribute the tested pull to this issue", `
				update pull_request_heads set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
				settlementRepo, settlementPull, f.issue.Key)
			verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
			source := f.take(t, "build", f.team)
			author := f.worker(t, "session-tested-work")
			f.reportFor(t, source, f.confirmAt(t, source, author, taskWorkflowHead), author, report.Facts{
				Summary: "The build is ready", Commit: taskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
			})
			test := f.take(t, "test", f.team)
			tester := f.worker(t, "session-exact-tester")
			binding := f.confirmAt(t, test, tester, taskWorkflowHead)
			f.publishAt(t, taskWorkflowHead, nil)
			receipt := f.reportFor(t, test, binding, tester, report.Facts{
				Summary: "I tested the original head", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}",
			})
			standing := taskAttemptIn(t, f.workflow(t), test)
			if !standing.PassStands || standing.Decision != "pass" || standing.CheckSerial != 1 ||
				!slices.Equal(standing.Inputs, []workflowstore.AttemptInput{{Attempt: source, Attests: true}}) ||
				len(standing.Independent) != 1 {
				t.Fatalf("before finalization the exact independent tester did not stand at check serial 1: %+v", standing)
			}

			finalize := func(number int, head, base, state string) {
				t.Helper()
				now := time.Now()
				merge := ""
				var mergedAt *time.Time
				if state == "merged" {
					merge, mergedAt = strings.Repeat("c", 40), &now
				}
				if err := delivery.UpsertPullRequestHead(ctx, f.database.Pool, f.served.deps.Events, delivery.PullRequestHead{
					Repo: settlementRepo, Number: number, HeadSHA: head, HeadRef: "legion/" + f.issue.Key,
					BaseRef: base, IssueKey: &f.issue.Key, AttributionSource: "branch", AttributionComplete: true,
					State: state, MergeCommitSHA: merge, MergedAt: mergedAt, EventAt: &now, CheckedAt: &now,
					VerifiedHeadRepository: settlementRepo,
				}); err != nil {
					t.Fatal(err)
				}
			}
			changeInput := func() {
				t.Helper()
				other := f.take(t, "other", f.team)
				f.reportFor(t, other, f.confirm(t, other, f.team, author), author,
					report.Facts{Summary: "Other work", Commit: taskWorkflowHead, Body: "{}"})
				seedExec(t, f.database, "replace the tester's recorded input for the fault control", `
					update workflow_task_attempt_inputs set input_attempt = $3 where issue_key = $1 and attempt = $2`,
					f.issue.Key, test, other)
			}
			replaceChecks := func() {
				t.Helper()
				f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "new-check", state: "no", reason: "no_result", version: 1})
			}
			revokeTester := func() {
				t.Helper()
				seedExec(t, f.database, "revoke the launch that reported the pass", `
					update workflow_run_launches set retired = true where issue_key = $1 and run_id = $2 and launch = 1`,
					f.issue.Key, test)
			}
			afterPrune := strings.HasPrefix(tc, "after prune/")
			head, base, state := taskWorkflowHead, "main", "merged"
			switch tc {
			case "changed head":
				head = lifecycleNextHead
			case "different input":
				changeInput()
			case "replaced checks":
				replaceChecks()
			case "revoked tester":
				revokeTester()
			case "unrelated merge":
				state = "closed"
				finalize(settlementPull+1, taskWorkflowHead, "main", "merged")
			case "unprotected merge":
				base = "integration"
			}
			finalize(settlementPull, head, base, state)
			before := f.workflow(t)
			if (tc == "exact delivery" || afterPrune) && (!taskAttemptIn(t, before, source).Delivered ||
				!taskAttemptIn(t, before, test).PassStands || len(before.Checks) != 1 || !before.Checks[0].Current) {
				t.Fatalf("before pruning, expected protected delivery and the current tested check set: %+v", before)
			}
			computed, err := f.settler.compute(ctx, f.issue.Key)
			if err != nil || len(computed.heads) != 0 {
				t.Fatalf("a closed pull is still a live check subject: %d heads, %v", len(computed.heads), err)
			}
			for range 2 {
				if _, err := f.settler.publish(ctx, f.issue.Key, nil, 0, computed); err != nil {
					t.Fatal(err)
				}
			}
			after := f.workflow(t)
			if len(after.Checks) != 0 {
				t.Fatalf("pruning still exposes live check sets: %+v", after.Checks)
			}
			result := taskAttemptIn(t, after, test)
			if result.Report == nil || result.Report.ID != receipt.ID || result.Report.Commit != standing.Report.Commit ||
				result.CheckSerial != standing.CheckSerial {
				t.Fatalf("the same report and check serial were not preserved: before %+v, after %+v", standing, result)
			}
			want := tc == "exact delivery" || afterPrune
			if result.PassStands != want || (result.Decision == "pass") != want {
				t.Fatalf("after the live check set was pruned, recorded tester pass stands=%t decision=%q, want standing=%t", result.PassStands, result.Decision, want)
			}
			if !afterPrune {
				return
			}
			requireNoStanding := func(stage string) {
				t.Helper()
				result := taskAttemptIn(t, f.workflow(t), test)
				if result.Report == nil || result.Report.ID != receipt.ID || result.PassStands || result.Decision != "waiting" {
					t.Fatalf("%s should invalidate the retained pass of receipt %s: %+v", stage, receipt.ID, result)
				}
			}
			switch tc {
			case "after prune/changed head":
				finalize(settlementPull, lifecycleNextHead, "main", "merged")
			case "after prune/different input":
				changeInput()
			case "after prune/replaced checks":
				replaceChecks()
				requireNoStanding("publishing a replacement check set")
				if _, err := f.settler.publish(ctx, f.issue.Key, nil, 0, computed); err != nil {
					t.Fatal(err)
				}
				if checks := f.workflow(t).Checks; len(checks) != 0 {
					t.Fatalf("the replacement set survived pruning: %+v", checks)
				}
			case "after prune/revoked tester":
				revokeTester()
			case "after prune/replaced launch":
				revokeTester()
				seedExec(t, f.database, "record a replacement launch without a tester report", `
					insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
					select issue_key, run_id, 2, task, kind, place, start_no, 'session-replacement-tester', gen_random_uuid()
					from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
					f.issue.Key, test)
				result := taskAttemptIn(t, f.workflow(t), test)
				replacement := result.LatestLaunch()
				if replacement == nil || replacement.Number != 2 || replacement.Session != "session-replacement-tester" {
					t.Fatalf("replacement launch control did not become the latest launch: %+v", replacement)
				}
			}
			requireNoStanding(tc)
		})
	}
}

func TestTaskTesterFailureAfterReportOpensOneFailureRound(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	producer := f.take(t, "join", f.team)
	joiner := f.worker(t, "session-joiner")
	f.reportFor(t, producer, f.confirmAt(t, producer, joiner, taskWorkflowHead), joiner,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
	test := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	testBinding := f.confirmAt(t, test, tester, taskWorkflowHead)
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer")
	reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)

	ciPending := checkStateAt{check: "build", state: "no", reason: "no_result", ciCase: "not_completed", version: 1}
	proof := checkStateAt{check: "functional-proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, ciPending, proof)
	receipt := f.reportFor(t, test, testBinding, tester, report.Facts{Summary: "Test recorded", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	if before := f.workflow(t); len(before.FailureRounds) != 0 {
		t.Fatalf("a pending test opened failure rounds: %+v", before.FailureRounds)
	}

	proof.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, ciPending, proof)
	f.requireStoredDecision(t, receipt.ID, "fail")
	f.publishAt(t, taskWorkflowHead, nil, ciPending, proof)
	opened := f.workflow(t).FailureRounds
	if len(opened) != 1 || len(opened[0].Members) != 2 || !slices.Contains(opened[0].Members, test) ||
		!slices.Contains(opened[0].Members, review) || !slices.Equal(opened[0].Failed, []string{producer}) {
		t.Fatalf("publishing and replaying the failure opened %+v, want one round holding the tester and reviewer", opened)
	}
	f.reportFor(t, review, reviewBinding, reviewer, report.Facts{Summary: "Review complete", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"})
	finished := f.workflow(t)
	if len(finished.FailureRounds) != 0 || len(finished.Attempts) != 4 {
		t.Fatalf("the owed review did not reopen the producer once: %+v", finished)
	}
}

func TestTaskTesterSettlesWhenOnlyVerificationBasisClears(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	pass := checkStateAt{check: "functional-proof", state: "yes", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, pass)
	var basis string
	if err := f.database.Pool.QueryRow(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id()
		where issue_key = $1 returning basis_owed::text`, f.issue.Key).Scan(&basis); err != nil || basis == "" {
		t.Fatalf("mark the existing verification basis owed: %q %v", basis, err)
	}
	receipt := f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Test recorded", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	events := f.publishAt(t, taskWorkflowHead, &basis, pass)
	if slices.ContainsFunc(events, func(e model.Event) bool { return e.Type == model.CheckStateChangedEventType }) {
		t.Fatalf("the fixture changed a check state instead of clearing only the basis: %+v", events)
	}
	var owed bool
	if err := f.database.Pool.QueryRow(t.Context(), `select basis_owed is not null from check_state_serials where issue_key = $1`, f.issue.Key).
		Scan(&owed); err != nil || owed {
		t.Fatalf("the verification basis was not cleared: owed=%t err=%v", owed, err)
	}
	f.requireStoredDecision(t, receipt.ID, "pass")
	if len(events) != 1 || events[0].Type != report.TaskChangedEvent || events[0].IssueKey == nil || *events[0].IssueKey != f.issue.Key {
		t.Fatalf("settling the stored decision emitted %+v, want one task wake for %s", events, f.issue.Key)
	}
	workflow := f.workflow(t)
	if len(workflow.Attempts) != 1 || !workflow.Attempts[0].PassStands || len(workflow.FailureRounds) != 0 {
		t.Fatalf("the current test did not settle after a basis-only publication: %+v", workflow)
	}
}

func TestTaskCIFailureOnFixHeadOpensNewRoundAfterPriorRoundCloses(t *testing.T) {
	const fixedHead = "abcdef0123456789abcdef0123456789abcdef01"
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	producer := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	f.reportFor(t, producer, f.confirmAt(t, producer, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
	failedCI := checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, failedCI)
	first := f.workflow(t)
	if len(first.CIFailures) != 1 || len(first.FailureRounds) != 1 || first.CIFailures[0].Source != producer {
		t.Fatalf("the first CI failure did not open a fix: %+v", first)
	}
	prior := first.CIFailures[0]
	f.reportFor(t, prior.Fix, f.confirmAt(t, prior.Fix, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Applied the first CI fix", Verdict: "pass", Commit: fixedHead})
	if closed := f.workflow(t); len(closed.FailureRounds) != 0 {
		t.Fatalf("the first fix left a round open: %+v", closed.FailureRounds)
	}
	writeHead(t, f.database, settlementRepo, settlementPull, fixedHead, "open", f.issue.Key)
	f.publishAt(t, fixedHead, nil, failedCI)
	f.publishAt(t, fixedHead, nil, failedCI)
	after := f.workflow(t)
	if len(after.CIFailures) != 2 || len(after.FailureRounds) != 1 || len(after.Attempts) != 3 {
		t.Fatalf("the new CI failure and its replay did not open exactly one new fix: %+v", after)
	}
	next := after.CIFailures[1]
	if next.Source != prior.Fix || next.Fix == prior.Fix || next.Head != fixedHead || next.Round == prior.Round {
		t.Fatalf("new failure %+v did not start a different round and fix on %s after %+v", next, fixedHead, prior)
	}
}

func TestTaskProducerConsumesCIRecordedBeforeItsReport(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	producer := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	binding := f.confirmAt(t, producer, worker, taskWorkflowHead)
	failedCI := checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure", version: 1}
	events := f.publishAt(t, taskWorkflowHead, nil, failedCI)
	if len(events) == 0 {
		t.Fatal("the fixture did not publish the CI failure")
	}
	if pending := f.workflow(t); len(pending.CIFailures) != 0 || len(pending.FailureRounds) != 0 {
		t.Fatalf("CI opened a fix before the producer reported its matching revision: %+v", pending)
	}
	facts := report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead}
	first := f.reportFor(t, producer, binding, worker, facts)
	if replay := f.reportFor(t, producer, binding, worker, facts); replay.ID != first.ID {
		t.Fatalf("report replay returned %s, want %s", replay.ID, first.ID)
	}
	after := f.workflow(t)
	if len(after.CIFailures) != 1 || len(after.FailureRounds) != 1 || len(after.Attempts) != 2 ||
		after.CIFailures[0].Source != producer || after.CIFailures[0].Head != taskWorkflowHead {
		t.Fatalf("the producer's report did not consume exactly one recorded CI failure: %+v", after)
	}
	var published int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2`,
		f.issue.Key, model.CheckStateChangedEventType).Scan(&published); err != nil || published != len(events) {
		t.Fatalf("reporting published %d check events, want the same %d events from the earlier publication: %v", published, len(events), err)
	}

	fix := after.CIFailures[0].Fix
	f.reportFor(t, fix, f.confirmAt(t, fix, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Fix kept the same revision", Verdict: "pass", Commit: taskWorkflowHead})
	f.publishAt(t, taskWorkflowHead, nil, failedCI)
	unchanged := f.workflow(t)
	if len(unchanged.CIFailures) != 1 || len(unchanged.FailureRounds) != 0 || len(unchanged.Attempts) != 2 {
		t.Fatalf("the same reported revision and check started a second fix: %+v", unchanged)
	}
}

type taskCIDelivery struct {
	Target  string
	Body    string
	Session string
	Type    string
	EventID int64
}

func taskCIFailureDeliveries(t *testing.T, f taskSettlementFixture) []taskCIDelivery {
	t.Helper()
	rows, err := f.database.Pool.Query(t.Context(), `
		select m.target, m.body, d.session_id, e.type, e.id
		from messages m
		join message_deliveries d on d.message_id = m.id
		join delivery_intents i on i.post_id = m.id and i.attempt = d.attempt
		join events e on e.id = i.event_id and e.issue_key = m.issue_key
		where m.issue_key = $1
		order by e.seq, m.id
	`, f.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var notices []taskCIDelivery
	for rows.Next() {
		var notice taskCIDelivery
		if err := rows.Scan(&notice.Target, &notice.Body, &notice.Session, &notice.Type, &notice.EventID); err != nil {
			t.Fatal(err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return notices
}

func TestTaskCIActiveFixReceivesEachManualFinding(t *testing.T) {
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	work := f.take(t, "work", f.team)
	worker := f.worker(t, "session-ci-findings-implementer")
	f.reportFor(t, work, f.confirmAt(t, work, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Implemented work", Commit: taskWorkflowHead, Body: "{}"})
	test, review := f.take(t, "test", f.team), f.take(t, "review", f.team)
	tester, reviewer := f.worker(t, "session-ci-findings-tester"), f.worker(t, "session-ci-findings-reviewer")
	testBinding := f.confirmAt(t, test, tester, taskWorkflowHead)
	reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild())
	view := f.workflow(t)
	if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work || len(view.FailureRounds) != 1 {
		t.Fatalf("UNKNOWN: no current CI fix for %s: %+v", work, view.CIFailures)
	}
	fix := view.CIFailures[0].Fix
	fixer := f.worker(t, tourRecipient)
	fixBinding := f.confirmAt(t, fix, fixer, taskWorkflowHead)
	held := taskAttemptIn(t, f.workflow(t), fix)
	launch := held.LatestLaunch()
	if !held.Current || held.Report != nil || launch == nil || launch.Session != fixer.Token {
		t.Fatalf("UNKNOWN: the known recipient does not hold the live fix: %+v", held)
	}
	initialNotices := len(taskCIFailureDeliveries(t, f))
	var queued []model.DeliveryIntent
	for _, finding := range []struct {
		attempt, binding string
		author           tourCaller
		summary, body    string
	}{
		{test, testBinding, tester, "Independent tester observed a failing case", `{"finding":"specific test finding"}`},
		{review, reviewBinding, reviewer, "Reviewer found a missing edge case", `{"finding":"specific review finding"}`},
	} {
		facts := report.Facts{Summary: finding.summary, Verdict: "fail", FailedTasks: []string{"work"}, Commit: taskWorkflowHead, Body: finding.body}
		receipt := f.reportFor(t, finding.attempt, finding.binding, finding.author, facts)
		if replay := f.reportFor(t, finding.attempt, finding.binding, finding.author, facts); replay.ID != receipt.ID {
			t.Fatalf("the same finding replaced receipt %s with %s", receipt.ID, replay.ID)
		}
		var eventID int64
		if err := f.database.Pool.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3`,
			f.issue.Key, report.Event, receipt.ID).Scan(&eventID); err != nil || eventID == 0 {
			t.Fatalf("UNKNOWN: the accepted finding %s had no exact event: %d %v", receipt.ID, eventID, err)
		}
		var matching []taskCIDelivery
		for _, notice := range taskCIFailureDeliveries(t, f) {
			if notice.EventID == eventID {
				matching = append(matching, notice)
			}
		}
		if len(matching) != 1 || matching[0].Target != "session:"+fixer.Token || matching[0].Session != fixer.Token ||
			!strings.Contains(matching[0].Body, receipt.ID) || !strings.Contains(matching[0].Body, finding.summary) ||
			!strings.Contains(matching[0].Body, finding.body) {
			t.Errorf("manual report %s owed one direct finding to %s with its exact report evidence, got %+v",
				receipt.ID, fixer.Token, matching)
		} else {
			intents, err := readDeliveryIntents(t.Context(), f.database.Pool, `event_id = $1 and state = 'pending'`, eventID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("UNKNOWN: the finding did not remain queued for the active repair: %+v %v", intents, err)
			}
			queued = append(queued, intents[0])
		}
	}
	if after := f.workflow(t); len(after.CIFailures) != 1 || len(after.Attempts) != len(view.Attempts) ||
		len(after.FailureRounds) != 1 || taskSlotIn(t, after, "work").Attempt != fix {
		t.Errorf("manual findings changed the current fix or created another return: %+v", after.CIFailures)
	}
	if notices := taskCIFailureDeliveries(t, f); len(notices) != initialNotices+2 {
		t.Errorf("two findings and their replays changed %d initial notices to %d, want exactly two additional notices", initialNotices, len(notices))
	}
	if len(queued) != 2 {
		return
	}
	relayTaskNoticeAtSendTurn(t, f, queued[0], func() {
		f.reportFor(t, fix, fixBinding, fixer,
			report.Facts{Summary: "Finished the repairs", Commit: taskWorkflowHead, Verdict: "pass", Body: "{}"})
		settled := f.workflow(t)
		if len(settled.FailureRounds) != 0 || taskAttemptIn(t, settled, fix).Report == nil {
			t.Fatalf("UNKNOWN: the live fix's round did not finish: %+v", settled.FailureRounds)
		}
	})
	relaySeededIntents(t, f.served, f.database, queued[1].PostID)
	for _, intent := range queued {
		delivery, err := loadMessageDeliveryAttempt(t.Context(), f.database.Pool, intent.PostID, 1)
		if err != nil || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
			t.Errorf("finding %s reached a repair after the round finished: %+v %v", intent.PostID, delivery, err)
		}
		retry := dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/messages/"+intent.PostID+"/deliveries",
			map[string]any{"delivery": "aside"}, "alice")
		if retry.Code != http.StatusCreated {
			t.Fatalf("UNKNOWN: the signed operator did not reach the mounted retry route: HTTP %d %s", retry.Code, retry.Body)
		}
		retryAttempt := decodeBody[model.MessageDelivery](t, retry)
		if retryAttempt.Attempt != 2 || retryAttempt.Delivery != "aside" {
			t.Fatalf("UNKNOWN: the retry did not create the exact new-mode attempt: %+v", retryAttempt)
		}
		attempts, err := readDeliveryIntents(t.Context(), f.database.Pool,
			`post_kind = 'message' and post_id = $1 and attempt = 2`, intent.PostID)
		if err != nil || len(attempts) != 1 {
			t.Fatalf("UNKNOWN: no exact retry intent for %s: %+v (%v)", intent.PostID, attempts, err)
		}
		retried := attempts[0]
		if intent.EventID == nil || retried.EventID == nil || *retried.EventID != *intent.EventID ||
			retried.EventSeq != intent.EventSeq || retried.DedupeID != intent.DedupeID {
			t.Errorf("the mounted retry lost the automatic finding's source or identity: original %+v, retry %+v", intent, retried)
		}
		relaySeededIntents(t, f.served, f.database, intent.PostID)
		delivery, err = loadMessageDeliveryAttempt(t.Context(), f.database.Pool, intent.PostID, retryAttempt.Attempt)
		if err != nil || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
			t.Errorf("the mounted retry delivered a stale automatic finding: %+v (%v)", delivery, err)
		}
	}
}

func relayTaskNoticeAtSendTurn(t *testing.T, f taskSettlementFixture, intent model.DeliveryIntent, whileHeld func()) {
	t.Helper()
	blocked := model.NewSendTurn(nil)
	t.Cleanup(func() { blocked.Release(true) })
	turn := model.NewSendTurn(blocked)
	result := make(chan error, 1)
	go func() {
		_, err := f.served.background().RelayIntent(t.Context(), intent, turn, model.Fence{})
		result <- err
	}()
	testwait.UntilBeforeAnswer(t, "the outbox to renew its claim for the prepared delivery", "the held relay", result, func() (bool, bool) {
		var prepared bool
		if err := f.database.Pool.QueryRow(t.Context(), `select coalesce(claimed_at > first_tried_at, false)
			from delivery_intents where id = $1`, intent.ID).Scan(&prepared); err != nil {
			t.Fatal(err)
		}
		return prepared, prepared
	})
	whileHeld()
	blocked.Release(true)
	if err := testwait.Receive(t, "the task notice relay to finish", result); err != nil {
		t.Fatal(err)
	}
}

func TestTaskCIFindingMailboxRetryRequiresActiveRepair(t *testing.T) {
	for _, control := range []string{"active-repair", "finished-repair"} {
		t.Run(control, func(t *testing.T) {
			f := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			work := f.take(t, "work", f.team)
			implementer := f.worker(t, "session-mailbox-implementer")
			f.reportFor(t, work, f.confirmAt(t, work, implementer, taskWorkflowHead), implementer,
				report.Facts{Summary: "Implemented work", Commit: taskWorkflowHead, Body: "{}"})
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-mailbox-reviewer")
			reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
			f.publishAt(t, taskWorkflowHead, nil, failedBuild())
			view := f.workflow(t)
			if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work || len(view.FailureRounds) != 1 {
				t.Fatalf("UNKNOWN: the provider did not start one exact repair: %+v", view.CIFailures)
			}
			fix := view.CIFailures[0].Fix
			fixer := f.worker(t, tourRecipient)
			fixBinding := f.confirmAt(t, fix, fixer, taskWorkflowHead)
			finding := f.reportFor(t, review, reviewBinding, reviewer, report.Facts{
				Summary: "Manual finding for the repair mailbox", Verdict: "fail", FailedTasks: []string{"work"}, Commit: taskWorkflowHead, Body: "{}",
			})
			intents, err := readDeliveryIntents(t.Context(), f.database.Pool, `event_id in (
				select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3) and state = 'pending'`,
				f.issue.Key, report.Event, finding.ID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("UNKNOWN: no exact automatic intent for finding %s: %+v (%v)", finding.ID, intents, err)
			}
			original := intents[0]
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+fixer.Token {
					WriteJSON(w, http.StatusOK, map[string]string{"session_id": fixer.Token, "state": dispatchenvoy.StateGone})
					return
				}
				t.Errorf("the gone-session fixture did not expect %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			t.Cleanup(listener.Close)
			f.served.deps.Envoy = dispatchenvoy.New(listener.URL)
			gone, err := f.served.deps.Envoy.SessionIncludingStopped(t.Context(), fixer.Token)
			if err != nil || gone.SessionID != fixer.Token || gone.State != dispatchenvoy.StateGone {
				t.Fatalf("UNKNOWN: the real registry client did not read the target as gone: %+v (%v)", gone, err)
			}
			f.served.deps.AgentPublisher = nil
			expireFindingTakeover(t, f, original.ID)
			relaySeededIntents(t, f.served, f.database, original.PostID)
			delivery, err := loadMessageDeliveryAttempt(t.Context(), f.database.Pool, original.PostID, 1)
			if err != nil || delivery.State != model.DeliveryStateFailed || delivery.EnvelopeID != nil ||
				delivery.Error == nil || !strings.HasPrefix(*delivery.Error, contracts.NoLiveSession) {
				t.Fatalf("UNKNOWN: the original attempt did not fail without a mailbox publisher: %+v (%v)", delivery, err)
			}
			if control == "finished-repair" {
				f.reportFor(t, fix, fixBinding, fixer, report.Facts{Summary: "Finished the repair", Commit: taskWorkflowHead, Verdict: "pass", Body: "{}"})
				if after := f.workflow(t); len(after.FailureRounds) != 0 || taskAttemptIn(t, after, fix).Report == nil {
					t.Fatalf("UNKNOWN: the repair's active round did not finish: %+v", after.FailureRounds)
				}
			}
			publisher := NewAgentPublishRecorder()
			f.served.deps.AgentPublisher = publisher
			retry := decodeBody[model.MessageDelivery](t, wantStatus(t, "retry through the mounted route",
				dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/messages/"+original.PostID+"/deliveries",
					map[string]string{"delivery": "aside"}, "alice"), http.StatusCreated))
			retries, err := readDeliveryIntents(t.Context(), f.database.Pool, `post_kind = 'message' and post_id = $1 and attempt = 2 and state = 'pending'`, original.PostID)
			if err != nil || retry.Attempt != 2 || len(retries) != 1 {
				t.Fatalf("UNKNOWN: no mounted retry pending for the exact finding: %+v (%v)", retries, err)
			}
			if retried := retries[0]; retried.EventID == nil || original.EventID == nil || *retried.EventID != *original.EventID ||
				retried.EventSeq != original.EventSeq || retried.DedupeID != original.DedupeID {
				t.Fatalf("UNKNOWN: the retry lost its original finding provenance: original %+v, retry %+v", original, retried)
			}
			expireFindingTakeover(t, f, retries[0].ID)
			relaySeededIntents(t, f.served, f.database, original.PostID)
			published := publisher.Published()
			delivery, err = loadMessageDeliveryAttempt(t.Context(), f.database.Pool, original.PostID, 2)
			if err != nil {
				t.Fatal(err)
			}
			if control == "active-repair" {
				if len(published) != 1 || published[0].Topic != contracts.LegacyAgentSubject(fixer.Token) ||
					published[0].DedupeKey != contracts.AgentSendDedupeKey(fixer.Token, original.DedupeID) ||
					!strings.Contains(published[0].PayloadSummary+published[0].Payload, finding.ID) ||
					delivery.State != model.DeliveryStateQueued || delivery.EnvelopeID == nil {
					t.Fatalf("UNKNOWN: the active repair's mailbox control did not publish its exact automatic finding: %+v with delivery %+v", published, delivery)
				}
			} else if len(published) != 0 || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
				t.Fatalf("mailbox fallback published a finding after its repair finished: %+v with delivery %+v", published, delivery)
			}
		})
	}
}

func expireFindingTakeover(t *testing.T, f taskSettlementFixture, intent string) {
	t.Helper()
	var expired bool
	if err := f.database.Pool.QueryRow(t.Context(), `update delivery_intents set first_tried_at = now() - interval '1 hour'
		where id = $1 and state = 'pending' and first_tried_at is null returning first_tried_at < now() - interval '1 minute'`,
		intent).Scan(&expired); err != nil || !expired {
		t.Fatalf("UNKNOWN: the exact intent did not move past the listener takeover window: %t (%v)", expired, err)
	}
}
