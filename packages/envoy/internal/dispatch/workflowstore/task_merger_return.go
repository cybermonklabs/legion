package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

// GeneratedMerger reports whether a task key names a generated merger.
func GeneratedMerger(key string) bool {
	duty, generated := generatedTaskOf(key)
	return generated && duty.role == generatedMerger
}

// ConvertedMerger reports whether a is an attempt of a merger of a pull request that the import of
// a legacy workflow converted: the stored import, or a continuation of it, holds the attempt, or a
// follows such an attempt through its previous attempts of the same task (TaskAttempt.Previous),
// as when the task takes a new attempt after it is opened again, also under a later plan version.
// Each attempt on that walk is a merger of a pull request, so a merger that a plan names keeps the
// rules of an ordinary task, whatever its id, also where it follows an imported attempt of another
// role. The count bounds the walk, whatever previous attempts are stored.
func (w *TaskWorkflow) ConvertedMerger(a *TaskAttempt) bool {
	return a != nil && a.Definition.PullRequest > 0 && w.convertedMergerOrigin(a) != nil
}

func (w *TaskWorkflow) convertedMergerOrigin(a *TaskAttempt) *TaskAttempt {
	for walked := 0; a != nil && walked <= len(w.Attempts); walked++ {
		if a.Definition.Role != generatedMerger || GeneratedMerger(a.TaskKey) {
			return nil
		}
		if w.byAttempt[a.ID].imported {
			return a
		}
		prior := w.Attempt(a.Previous)
		if prior == nil || prior.TaskKey != a.TaskKey {
			return nil
		}
		a = prior
	}
	return nil
}

func (w *TaskWorkflow) convertedMergerSlot(slot *TaskSlot) *TaskAttempt {
	a := w.ReleaseOwner(slot)
	if !w.ConvertedMerger(a) {
		return nil
	}
	return a
}

func (w *TaskWorkflow) mergerInSelectedGeneration(a *TaskAttempt) bool {
	return w.Plan != nil && (a.PlanID == w.Plan.ID || w.byAttempt[a.ID].planGeneration == w.Plan.Generation)
}

func (w *TaskWorkflow) convertedMergerCanTake(a *TaskAttempt) bool {
	return !slices.ContainsFunc(a.Launches, launchMayRun) && w.convertedMergerReadyPull(a) != nil
}

func (w *TaskWorkflow) convertedMergerReadyPull(a *TaskAttempt) *TaskPull {
	ref, ok := w.convertedMergerIdentity(a)
	if !ok {
		return nil
	}
	pull := w.openMergerPull(ref)
	if pull == nil || w.mergerOccupiesPull(ref, a) || !w.convertedMergerAtHead(a, pull) {
		return nil
	}
	return pull
}

// ConvertedMergerAssignment gives a new launch the immutable identity of its original pull.
func (w *TaskWorkflow) ConvertedMergerAssignment(a *TaskAttempt) *report.ResultPullRequest {
	pull := w.convertedMergerReadyPull(a)
	if pull == nil {
		return nil
	}
	ref, _ := w.convertedMergerIdentity(a)
	return &ref
}

func (w *TaskWorkflow) convertedMergerAtHead(a *TaskAttempt, pull *TaskPull) bool {
	origin := w.convertedMergerOrigin(a)
	if origin == nil {
		return false
	}
	for _, launch := range origin.Launches {
		if launch.Placement != nil && launch.Placement.Revision != "" {
			return launch.Placement.Revision == pull.Head || w.convertedMergerHeadApproved(pull)
		}
	}
	source := w.MergeProducer(pull.Repository, pull.Number)
	return source == nil || w.pullHoldsReport(pull, source.Report) || w.convertedMergerHeadApproved(pull)
}

func launchMayRun(launch AttemptLaunch) bool {
	return !launch.Retired && launch.EndedAt == nil && launch.ScopeEndedAt == nil
}

func (w *TaskWorkflow) mergerOccupiesPull(ref report.ResultPullRequest, except *TaskAttempt) bool {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a == except || !GeneratedMerger(a.TaskKey) && !w.ConvertedMerger(a) {
			continue
		}
		for _, launch := range a.Launches {
			p := launch.Placement
			if p == nil || p.PullRequest == 0 || !launchMayRun(launch) {
				continue
			}
			held := report.ResultPullRequest{Repository: p.Repository, Number: p.PullRequest, RepositoryID: p.RepositoryID, PullID: p.PullID}
			if held.RepositoryID == 0 && held.PullID == 0 && w.ConvertedMerger(a) {
				resolved, ok := w.convertedMergerIdentity(a)
				if ok && resolved.Number == held.Number {
					held = resolved
				} else if _, disputed := w.retainedMergerPull(a); disputed && ref.RepositoryID > 0 && ref.PullID > 0 {
					continue
				} else if alias, ambiguous := w.namedDeliveryPull(&held, true); !ambiguous && alias != nil {
					facts := w.pullFacts(alias)
					held.RepositoryID, held.PullID = facts.repositoryID, facts.pullRequestID
				}
			}
			if sameMergerPull(ref, held) || unresolvedMergerPull(ref, held) {
				return true
			}
		}
	}
	return false
}

func (w *TaskWorkflow) retainedMergerPull(a *TaskAttempt) (report.ResultPullRequest, bool) {
	origin := w.convertedMergerOrigin(a)
	if origin == nil {
		return report.ResultPullRequest{}, false
	}
	ref := report.ResultPullRequest{Repository: origin.Definition.Repository, Number: origin.Definition.PullRequest}
	if ref.Repository == "" || ref.Number <= 0 {
		return ref, false
	}
	evidence := w.byAttempt[origin.ID]
	ref.RepositoryID, ref.PullID = evidence.retainedMergerIdentity.RepositoryID, evidence.retainedMergerIdentity.PullID
	mergeLaunchIDs := func(attempt *TaskAttempt) bool {
		for _, launch := range attempt.Launches {
			p := launch.Placement
			if p == nil || p.PullRequest == 0 {
				continue
			}
			sameName := strings.EqualFold(ref.Repository, p.Repository)
			if p.PullRequest != ref.Number || p.Repository != "" && !sameName &&
				(ref.RepositoryID <= 0 || ref.PullID <= 0 || ref.RepositoryID != p.RepositoryID || ref.PullID != p.PullID) {
				return false
			}
			if p.RepositoryID > 0 && ref.RepositoryID > 0 && p.RepositoryID != ref.RepositoryID ||
				p.PullID > 0 && ref.PullID > 0 && p.PullID != ref.PullID {
				return false
			}
			if p.RepositoryID > 0 && p.PullID > 0 && (sameName || ref.RepositoryID > 0) {
				ref.RepositoryID, ref.PullID = p.RepositoryID, p.PullID
			}
		}
		return true
	}
	if !mergeLaunchIDs(origin) {
		ref.RepositoryID, ref.PullID = 0, 0
		return ref, true
	}
	for launchOwner := a; launchOwner != origin; launchOwner = w.Attempt(launchOwner.Previous) {
		if !mergeLaunchIDs(launchOwner) {
			ref.RepositoryID, ref.PullID = 0, 0
			return ref, true
		}
	}
	return ref, evidence.retainedMergerNameReused
}

func (w *TaskWorkflow) convertedMergerIdentity(a *TaskAttempt) (report.ResultPullRequest, bool) {
	ref, disputed := w.retainedMergerPull(a)
	if disputed || ref.Number <= 0 || ref.Repository == "" {
		return ref, false
	}
	if ref.RepositoryID > 0 && ref.PullID > 0 {
		return ref, true
	}
	pull, ambiguous := w.namedDeliveryPull(&ref, true)
	if ambiguous || pull == nil || !strings.EqualFold(pull.HeadRepository, ref.Repository) {
		return ref, false
	}
	facts := w.pullFacts(pull)
	if !ref.MatchesIdentity(facts.repositoryID, facts.pullRequestID) || facts.repositoryID <= 0 || facts.pullRequestID <= 0 {
		return ref, false
	}
	ref.RepositoryID, ref.PullID = facts.repositoryID, facts.pullRequestID
	return ref, true
}

func sameMergerPull(a, b report.ResultPullRequest) bool {
	return a.Number > 0 && a.Number == b.Number &&
		a.RepositoryID > 0 && a.PullID > 0 && a.RepositoryID == b.RepositoryID && a.PullID == b.PullID
}

func unresolvedMergerPull(a, b report.ResultPullRequest) bool {
	return a.Number > 0 && a.Number == b.Number && a.Repository != "" && strings.EqualFold(a.Repository, b.Repository) &&
		(a.RepositoryID == 0 || b.RepositoryID == 0 || a.RepositoryID == b.RepositoryID) &&
		(a.PullID == 0 || b.PullID == 0 || a.PullID == b.PullID) &&
		(a.RepositoryID == 0 || a.PullID == 0 || b.RepositoryID == 0 || b.PullID == 0)
}

func (w *TaskWorkflow) generatedMergerBlocked(duty generatedTask) bool {
	if duty.role != generatedMerger {
		return false
	}
	_, source := w.generatedSource(duty)
	if source == nil {
		return false
	}
	pull := w.DeliveryPull(source)
	if source.Delivered || pull != nil && (pull.State == "merged" || w.DeliveryMerge(pull) != "") {
		return true
	}
	var held *TaskAttempt
	if slot := w.Slot(duty.key()); slot != nil {
		held = w.Attempt(slot.Attempt)
	}
	ref := w.RecordedResultPull(source)
	return ref != nil && w.mergerOccupiesPull(*ref, held)
}

func (w *TaskWorkflow) openMergerPull(ref report.ResultPullRequest) *TaskPull {
	if ref.Repository == "" || ref.Number <= 0 {
		return nil
	}
	if ref.RepositoryID <= 0 || ref.PullID <= 0 {
		return nil
	}
	if named := w.Pull(ref.Repository, ref.Number); named != nil {
		facts := w.pullFacts(named)
		if ref.RepositoryID != facts.repositoryID || ref.PullID != facts.pullRequestID {
			return nil
		}
	}
	var newest *TaskPull
	for pull := range w.pullObservations() {
		facts := w.pullFacts(pull)
		if pull.Number != ref.Number || facts.repositoryID != ref.RepositoryID || facts.pullRequestID != ref.PullID {
			continue
		}
		if pull.State == "merged" || w.DeliveryMerge(pull) != "" {
			return nil
		}
		held := w.pullFacts(newest)
		if newest == nil || facts.stateAt != nil && (held.stateAt == nil || facts.stateAt.After(*held.stateAt)) ||
			facts.stateAt == nil && held.stateAt == nil && facts.latest && !held.latest {
			newest = pull
		}
	}
	if newest == nil || newest.State != "open" {
		return nil
	}
	return newest
}

func (w *TaskWorkflow) convertedMergerToSettle(slot *TaskSlot) *TaskAttempt {
	task := w.Plan.TaskByKey(slot.Key)
	if task == nil || task.Role != generatedMerger || slot.Cancelled {
		return nil
	}
	a := w.convertedMergerSlot(slot)
	if a == nil || w.RevokedByFold(a) || !selectedAttempt(slot, a) && slot.ReleaseID == "" {
		return nil
	}
	return a
}

func (w *TaskWorkflow) convertedMergerDeliveryCandidate(a *TaskAttempt) *TaskPull {
	if a == nil || slices.ContainsFunc(a.Launches, launchMayRun) {
		return nil
	}
	ref, ok := w.convertedMergerIdentity(a)
	if !ok || w.mergerOccupiesPull(ref, nil) {
		return nil
	}
	for pull := range w.pullObservations() {
		facts := w.pullFacts(pull)
		if pull.Number == ref.Number && facts.repositoryID == ref.RepositoryID && facts.pullRequestID == ref.PullID &&
			pull.Protected && pull.State == "merged" &&
			commitid.Valid(pull.Head) && !commitid.Zero(pull.Head) &&
			commitid.Valid(pull.Merge) && !commitid.Zero(pull.Merge) {
			return pull
		}
	}
	return nil
}

func (w *TaskWorkflow) settleConvertedMerger(slot *TaskSlot) {
	a := w.convertedMergerToSettle(slot)
	if a == nil {
		return
	}
	state := w.byAttempt[a.ID]
	pull := state.retainedMergeFinalized
	if pull == nil || !pull.Protected || w.convertedMergerDeliveryCandidate(a) == nil || w.producerTakenAgain(pull.Repository, pull.Number) {
		return
	}
	source := w.MergeProducer(pull.Repository, pull.Number)
	if source != nil && (w.JoinedDeliveryOwed(pull, source.Report) ||
		!w.pullHoldsReport(pull, source.Report) && !w.mergeInclusions[w.mergeInclusionOf(source, pull)]) {
		return
	}
	a.Delivered = true
	if a.Report == nil || !a.PassStands || a.Report.PullRequest == nil || a.Report.PullRequest.MergeCommit != pull.Merge {
		slot.CompletedWithoutCommit = true
	}
}

func (w *TaskWorkflow) settleConvertedMergers() {
	for i := range w.Tasks {
		w.settleConvertedMerger(&w.Tasks[i])
	}
}

func (w *TaskWorkflow) convertedMergerDelivery(slot *TaskSlot) *TaskDependencyResult {
	if slot == nil {
		return nil
	}
	a := w.convertedMergerSlot(slot)
	if a == nil || !a.Delivered {
		return nil
	}
	state := w.byAttempt[a.ID]
	if pull := state.retainedMergeFinalized; pull != nil {
		return &TaskDependencyResult{Issue: w.Issue, TaskKey: slot.Key, Attempt: a.ID,
			Repository: strings.ToLower(pull.Repository), Revision: pull.Merge, Evidence: state.retainedMergeEvidence}
	}
	return nil
}

func (w *TaskWorkflow) convertedMergerMayLaunch(a *TaskAttempt) bool {
	slot := w.Slot(a.TaskKey)
	if slot == nil || slot.CompletedWithoutCommit || w.convertedMergerToSettle(slot) != a ||
		!w.mergerInSelectedGeneration(a) && !slices.ContainsFunc(a.Launches, launchMayRun) {
		return false
	}
	pull := w.convertedMergerReadyPull(a)
	if pull == nil {
		return false
	}
	producer := w.MergeProducer(pull.Repository, pull.Number)
	return (producer == nil || producer.PassStands) && !w.producerTakenAgain(pull.Repository, pull.Number)
}

// MergerSource returns the work a generated merger attempt merges: its input of the task the
// merger serves. It is nil for any other attempt.
func (w *TaskWorkflow) MergerSource(a *TaskAttempt) *TaskAttempt {
	if a == nil {
		return nil
	}
	duty, generated := generatedTaskOf(a.TaskKey)
	if !generated || duty.role != generatedMerger {
		return nil
	}
	for _, edge := range a.Inputs {
		if input := w.Attempt(edge.Attempt); input != nil && input.TaskKey == duty.serves {
			return input
		}
	}
	return nil
}

// MergedWork returns the work a merger attempt merges: a generated merger's input of the task it
// serves (MergerSource), or the producer whose result binds a converted merger's pull request
// (MergeProducer). It is nil for any other attempt. The rules of a merger's report and return use
// it; the hold of work from a separate CI fix uses HeldWork.
func (w *TaskWorkflow) MergedWork(merger *TaskAttempt) *TaskAttempt {
	if source := w.MergerSource(merger); source != nil || merger == nil || !w.ConvertedMerger(merger) {
		return source
	}
	return w.MergeProducer(merger.Definition.Repository, merger.Definition.PullRequest)
}

// MergerReportPullIdentity verifies the identity of the pull held by this launch.
func (w *TaskWorkflow) MergerReportPullIdentity(a *TaskAttempt, placement *report.Placement) (ReportPullIdentity, bool) {
	identity := ReportPullIdentity{RepositoryID: placement.RepositoryID, PullID: placement.PullID}
	if !w.ConvertedMerger(a) {
		return identity, identity.Known()
	}
	ref, ok := w.convertedMergerIdentity(a)
	return ReportPullIdentity{RepositoryID: ref.RepositoryID, PullID: ref.PullID},
		ok && ref.Number == placement.PullRequest &&
			(ref.RepositoryID == placement.RepositoryID || placement.RepositoryID == 0) &&
			(ref.PullID == placement.PullID || placement.PullID == 0)
}

// MergerMergeDelivers reports whether the protected merge of pull delivers source, the work that
// merger merges (MergedWork), so that the merger's report of the merge commit stands. The merge
// delivers work that an observation of pull delivered. A converted merger's producer that
// finished before the import may have a launch with no GitHub ids of its pull request
// (UnanchoredLegacyPull): no observation delivers it (R34), so the merge carries it when the
// merged head holds its report, and the producer stays undelivered.
func (w *TaskWorkflow) MergerMergeDelivers(merger, source *TaskAttempt, pull *TaskPull) bool {
	if source == nil || pull == nil || w.ReportedPull(source) != pull {
		return false
	}
	return source.Delivered || w.ConvertedMerger(merger) && w.UnanchoredLegacyPull(source) && w.pullHoldsReport(pull, source.Report)
}

// mergerHolds reports whether source's unmerged work is held from a separate CI fix: a merger
// holds it now (HeldWork), or the work reaches main only through a checker that attests it and
// merges it (checkerDelivers).
func (w *TaskWorkflow) mergerHolds(source *TaskAttempt) bool {
	return w.checkerDelivers(source) || w.heldByMerger(source)
}

func (w *TaskWorkflow) heldByMerger(source *TaskAttempt) bool {
	for i := range w.Attempts {
		if held := w.HeldWork(&w.Attempts[i]); held != nil && held.ID == source.ID {
			return true
		}
	}
	return false
}

// HeldWork returns the work that merger holds from a separate CI fix now, or nil. A generated
// merger holds the work it merges from its launch until its worker has stopped: during merge a CI
// failure starts no separate fix, and the merger reads it and returns the work itself (R7a, R13).
// The hold outlasts the merger's task, because a release closes the task before it stops the
// merger's worker, and that worker can still write to the branch. A merger with no report holds
// the work until Dispatch retires its launch, also after a recorded end of that launch, so a
// failure received before the end can still be recorded. A merger's report leaves the hold in
// place until the worker ends. A cancelled task also stops holding work once its launch ends.
// A converted merger can hold the producer's work even after a new plan changes who merges it.
func (w *TaskWorkflow) HeldWork(merger *TaskAttempt) *TaskAttempt {
	launch := merger.LatestLaunch()
	if launch == nil || launch.Session == "" || launch.Retired {
		return nil
	}
	if slot := w.Slot(merger.TaskKey); !launchMayRun(*launch) && (merger.Report != nil || slot != nil && slot.Cancelled) {
		return nil
	}
	return w.mergerWork(merger)
}

// mergerWork returns the work that a merger attempt can hold: the work it merges (MergedWork), or
// the producer whose result binds a converted merger's pull request, also after a plan stops that
// producer from merging by itself (pullProducer), when the merger no longer merges it.
func (w *TaskWorkflow) mergerWork(merger *TaskAttempt) *TaskAttempt {
	if source := w.MergedWork(merger); source != nil || !w.ConvertedMerger(merger) {
		return source
	}
	return w.pullProducer(merger.Definition.Repository, merger.Definition.PullRequest)
}

// checkerDelivers reports whether source's work reaches main only through checking tasks that
// attest it and merge it (workMergers). That work has no implementer of its own: a CI failure at
// its head goes to the checker, and only the checker's report names the work that returns (R7a).
func (w *TaskWorkflow) checkerDelivers(source *TaskAttempt) bool {
	task := w.Plan.TaskByKey(source.TaskKey)
	return task != nil && !w.SeparatelyMerges(*task) && w.workMergers(*task, map[string]workMerger{}) == mergedByAttester
}

// workMerger names the kind of task that merges a task's work to main.
type workMerger int

const (
	mergedByNone workMerger = iota
	// mergedByAttester: only checking tasks that attest the work merge it, and their reports can
	// return it.
	mergedByAttester
	// mergedByOther: a producer merges the work, or a task whose report cannot return it.
	mergedByOther
)

// workMergers follows task's work to the tasks that merge it. A local task that needs or attests
// the work and merges separately merges it; a producer that carries the work without merging
// passes it on, as MergeContributors does. A checking task returns only the work it attests
// (TaskFailureTargets), so one that merges the work through its needs alone counts as another
// merger. A plan has no cycle of needs or attests, and known keeps the walk linear.
func (w *TaskWorkflow) workMergers(task PlanTask, known map[string]workMerger) workMerger {
	if merger, found := known[task.ID]; found {
		return merger
	}
	merger := mergedByNone
	for _, carrier := range w.Plan.Tasks {
		if carrier.ChildIssue != "" || !slices.Contains(taskNeeds(carrier), task.ID) && !slices.Contains(carrier.Attests, task.ID) &&
			!slices.ContainsFunc(carrier.QualifiedNeeds, func(need TaskNeed) bool { return need.Issue == w.Plan.Issue && need.TaskKey == task.TaskKey() }) {
			continue
		}
		switch {
		case w.SeparatelyMerges(carrier) && !carrier.ProducesWork() && slices.Contains(carrier.Attests, task.ID):
			merger = max(merger, mergedByAttester)
		case w.SeparatelyMerges(carrier):
			merger = mergedByOther
		case carrier.ProducesWork():
			merger = max(merger, w.workMergers(carrier, known))
		}
	}
	known[task.ID] = merger
	return merger
}

// MergerReturnChecks returns the work a generated or converted merger merges (MergedWork), that
// work's pull request and the required CI checks that failed at the pull request's head. It names
// failed checks only while the work is current, passing and undelivered and the open pull request
// still stands at the work's reported head (R13, R23).
func (w *TaskWorkflow) MergerReturnChecks(merger *TaskAttempt) (source *TaskAttempt, pull *TaskPull, failed []string) {
	source, pull, checks := w.mergerReturnChecks(merger)
	for _, check := range checks {
		failed = append(failed, check.ID)
	}
	return source, pull, failed
}

// MergerHasCurrentConflict verifies an open pull conflict against the accepted producer
// receipt, the merger's launch and the latest observation of the same GitHub pull.
func (w *TaskWorkflow) MergerHasCurrentConflict(source *TaskAttempt, pull *TaskPull, placement *report.Placement) bool {
	facts := w.pullFacts(pull)
	if !facts.currentConflict || placement.Revision != pull.Head || !strings.EqualFold(pull.HeadRepository, pull.Repository) ||
		placement.RepositoryID != 0 && placement.RepositoryID != facts.repositoryID ||
		placement.PullID != 0 && placement.PullID != facts.pullRequestID {
		return false
	}
	original := w.mergerConflictPullIdentity(source)
	return original.RepositoryID == facts.repositoryID && original.PullID == facts.pullRequestID
}

func (w *TaskWorkflow) mergerConflictPullIdentity(source *TaskAttempt) ReportPullIdentity {
	state := w.byAttempt[source.ID]
	if !w.legacyReceipt(source) {
		return ReportPullIdentity{RepositoryID: state.pullRepositoryID, PullID: state.pullRequestID}
	}
	reported := ResultPullRequest(source)
	if reported == nil {
		return ReportPullIdentity{}
	}
	for _, launch := range source.Launches {
		p := launch.Placement
		if uint64(launch.Number) == source.Report.Launch && p != nil && p.PullRequest == reported.Number &&
			strings.EqualFold(p.Repository, reported.Repository) &&
			(reported.RepositoryID == 0 || reported.RepositoryID == p.RepositoryID) &&
			(reported.PullID == 0 || reported.PullID == p.PullID) {
			return ReportPullIdentity{RepositoryID: p.RepositoryID, PullID: p.PullID}
		}
	}
	return ReportPullIdentity{}
}

func (w *TaskWorkflow) mergerReturnChecks(merger *TaskAttempt) (*TaskAttempt, *TaskPull, []TaskCheck) {
	source := w.MergedWork(merger)
	if source == nil || source.Report == nil {
		return source, nil, nil
	}
	pull := w.ReportedPull(source)
	if !source.Current || source.Delivered || source.Decision != report.TaskPass ||
		pull == nil || pull.State != "open" || source.Report.Commit != pull.Head {
		return source, pull, nil
	}
	set, ids, known := w.producerCIChecks(pull)
	if !known {
		return source, pull, nil
	}
	var failed []TaskCheck
	for _, check := range set.Checks {
		if (ids == nil || slices.Contains(ids, check.ID)) && failedTaskCI(check) {
			failed = append(failed, check)
		}
	}
	return source, pull, failed
}

// startMergerReturn starts the CI fix that a launched merger held when the merger's own failing
// report returns the work it merges, and makes the merger a member of that fix's round. The
// round then carries the merger's report, with the failed check and any defect it names, to the
// fix (R7a, R13, R23). It starts the fix only when failed, the attempts that the report fails,
// holds that work: where the merger's return rule refused the report, the report fails the merger
// alone (ValidateMergerReturn), and the work keeps its pass. A merger report with no failed
// required check starts nothing here. Nor does the return of a checker's work: a checker produced
// no change to fix, so its return is the ordinary failure round of the merger's report, which
// hands the report to the checker's next attempt and records no CI fix (R7a).
func (w *TaskWorkflow) startMergerReturn(ctx context.Context, tx pgx.Tx, merger *TaskAttempt, failed []string) error {
	source, pull, checks := w.mergerReturnChecks(merger)
	if len(checks) == 0 || !slices.Contains(failed, source.ID) || !w.TaskForAttempt(source).ProducesWork() {
		return nil
	}
	slot := w.Slot(source.TaskKey)
	if slot == nil || slot.Cancelled || slot.ClosedAt != nil {
		return nil
	}
	set, _, _ := w.producerCIChecks(pull)
	facts := w.checkFacts(set)
	sourceID, mergerID := source.ID, merger.ID
	for _, check := range checks {
		// recordCIFailure may grow w.Attempts, so each pass reads the source again.
		if err := w.recordCIFailure(ctx, tx, slot, w.Attempt(sourceID), pull, check, facts.ci[check.ID], set.Serial); err != nil {
			return err
		}
	}
	for i := range w.FailureRounds {
		round := &w.FailureRounds[i]
		if !slices.Contains(round.Failed, sourceID) || slices.Contains(round.Members, mergerID) {
			continue
		}
		round.Members = append(round.Members, mergerID)
		return w.saveFailureRound(ctx, tx, *round)
	}
	return nil
}

// SettleHeldCI settles the CI, as SettleProducerCI does, of each task's result (TaskResultAttempt):
// the attempt its team holds, or the result a released task keeps. A required check that failed
// while a merger held that work (mergerHolds), while a retrospective ran on it (retroHolds), while
// the issue was closed, or at the head of a released task's kept result, then starts its one fix
// (R7a). A write that can release held work calls it: the retirement of a merger's or a
// retrospective's launch, the record of a merger's end, the open of a closed task, a plan write, a
// merger's or a retrospective's report, and the reopen of its issue. It returns the current slugs
// of tasks with a newly eligible Return or a new fix.
func (w *TaskWorkflow) SettleHeldCI(ctx context.Context, tx pgx.Tx, ends ...report.LaunchEnd) ([]string, error) {
	var ids []string
	for i := range w.Tasks {
		if result := w.TaskResultAttempt(&w.Tasks[i]); result != nil {
			ids = append(ids, result.ID)
		}
	}
	var slots []string
	finishReleased := false
	for _, end := range ends {
		source := w.endedMergerReturnSource(end)
		if source == nil {
			continue
		}
		slot := w.Slot(source.TaskKey)
		if w.returnableAttempt(source) {
			slots = unionTaskIDs(slots, []string{slot.ID})
		} else if w.Open && slot != nil && !slot.Cancelled && slot.ClosedAt == nil && w.keptResult(slot, source) {
			finishReleased = true
			slots = unionTaskIDs(slots, []string{slot.ID})
		}
	}
	for _, id := range ids {
		source := w.Attempt(id)
		beforeFailures, beforeAttempts := len(w.CIFailures), len(w.Attempts)
		key := source.TaskKey
		if err := w.SettleProducerCI(ctx, tx, source); err != nil {
			return nil, err
		}
		if len(w.CIFailures) != beforeFailures || len(w.Attempts) != beforeAttempts {
			slots = unionTaskIDs(slots, []string{w.Slot(key).ID})
		}
	}
	if finishReleased {
		changed, err := w.finishFailureRounds(ctx, tx)
		if err != nil {
			return nil, err
		}
		slots = unionTaskIDs(slots, changed)
	}
	return slots, TaskReadinessChanged(ctx, tx, w.Plan, slots)
}

func (w *TaskWorkflow) endedMergerReturnSource(end report.LaunchEnd) *TaskAttempt {
	merger := w.Attempt(end.Attempt)
	if merger == nil || merger.Report == nil || merger.Report.Launch != uint64(end.Number) || merger.Decision != report.TaskFail {
		return nil
	}
	launch := merger.LatestLaunch()
	if launch == nil || launch.Number != end.Number ||
		launch.Retired && end.BindingID == "" && (launch.EndedAt != nil || launch.ScopeEndedAt != nil) {
		return nil
	}
	source := w.mergerWork(merger)
	if source == nil || source.Delivered || w.heldByMerger(source) {
		return nil
	}
	if slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
		return slices.Contains(round.Failed, source.ID) && w.roundInputsCurrent(round) &&
			slices.Contains(w.roundFindings(round, source.ID), merger.Report.ID)
	}) {
		return source
	}
	return nil
}
