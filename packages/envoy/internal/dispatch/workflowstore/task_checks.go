package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

// TestedHead uses the reported commit or the confirmed launch revision when the report omits it.
// A historical or imported report keeps this rule, since its completion is not now.
func TestedHead(placement *report.Placement, commit string) string {
	if commit != "" {
		return commit
	}
	return placement.Revision
}

// CompletionHead uses the commit a live testing report names. If the report omits it, Dispatch
// uses the current head of the launch's own pull request, or the launch revision when no pull
// is bound. An unavailable pull head leaves the report waiting.
func CompletionHead(placement *report.Placement, commit string, pull TaskPullHead) string {
	if commit == "" && placement.PullRequest > 0 {
		if pull.RepositoryID == placement.RepositoryID && pull.PullRequestID == placement.PullID && usableTestingPullHead(pull) {
			return pull.Head
		}
		return ""
	}
	return TestedHead(placement, commit)
}

func (w *TaskWorkflow) testedHead(a *TaskAttempt, placement *report.Placement) string {
	if a.TestedCommit != "" {
		return a.TestedCommit
	}
	if w.byAttempt[a.ID].awaitingTestedPullHead {
		return ""
	}
	return TestedHead(placement, a.Report.Commit)
}

func usableTestingPullHead(pull TaskPullHead) bool {
	return pull.Identified() && !pull.Ambiguous && commitid.Valid(pull.Head) && !commitid.Zero(pull.Head)
}

// PinWaitingTesterReports records the first usable signed head on live waiting reports whose
// launch identifies that exact pull. The caller holds the pull identity lock for the head write.
func PinWaitingTesterReports(ctx context.Context, tx pgx.Tx, repository string, number int, repositoryID, pullID int64, commit string) error {
	current, err := ReadTaskPullHeadByID(ctx, tx, repository, number, repositoryID, pullID)
	if err != nil {
		return err
	}
	if !usableTestingPullHead(current) || current.Head != commit {
		return nil
	}
	_, err = tx.Exec(ctx, `
		with pinned as (
			update workflow_run_reports r
			set tested_commit = $4, awaiting_tested_pull_head = false
			from pull_request_heads h
			join workflow_run_launches l on l.placement->>'pull_request' = h.number::text
			  and l.placement->>'repository_id' = h.pull_repository_id::text and l.placement->>'pull_id' = h.pull_request_id::text
			cross join lateral (values (lower(l.placement->>'repository'), h.number, h.pull_repository_id, h.pull_request_id))
			  s(repo, number, repository_id, pull_id),
			workflow_task_slots slot, workflow_task_attempts a, issues i
			where h.repo = $5 and h.number = $1 and h.pull_repository_id = $2 and h.pull_request_id = $3 and h.head_sha = $4
			  and h.event_at is not distinct from $6::timestamptz
			  and coalesce(r.awaiting_tested_pull_head, false) and r.tested_commit is null
			  and r.state in ('accepted', 'applied') and r.task_decision = 'waiting'
			  and (l.issue_key, l.run_id, l.launch) = (r.issue_key, r.run_id, r.launch) and not l.retired
			  and not (`+taskPullSupersededByIncomplete+`)
			  and (slot.issue_key, slot.attempt) = (r.issue_key, r.run_id) and slot.closed_at is null and not slot.cancelled
			  and (a.issue_key, a.id) = (r.issue_key, r.run_id) and a.task->'revoked_by_fold' is distinct from 'true'::jsonb
			  and i.key = r.issue_key and i.closed_at is null
			  and not exists (select from workflow_run_launches n
			      where (n.issue_key, n.run_id) = (l.issue_key, l.run_id) and n.launch > l.launch)
			returning r.issue_key
		)
		select check_scope_owe_issue(issue_key) from (select distinct issue_key from pinned order by issue_key) issues`,
		number, repositoryID, pullID, commit, repository, current.EventAt)
	return err
}

// checkedCommit is the commit a checking task's current report stands on: the commit it names, or
// for a testing report that names none, the commit Dispatch tested.
func checkedCommit(a *TaskAttempt) string {
	switch {
	case a.Report == nil:
		return ""
	case a.Report.Commit != "":
		return a.Report.Commit
	}
	return a.TestedCommit
}

func (w *TaskWorkflow) testingDecisionFinal(a *TaskAttempt) bool {
	saved := w.byAttempt[a.ID].decision
	if saved == report.TaskFail {
		return true
	}
	return saved == report.TaskPass && (a.CheckSerial == 0 || slices.ContainsFunc(w.Defects, func(defect TaskDefect) bool {
		return defect.Receipt == a.Report.ID
	}))
}

func (w *TaskWorkflow) testingInputsMatchPlan(a *TaskAttempt) bool {
	slot := w.Slot(a.TaskKey)
	if slot == nil {
		return false
	}
	task := w.PlanTask(slot.ID)
	if task == nil || task.TaskKey() != a.TaskKey || !task.withRoleTypeFrom(a).Testing() {
		return false
	}
	return w.localInputsMatchPlan(a, *task)
}

func (w *TaskWorkflow) localInputsMatchPlan(a *TaskAttempt, task PlanTask) bool {
	selected := make(map[string]bool, len(a.Inputs))
	if !w.visitLocalTaskInputs(task, func(input *PlanTask, attests bool) bool {
		key := input.TaskKey()
		if input.ChildIssue == "" && !w.completedWithoutCommitSatisfies(task, *input, w.Slot(key), attests) {
			selected[key] = selected[key] || attests
		}
		return true
	}) || len(selected) != len(a.Inputs) {
		return false
	}
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil {
			return false
		}
		attests, ok := selected[input.TaskKey]
		if !ok || attests != edge.Attests {
			return false
		}
		delete(selected, input.TaskKey)
	}
	return true
}

type protectedTestDelivery struct {
	Repository, Head, Base, Merge string
	Number                        int
}

type protectedTestInput struct {
	Attempt, Receipt string
	Attests          bool
}

type protectedTestEvidence struct {
	Delivery        protectedTestDelivery
	CheckRepository string `json:",omitempty"`
	Finalization    string
	Serial          int64
	Agent, Session  string
	Inputs          []protectedTestInput
}

func (w *TaskWorkflow) protectedTestBasis(a *TaskAttempt) (protectedTestEvidence, *TaskPull, *TaskAttempt) {
	launch := a.LatestLaunch()
	if w.byAttempt[a.ID].decision != report.TaskPass || a.CheckSerial <= 0 || a.Report == nil || launch == nil ||
		launch.Placement == nil || launch.Retired || launch.Agent == "" ||
		!a.Report.ForLaunch(w.Issue, a.ID, uint64(launch.Number), launch.Session) ||
		w.TaskResultAttempt(w.Slot(a.TaskKey)) != a {
		return protectedTestEvidence{}, nil, nil
	}
	placement := launch.Placement
	head := w.testedHead(a, placement)
	if head == "" {
		return protectedTestEvidence{}, nil, nil
	}
	basis := protectedTestEvidence{Serial: a.CheckSerial, Agent: launch.Agent, Session: launch.Session}
	var delivered *TaskAttempt
	var deliveredPull *TaskPull
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil || input.Report == nil || w.TaskResultAttempt(w.Slot(input.TaskKey)) != input {
			return protectedTestEvidence{}, nil, nil
		}
		basis.Inputs = append(basis.Inputs, protectedTestInput{Attempt: edge.Attempt, Receipt: input.Report.ID, Attests: edge.Attests})
		if !edge.Attests {
			continue
		}
		pull := w.ReportedPull(input)
		if !w.suppliesPullOutput(input, pull) || !input.Delivered || !w.IndependentOf(a, input) ||
			pull == nil || pull.State != "merged" || pull.Merge == "" || !pull.Protected ||
			pull.Head != head ||
			(placement.PullRequest > 0 && (!strings.EqualFold(pull.Repository, placement.Repository) || placement.PullRequest != pull.Number)) ||
			(placement.PullRequest == 0 && !strings.EqualFold(pull.Repository, placement.Repository) &&
				!strings.EqualFold(w.pullCheckRepository(pull), placement.Repository)) {
			return protectedTestEvidence{}, nil, nil
		}
		merge := protectedTestDelivery{Repository: strings.ToLower(pull.Repository), Head: pull.Head,
			Base: pull.Base, Merge: pull.Merge, Number: pull.Number}
		if delivered != nil && merge != basis.Delivery {
			return protectedTestEvidence{}, nil, nil
		}
		basis.Delivery, delivered, deliveredPull = merge, input, pull
		basis.CheckRepository = strings.ToLower(w.pullCheckRepository(pull))
	}
	if delivered == nil {
		pull := w.OpeningTaskPull()
		if pull == nil || pull.State != "merged" || pull.Merge == "" || !pull.Protected || pull.Head != head ||
			placement.PullRequest != pull.Number || !strings.EqualFold(placement.Repository, pull.Repository) {
			return protectedTestEvidence{}, nil, nil
		}
		basis.Delivery = protectedTestDelivery{Repository: strings.ToLower(pull.Repository), Head: pull.Head,
			Base: pull.Base, Merge: pull.Merge, Number: pull.Number}
		basis.CheckRepository = strings.ToLower(w.pullCheckRepository(pull))
		deliveredPull = pull
	}
	return basis, deliveredPull, delivered
}

func (w *TaskWorkflow) protectedTestPassStands(a *TaskAttempt) bool {
	basis, pull, _ := w.protectedTestBasis(a)
	if pull == nil {
		return false
	}
	set := w.checkSet(basis.CheckRepository, basis.Delivery.Head)
	saved := w.byAttempt[a.ID].protectedTestEvidence
	if saved == nil {
		// A delivered subject can still have its old set while the pruning wake
		// is pending. Only a previously settled pass on that delivery can stand.
		return set != nil && w.checkFacts(set).scopePending && w.protectedTestChecksStand(basis, pull, set)
	}
	return set == nil && saved.Finalization != "" && basis.CheckRepository == saved.checkRepository() &&
		basis.Delivery == saved.Delivery && basis.Serial == saved.Serial &&
		basis.Agent == saved.Agent && basis.Session == saved.Session && slices.Equal(basis.Inputs, saved.Inputs)
}

func (basis protectedTestEvidence) checkRepository() string {
	if basis.CheckRepository != "" {
		return basis.CheckRepository
	}
	return basis.Delivery.Repository
}

func (w *TaskWorkflow) protectedTestChecksStand(basis protectedTestEvidence, pull *TaskPull, set *TaskCheckSet) bool {
	if set == nil || set.Serial < basis.Serial {
		return false
	}
	facts := w.checkFacts(set)
	if scope := facts.pullChecks; scope != nil && scope.Pulls != nil &&
		(facts.checkArtifact != w.verificationArtifact || scope.VerificationVersion != w.verificationVersion) {
		return false
	}
	// The pruning wake does not replace the verdicts, and a settle that stopped can
	// have taken the set's stamp. The current Verification version and exact pull
	// scope must still match.
	pruning, stored := facts, *set
	pruning.scopePending, stored.Current = false, !facts.basisOwed
	ids, known := w.taskPullChecks(&stored, pruning, pull, basis.Delivery.Number)
	if !known {
		return false
	}
	waiting, failed, _ := testingCheckVerdicts(set, ids)
	return !waiting && !failed
}

// RetainProtectedTestEvidence keeps a standing test only when settlement removes
// the exact check set of a protected delivery. A newly published set supersedes
// that evidence, even if it names the same head.
func (w *TaskWorkflow) RetainProtectedTestEvidence(ctx context.Context, tx pgx.Tx, keepsSet func(repo, head string) bool) error {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !w.TaskForAttempt(a).Testing() || a.Report == nil {
			continue
		}
		if saved := w.byAttempt[a.ID].protectedTestEvidence; saved != nil {
			if keepsSet(saved.checkRepository(), saved.Delivery.Head) {
				if _, err := tx.Exec(ctx, `update workflow_run_reports set protected_test_evidence = null
					where issue_key = $1 and id = $2`, w.Issue, a.Report.ID); err != nil {
					return err
				}
			}
			continue
		}
		if !a.PassStands {
			continue
		}
		basis, pull, delivered := w.protectedTestBasis(a)
		if pull == nil || keepsSet(basis.CheckRepository, basis.Delivery.Head) {
			continue
		}
		set := w.checkSet(basis.CheckRepository, basis.Delivery.Head)
		if !w.protectedTestChecksStand(basis, pull, set) {
			continue
		}
		reader := &dependencyResultsReader{q: tx}
		var delivery *protectedTaskDelivery
		var err error
		if delivered != nil {
			delivery, err = reader.protectedTaskFinalization(ctx, w, delivered)
		} else {
			delivery, err = reader.protectedPullFinalization(ctx, w, pull)
		}
		if err != nil {
			return err
		}
		if delivery == nil {
			continue
		}
		basis.Finalization = delivery.result.Evidence
		if _, err := tx.Exec(ctx, `update workflow_run_reports set protected_test_evidence = $3
			where issue_key = $1 and id = $2`, w.Issue, a.Report.ID, basis); err != nil {
			return err
		}
	}
	return nil
}

// ClosedTest is a tester's waiting report that SettleTaskChecks ended because each pull request it
// tests closed without a merge.
type ClosedTest struct {
	Task, Receipt string
}

// SettleTaskChecks decides the reports whose check states changed. It also returns the waiting
// tester reports it ended because their pull requests closed without a merge, since the checks
// there are no longer published and can never decide them.
func (w *TaskWorkflow) SettleTaskChecks(ctx context.Context, tx pgx.Tx, changedHead func(repo, head string) bool, legacy []LegacyTesterHead) ([]string, []ClosedTest, error) {
	var changed []string
	var closed []ClosedTest
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		if latest == nil || latest.Placement == nil || a.Report == nil || uint64(latest.Number) != a.Report.Launch {
			continue
		}
		legacyHeld := slices.ContainsFunc(legacy, func(wait LegacyTesterHead) bool { return wait.Attempt == a })
		placement := latest.Placement
		repository := placement.Repository
		head := w.testedHead(a, placement)
		if pull := w.Pull(repository, placement.PullRequest); pull != nil {
			repository = w.pullCheckRepository(pull)
		}
		task := w.TaskForAttempt(a)
		if task.ProducesWork() {
			if pull := w.ReportedPull(a); pull != nil {
				repository, head = w.pullCheckRepository(pull), a.Report.Commit
			}
		}
		saved := w.byAttempt[a.ID].decision
		closedWait := w.Open && a.Current && !latest.Retired && task.Testing() && saved == report.TaskWaiting &&
			w.testedPullsClosed(a, placement, head)
		relevant := legacyHeld && closedWait
		if task.Testing() {
			w.visitTestingCheckTargets(a, placement, head, func(repo string, _ *TaskPull, _ int) {
				relevant = relevant || changedHead(repo, head)
			})
		} else {
			relevant = changedHead(repository, head)
		}
		if !relevant || (legacyHeld && !closedWait) {
			continue
		}
		changed = unionTaskIDs(changed, []string{w.Slot(a.TaskKey).ID})
		if err := w.SettleProducerCI(ctx, tx, a); err != nil {
			return nil, nil, err
		}
		if !w.Open || !a.Current || latest.Retired || !task.Testing() || w.testingDecisionFinal(a) {
			continue
		}
		decision, serial, tested := report.TaskWaiting, int64(0), TestingResult{}
		if !legacyHeld {
			decision, serial, tested = w.TestingDecision(a, placement, head)
		}
		if decision == report.TaskWaiting && closedWait {
			if err := w.RecordTaskDecision(ctx, tx, a, *a.Report, report.TaskStale, a.CheckSerial, nil, tested); err != nil {
				return nil, nil, err
			}
			closed = append(closed, ClosedTest{Task: a.Task, Receipt: a.Report.ID})
			continue
		}
		if decision == report.TaskWaiting || serial < a.CheckSerial || !w.testingInputsMatchPlan(a) {
			continue
		}
		outcome, err := w.taskOutcome(a, a.Report.Facts, decision, serial, tested)
		if err != nil || saved == outcome.decision && serial == a.CheckSerial {
			continue
		}
		if err := w.RecordTaskDecision(ctx, tx, a, *a.Report, outcome.decision, outcome.serial, outcome.failed, tested); err != nil {
			return nil, nil, err
		}
	}
	if len(changed) != 0 {
		if err := w.FinishFailureRounds(ctx, tx); err != nil {
			return nil, nil, err
		}
	}
	return changed, closed, TaskReadinessChanged(ctx, tx, w.Plan, changed)
}

// testedPullsClosed reports whether each pull request that a's test reads at head closed without a merge.
func (w *TaskWorkflow) testedPullsClosed(a *TaskAttempt, placement *report.Placement, head string) bool {
	visited, closed := 0, 0
	w.visitTestingCheckTargets(a, placement, head, func(_ string, pull *TaskPull, _ int) {
		visited++
		if pull != nil && pull.State == "closed" {
			closed++
		}
	})
	return visited != 0 && closed == visited
}

// testReadsClosedPulls reports whether a's report is a test whose pull requests all closed without a merge.
func (w *TaskWorkflow) testReadsClosedPulls(a *TaskAttempt) bool {
	latest := a.LatestLaunch()
	if a.Report == nil || latest == nil || latest.Placement == nil || uint64(latest.Number) != a.Report.Launch ||
		!w.TaskForAttempt(a).Testing() {
		return false
	}
	return w.testedPullsClosed(a, latest.Placement, w.testedHead(a, latest.Placement))
}

//carry:part task_review_checks.go

//carry:part task_ci_results.go
