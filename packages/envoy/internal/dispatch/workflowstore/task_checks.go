package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestedHead uses the reported commit or the confirmed launch revision when the report omits it.
// A historical or imported report keeps this rule, since its completion is not now.
func TestedHead(placement *report.Placement, commit string) string {
	if commit != "" {
		return commit
	}
	return placement.Revision
}

// CompletionHead is the commit whose checks decide a testing report that arrives now: the commit
// it names, or else the current head of the launch's own pull request. A pull request that a
// repository rename or reuse put under the launch's name is not the launch's own.
func (w *TaskWorkflow) CompletionHead(placement *report.Placement, commit string) string {
	if commit == "" && placement.PullRequest > 0 {
		if pull := w.Pull(placement.Repository, placement.PullRequest); pull != nil && commitid.Valid(pull.Head) && !commitid.Zero(pull.Head) {
			facts := w.pullFacts(pull)
			if (report.ResultPullRequest{RepositoryID: placement.RepositoryID, PullID: placement.PullID}).MatchesIdentity(facts.repositoryID, facts.pullRequestID) {
				return pull.Head
			}
		}
	}
	return TestedHead(placement, commit)
}

// testedHead is the commit whose checks decide a's stored report. A report stored before Dispatch
// recorded that commit falls back to TestedHead.
func testedHead(a *TaskAttempt, placement *report.Placement) string {
	if a.TestedCommit != "" {
		return a.TestedCommit
	}
	return TestedHead(placement, a.Report.Commit)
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
	return saved == report.TaskPass && (a.CheckSerial == 0 || w.testingDefectRecorded(a))
}

func (w *TaskWorkflow) testingDefectRecorded(a *TaskAttempt) bool {
	return slices.ContainsFunc(w.Defects, func(defect TaskDefect) bool {
		return defect.Receipt == a.Report.ID
	})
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
	head := testedHead(a, placement)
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
func (w *TaskWorkflow) SettleTaskChecks(ctx context.Context, tx pgx.Tx, changedHead func(repo, head string) bool, evidence DeliveredTestingEvidence) ([]string, []ClosedTest, error) {
	var changed []string
	var closed []ClosedTest
	if evidence.Artifact != w.verificationArtifact || evidence.Version != w.verificationVersion {
		evidence.Read = nil
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		if latest == nil || latest.Placement == nil || a.Report == nil || uint64(latest.Number) != a.Report.Launch {
			continue
		}
		placement := latest.Placement
		repository := placement.Repository
		head := testedHead(a, placement)
		if pull := w.Pull(repository, placement.PullRequest); pull != nil {
			repository = w.pullCheckRepository(pull)
		}
		if w.TaskForAttempt(a).ProducesWork() {
			if pull := w.ReportedPull(a); pull != nil {
				repository, head = w.pullCheckRepository(pull), a.Report.Commit
			}
		}
		relevant := changedHead(repository, head)
		if !relevant && w.TaskForAttempt(a).Testing() {
			w.visitTestingCheckTargets(a, placement, head, func(repo string, _ *TaskPull, _ int) {
				relevant = relevant || changedHead(repo, head)
			})
		}
		if relevant {
			changed = unionTaskIDs(changed, []string{w.Slot(a.TaskKey).ID})
			if err := w.SettleProducerCI(ctx, tx, a); err != nil {
				return nil, nil, err
			}
		}
		saved := w.byAttempt[a.ID].decision
		if !w.Open || !a.Current || latest.Retired || !w.TaskForAttempt(a).Testing() ||
			!relevant && evidence.Read == nil {
			continue
		}
		final := w.testingDecisionFinal(a)
		if final && (saved != report.TaskPass || evidence.Read == nil || w.testingDefectRecorded(a)) {
			continue
		}
		decision, serial, tested := w.testingDecision(a, placement, head, false, evidence.Read)
		if final && (decision != report.TaskFail || len(tested.FailureResults) == 0) {
			continue
		}
		resultIDs := unionTaskIDs(tested.passResults, tested.FailureResults)
		if !relevant && len(resultIDs) == 0 {
			continue
		}
		if decision == report.TaskWaiting && saved == report.TaskWaiting && w.testedPullsClosed(a, placement, head) {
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
		if final && (len(outcome.failed) == 0 || slices.ContainsFunc(outcome.failed, func(id string) bool {
			input := w.Attempt(id)
			return input == nil || !input.Delivered || !slices.Contains(tested.Failed, id)
		})) {
			continue
		}
		if len(resultIDs) != 0 {
			var current bool
			err := store.AsOwnerIn(ctx, tx, store.OwnerJudgesChecks, func(q store.Queryer) error {
				return q.QueryRow(ctx, `select count(*) = cardinality($2::uuid[])
					from check_results r where r.issue_key = $1 and r.id = any($2::uuid[])
						and r.verdict = case when r.id = any($5::uuid[]) then 'pass' else 'fail' end
						and not r.ci_absent and not exists (
							select from check_result_retractions retracted where retracted.result_id = r.id)
						and not exists (
							select from check_results other
							where other.issue_key = r.issue_key and other.check_artifact_id = r.check_artifact_id
								and other.check_block_id = r.check_block_id and other.commit_sha = r.commit_sha
								and lower(coalesce(other.commit_repo, $4)) = lower(coalesce(r.commit_repo, $4))
								and (other.check_version = $3 or other.check_version = r.check_version or other.check_sha256 = r.check_sha256)
								and other.verdict in ('pass', 'fail') and other.verdict <> r.verdict
								and not other.ci_absent and other.event_seq > coalesce(r.event_seq, 0)
								and not exists (select from check_result_retractions retracted where retracted.result_id = other.id))`,
					w.Issue, resultIDs, evidence.Version, evidence.Repository, tested.passResults).Scan(&current)
			})
			if err != nil {
				return nil, nil, err
			}
			if !current {
				continue
			}
		}
		if err := w.RecordTaskDecision(ctx, tx, a, *a.Report, outcome.decision, outcome.serial, outcome.failed, tested); err != nil {
			return nil, nil, err
		}
		changed = unionTaskIDs(changed, []string{w.Slot(a.TaskKey).ID})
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
	return w.testedPullsClosed(a, latest.Placement, testedHead(a, latest.Placement))
}

//carry:part task_review_checks.go

//carry:part task_ci_results.go
