package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
		return w.releaseSlot(ctx, tx, slot, "", "")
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
	if f := w.Attempt(fix); f != nil && f.FixCheck != check.ID {
		fix = ""
	}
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
