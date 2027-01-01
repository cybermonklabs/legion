package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// GeneratedMerger reports whether a task key names a generated merger.
func GeneratedMerger(key string) bool {
	duty, generated := generatedTaskOf(key)
	return generated && duty.role == generatedMerger
}

// ConvertedMerger reports whether a is an attempt of a merger of a pull request that the import of
// a legacy workflow converted: the stored import, or a continuation of it, holds the attempt
// (TaskAttempt.Imported), or a follows such an attempt of the same task through Previous. A
// return, a retake and a release each make a new attempt of the merger's task, and that attempt
// keeps these rules. A merger that a plan names keeps the rules of an ordinary task, whatever its
// id.
func (w *TaskWorkflow) ConvertedMerger(a *TaskAttempt) bool {
	if a == nil || a.Definition.Role != "merger" || a.Definition.PullRequest <= 0 {
		return false
	}
	for range len(w.Attempts) {
		if a.Imported {
			return true
		}
		previous := w.Attempt(a.Previous)
		if previous == nil || previous.TaskKey != a.TaskKey {
			return false
		}
		a = previous
	}
	return false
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
// (MergeProducer). It is nil for any other attempt.
func (w *TaskWorkflow) MergedWork(merger *TaskAttempt) *TaskAttempt {
	if source := w.MergerSource(merger); source != nil || !w.ConvertedMerger(merger) {
		return source
	}
	return w.MergeProducer(merger.Definition.Repository, merger.Definition.PullRequest)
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

// mergerHolds reports whether source's unmerged work is held from a separate CI fix. A generated
// merger holds the work it merges from its launch until its worker has stopped: during merge a CI
// failure starts no separate fix, and the merger reads it and returns the work itself (R7a, R13).
// The hold outlasts the merger's task, because a release closes the task before it stops the
// merger's worker, and that worker can still write to the branch. A merger with no report holds
// the work until Dispatch retires its launch, also after a recorded end of that launch, so a
// failing report the merger sent before the end still returns the work. A merger's pass does not
// end the hold while its worker runs. When its pass stands, or a plan cancelled its task, no report
// of it can return the work any more, and the recorded end of its launch ends the hold too: the
// daemon retires no such launch. A merger that returned the work holds nothing. A converted
// merger holds the work of the producer whose result binds its pull request (MergeProducer) in the
// same way. Work that reaches main only through a checker that attests it and merges it is held
// too (checkerDelivers).
func (w *TaskWorkflow) mergerHolds(source *TaskAttempt) bool {
	if w.checkerDelivers(source) {
		return true
	}
	for i := range w.Attempts {
		merger := &w.Attempts[i]
		launch := merger.LatestLaunch()
		if launch == nil || launch.Session == "" || launch.Retired || merger.Report != nil && merger.Report.Verdict == "fail" {
			continue
		}
		if slot := w.Slot(merger.TaskKey); (launch.EndedAt != nil || launch.ScopeEndedAt != nil) && (merger.Report != nil || slot != nil && slot.Cancelled) {
			continue
		}
		if served := w.MergedWork(merger); served != nil && served.ID == source.ID {
			return true
		}
	}
	return false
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
// fix (R7a, R13, R23). A merger report with no failed required check starts nothing here. Nor
// does the return of a checker's work: a checker produced no change to fix, so its return is the
// ordinary failure round of the merger's report, which hands the report to the checker's next
// attempt and records no CI fix (R7a).
func (w *TaskWorkflow) startMergerReturn(ctx context.Context, tx pgx.Tx, merger *TaskAttempt) error {
	source, pull, failed := w.mergerReturnChecks(merger)
	if len(failed) == 0 || !PlanTask(source.Definition).ProducesWork() {
		return nil
	}
	slot := w.Slot(source.TaskKey)
	if slot == nil || slot.Cancelled || slot.ClosedAt != nil {
		return nil
	}
	set, _, _ := w.producerCIChecks(pull)
	facts := w.checkFacts(set)
	sourceID, mergerID := source.ID, merger.ID
	for _, check := range failed {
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

// ReleaseMergerCI settles the CI of the work a generated or converted merger attempt merges once
// no launched merger holds it, so a failure the merger held starts its fix (R7a). Each write that
// can end a merger's hold calls it: the retirement of its launch, the Open of its closed task, the
// record of its launch's end, its pass, and the plan write that cancels its task (mergerHolds). It
// returns the slug of the task whose fix started, or "".
func (w *TaskWorkflow) ReleaseMergerCI(ctx context.Context, tx pgx.Tx, run string) (string, error) {
	source := w.MergedWork(w.Attempt(run))
	if source == nil {
		return "", nil
	}
	before := len(w.CIFailures)
	task, key := source.Task, source.TaskKey
	if err := w.SettleProducerCI(ctx, tx, source); err != nil || len(w.CIFailures) == before {
		return "", err
	}
	return task, TaskReadinessChanged(ctx, tx, w.Plan, []string{w.Slot(key).ID})
}
