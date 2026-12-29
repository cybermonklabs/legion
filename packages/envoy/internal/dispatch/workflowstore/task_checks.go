package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestedHead uses the reported commit or the confirmed launch revision when the report omits it.
func TestedHead(placement *report.Placement, commit string) string {
	if commit != "" {
		return commit
	}
	return placement.Revision
}

// CompletionTestHead uses the task's confirmed pull when a native tester omits its commit.
func (w *TaskWorkflow) CompletionTestHead(placement *report.Placement, commit string) string {
	if commit != "" {
		return commit
	}
	pull := w.Pull(placement.Repository, placement.PullRequest)
	if pull == nil || pull.State != "open" && pull.State != "merged" {
		return ""
	}
	facts := w.pullFacts(pull)
	if facts.repositoryID == 0 || facts.pullRequestID == 0 ||
		placement.RepositoryID != 0 && placement.RepositoryID != facts.repositoryID ||
		placement.PullID != 0 && placement.PullID != facts.pullRequestID ||
		!strings.EqualFold(pull.HeadRepository, placement.Repository) {
		return ""
	}
	return pull.Head
}

// reportTestHead preserves the original subject of accepted native reports.
// Older reports keep the launch-based interpretation used at their acceptance.
func (w *TaskWorkflow) reportTestHead(a *TaskAttempt, placement *report.Placement) string {
	if head := w.byAttempt[a.ID].testedHead; head != nil {
		return *head
	}
	return TestedHead(placement, a.Report.Commit)
}

func (w *TaskWorkflow) mergeReportHead(a *TaskAttempt) string {
	if a == nil || a.Report == nil {
		return ""
	}
	if head := w.byAttempt[a.ID].testedHead; head != nil && PlanTask(a.Definition).Testing() {
		return *head
	}
	return a.Report.Commit
}

func (w *TaskWorkflow) reportChecksPull(a *TaskAttempt, repo string, number int) bool {
	if w.byAttempt[a.ID].testedHead == nil || !PlanTask(a.Definition).Testing() {
		return true
	}
	launch := reportLaunch(a, repo)
	pull := w.Pull(repo, number)
	if launch == nil || pull == nil {
		return false
	}
	placement := launch.Placement
	matched := false
	known := w.visitTestingCheckTargets(a, placement, w.mergeReportHead(a), func(_ string, scope *TaskPull, _ int, _ *TaskAttempt) {
		matched = matched || scope == pull
	})
	return known && matched
}

func (w *TaskWorkflow) testingPullIdentityMatches(a *TaskAttempt, placement *report.Placement, pull *TaskPull) bool {
	facts := w.pullFacts(pull)
	if placement.RepositoryID > 0 && placement.RepositoryID != facts.repositoryID ||
		placement.PullID > 0 && placement.PullID != facts.pullRequestID {
		return false
	}
	state := w.byAttempt[a.ID]
	return state.testedHead == nil ||
		(state.pullRepositoryID == 0 || state.pullRepositoryID == facts.repositoryID) &&
			(state.pullRequestID == 0 || state.pullRequestID == facts.pullRequestID)
}

// RecordTestingBasis stores the selected head without changing the submitted receipt.
// A non-null empty head records that there was no attested head at acceptance.
func (w *TaskWorkflow) RecordTestingBasis(ctx context.Context, tx pgx.Tx, a *TaskAttempt, receipt, head string, failed []string) error {
	if _, err := tx.Exec(ctx, `
		update workflow_run_reports set tested_head = $3, failed_checks = $4
		where issue_key = $1 and id = $2`, w.Issue, receipt, head, failed); err != nil {
		return err
	}
	state := w.byAttempt[a.ID]
	state.testedHead = &head
	w.byAttempt[a.ID] = state
	a.FailedChecks = failed
	return nil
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
	if task == nil || task.TaskKey() != a.TaskKey || !task.Testing() {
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

func (w *TaskWorkflow) protectedTestBasis(a *TaskAttempt) (protectedTestEvidence, *TaskAttempt) {
	launch := a.LatestLaunch()
	if w.byAttempt[a.ID].decision != report.TaskPass || a.CheckSerial <= 0 || a.Report == nil || launch == nil ||
		launch.Placement == nil || launch.Retired || launch.Agent == "" ||
		!a.Report.ForLaunch(w.Issue, a.ID, uint64(launch.Number), launch.Session) ||
		w.TaskResultAttempt(w.Slot(a.TaskKey)) != a {
		return protectedTestEvidence{}, nil
	}
	placement := launch.Placement
	head := w.reportTestHead(a, placement)
	if head == "" {
		return protectedTestEvidence{}, nil
	}
	basis := protectedTestEvidence{Serial: a.CheckSerial, Agent: launch.Agent, Session: launch.Session}
	var delivered *TaskAttempt
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil || input.Report == nil || w.TaskResultAttempt(w.Slot(input.TaskKey)) != input {
			return protectedTestEvidence{}, nil
		}
		basis.Inputs = append(basis.Inputs, protectedTestInput{Attempt: edge.Attempt, Receipt: input.Report.ID, Attests: edge.Attests})
		if !edge.Attests {
			continue
		}
		pull := w.ReportedPull(input)
		if !PlanTask(input.Definition).ProducesWork() || !input.Delivered || !w.IndependentOf(a, input) ||
			pull == nil || pull.State != "merged" || pull.Merge == "" || !pull.Protected ||
			pull.Head != head ||
			(placement.PullRequest > 0 && (!strings.EqualFold(pull.Repository, placement.Repository) ||
				placement.PullRequest != pull.Number || !w.testingPullIdentityMatches(a, placement, pull))) ||
			(placement.PullRequest == 0 && !strings.EqualFold(pull.Repository, placement.Repository) &&
				!strings.EqualFold(w.pullCheckRepository(pull), placement.Repository)) {
			return protectedTestEvidence{}, nil
		}
		merge := protectedTestDelivery{Repository: strings.ToLower(pull.Repository), Head: pull.Head,
			Base: pull.Base, Merge: pull.Merge, Number: pull.Number}
		if delivered != nil && merge != basis.Delivery {
			return protectedTestEvidence{}, nil
		}
		basis.Delivery, delivered = merge, input
		basis.CheckRepository = strings.ToLower(w.pullCheckRepository(pull))
	}
	return basis, delivered
}

func (w *TaskWorkflow) protectedTestPassStands(a *TaskAttempt) bool {
	basis, delivered := w.protectedTestBasis(a)
	if delivered == nil {
		return false
	}
	set := w.checkSet(basis.CheckRepository, basis.Delivery.Head)
	saved := w.byAttempt[a.ID].protectedTestEvidence
	if saved == nil {
		// A delivered subject can still have its old set while the pruning wake
		// is pending. Only a previously settled pass on that delivery can stand.
		return set != nil && w.checkFacts(set).scopePending && w.protectedTestChecksStand(basis, delivered, set)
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

func (w *TaskWorkflow) protectedTestChecksStand(basis protectedTestEvidence, delivered *TaskAttempt, set *TaskCheckSet) bool {
	if set == nil || set.Serial != basis.Serial {
		return false
	}
	facts := w.checkFacts(set)
	if scope := facts.pullChecks; scope != nil && scope.Pulls != nil &&
		(facts.checkArtifact != w.verificationArtifact || scope.VerificationVersion != w.verificationVersion) {
		return false
	}
	// The pruning wake does not replace the verdicts. The publication stamp,
	// current Verification version and exact pull scope must still match.
	pruning := facts
	pruning.scopePending = false
	ids, known := w.taskPullChecks(set, pruning, w.ReportedPull(delivered), basis.Delivery.Number)
	if !known {
		return false
	}
	missing, failed := testingCheckVerdicts(set, ids)
	return len(missing) == 0 && len(failed) == 0
}

// RetainProtectedTestEvidence keeps a standing test only when settlement removes
// the exact check set of a protected delivery. A newly published set supersedes
// that evidence, even if it names the same head.
func (w *TaskWorkflow) RetainProtectedTestEvidence(ctx context.Context, tx pgx.Tx, keepsSet func(repo, head string) bool) error {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !PlanTask(a.Definition).Testing() || a.Report == nil {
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
		basis, delivered := w.protectedTestBasis(a)
		if delivered == nil || keepsSet(basis.CheckRepository, basis.Delivery.Head) {
			continue
		}
		set := w.checkSet(basis.CheckRepository, basis.Delivery.Head)
		if !w.protectedTestChecksStand(basis, delivered, set) {
			continue
		}
		reader := &dependencyResultsReader{q: tx}
		delivery, err := reader.protectedTaskFinalization(ctx, w, delivered)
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

func (w *TaskWorkflow) SettleTaskChecks(ctx context.Context, tx pgx.Tx, changedHead func(repo, head string) bool) ([]string, error) {
	if err := w.capturePublishedTaskCI(ctx, tx, changedHead); err != nil {
		return nil, err
	}
	var changed []string
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		if latest == nil || latest.Placement == nil || a.Report == nil || uint64(latest.Number) != a.Report.Launch {
			continue
		}
		placement := latest.Placement
		repository := placement.Repository
		head := w.reportTestHead(a, placement)
		if pull := w.Pull(repository, placement.PullRequest); pull != nil {
			repository = w.pullCheckRepository(pull)
		}
		if PlanTask(a.Definition).ProducesWork() {
			if pull := w.ReportedPull(a); pull != nil {
				repository, head = w.pullCheckRepository(pull), a.Report.Commit
			}
		}
		relevant := changedHead(repository, head)
		if !relevant && PlanTask(a.Definition).Testing() {
			w.visitTestingCheckTargets(a, placement, head, func(repo string, _ *TaskPull, _ int, _ *TaskAttempt) {
				relevant = relevant || changedHead(repo, head)
			})
		}
		if !relevant {
			continue
		}
		changed = unionTaskIDs(changed, []string{w.Slot(a.TaskKey).ID})
		saved := w.byAttempt[a.ID].decision
		if !w.Open || !a.Current || latest.Retired || !PlanTask(a.Definition).Testing() || w.testingDecisionFinal(a) {
			continue
		}
		result := w.JudgeTesting(a, placement, head)
		var testing *TestingResult
		if w.byAttempt[a.ID].testedHead == nil {
			result.Decision = result.legacyDecision(false)
		} else {
			testing = &result
		}
		if result.Decision == report.TaskWaiting || result.Serial < a.CheckSerial || !w.testingInputsMatchPlan(a) {
			continue
		}
		outcome, err := w.taskOutcome(a, a.Report.Facts, result.Decision, result.Serial, testing)
		if err != nil && testing != nil && result.Decision == report.TaskFail {
			// Settle the check result without returning work outside the report's explicit targets.
			outcome = taskOutcome{decision: result.Decision, serial: result.Serial, failed: []string{}}
			err = nil
		}
		if err != nil || saved == outcome.decision && result.Serial == a.CheckSerial {
			continue
		}
		if w.byAttempt[a.ID].testedHead != nil {
			if err := w.RecordTestingBasis(ctx, tx, a, a.Report.ID, head, result.Failed); err != nil {
				return nil, err
			}
		}
		if err := w.RecordTaskDecision(ctx, tx, a, *a.Report, outcome.decision, outcome.serial, outcome.failed); err != nil {
			return nil, err
		}
	}
	if err := w.FinishFailureRounds(ctx, tx); err != nil {
		return nil, err
	}
	return changed, TaskReadinessChanged(ctx, tx, w.Plan, changed)
}

func (task PlanTask) ReviewsWork() bool {
	return task.Role != "acceptance" && !task.Testing() &&
		(task.Role == "reviewer" || task.Type == "review" || task.Type == "reviewing")
}

func (w *TaskWorkflow) reviewPulls(a *TaskAttempt, placement *report.Placement, head string) []*TaskPull {
	if placement.PullRequest > 0 {
		if pull := w.Pull(placement.Repository, placement.PullRequest); pull != nil {
			return []*TaskPull{pull}
		}
		return nil
	}
	var pulls []*TaskPull
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if !edge.Attests || input == nil || !PlanTask(input.Definition).ProducesWork() || input.Report == nil ||
			input.Report.Commit != head {
			continue
		}
		pull := w.ReportedPull(input)
		if pull != nil && strings.EqualFold(pull.Repository, placement.Repository) && !slices.Contains(pulls, pull) {
			pulls = append(pulls, pull)
		}
	}
	return pulls
}

func (w *TaskWorkflow) reviewReadyForSuccessor(a *TaskAttempt) bool {
	if !PlanTask(a.Definition).ReviewsWork() || a.Report == nil || a.Delivered {
		return true
	}
	launch := a.LatestLaunch()
	if launch == nil || launch.Placement == nil {
		return true
	}
	head := a.Report.Commit
	pulls := w.reviewPulls(a, launch.Placement, head)
	if len(pulls) == 0 {
		return launch.Placement.PullRequest == 0
	}
	for _, pull := range pulls {
		if pull.GitHubReadiness == nil || w.joiningPull(a, pull) != nil {
			continue
		}
		if !w.pullHoldsReport(pull, a.Report) {
			return false
		}
		if pull.State == "merged" && pull.Protected && pull.Merge != "" {
			continue
		}
		if pull.State != "open" || pull.GitHubReadiness.Head != pull.Head || pull.GitHubReadiness.State != report.GitHubReadinessYes {
			return false
		}
	}
	return true
}

// joiningPull returns the joined pull request that carries the review a made on pull to the merge
// instead of pull, or nil: the joined pull request of joinedPull, when it holds a's report. The
// joined pull request's own readiness gates that merge, so a forward merge into pull, or its close
// before the joined merge, does not hold a's successor.
func (w *TaskWorkflow) joiningPull(a *TaskAttempt, pull *TaskPull) *TaskPull {
	return w.joinedPull(a, pull, true)
}

// joinedPull returns the pull request of a separately merging task that joins an input a attests,
// or nil. That is so only when pull belongs only to joined inputs and never merges itself (it has
// no MergeProducer). With holding, the joined pull request must also hold a's report
// (pullHoldsReport): its head is the reviewed commit, or the gate carried a's receipt to it.
func (w *TaskWorkflow) joinedPull(a *TaskAttempt, pull *TaskPull, holding bool) *TaskPull {
	if w.MergeProducer(pull.Repository, pull.Number) != nil {
		return nil
	}
	for i := range w.Attempts {
		source := &w.Attempts[i]
		joined := w.ReportedPull(source)
		if joined == nil || joined == pull || w.MergeProducer(joined.Repository, joined.Number) != source ||
			holding && !w.pullHoldsReport(joined, a.Report) {
			continue
		}
		contributors := w.MergeContributors(source)
		for _, edge := range a.Inputs {
			input := w.Attempt(edge.Attempt)
			if !edge.Attests || input == nil || input.ID == source.ID {
				continue
			}
			if joinedInput := contributors[input.TaskKey]; joinedInput != nil && joinedInput.ID == input.ID {
				return joined
			}
		}
	}
	return nil
}

type ReviewCheckReadiness = report.ReviewCheckReadiness

type ReviewCIEvidence struct {
	Known    bool
	Runs     []cievidence.CheckRun
	Statuses []cievidence.Status
}

type ReviewCIEvidenceReader func(context.Context, store.Queryer, string, string) (ReviewCIEvidence, error)

func reviewChecksHold(reads []ReviewCheckReadiness) bool {
	return slices.ContainsFunc(reads, func(read ReviewCheckReadiness) bool {
		return read.Reason == "checks_pending" || read.Reason == "checks_unread" || read.Reason == "pull_not_current"
	})
}

func (w *TaskWorkflow) ReviewChecksPending(ctx context.Context, q store.Queryer, a *TaskAttempt, placement *report.Placement, head string, evidence ReviewCIEvidenceReader) (bool, error) {
	reads, err := w.readReviewChecks(ctx, q, a, placement, head, evidence)
	return reviewChecksHold(reads), err
}

// reviewPassAtALeftHead reports whether a is a review whose reported pass waits for CI at a head
// that each pull request it reads has left (readReviewChecks' pull_not_current): the evidence it
// waits for can never arrive at that head.
func (w *TaskWorkflow) reviewPassAtALeftHead(a *TaskAttempt) bool {
	launch := a.LatestLaunch()
	if a.Report == nil || a.Report.Verdict != "pass" || !PlanTask(a.Definition).ReviewsWork() ||
		launch == nil || launch.Placement == nil || a.Report.Commit == "" || a.Report.Commit != launch.Placement.Revision {
		return false
	}
	head := a.Report.Commit
	for _, pull := range w.reviewPulls(a, launch.Placement, head) {
		at := head
		if joined := w.joiningPull(a, pull); joined != nil {
			pull, at = joined, joined.Head
		}
		if pull.Head == at && pull.State != "closed" {
			return false
		}
	}
	return true
}

func (w *TaskWorkflow) ProjectReviewChecks(ctx context.Context, q store.Queryer, evidence ReviewCIEvidenceReader) error {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		launch := a.LatestLaunch()
		if !a.Current || !PlanTask(a.Definition).ReviewsWork() || a.Report == nil || a.Report.Verdict != "pass" ||
			launch == nil || launch.Retired || launch.Placement == nil ||
			!a.Report.ForLaunch(w.Issue, a.ID, uint64(launch.Number), launch.Session) {
			continue
		}
		read, err := w.readReviewChecks(ctx, q, a, launch.Placement, a.Report.Commit, evidence)
		if err != nil {
			return err
		}
		a.ReviewChecks = read
	}
	return nil
}

func (w *TaskWorkflow) readReviewChecks(ctx context.Context, q store.Queryer, a *TaskAttempt, placement *report.Placement, head string, evidence ReviewCIEvidenceReader) ([]ReviewCheckReadiness, error) {
	if head == "" || head != placement.Revision || !PlanTask(a.Definition).ReviewsWork() {
		return nil, nil
	}
	pulls := w.reviewPulls(a, placement, head)
	saved := w.byAttempt[a.ID].decision
	if len(pulls) == 0 && (saved == report.TaskWaiting || placement.PullRequest > 0) {
		return []ReviewCheckReadiness{{Repository: placement.Repository, Number: placement.PullRequest, Head: head, Reason: "pull_not_current"}}, nil
	}
	var reads []ReviewCheckReadiness
	for _, pull := range pulls {
		// A review of an input that a separately merging task's pull request joins reads its own CI
		// at the reviewed commit, and names the joined pull request, whatever state the input's own
		// pull request is in: that pull request never merges, so its forward merge or close leaves
		// the review to the joined one. The joined head is usually a join commit on the reviewed
		// commit, and the gate carries only a standing pass, so the review settles on its own CI.
		// That credits the joined merge with nothing: the gate's joined containment proof
		// (MergeEvidenceReads.JoinedContains) still decides whether the joined head keeps the
		// reviewed commit, and so whether the joined merge carries the review. Without such a pull
		// request the review keeps reading its own.
		joined := w.joinedPull(a, pull, false)
		if joined != nil {
			pull = joined
		}
		if slices.ContainsFunc(reads, func(read ReviewCheckReadiness) bool {
			return read.Number == pull.Number && strings.EqualFold(read.Repository, pull.Repository)
		}) {
			continue
		}
		read := ReviewCheckReadiness{Repository: pull.Repository, Number: pull.Number, Head: head}
		switch {
		case pull.State == "closed" || joined == nil && pull.Head != head:
			read.Reason = "pull_not_current"
		case pull.State == "open" || pull.State == "merged":
			held, err := evidence(ctx, q, pull.Repository, head)
			if err != nil {
				return nil, err
			}
			if !held.Known && saved != report.TaskWaiting {
				continue
			}
			read.Reason, read.Checks = reviewCheckReason(held)
		default:
			continue
		}
		reads = append(reads, read)
	}
	return reads, nil
}

func reviewCheckReason(held ReviewCIEvidence) (string, []string) {
	if !held.Known {
		return "checks_unread", nil
	}
	type checkSource struct {
		name string
		app  int64
	}
	newest := make(map[checkSource]cievidence.CheckRun)
	for _, run := range held.Runs {
		source := checkSource{run.Name, run.AppID}
		if run.ID > newest[source].ID {
			newest[source] = run
		}
	}
	var pending, mergeChecks []string
	for _, run := range newest {
		if run.Status == cievidence.RunCompleted && !run.Unresolved && !run.Held {
			continue
		}
		if checknames.DispatchWritten(run.Name) {
			mergeChecks = append(mergeChecks, run.Name)
			continue
		}
		pending = append(pending, run.Name)
	}
	for _, status := range held.Statuses {
		if status.State == cievidence.StatePending {
			if checknames.DispatchWritten(status.Context) {
				mergeChecks = append(mergeChecks, status.Context)
			} else {
				pending = append(pending, status.Context)
			}
		}
	}
	if len(pending) > 0 {
		slices.Sort(pending)
		return "checks_pending", slices.Compact(pending)
	}
	if len(mergeChecks) > 0 {
		slices.Sort(mergeChecks)
		return "merge_checks_pending", slices.Compact(mergeChecks)
	}
	return "checks_complete", nil
}

func (w *TaskWorkflow) SettleReviewChecks(ctx context.Context, tx pgx.Tx, evidence ReviewCIEvidenceReader) ([]string, error) {
	var changed []string
	if !w.Open {
		return changed, nil
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		launch := a.LatestLaunch()
		if !a.Current || !PlanTask(a.Definition).ReviewsWork() || w.byAttempt[a.ID].decision != report.TaskWaiting || a.Report == nil ||
			a.Report.Verdict != "pass" || launch == nil || launch.Retired || launch.Placement == nil ||
			a.Report.Commit != launch.Placement.Revision ||
			!a.Report.ForLaunch(w.Issue, a.ID, uint64(launch.Number), launch.Session) || !w.InputsCurrent(a) {
			continue
		}
		pending, err := w.ReviewChecksPending(ctx, tx, a, launch.Placement, a.Report.Commit, evidence)
		if err != nil {
			return nil, err
		}
		if pending {
			continue
		}
		if err := w.RecordTaskDecision(ctx, tx, a, *a.Report, report.TaskPass, 0, nil); err != nil {
			return nil, err
		}
		changed = unionTaskIDs(changed, []string{w.Slot(a.TaskKey).ID})
	}
	return changed, nil
}

func (w *TaskWorkflow) producerCIFailures(source *TaskAttempt) (*TaskPull, *TaskCheckSet, []string) {
	return w.currentProducerCIFailures(source, source)
}

func (w *TaskWorkflow) currentProducerCIFailures(held, source *TaskAttempt) (*TaskPull, *TaskCheckSet, []string) {
	if held == nil || source == nil || !held.Current || held.TaskKey != source.TaskKey ||
		!PlanTask(held.Definition).ProducesWork() || !w.Open || source.Delivered || w.mergerHolds(source) {
		return nil, nil, nil
	}
	slot := w.Slot(source.TaskKey)
	if slot == nil || slot.Cancelled || slot.ClosedAt != nil {
		return nil, nil, nil
	}
	var pull *TaskPull
	if source.Report != nil {
		pull = w.DeliveryPull(source)
		if pull == nil || held == source && (source.Decision != report.TaskPass || source.Report.Commit != pull.Head) {
			return nil, nil, nil
		}
		if held != source && source.Report.Commit != pull.Head {
			launch := held.LatestLaunch()
			if launch == nil || launch.Session == "" || launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil ||
				launch.Placement == nil || launch.Placement.RepositoryID != pull.RepositoryID || launch.Placement.PullID != pull.PullID {
				return nil, nil, nil
			}
		}
	} else {
		latest := source.LatestLaunch()
		if latest == nil || latest.Retired || latest.Session == "" || latest.EndedAt != nil || latest.ScopeEndedAt != nil || latest.Placement == nil {
			return nil, nil, nil
		}
		place := latest.Placement
		pull = w.Pull(place.Repository, place.PullRequest)
		if pull == nil || pull.RepositoryID != place.RepositoryID || pull.PullID != place.PullID {
			return nil, nil, nil
		}
	}
	if pull.State != "open" || pull.RepositoryID == 0 || pull.PullID == 0 {
		return nil, nil, nil
	}
	set, ids, known := w.producerCIChecks(pull)
	if !known {
		return nil, nil, nil
	}
	var failed []string
	for _, check := range set.Checks {
		if (ids == nil || slices.Contains(ids, check.ID)) && failedTaskCI(check) &&
			!slices.ContainsFunc(w.CIFailures, func(prior TaskCIFailure) bool {
				input := w.Attempt(prior.Source)
				return input != nil && input.TaskKey == source.TaskKey && prior.Head == pull.Head &&
					strings.EqualFold(prior.Repository, pull.Repository) && prior.Check == check.ID
			}) {
			failed = append(failed, check.ID)
		}
	}
	slices.Sort(failed)
	return pull, set, failed
}

func (w *TaskWorkflow) observeTaskCI() {
	w.CIObservations = nil
	for i := range w.Attempts {
		held := &w.Attempts[i]
		if !held.Current {
			continue
		}
		source := w.ciSource(held)
		if pull, set, checks := w.currentProducerCIFailures(held, source); len(checks) != 0 {
			observation := report.TaskCIObservation{
				Attempt: held.ID, Failure: report.TaskCIRetry{Repository: pull.Repository, Number: pull.Number,
					RepositoryID: pull.RepositoryID, PullID: pull.PullID, Head: pull.Head, Serial: set.Serial, Checks: checks},
			}
			for _, round := range w.FailureRounds {
				if roundObservedCI(round, held.ID, observation.Failure) {
					observation.Round = round.ID
					break
				}
			}
			w.CIObservations = append(w.CIObservations, observation)
		}
	}
}

func roundObservedCI(round TaskFailureRound, attempt string, basis report.TaskCIRetry) bool {
	return slices.Contains(round.ObservedCI, taskCIRoundSubject(attempt, basis))
}

func taskCIRoundSubject(attempt string, basis report.TaskCIRetry) report.TaskCIRoundSubject {
	return report.TaskCIRoundSubject{Attempt: attempt, RepositoryID: basis.RepositoryID, PullID: basis.PullID, Head: basis.Head}
}

func (w *TaskWorkflow) roundHasCurrentCI(round TaskFailureRound) bool {
	for _, previous := range round.ObservedCI {
		a := w.Attempt(previous.Attempt)
		if a == nil {
			continue
		}
		if pull, _, checks := w.currentProducerCIFailures(a, a); len(checks) != 0 &&
			pull.RepositoryID == previous.RepositoryID && pull.PullID == previous.PullID &&
			pull.Head == previous.Head {
			return true
		}
	}
	return false
}

// capturePublishedTaskCI freezes who was already checking the work when
// Dispatch published a failing check. The check write grants no replacement.
func (w *TaskWorkflow) capturePublishedTaskCI(ctx context.Context, tx pgx.Tx, changedHead func(string, string) bool) error {
	w.observeTaskCI()
	for _, observed := range w.CIObservations {
		basis := observed.Failure
		a := w.Attempt(observed.Attempt)
		pull := w.Pull(basis.Repository, basis.Number)
		if observed.Round != "" || a == nil || w.ciSource(a) != a ||
			pull == nil || !changedHead(w.pullCheckRepository(pull), basis.Head) {
			continue
		}
		frozen := taskCIRoundSubject(a.ID, basis)
		if i := slices.IndexFunc(w.FailureRounds, func(r TaskFailureRound) bool {
			return slices.Contains(r.Failed, a.ID)
		}); i >= 0 {
			r := &w.FailureRounds[i]
			r.ObservedCI = append(r.ObservedCI, frozen)
			if err := w.saveFailureRound(ctx, tx, r); err != nil {
				return err
			}
			continue
		}
		inputs := []string{a.ID}
		round := TaskFailureRound{Inputs: inputs, Members: append([]string{a.ID}, w.confirmedRoundChecks(a.ID, inputs)...),
			Failed: []string{}, Reports: []string{}, Released: []string{}, ObservedCI: []report.TaskCIRoundSubject{frozen}}
		if err := w.mergeFailureRound(ctx, tx, round); err != nil {
			return err
		}
	}
	return nil
}

func (w *TaskWorkflow) ciSource(held *TaskAttempt) *TaskAttempt {
	if held.Report == nil && held.FixCheck != "" {
		for _, previous := range w.CIFailures {
			if previous.Fix == held.ID {
				return w.Attempt(previous.Source)
			}
		}
	}
	return held
}

func (w *TaskWorkflow) takeCIRetry(ctx context.Context, tx pgx.Tx, slot *TaskSlot, held *TaskAttempt, round string, basis *report.TaskCIRetry) (string, error) {
	source := w.ciSource(held)
	if source == nil || source.Report == nil {
		return "", ErrTaskStale
	}
	pull, set, checks := w.currentProducerCIFailures(held, source)
	if len(checks) == 0 || !slices.Equal(checks, basis.Checks) || basis.Serial != set.Serial ||
		!strings.EqualFold(basis.Repository, pull.Repository) || basis.Number != pull.Number || basis.Head != pull.Head ||
		basis.RepositoryID != pull.RepositoryID || basis.PullID != pull.PullID {
		return "", ErrTaskStale
	}
	for _, observed := range w.CIObservations {
		if observed.Attempt == held.ID && observed.Round != "" && observed.Round != round {
			return "", ErrTaskStale
		}
	}
	facts, sourceID := w.checkFacts(set), source.ID
	prior := len(w.CIFailures)
	for _, check := range set.Checks {
		if slices.Contains(checks, check.ID) {
			if err := w.recordCIFailure(ctx, tx, slot, w.Attempt(sourceID), pull, check, facts.ci[check.ID], set.Serial, round); err != nil {
				return "", err
			}
		}
	}
	if slot.Attempt == sourceID || len(w.CIFailures) == prior {
		return "", ErrTaskStale
	}
	return slot.Attempt, nil
}

func (w *TaskWorkflow) producerCIChecks(pull *TaskPull) (*TaskCheckSet, []string, bool) {
	set := w.checkSet(w.pullCheckRepository(pull), pull.Head)
	ids, known := w.taskPullChecks(set, w.checkFacts(set), pull, pull.Number)
	return set, ids, known
}

func failedTaskCI(check TaskCheck) bool {
	return check.Cursor != 0 && check.State == model.PassStandsNo &&
		check.Reason == model.PassSubjectReasonFail && cicase.Ended(check.CI)
}

func (w *TaskWorkflow) recordCIFailure(ctx context.Context, tx pgx.Tx, slot *TaskSlot, source *TaskAttempt, pull *TaskPull, check TaskCheck, ci taskCIObservation, serial int64, heldRound string) error {
	for _, failure := range w.CIFailures {
		input := w.Attempt(failure.Source)
		if input != nil && input.TaskKey == source.TaskKey && failure.Head == pull.Head &&
			strings.EqualFold(failure.Repository, pull.Repository) && failure.Check == check.ID {
			return nil
		}
	}
	var fix, round string
	for _, active := range w.FailureRounds {
		if active.ID != heldRound && !slices.Contains(active.Failed, source.ID) &&
			!slices.ContainsFunc(w.CIFailures, func(previous TaskCIFailure) bool {
				return previous.Round == active.ID && (previous.Source == source.ID || previous.Fix == source.ID)
			}) {
			continue
		}
		round = active.ID
		if pending := w.Attempt(slot.Attempt); pending != nil && pending.Report == nil && pending.FixCheck != "" &&
			w.roundCIFix(active.ID, source.ID, pending.ID) && !slices.Contains(active.Released, pending.ID) {
			fix = pending.ID
		}
		break
	}
	if fix == "" {
		if !source.Current {
			return nil
		}
		task := w.PlanTask(slot.ID)
		if task == nil || task.TaskKey() != slot.Key {
			return nil
		}
		if round == "" {
			return ErrTaskStale
		}
		var err error
		fix, err = w.newTaskAttempt(ctx, tx, slot, *task, source.TeamRun, source.TeamProject, source.Inputs, check.ID)
		if err != nil {
			return err
		}
		if err := w.linkRound(ctx, tx, fix, round); err != nil {
			return err
		}
		slot.Attempt, source.Current = fix, false
		w.addAttempt(TaskAttempt{ID: fix, Task: source.Task, TaskKey: source.TaskKey, TeamRun: source.TeamRun,
			TeamProject: source.TeamProject, Definition: report.AttemptPlanTask(*task), Previous: source.ID, FixCheck: check.ID, Current: true})
		for i := range w.FailureRounds {
			active := &w.FailureRounds[i]
			if active.ID == round {
				active.Reports = unionTaskIDs(active.Reports, []string{source.Report.ID})
				if err := w.saveFailureRound(ctx, tx, active); err != nil {
					return err
				}
				break
			}
		}
	}
	failure := TaskCIFailure{Source: source.ID, Fix: fix, Round: round, Repository: pull.Repository,
		Head: pull.Head, Check: check.ID, Serial: serial, LogURL: ci.logURL, JobName: ci.jobName}
	if _, err := tx.Exec(ctx, `insert into workflow_task_ci_failures (issue_key, source, fix, round, repo, head, check_id, serial, ci_result_id, log_url, job_name)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`, w.Issue, failure.Source, failure.Fix, failure.Round,
		failure.Repository, failure.Head, failure.Check, failure.Serial, ci.resultID, failure.LogURL, failure.JobName); err != nil {
		return err
	}
	w.CIFailures = append(w.CIFailures, failure)
	return nil
}
