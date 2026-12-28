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

// TestedHead uses the reported commit, or the bound open pull request when no commit was reported.
func (w *TaskWorkflow) TestedHead(placementRepo string, pull int, commit string) string {
	if commit != "" {
		return commit
	}
	if p := w.Pull(placementRepo, pull); p != nil && p.State == "open" {
		return p.Head
	}
	return ""
}

func (w *TaskWorkflow) SettleTaskChecks(ctx context.Context, tx pgx.Tx, changedHead func(repo, head string) bool) ([]string, error) {
	var changed []string
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		if latest == nil || latest.Placement == nil || a.Report == nil {
			continue
		}
		placement := latest.Placement
		repository := placement.Repository
		head := w.TestedHead(repository, placement.PullRequest, a.Report.Commit)
		if PlanTask(a.Definition).ProducesWork() {
			if pull := w.ReportedPull(a); pull != nil {
				repository, head = pull.Repository, a.Report.Commit
			}
		}
		if !changedHead(repository, head) {
			continue
		}
		changed = unionTaskIDs(changed, []string{w.Slot(a.TaskKey).ID})
		if err := w.SettleProducerCI(ctx, tx, a); err != nil {
			return nil, err
		}
		saved := w.byAttempt[a.ID].decision
		if !a.Current || !PlanTask(a.Definition).Testing() || saved == report.TaskFail {
			continue
		}
		decision, serial := w.testingReportDecision(placement, a.Report.Facts)
		if decision == report.TaskWaiting || serial < a.CheckSerial {
			continue
		}
		outcome, err := w.taskOutcome(a, a.Report.Facts, decision, serial)
		if err != nil || saved == outcome.decision && serial == a.CheckSerial {
			continue
		}
		if err := w.recordTaskDecision(ctx, tx, a, *a.Report, outcome); err != nil {
			return nil, err
		}
	}
	return changed, TaskReadinessChanged(ctx, tx, w.Plan, changed)
}

func (w *TaskWorkflow) SettleProducerCI(ctx context.Context, tx pgx.Tx, source *TaskAttempt) error {
	if !PlanTask(source.Definition).ProducesWork() || source.Report == nil || source.Decision != report.TaskPass || !w.Open || source.Delivered {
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
	if set == nil || !set.Current {
		return nil
	}
	facts := w.checkState[taskCheckHead{set.Repository, set.Head}]
	if !slices.Contains(facts.pullRequests, pull.Number) {
		return nil
	}
	for _, check := range set.Checks {
		if check.Cursor == 0 || check.State != model.PassStandsNo || check.Reason != model.PassSubjectReasonFail || !cicase.Ended(check.CI) {
			continue
		}
		if err := w.recordCIFailure(ctx, tx, slot, source, pull, check, facts.ci[check.ID], set.Serial); err != nil {
			return err
		}
	}
	return nil
}

func (w *TaskWorkflow) recordCIFailure(ctx context.Context, tx pgx.Tx, slot *TaskSlot, source *TaskAttempt, pull *TaskPull, check TaskCheck, ci taskCIObservation, serial int64) error {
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
		task := w.PlanTask(slot.ID)
		if task == nil || task.TaskKey() != slot.Key {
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
			TeamProject: source.TeamProject, Definition: report.AttemptPlanTask(*task), Previous: source.ID, FixCheck: check.ID, Current: true})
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
		Head: pull.Head, Check: check.ID, Serial: serial, LogURL: ci.logURL, JobName: ci.jobName}
	if _, err := tx.Exec(ctx, `insert into workflow_task_ci_failures (issue_key, source, fix, round, repo, head, check_id, serial, ci_result_id, log_url, job_name)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`, w.Issue, failure.Source, failure.Fix, failure.Round,
		failure.Repository, failure.Head, failure.Check, failure.Serial, ci.resultID, failure.LogURL, failure.JobName); err != nil {
		return err
	}
	w.CIFailures = append(w.CIFailures, failure)
	return nil
}
