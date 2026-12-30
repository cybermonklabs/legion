package workflowstore

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GeneratedMerger reports whether a task key names a generated merger.
func GeneratedMerger(key string) bool {
	duty, generated := generatedTaskOf(key)
	return generated && duty.role == generatedMerger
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

// mergerHolds reports whether a launched generated merger holds source's unmerged work. During
// merge a CI failure starts no separate fix: the merger reads it and returns the work itself
// (R7a, R13).
func (w *TaskWorkflow) mergerHolds(source *TaskAttempt) bool {
	for i := range w.Attempts {
		merger := &w.Attempts[i]
		if !merger.Current || merger.Report != nil {
			continue
		}
		if served := w.MergerSource(merger); served == nil || served.ID != source.ID {
			continue
		}
		if launch := merger.LatestLaunch(); launch != nil && !launch.Retired && launch.Session != "" {
			return true
		}
	}
	return false
}

// MergerReturnChecks returns the work a generated merger merges, that work's pull request and the
// required CI checks that failed at the pull request's head. It names failed checks only while
// the work is current, passing and undelivered and the open pull request still stands at the
// work's reported head (R13, R23).
func (w *TaskWorkflow) MergerReturnChecks(merger *TaskAttempt) (source *TaskAttempt, pull *TaskPull, failed []string) {
	source, pull, checks := w.mergerReturnChecks(merger)
	for _, check := range checks {
		failed = append(failed, check.ID)
	}
	return source, pull, failed
}

// MergerConflictQuestion names the merge that a merger returns its work for: the head of its pull
// request onto the commit that Dispatch has recorded as the tip of the base branch.
type MergerConflictQuestion struct {
	Repository, Head, Tip string
}

// MergerConflictQuestion returns the merge that decides a merger's return, for Dispatch's own git
// worker. It is nil where the pull request is not proven to be the one the merger was launched on,
// or where Dispatch has recorded no tip of its base branch.
func (w *TaskWorkflow) MergerConflictQuestion(ctx context.Context, q store.Queryer, source *TaskAttempt, pull *TaskPull, placement *report.Placement) (*MergerConflictQuestion, error) {
	facts := w.pullFacts(pull)
	if !facts.latest || !w.mergesOriginalPull(source, pull, placement) {
		return nil, nil
	}
	question := MergerConflictQuestion{Repository: strings.ToLower(pull.Repository), Head: pull.Head}
	err := q.QueryRow(ctx, `
		select coalesce(workflow_task_readiness_base_tip(h.base_ref, tip.sha, tip.observed_at,
			r.default_branch, r.base_sha, greatest(r.read_at, r.base_moved_at)), '')
		from pull_request_heads h
		left join merge_window_repositories r on r.repo = lower(h.repo)
		left join workflow_task_readiness_base_tips tip on tip.repo = lower(h.repo) and tip.base_ref = h.base_ref
		where h.repo = $1 and h.number = $2 and h.head_sha = $3 and h.repo = (`+taskPullLatestIdentity+`)`,
		pull.Repository, pull.Number, pull.Head).Scan(&question.Tip)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil || !commitid.Valid(question.Tip) {
		return nil, err
	}
	return &question, nil
}

// MergerHasCurrentConflict verifies an open pull conflict against the accepted producer
// receipt, the merger's launch and the latest observation of the same GitHub pull.
func (w *TaskWorkflow) MergerHasCurrentConflict(source *TaskAttempt, pull *TaskPull, placement *report.Placement) bool {
	return w.pullFacts(pull).currentConflict && w.mergesOriginalPull(source, pull, placement)
}

func (w *TaskWorkflow) mergesOriginalPull(source *TaskAttempt, pull *TaskPull, placement *report.Placement) bool {
	facts := w.pullFacts(pull)
	if facts.repositoryID <= 0 || facts.pullRequestID <= 0 ||
		placement.Revision != pull.Head || !strings.EqualFold(pull.HeadRepository, pull.Repository) ||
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
	source := w.MergerSource(merger)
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
// fix (R7a, R13, R23). A merger report with no failed required check starts nothing here.
func (w *TaskWorkflow) startMergerReturn(ctx context.Context, tx pgx.Tx, merger *TaskAttempt) error {
	source, pull, failed := w.mergerReturnChecks(merger)
	if len(failed) == 0 {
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

// ReleaseMergerCI settles the CI of the work a generated merger attempt merges once no launched
// merger holds it, so a failure the merger held starts its fix (R7a). It returns the slug of the
// task whose fix started, or "".
func (w *TaskWorkflow) ReleaseMergerCI(ctx context.Context, tx pgx.Tx, run string) (string, error) {
	source := w.MergerSource(w.Attempt(run))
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
