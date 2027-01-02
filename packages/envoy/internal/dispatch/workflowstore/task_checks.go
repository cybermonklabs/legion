package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// TestingReportHead keeps the current-head convention for earlier check launches.
// A launch with a recorded join can only attest the revision it checked out.
func (w *TaskWorkflow) TestingReportHead(a *TaskAttempt, placement *report.Placement, commit string) string {
	if w.joinedBasisForPlacement(a, placement).Attempt != "" {
		return TestedHead(placement, commit)
	}
	return w.CompletionHead(placement, commit)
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
func (w *TaskWorkflow) SettleTaskChecks(ctx context.Context, tx pgx.Tx, changedHead func(repo, head string) bool) ([]string, []ClosedTest, error) {
	var changed []string
	var closed []ClosedTest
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
		if !relevant {
			continue
		}
		changed = unionTaskIDs(changed, []string{w.Slot(a.TaskKey).ID})
		if err := w.SettleProducerCI(ctx, tx, a); err != nil {
			return nil, nil, err
		}
		saved := w.byAttempt[a.ID].decision
		if !w.Open || !a.Current || latest.Retired || !w.TaskForAttempt(a).Testing() || w.testingDecisionFinal(a) {
			continue
		}
		decision, serial, tested := w.TestingDecision(a, placement, head)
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
	return w.testedPullsClosed(a, latest.Placement, testedHead(a, latest.Placement))
}

func (task PlanTask) ReviewsWork() bool {
	return task.Role != "acceptance" && !task.Testing() &&
		(task.Role == "reviewer" || task.Type == "review" || task.Type == "reviewing" ||
			len(task.Attests) != 0 && report.IsProducerTask(task.Role, task.Type, nil))
}

func (w *TaskWorkflow) reviewPulls(a *TaskAttempt, placement *report.Placement, head string) []*TaskPull {
	if joined := w.joinedBasisForPlacement(a, placement); joined.Attempt != "" {
		if pull := w.ObservedJoinedPull(joined.Pull); pull != nil {
			return []*TaskPull{pull}
		}
		return nil
	}
	if placement.PullRequest > 0 {
		if pull := w.Pull(placement.Repository, placement.PullRequest); pull != nil {
			return []*TaskPull{pull}
		}
		return nil
	}
	var pulls []*TaskPull
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if !edge.Attests || input == nil || input.Report == nil ||
			input.Report.Commit != head {
			continue
		}
		pull := w.ReportedPull(input)
		if pull != nil && w.suppliesPullOutput(input, pull) && strings.EqualFold(pull.Repository, placement.Repository) && !slices.Contains(pulls, pull) {
			pulls = append(pulls, pull)
		}
	}
	return pulls
}

func (w *TaskWorkflow) reviewReadyForSuccessor(a *TaskAttempt) bool {
	if !w.TaskForAttempt(a).ReviewsWork() || a.Report == nil || a.Delivered {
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
	if launch := a.LatestLaunch(); launch != nil && w.JoinedLaunchBasis(a, launch.Number).Attempt != "" {
		return nil
	}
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
	if a.Report == nil || a.Report.Verdict != "pass" || !w.TaskForAttempt(a).ReviewsWork() ||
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
		if !a.Current || !w.TaskForAttempt(a).ReviewsWork() || a.Report == nil || a.Report.Verdict != "pass" ||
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
	if head == "" || head != placement.Revision || !w.TaskForAttempt(a).ReviewsWork() {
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
			required, hasRequiredResult := w.unfinishedReviewChecks(pull, head, held)
			if !held.Known && saved != report.TaskWaiting && len(required) == 0 && !hasRequiredResult {
				continue
			}
			read.Reason, read.Checks = reviewCheckReason(held)
			if len(required) != 0 {
				if read.Reason != "checks_pending" {
					read.Reason, read.Checks = "checks_unread", nil
				}
				read.Checks = append(read.Checks, required...)
				slices.Sort(read.Checks)
				read.Checks = slices.Compact(read.Checks)
			} else if hasRequiredResult && (!held.Known || pull.State == "merged") {
				read.Reason, read.Checks = "checks_complete", nil
			}
		default:
			continue
		}
		reads = append(reads, read)
	}
	return reads, nil
}

func (w *TaskWorkflow) unfinishedReviewChecks(pull *TaskPull, head string, held ReviewCIEvidence) ([]string, bool) {
	policy := w.pullFacts(pull).reviewCheckPolicy
	if policy == nil || policy.Head != head {
		return nil, false
	}
	var rollup []taskPullCheck
	if policy.HeadChecks != nil && policy.HeadChecks.Commit == head {
		rollup = policy.HeadChecks.Contexts
	}
	observed := make([]taskPullCheck, 0, len(held.Runs)+len(held.Statuses))
	for _, run := range held.Runs {
		state := strings.ToUpper(string(run.Status))
		if run.Unresolved || run.Held {
			state = "PENDING"
		} else if pull.State == "merged" && slices.ContainsFunc(rollup, func(check taskPullCheck) bool {
			return check.Run == run.ID && check.App == run.AppID && check.Name == run.Name && check.State == "COMPLETED"
		}) {
			state = "COMPLETED"
		}
		observed = append(observed, taskPullCheck{Name: run.Name, App: run.AppID, Run: run.ID, State: state})
	}
	for _, status := range held.Statuses {
		observed = append(observed, taskPullCheck{Name: status.Context, State: strings.ToUpper(string(status.State)), At: status.CreatedAt})
	}
	hasRequiredResult := slices.ContainsFunc(rollup, func(check taskPullCheck) bool {
		return !checknames.DispatchWritten(check.Name) && slices.Contains(policy.Rules.Required, check.Name)
	})
	return policy.unfinishedRequiredChecks(observed), hasRequiredResult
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

// reviewAwaitsChecks reports whether a review passed and its decision waits only for its checks.
func (w *TaskWorkflow) reviewAwaitsChecks(a *TaskAttempt) bool {
	return w.TaskForAttempt(a).ReviewsWork() && w.byAttempt[a.ID].decision == report.TaskWaiting &&
		a.Report != nil && a.Report.Verdict == "pass"
}

// keptWaitingReview reports whether an open slot keeps a released review that waits for its checks
// as its result (OpenTask): its launch is retired, and its checks still decide it.
func (w *TaskWorkflow) keptWaitingReview(a *TaskAttempt) bool {
	slot := w.Slot(a.TaskKey)
	return slot != nil && !slot.Cancelled && slot.ClosedAt == nil && slot.Attempt == "" &&
		w.byTaskKey[slot.Key].resultAttempt == a.ID && w.reviewAwaitsChecks(a)
}

func (w *TaskWorkflow) SettleReviewChecks(ctx context.Context, tx pgx.Tx, evidence ReviewCIEvidenceReader) ([]string, error) {
	var changed []string
	if !w.Open {
		return changed, nil
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		launch := a.LatestLaunch()
		kept := w.keptWaitingReview(a)
		if !a.Current && !kept || !w.TaskForAttempt(a).ReviewsWork() || w.byAttempt[a.ID].decision != report.TaskWaiting || a.Report == nil ||
			a.Report.Verdict != "pass" || launch == nil || launch.Retired && !kept || launch.Placement == nil ||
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
		if err := w.RecordTaskDecision(ctx, tx, a, *a.Report, report.TaskPass, w.DecidedCheckSerial(a, launch.Placement, a.Report.Commit), nil, TestingResult{}); err != nil {
			return nil, err
		}
		changed = unionTaskIDs(changed, []string{w.Slot(a.TaskKey).ID})
	}
	return changed, nil
}

// SettleProducerCI starts the one fix of source's work for each required check that failed at the
// head of its reported open pull request (R7a), unless a merger, checker or retrospective holds that
// work. A released task keeps a pass as its result, and its team holds no attempt
// (OpenTask): a check that failed at that result's head still starts the fix, and the release then
// leaves the fix to the next take, as the open of a task whose team held the fix does.
func (w *TaskWorkflow) SettleProducerCI(ctx context.Context, tx pgx.Tx, source *TaskAttempt) error {
	if !w.TaskForAttempt(source).ProducesWork() || source.Report == nil || source.Decision != report.TaskPass || !w.Open || source.Delivered ||
		w.mergerHolds(source) {
		return nil
	}
	slot := w.Slot(source.TaskKey)
	if slot == nil || slot.Cancelled || slot.ClosedAt != nil {
		return nil
	}
	pull := w.currentCIPull(source)
	if pull == nil {
		return nil
	}
	kept := w.keptResult(slot, source)
	retro := w.retroHolds(source, pull)
	if retro && !kept {
		return nil
	}
	if !source.Current && !kept {
		original := w.DeliveryPull(source)
		if original == nil || original.RepositoryID != pull.RepositoryID || original.PullID != pull.PullID {
			return nil
		}
	}
	set, ids, known := w.producerCIChecks(pull)
	if !known {
		return nil
	}
	facts := w.checkFacts(set)
	for _, check := range set.Checks {
		if ids != nil && !slices.Contains(ids, check.ID) {
			continue
		}
		if !failedTaskCI(check) {
			continue
		}
		if retro && !slices.ContainsFunc(w.CIFailures, func(failure TaskCIFailure) bool {
			return failure.Source == source.ID && failure.Fix == "" && failure.Check == check.ID &&
				failure.Head == pull.Head && strings.EqualFold(failure.Repository, pull.Repository) &&
				failure.EventCursor == check.Cursor && failure.ResultID == facts.ci[check.ID].result() &&
				w.mergerReportedCIReturn(source, failure)
		}) {
			continue
		}
		if err := w.recordCIFailure(ctx, tx, slot, source, pull, check, facts.ci[check.ID], set.Serial); err != nil {
			return err
		}
	}
	if kept && slot.Attempt != "" {
		return w.releaseSlot(ctx, tx, slot, "")
	}
	return nil
}

// retroHolds keeps a CI failure from opening a fix while a retrospective runs on the same work and pull.
func (w *TaskWorkflow) retroHolds(source *TaskAttempt, pull *TaskPull) bool {
	for i := range w.Attempts {
		retro := &w.Attempts[i]
		if !w.HeldRetro(retro) || retro.Report != nil {
			continue
		}
		duty, _ := generatedTaskOf(retro.TaskKey)
		launch := retro.LatestLaunch()
		if duty.serves != source.TaskKey || launch == nil || launch.Retired || launch.Session == "" || launch.Placement == nil {
			continue
		}
		place := launch.Placement
		if place.PullRequest == pull.Number && strings.EqualFold(place.Repository, pull.Repository) &&
			place.Revision == pull.Head && slices.Contains(retro.Inputs, AttemptInput{Attempt: source.ID}) {
			return true
		}
	}
	return false
}

func (w *TaskWorkflow) keptResult(slot *TaskSlot, source *TaskAttempt) bool {
	result := w.TaskResultAttempt(slot)
	return slot.Attempt == "" && result != nil && result.ID == source.ID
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

func (w *TaskWorkflow) ciRepairRound(slot *TaskSlot, source *TaskAttempt) (fix, round string) {
	for _, active := range w.FailureRounds {
		if !w.roundInputsCurrent(active) {
			continue
		}
		if !slices.Contains(active.Failed, source.ID) && !slices.ContainsFunc(w.CIFailures, func(previous TaskCIFailure) bool {
			return previous.Round == active.ID && (previous.Source == source.ID || previous.Fix == source.ID)
		}) {
			continue
		}
		if pending := w.Attempt(slot.Attempt); pending != nil && pending.Report == nil && pending.FixCheck != "" &&
			slices.Contains(active.Members, pending.ID) && !slices.Contains(active.Released, pending.ID) {
			fix = pending.ID
		} else if released := w.releasedFix(slot); released != nil && slices.Contains(active.Members, released.ID) {
			fix = released.ID
		}
		return fix, active.ID
	}
	return "", ""
}

func (w *TaskWorkflow) recordCIFailure(ctx context.Context, tx pgx.Tx, slot *TaskSlot, source *TaskAttempt, pull *TaskPull, check TaskCheck, ci taskCIObservation, serial int64) error {
	index := -1
	for i, failure := range w.CIFailures {
		if failure.Head != pull.Head || !strings.EqualFold(failure.Repository, pull.Repository) || failure.Check != check.ID {
			continue
		}
		if prior := w.Attempt(failure.Source); prior != nil && prior.TaskKey == source.TaskKey && failure.Fix != "" {
			return nil
		}
		if failure.Source == source.ID {
			index = i
		}
	}
	fix, round := w.ciRepairRound(slot, source)
	if fix == "" {
		kept := w.keptResult(slot, source)
		if !source.Current && !kept {
			return nil
		}
		task := w.PlanTask(slot.ID)
		if task == nil || task.TaskKey() != slot.Key {
			return nil
		}
		mergerReturn := index >= 0 && w.mergerReportedCIReturn(source, w.CIFailures[index])
		if !mergerReturn || w.CIFailures[index].Round != round {
			if err := w.captureFailureRound(ctx, tx, source, source.Report.ID, []string{source.ID}); err != nil {
				return err
			}
			round = w.FailureRounds[len(w.FailureRounds)-1].ID
		}
		if kept {
			var err error
			fix, err = w.newTaskAttempt(ctx, tx, slot, *task, source.TeamRun, source.TeamProject, source.Inputs, check.ID)
			if err != nil {
				return err
			}
			if err := w.linkRound(ctx, tx, fix, round); err != nil {
				return err
			}
			active := &w.FailureRounds[slices.IndexFunc(w.FailureRounds, func(r TaskFailureRound) bool { return r.ID == round })]
			active.Reports = unionTaskIDs(active.Reports, []string{source.Report.ID})
			if slices.ContainsFunc(w.CIFailures, func(failure TaskCIFailure) bool {
				return failure.Source == source.ID && failure.Round == round && failure.Fix == "" && w.mergerReportedCIReturn(source, failure)
			}) {
				findings := w.returnFindings(*active, source, w.roundFindings(*active, source.ID), true)
				if err := w.storeReturnFindings(ctx, tx, fix, findings); err != nil {
					return err
				}
			}
			slot.Attempt, source.Current = fix, false
			w.byAttempt[fix] = taskAttemptState{round: round}
			w.addAttempt(TaskAttempt{ID: fix, Task: source.Task, TaskKey: source.TaskKey, TeamRun: source.TeamRun,
				TeamProject: source.TeamProject, Definition: report.AttemptPlanTask(*task), Previous: source.ID, FixCheck: check.ID, Current: true})
			active.Members = unionTaskIDs(active.Members, []string{fix})
			if err := w.saveFailureRound(ctx, tx, *active); err != nil {
				return err
			}
		}
	}
	failure := TaskCIFailure{Source: source.ID, Fix: fix, Round: round, Repository: pull.Repository,
		Head: pull.Head, Check: check.ID, Serial: serial, LogURL: ci.logURL, JobName: ci.jobName,
		EventCursor: check.Cursor, ResultID: ci.result()}
	if index >= 0 {
		failure.LogURL, failure.JobName = w.CIFailures[index].LogURL, w.CIFailures[index].JobName
	}
	if fix == "" {
		if _, err := tx.Exec(ctx, `insert into workflow_task_pending_ci_failures
			(issue_key, source, round, repo, head, check_id, serial, ci_result_id, log_url, job_name, event_cursor)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			on conflict (issue_key, source, repo, head, check_id) do update
			set round = excluded.round, serial = excluded.serial, ci_result_id = excluded.ci_result_id,
			    event_cursor = excluded.event_cursor`,
			w.Issue, failure.Source, failure.Round, failure.Repository, failure.Head, failure.Check,
			failure.Serial, ci.resultID, failure.LogURL, failure.JobName, failure.EventCursor); err != nil {
			return err
		}
	} else {
		if index >= 0 {
			if _, err := tx.Exec(ctx, `delete from workflow_task_pending_ci_failures
				where issue_key = $1 and source = $2 and lower(repo) = lower($3) and head = $4 and check_id = $5`,
				w.Issue, failure.Source, failure.Repository, failure.Head, failure.Check); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_ci_failures
			(issue_key, source, fix, round, repo, head, check_id, serial, ci_result_id, log_url, job_name, event_cursor)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			on conflict (issue_key, source, repo, head, check_id) do nothing`,
			w.Issue, failure.Source, failure.Fix, failure.Round, failure.Repository, failure.Head,
			failure.Check, failure.Serial, ci.resultID, failure.LogURL, failure.JobName, failure.EventCursor); err != nil {
			return err
		}
	}
	if index >= 0 {
		w.CIFailures[index] = failure
	} else {
		w.CIFailures = append(w.CIFailures, failure)
	}
	if index >= 0 || fix != "" {
		return nil
	}
	return TaskReadinessChanged(ctx, tx, w.Plan, []string{slot.ID})
}

func (w *TaskWorkflow) currentCIPull(source *TaskAttempt) *TaskPull {
	pull := w.ReportedPull(source)
	if pull == nil || pull.State != "open" || source.Report.Commit != pull.Head {
		return nil
	}
	state := w.byAttempt[source.ID]
	if state.pullRepositoryID != 0 && state.pullRepositoryID != pull.RepositoryID ||
		state.pullRequestID != 0 && state.pullRequestID != pull.PullID {
		return nil
	}
	return pull
}

func (ci taskCIObservation) result() string {
	if ci.resultID == nil {
		return ""
	}
	return *ci.resultID
}

func ciReturnResult(pull *TaskPull, check TaskCheck, result string, serial int64) *report.TaskCIResult {
	return &report.TaskCIResult{Repository: pull.Repository, Number: pull.Number, RepositoryID: pull.RepositoryID,
		PullID: pull.PullID, Head: pull.Head, Check: check.ID, Serial: serial, Cursor: check.Cursor, Result: result}
}

func (w *TaskWorkflow) currentCIResult(source *TaskAttempt, failure TaskCIFailure) *report.TaskCIResult {
	if !w.returnableAttempt(source) || w.mergerHolds(source) || !slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
		return round.ID == failure.Round && slices.Contains(round.Failed, source.ID) && w.roundInputsCurrent(round)
	}) {
		return nil
	}
	return w.applicableCIResult(source, failure)
}

func (w *TaskWorkflow) applicableCIResult(source *TaskAttempt, failure TaskCIFailure) *report.TaskCIResult {
	if failure.Fix != "" || failure.EventCursor == 0 {
		return nil
	}
	pull := w.currentCIPull(source)
	if pull == nil || !strings.EqualFold(failure.Repository, pull.Repository) || pull.Head != failure.Head ||
		w.retroHolds(source, pull) && !w.mergerReportedCIReturn(source, failure) {
		return nil
	}
	set, ids, known := w.producerCIChecks(pull)
	if !known || ids != nil && !slices.Contains(ids, failure.Check) {
		return nil
	}
	for _, check := range set.Checks {
		if check.ID != failure.Check || !failedTaskCI(check) || check.Cursor != failure.EventCursor {
			continue
		}
		result := w.checkFacts(set).ci[check.ID].result()
		if result == failure.ResultID {
			return ciReturnResult(pull, check, result, set.Serial)
		}
	}
	return nil
}

func (w *TaskWorkflow) mergerReportedCIReturn(source *TaskAttempt, failure TaskCIFailure) bool {
	for _, round := range w.FailureRounds {
		if round.ID != failure.Round || !w.roundInputsCurrent(round) || !slices.Contains(round.Failed, source.ID) {
			continue
		}
		findings := w.roundFindings(round, source.ID)
		return slices.ContainsFunc(round.Members, func(id string) bool {
			merger := w.Attempt(id)
			if merger == nil || merger.Decision != report.TaskFail || merger.Report == nil ||
				merger.Report.Commit != failure.Head || !slices.Contains(findings, merger.Report.ID) {
				return false
			}
			merged := w.MergedWork(merger)
			return merged != nil && merged.ID == source.ID
		})
	}
	return false
}

func (w *TaskWorkflow) currentCIReturns(source *TaskAttempt, round string) []report.TaskCIResult {
	var results []report.TaskCIResult
	for _, failure := range w.CIFailures {
		if failure.Source == source.ID && failure.Round == round {
			if result := w.currentCIResult(source, failure); result != nil {
				results = append(results, *result)
			}
		}
	}
	slices.SortFunc(results, func(a, b report.TaskCIResult) int { return strings.Compare(a.Check, b.Check) })
	return results
}
