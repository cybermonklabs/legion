package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type MergeInclusion struct {
	Repository      string `json:"repo"`
	Reported        string `json:"reported_sha"`
	Head            string `json:"head_sha"`
	Merge           string `json:"merge_sha"`
	AcceptedAttempt string `json:"accepted_attempt"`
	AcceptedReport  string `json:"accepted_report"`
	RepositoryID    int64  `json:"repository_id"`
	PullNumber      int    `json:"pull_number"`
	PullRequestID   int64  `json:"pull_request_id"`
}

func (inclusion MergeInclusion) CanCompare() bool {
	return inclusion.Merge != "" && inclusion.RepositoryID > 0 && inclusion.PullRequestID > 0 &&
		commitid.Valid(inclusion.Head) && !commitid.Zero(inclusion.Head) &&
		commitid.Valid(inclusion.Reported) && !commitid.Zero(inclusion.Reported)
}

func (inclusion MergeInclusion) record(ctx context.Context, q refs.Execer, included bool) error {
	_, err := q.Exec(ctx, `
		insert into workflow_merge_inclusions
			(repo, reported_sha, head_sha, merge_sha, accepted_attempt, repository_id, pull_number, accepted_report, pull_request_id, included)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) on conflict do nothing
	`, inclusion.Repository, inclusion.Reported, inclusion.Head, inclusion.Merge, inclusion.AcceptedAttempt,
		inclusion.RepositoryID, inclusion.PullNumber, inclusion.AcceptedReport, inclusion.PullRequestID, included)
	return err
}

// DeliveryMerge is the merge commit that delivers this pull request into its repository's default
// branch: its own merge where it is protected, otherwise the merge of the pull request it merged
// through.
func (w *TaskWorkflow) DeliveryMerge(pull *TaskPull) string {
	if pull.Protected {
		return pull.Merge
	}
	return w.pullFacts(pull).joinedMerge
}

// AttemptDeliveryMerge returns the merge commit that delivered a delivered attempt's work into its
// repository's default branch, or "" when the workflow knows none. A review that merged an existing
// pull request without naming its identity uses the checked pull it reviewed.
func (w *TaskWorkflow) AttemptDeliveryMerge(attempt *TaskAttempt) string {
	if attempt == nil || !attempt.Delivered {
		return ""
	}
	if pull := w.DeliveryPull(attempt); pull != nil {
		return w.DeliveryMerge(pull)
	}
	if len(w.checkedPullDeliveryBasis(attempt)) != 0 {
		return w.ReportedPull(attempt).Merge
	}
	return ""
}

// UnchangedTaskResult reports whether the standing result and its contributions
// need no delivery. If the result itself changed nothing, the second return
// value names any contributions that still need delivery.
func (w *TaskWorkflow) UnchangedTaskResult(task PlanTask, attempt *TaskAttempt) (bool, []string) {
	if attempt == nil || !attempt.PassStands || !unchangedTaskReport(task, attempt) {
		return false, nil
	}
	if len(attempt.Inputs) == 0 {
		return true, nil
	}
	var pending []string
	for _, input := range w.mergeDeliveryContributors(attempt) {
		if input != attempt {
			pending = append(pending, w.mergeContributorTask(input).ID)
		}
	}
	slices.Sort(pending)
	return len(pending) == 0, pending
}

func unchangedTaskReport(task PlanTask, attempt *TaskAttempt) bool {
	if attempt.Report == nil || task.PullRequest != 0 || attempt.Definition.PullRequest != 0 || ResultPullRequest(attempt) != nil {
		return false
	}
	commit := attempt.Report.Commit
	if commit == "" {
		return true
	}
	launch := reportingTaskLaunch(attempt)
	return launch != nil && commit == launch.ReviewBase && commitid.Valid(commit) && !commitid.Zero(commit)
}

// mergeDeliveryContributors keeps the source and the input reports whose work
// still needs to be carried. Walk through unchanged inputs before removing
// them so an unchanged joiner cannot hide a changed contribution.
func (w *TaskWorkflow) mergeDeliveryContributors(source *TaskAttempt) map[string]*TaskAttempt {
	contributors := w.MergeContributors(source)
	for key, input := range contributors {
		if input != source && w.unchangedContribution(input) {
			delete(contributors, key)
		}
	}
	return contributors
}

func (w *TaskWorkflow) unchangedContribution(input *TaskAttempt) bool {
	return input != nil && input.PassStands && unchangedTaskReport(w.mergeContributorTask(input), input)
}

func (w *TaskWorkflow) mergeContributorTask(input *TaskAttempt) PlanTask {
	if task := w.Plan.TaskByKey(input.TaskKey); task != nil {
		return *task
	}
	return w.TaskForAttempt(input)
}

// TaskCloseMerge returns the selected task's delivering merge for verified close.
// An attributed join uses the terminal issue's finalization as judged by DeliveryReady.
func (w *TaskWorkflow) TaskCloseMerge(slot *TaskSlot) string {
	if slot != nil && w.Plan != nil && w.Plan.MergeMode == ExplicitMerges {
		task := w.Plan.TaskByKey(slot.Key)
		if task != nil && w.SeparatelyMerges(*task) && (slot.DeliveryReady == nil || !*slot.DeliveryReady) {
			return ""
		}
	}
	attempt := w.TaskResultAttempt(slot)
	pull := w.DeliveryPull(attempt)
	if pull == nil {
		return w.AttemptDeliveryMerge(attempt)
	}
	if pull.Protected || w.pullFacts(pull).unownedJoin {
		if attempt.Delivered {
			return w.DeliveryMerge(pull)
		}
	} else if slot.DeliveryReady != nil && *slot.DeliveryReady {
		return w.DeliveryMerge(pull)
	}
	return ""
}

// ExpectedTaskCloseMerge returns the merge that TaskCloseMerge can return once the workflow records which merges
// include the reports of its tasks. A verified close can record that itself, after it read the issue's checks.
func (w *TaskWorkflow) ExpectedTaskCloseMerge(slot *TaskSlot) string {
	attempt := w.TaskResultAttempt(slot)
	if attempt == nil {
		return ""
	}
	if pull := w.mergeDeliveryCandidate(attempt); pull != nil {
		return w.DeliveryMerge(pull)
	}
	if pull, _ := w.assignedReviewDelivery(attempt); pull != nil {
		return pull.Merge
	}
	return ""
}

// PendingJoiner names the open pull request this one merged through, while that one has no
// delivering merge of its own.
func (w *TaskWorkflow) PendingJoiner(pull *TaskPull) string {
	return w.pullFacts(pull).pendingJoiner
}

func (w *TaskWorkflow) readMergeInclusions(ctx context.Context, q store.Queryer) error {
	var keys []MergeInclusion
	seen := make(map[MergeInclusion]bool)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		key := w.mergeInclusionOf(a, w.DeliveryPull(a))
		if key.CanCompare() && !seen[key] {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	if len(keys) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `
		select evidence.repo, evidence.reported_sha, evidence.head_sha, evidence.merge_sha, evidence.accepted_attempt::text,
		       evidence.repository_id, evidence.pull_number, evidence.accepted_report::text, evidence.pull_request_id, evidence.included
		from jsonb_to_recordset($1::jsonb) as wanted(repo text, reported_sha text, head_sha text, merge_sha text,
		                                           accepted_attempt uuid, repository_id bigint, pull_number bigint,
		                                           accepted_report uuid, pull_request_id bigint)
		join workflow_merge_inclusions evidence using (repo, reported_sha, head_sha, merge_sha, accepted_attempt,
		                                              repository_id, pull_number, accepted_report, pull_request_id)
	`, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	w.mergeInclusions = make(map[MergeInclusion]bool)
	for rows.Next() {
		var key MergeInclusion
		var included bool
		if err := rows.Scan(&key.Repository, &key.Reported, &key.Head, &key.Merge, &key.AcceptedAttempt,
			&key.RepositoryID, &key.PullNumber, &key.AcceptedReport, &key.PullRequestID, &included); err != nil {
			return err
		}
		w.mergeInclusions[key] = included
	}
	return rows.Err()
}

func (w *TaskWorkflow) mergeInclusionOf(attempt *TaskAttempt, pull *TaskPull) MergeInclusion {
	facts := w.pullFacts(pull)
	if pull == nil || attempt.Report.Commit == "" || pull.Head == "" || pull.Head == attempt.Report.Commit ||
		slices.Contains(facts.carriedReceipts, attempt.Report.ID) {
		return MergeInclusion{}
	}
	reported := ResultPullRequest(attempt)
	if reported == nil {
		return MergeInclusion{}
	}
	return MergeInclusion{Repository: strings.ToLower(reported.Repository), Reported: attempt.Report.Commit,
		Head: pull.Head, Merge: w.DeliveryMerge(pull), AcceptedAttempt: attempt.ID, AcceptedReport: attempt.Report.ID,
		RepositoryID: facts.repositoryID, PullNumber: pull.Number, PullRequestID: facts.pullRequestID}
}

func (w *TaskWorkflow) ReportMergeInclusion(attempt *TaskAttempt) (key MergeInclusion, included, known bool) {
	if attempt == nil {
		return MergeInclusion{}, false, false
	}
	key = w.mergeInclusionOf(attempt, w.DeliveryPull(attempt))
	included, known = w.mergeInclusions[key]
	return key, included, known
}

// holdJoinedDeliveries keeps a joined delivery undelivered until its merged pull request holds the
// report of each joined input (pullHoldsJoinedInput): the gate's joined carry before the merge, or
// the post-merge proof (UnheldJoinedInputs), shows that the joined head or the protected merge
// commit holds that input's passed commit. A joined delivery delivers its inputs' work too, and
// unknown evidence is not delivery (R51). Each set of inputs is read before any delivery changes, so
// the order of the attempts changes nothing.
func (w *TaskWorkflow) holdJoinedDeliveries() {
	joined := make(map[*TaskAttempt]map[string]*TaskAttempt)
	for i := range w.Attempts {
		if a := &w.Attempts[i]; a.Delivered {
			joined[a] = w.MergeContributors(a)
		}
	}
	for a, contributors := range joined {
		pull := w.DeliveryPull(a)
		for _, input := range contributors {
			// This fold runs before PassStands is set on the snapshot.
			if input != a && unchangedTaskReport(w.mergeContributorTask(input), input) && w.attemptPassStands(input) {
				continue
			}
			if input != a && !w.pullHoldsJoinedInput(pull, input.Report) {
				a.Delivered = false
				break
			}
		}
	}
}

func (w *TaskWorkflow) pullHoldsJoinedInput(pull *TaskPull, receipt *report.Receipt) bool {
	return w.pullHoldsReport(pull, receipt) &&
		(pull.Head == receipt.Commit || pull.State != "merged" || slices.Contains(w.pullFacts(pull).provedReceipts, receipt.ID))
}

// JoinedInputProof is one joined input whose passed commit a post-merge read must find inside the
// protected merge commit: its receipt, that commit, and the review base its launch read the commit
// from.
type JoinedInputProof struct {
	Receipt, Commit, Base string
}

// UnheldJoinedInputs returns, sorted by receipt, the joined inputs of source that its protected
// merged pull request does not hold yet (pullHoldsJoinedInput). A post-merge read of each against
// the protected merge commit, the tree that landed, lets the pull request hold them (R51: a verified
// merge can deliver another task's work). It returns nil when no post-merge proof applies: pull does
// not hold source's report and holds no merge inclusion proof of the commit source reported (as
// deriveAttempts counts delivery), source is delivered already, or the gate's joined carry owns that
// head (HasJoinedApproval, also when the gate withdrew it). A carry of source's receipt that the
// gate recorded while a check waited holds source's report, as it does for a delivery of one task,
// but not the inputs': the read here proves them. It also returns nil when an input has no standing
// pass, or no launch review base to read from: that input stays unknown, so the delivery stays held.
func (w *TaskWorkflow) UnheldJoinedInputs(source *TaskAttempt, pull *TaskPull) []JoinedInputProof {
	if source == nil || source.Delivered || source.Report == nil || pull == nil || !pull.Protected ||
		w.DeliveryMerge(pull) == "" || !w.pullHoldsReport(pull, source.Report) && !w.mergeInclusions[w.mergeInclusionOf(source, pull)] ||
		w.HasJoinedApproval(pull, source.Report.ID) {
		return nil
	}
	var proofs []JoinedInputProof
	for _, input := range w.mergeDeliveryContributors(source) {
		if input == source || w.pullHoldsJoinedInput(pull, input.Report) {
			continue
		}
		launch := reportLaunch(input, pull.Repository)
		if !input.PassStands || launch == nil || !commitid.Valid(launch.ReviewBase) || !commitid.Valid(input.Report.Commit) {
			return nil
		}
		proofs = append(proofs, JoinedInputProof{Receipt: input.Report.ID, Commit: input.Report.Commit, Base: launch.ReviewBase})
	}
	slices.SortFunc(proofs, func(a, b JoinedInputProof) int { return strings.Compare(a.Receipt, b.Receipt) })
	return proofs
}

func reviewsExistingPull(task PlanTask) bool {
	return task.Role == "reviewer" || task.Role == "acceptance"
}

func (w *TaskWorkflow) assignedReviewDelivery(a *TaskAttempt) (*TaskPull, *PlanTask) {
	if a == nil || a.Report == nil || !reviewsExistingPull(PlanTask(a.Definition)) {
		return nil, nil
	}
	task := w.Plan.TaskByKey(a.TaskKey)
	if task == nil || task.ChildIssue != "" || !reviewsExistingPull(*task) ||
		!w.SeparatelyMerges(*task) || task.PullRequest <= 0 {
		return nil, nil
	}
	pull := w.ReportedPull(a)
	if pull == nil || !pull.Protected || pull.State != "merged" || pull.Merge == "" ||
		pull.Number != task.PullRequest || !w.taskBindsRepository(*task, pull.Repository) {
		return nil, nil
	}
	return pull, task
}

func (w *TaskWorkflow) checkedPullDeliveryBasis(a *TaskAttempt) []*TaskAttempt {
	pull, task := w.assignedReviewDelivery(a)
	if pull == nil || !a.PassStands || a.Report.Commit == "" || pull.Head != a.Report.Commit ||
		w.JoinedDeliveryOwed(pull, a.Report) || !w.checkStandsAtPull(a, *task, pull, true) {
		return nil
	}
	contributions, plannedChecks := mergePlanTasks(w.Plan, *task)
	if slices.ContainsFunc(contributions, PlanTask.ProducesWork) {
		return nil
	}
	basis := []*TaskAttempt{a}
	for _, other := range w.Plan.Tasks {
		if other.TaskKey() == task.TaskKey() {
			continue
		}
		slot := w.Slot(other.TaskKey())
		if slot != nil && slot.Cancelled {
			continue
		}
		check := w.TaskResultAttempt(slot)
		bound := other.PullRequest == pull.Number && w.taskBindsRepository(other, pull.Repository)
		if check != nil {
			ref := ResultPullRequest(check)
			bound = bound || ref != nil && ref.Number == pull.Number && strings.EqualFold(ref.Repository, pull.Repository)
		}
		if bound && w.SeparatelyMerges(other) {
			return nil
		}
		required := slices.ContainsFunc(plannedChecks, func(planned PlanTask) bool {
			return planned.TaskKey() == other.TaskKey()
		})
		acceptance := other.Role == "acceptance" &&
			(bound || w.Plan.Group == "owner-alone" || w.acceptanceNeedsCheckedTask(other, task.TaskKey()))
		if !required && !acceptance {
			continue
		}
		if !w.checkStandsAtPull(check, other, pull, false) {
			return nil
		}
		basis = append(basis, check)
	}
	return basis
}

func (w *TaskWorkflow) acceptanceNeedsCheckedTask(task PlanTask, key string) bool {
	seen := make(map[string]bool)
	var needs func(PlanTask) bool
	needs = func(task PlanTask) bool {
		if seen[task.TaskKey()] {
			return false
		}
		seen[task.TaskKey()] = true
		found := false
		w.visitLocalTaskInputs(task, func(input *PlanTask, _ bool) bool {
			found = input.TaskKey() == key || input.Checking() && needs(*input)
			return !found
		})
		return found
	}
	return needs(task)
}

func (w *TaskWorkflow) checkStandsAtPull(a *TaskAttempt, task PlanTask, pull *TaskPull, bound bool) bool {
	if a == nil || !a.PassStands || a.Report.Verdict == "fail" && !task.Testing() || checkedCommit(a) != pull.Head ||
		!w.localDeliveryBasisMatches(a, task) {
		return false
	}
	launch := a.LatestLaunch()
	if launch == nil || launch.EndResult == report.CheckoutMismatch || launch.Placement == nil ||
		!a.Report.ForLaunch(w.Issue, a.ID, uint64(launch.Number), launch.Session) {
		return false
	}
	placement := launch.Placement
	return strings.EqualFold(placement.Repository, pull.Repository) && placement.Revision == pull.Head &&
		(placement.PullRequest == pull.Number || !bound && placement.PullRequest == 0)
}

func (w *TaskWorkflow) localDeliveryBasisMatches(attempt *TaskAttempt, task PlanTask) bool {
	checked := make(map[string]bool)
	var matches func(*TaskAttempt, PlanTask) bool
	matches = func(attempt *TaskAttempt, task PlanTask) bool {
		if checked[attempt.ID] {
			return true
		}
		checked[attempt.ID] = true
		definition := attempt.Definition
		if definition.Role != task.Role || definition.Agent != task.Agent || definition.Type != task.Type ||
			!w.localInputsMatchPlan(attempt, task) {
			return false
		}
		for _, edge := range attempt.Inputs {
			input := w.Attempt(edge.Attempt)
			selected := w.Plan.TaskByKey(input.TaskKey)
			if selected == nil {
				return false
			}
			if w.TaskForAttempt(input).ProducesWork() {
				if !w.SeparatelyMerges(*selected) {
					return false
				}
				if input.Delivered {
					continue
				}
			}
			if !matches(input, *selected) {
				return false
			}
		}
		return true
	}
	return matches(attempt, task)
}

func (w *TaskWorkflow) deriveSelectedAttempts() {
	w.deriveAttempts()
	if w.dependencies != nil {
		for i := range w.Attempts {
			a := &w.Attempts[i]
			a.Delivered = a.Delivered || len(w.checkedPullDeliveryBasis(a)) > 0
		}
		for i := range w.Attempts {
			a := &w.Attempts[i]
			if task, generated := generatedTaskOf(a.TaskKey); generated && task.role == generatedProduction {
				a.PassStands = w.attemptPassStands(a)
			}
		}
	}
}

func (w *TaskWorkflow) deriveTaskSlots() {
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if w.deriveGeneratedTaskSlot(slot) {
			continue
		}
		if a := w.Attempt(slot.Attempt); a != nil {
			w.deriveHeldTaskSlot(slot, a)
		}
		if dependency, ok := w.dependencies[slot.Key]; ok {
			slot.DependencyInputs = slices.Clone(dependency.inputs)
			if dependency.delegated != nil {
				result := *dependency.delegated
				slot.DelegatedResult = &result
			}
		}
		if task := w.PlanTask(slot.ID); task != nil {
			// Only the selected slot may use the current plan role (ReadTaskRoles).
			if task.TaskKey() == slot.Key {
				slot.Role = task.Role
			}
			if duty, merge := w.explicitMergeDuty(*task); merge {
				slot.Serves, slot.MergeOccurrence = new(duty.serves), new(duty.occurrence(w.Issue))
			}
			slot.Ready = w.Open && slot.ClosedAt == nil && !slot.Cancelled && !slot.ReleaseRequired && w.ReadyToTake(slot, *task)
			if task.MergeOf != "" && slot.DeliveryReady != nil && *slot.DeliveryReady {
				slot.Ready, slot.LaunchReady = false, false
			}
		}
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.Definition.Role != "merger" && !GeneratedMerger(a.TaskKey) {
			continue
		}
		held := ""
		if work := w.HeldWork(a); work != nil {
			held = work.ID
		}
		a.HeldWork = &held
	}
}
