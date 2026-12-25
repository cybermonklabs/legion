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

// TestedHead uses the reported commit or the confirmed launch revision when the report omits it.
func TestedHead(placement *report.Placement, commit string) string {
	if commit != "" {
		return commit
	}
	return placement.Revision
}

func (w *TaskWorkflow) testingDecisionFinal(a *TaskAttempt) bool {
	if a.storedDecision == "fail" {
		return true
	}
	return a.storedDecision == "pass" && (a.CheckSerial == 0 || slices.ContainsFunc(w.Defects, func(defect TaskDefect) bool {
		return defect.Receipt == a.Report.ID
	}))
}

func (w *TaskWorkflow) SettleTaskChecks(ctx context.Context, tx pgx.Tx, changedHead func(repo, head string) bool) ([]string, error) {
	var changed []string
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		if latest == nil || latest.Placement == nil || a.Report == nil || uint64(latest.Number) != a.Report.Launch {
			continue
		}
		placement := latest.Placement
		repository := placement.Repository
		head := TestedHead(placement, a.Report.Commit)
		if a.Definition.ProducesWork() {
			if pull := w.ReportedPull(a); pull != nil {
				repository, head = pull.Repository, a.Report.Commit
			}
		}
		if !changedHead(repository, head) {
			continue
		}
		changed = unionTaskIDs(changed, []string{a.Task})
		if err := w.SettleProducerCI(ctx, tx, a); err != nil {
			return nil, err
		}
		if !w.Open || !a.Current || latest.Retired || !a.Definition.Testing() || w.testingDecisionFinal(a) {
			continue
		}
		decision, serial := w.TestingDecision(placement, a.Report.Commit, false)
		if decision == "waiting" || serial < a.CheckSerial || a.storedDecision == decision && serial == a.CheckSerial {
			continue
		}
		failed, valid := TaskFailureTargets(w, a, a.Report.FailedTasks)
		if decision == "fail" && !valid {
			continue
		}
		if err := w.RecordTaskDecision(ctx, tx, a, *a.Report, decision, serial, failed); err != nil {
			return nil, err
		}
	}
	return changed, TaskReadinessChanged(ctx, tx, w.Plan, changed)
}

func (w *TaskWorkflow) SettleProducerCI(ctx context.Context, tx pgx.Tx, source *TaskAttempt) error {
	if !source.Definition.ProducesWork() || source.Report == nil || source.Decision != "pass" || !w.Open || source.Delivered {
		return nil
	}
	slot := w.Slot(source.TaskKey)
	if slot == nil || slot.Cancelled || slot.ClosedAt != nil {
		return nil
	}
	pull := w.ReportedPull(source)
	if pull == nil || pull.State != "open" || source.Report.Commit != pull.Head {
		return nil
	}
	set := w.checkSet(pull.Repository, pull.Head)
	if set == nil || !set.Current || !slices.Contains(set.pullRequests, pull.Number) {
		return nil
	}
	for _, check := range set.Checks {
		if check.Cursor == 0 || check.State != model.PassStandsNo || check.Reason != model.PassSubjectReasonFail || !cicase.Ended(check.CI) {
			continue
		}
		if err := w.recordCIFailure(ctx, tx, slot, source, pull, check, set.Serial); err != nil {
			return err
		}
	}
	return nil
}

func (w *TaskWorkflow) recordCIFailure(ctx context.Context, tx pgx.Tx, slot *TaskSlot, source *TaskAttempt, pull *TaskPull, check TaskCheck, serial int64) error {
	for _, failure := range w.CIFailures {
		if failure.Head == pull.Head && strings.EqualFold(failure.Repository, pull.Repository) && failure.Check == check.ID &&
			w.Attempt(failure.Source).TaskKey == source.TaskKey {
			return nil
		}
	}
	var fix, round string
	for _, active := range w.FailureRounds {
		if !slices.Contains(active.Failed, source.ID) && !slices.ContainsFunc(w.CIFailures, func(previous TaskCIFailure) bool {
			return previous.Round == active.ID && (previous.Source == source.ID || previous.Fix == source.ID)
		}) {
			continue
		}
		round = active.ID
		if pending := w.Attempt(slot.Attempt); pending != nil && pending.Report == nil && pending.FixCheck != "" &&
			slices.Contains(active.Members, pending.ID) && !slices.Contains(active.Released, pending.ID) {
			fix = pending.ID
		}
		break
	}
	if fix == "" {
		if !source.Current {
			return nil
		}
		task := w.PlanTask(source.Task)
		if task == nil {
			return nil
		}
		if round == "" {
			if err := w.captureFailureRound(ctx, tx, source, source.Report.ID, []string{source.ID}); err != nil {
				return err
			}
			round = w.FailureRounds[len(w.FailureRounds)-1].ID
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
			TeamProject: source.TeamProject, Definition: *task, Previous: source.ID, FixCheck: check.ID, Current: true})
		for i := range w.FailureRounds {
			active := &w.FailureRounds[i]
			if active.ID == round {
				active.Members = append(active.Members, fix)
				active.Reports = unionTaskIDs(active.Reports, []string{source.Report.ID})
				if err := w.saveFailureRound(ctx, tx, *active); err != nil {
					return err
				}
				break
			}
		}
	}
	failure := TaskCIFailure{Source: source.ID, Fix: fix, Round: round, Repository: pull.Repository,
		Head: pull.Head, Check: check.ID, Serial: serial, LogURL: check.ciLogURL, JobName: check.ciJobName}
	if _, err := tx.Exec(ctx, `insert into workflow_task_ci_failures (issue_key, source, fix, round, repo, head, check_id, serial, ci_result_id, log_url, job_name)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`, w.Issue, failure.Source, failure.Fix, failure.Round,
		failure.Repository, failure.Head, failure.Check, failure.Serial, check.ciResult, failure.LogURL, failure.JobName); err != nil {
		return err
	}
	w.CIFailures = append(w.CIFailures, failure)
	return nil
}
