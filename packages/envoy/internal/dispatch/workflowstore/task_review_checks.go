package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (task PlanTask) ReviewsWork() bool {
	return task.Role != "acceptance" && !task.Testing() &&
		(task.Role == "reviewer" || task.Type == "review" || task.Type == "reviewing" ||
			len(task.Attests) != 0 && report.IsProducerTask(task.Role, task.Type, nil))
}

func (w *TaskWorkflow) reviewPulls(a *TaskAttempt, placement *report.Placement, head string, joined JoinedLaunchBasis) []*TaskPull {
	if joined.Attempt != "" {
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
	pulls := w.reviewPulls(a, launch.Placement, head, w.joinedBasisForPlacement(a, launch.Placement))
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
	Known       bool
	EmptySuites bool
	Runs        []cievidence.CheckRun
	Statuses    []cievidence.Status
}

type ReviewCIEvidenceReader func(context.Context, store.Queryer, string, string) (ReviewCIEvidence, error)

func (w *TaskWorkflow) ReviewChecksPending(ctx context.Context, q store.Queryer, a *TaskAttempt, placement *report.Placement, head string, joined JoinedLaunchBasis, evidence ReviewCIEvidenceReader) (bool, error) {
	pending, err := w.PendingReviewCheckReadiness(ctx, q, a, placement, head, joined, evidence)
	return pending != nil, err
}

// PendingReviewCheckReadiness returns the first pull whose checks still hold the review.
func (w *TaskWorkflow) PendingReviewCheckReadiness(ctx context.Context, q store.Queryer, a *TaskAttempt, placement *report.Placement, head string, joined JoinedLaunchBasis, evidence ReviewCIEvidenceReader) (*ReviewCheckReadiness, error) {
	reads, err := w.readReviewChecksForBasis(ctx, q, a, placement, head, joined, evidence)
	if err != nil {
		return nil, err
	}
	for _, read := range reads {
		switch read.Reason {
		case "checks_pending", "checks_unread", "pull_not_current":
			return &read, nil
		}
	}
	return nil, nil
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
	for _, pull := range w.reviewPulls(a, launch.Placement, head, w.joinedBasisForPlacement(a, launch.Placement)) {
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
	return w.readReviewChecksForBasis(ctx, q, a, placement, head, w.joinedBasisForPlacement(a, placement), evidence)
}

func (w *TaskWorkflow) readReviewChecksForBasis(ctx context.Context, q store.Queryer, a *TaskAttempt, placement *report.Placement, head string, basis JoinedLaunchBasis, evidence ReviewCIEvidenceReader) ([]ReviewCheckReadiness, error) {
	if head == "" || head != placement.Revision {
		return nil, nil
	}
	pulls := w.reviewPulls(a, placement, head, basis)
	requireObservation := basis.Pull != nil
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
		var joined *TaskPull
		if basis.Attempt == "" {
			joined = w.joinedPull(a, pull, false)
			if joined != nil {
				pull = joined
			}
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
			if requireObservation && len(held.Runs) == 0 && len(held.Statuses) == 0 {
				held.Known = held.EmptySuites || !held.Known && pull.GitHubReadiness == nil
			}
			required, hasRequiredResult, rollupEnded := w.unfinishedReviewChecks(pull, head, held)
			if !requireObservation && !held.Known && saved != report.TaskWaiting && len(required) == 0 && !hasRequiredResult {
				continue
			}
			rollupSettled := hasRequiredResult
			if requireObservation {
				rollupSettled = rollupEnded
			}
			read.Reason, read.Checks = reviewCheckReason(held)
			if len(required) != 0 {
				if read.Reason != "checks_pending" {
					read.Reason, read.Checks = "checks_unread", nil
				}
				read.Checks = append(read.Checks, required...)
				slices.Sort(read.Checks)
				read.Checks = slices.Compact(read.Checks)
			} else if rollupSettled && (!held.Known || pull.State == "merged" && hasRequiredResult) {
				read.Reason, read.Checks = "checks_complete", nil
			}
		default:
			continue
		}
		reads = append(reads, read)
	}
	return reads, nil
}

func (w *TaskWorkflow) unfinishedReviewChecks(pull *TaskPull, head string, held ReviewCIEvidence) (pending []string, hasRequiredResult, rollupEnded bool) {
	policy := w.pullFacts(pull).reviewCheckPolicy
	if policy == nil || policy.Head != head {
		return nil, false, false
	}
	var rollup []taskPullCheck
	if policy.HeadChecks != nil && policy.HeadChecks.Commit == head {
		rollup = policy.HeadChecks.Contexts
		rollupEnded = !slices.ContainsFunc(rollup, func(check taskPullCheck) bool {
			switch check.State {
			case "COMPLETED", "SUCCESS", "FAILURE", "ERROR":
				return false
			default:
				return !checknames.DispatchWritten(check.Name)
			}
		})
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
	hasRequiredResult = slices.ContainsFunc(rollup, func(check taskPullCheck) bool {
		return !checknames.DispatchWritten(check.Name) && slices.Contains(policy.Rules.Required, check.Name)
	})
	return policy.unfinishedRequiredChecks(observed), hasRequiredResult, rollupEnded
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
		pending, err := w.ReviewChecksPending(ctx, tx, a, launch.Placement, a.Report.Commit, w.JoinedLaunchBasis(a, launch.Number), evidence)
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
