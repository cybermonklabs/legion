package workflowstore

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"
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
		if a.Definition.ProducesWork() {
			if pull := w.producerPull(a); pull != nil {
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
		if !a.Current || !a.Definition.Testing() || a.storedDecision == "fail" {
			continue
		}
		decision, serial := w.TestingDecision(placement.Repository, head)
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

func (w *TaskWorkflow) producerPull(attempt *TaskAttempt) *TaskPull {
	if launch := attempt.LatestLaunch(); launch != nil && launch.Placement != nil {
		return w.Pull(launch.Placement.Repository, launch.Placement.PullRequest)
	}
	return nil
}

func (w *TaskWorkflow) SettleProducerCI(ctx context.Context, tx pgx.Tx, source *TaskAttempt) error {
	if !source.Definition.ProducesWork() || source.Report == nil || source.Decision != "pass" || !w.Open || source.Delivered {
		return nil
	}
	slot := w.Slot(source.TaskKey)
	if slot == nil || slot.Cancelled || slot.ClosedAt != nil {
		return nil
	}
	pull := w.producerPull(source)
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
		if err := w.recordCIFailure(ctx, tx, slot, source, pull, check.ID, set.Serial); err != nil {
			return err
		}
	}
	return nil
}

func (w *TaskWorkflow) recordCIFailure(ctx context.Context, tx pgx.Tx, slot *TaskSlot, source *TaskAttempt, pull *TaskPull, check string, serial int64) error {
	for _, failure := range w.CIFailures {
		if failure.Head == pull.Head && strings.EqualFold(failure.Repository, pull.Repository) && failure.Check == check &&
			w.Attempt(failure.Source).TaskKey == source.TaskKey {
			return nil
		}
	}
	var fix, round string
	for _, active := range w.FailureRounds {
		for _, previous := range w.CIFailures {
			if previous.Round == active.ID && (previous.Source == source.ID || previous.Fix == source.ID) {
				fix, round = previous.Fix, active.ID
				break
			}
		}
		if fix != "" {
			break
		}
		if slices.Contains(active.Failed, source.ID) {
			round = active.ID
		}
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
		fix, err = w.newTaskAttempt(ctx, tx, slot, *task, source.TeamRun, source.TeamProject, source.Inputs, check)
		if err != nil {
			return err
		}
		if err := w.linkRound(ctx, tx, fix, round); err != nil {
			return err
		}
		slot.Attempt, source.Current = fix, false
		w.addAttempt(TaskAttempt{ID: fix, Task: source.Task, TaskKey: source.TaskKey, TeamRun: source.TeamRun,
			TeamProject: source.TeamProject, Definition: *task, Previous: source.ID, FixCheck: check, Current: true})
		for i := range w.FailureRounds {
			active := &w.FailureRounds[i]
			if active.ID == round {
				active.Members = append(active.Members, fix)
				if err := w.saveFailureRound(ctx, tx, *active); err != nil {
					return err
				}
				break
			}
		}
	}
	failure := TaskCIFailure{Source: source.ID, Fix: fix, Round: round, Repository: pull.Repository,
		Head: pull.Head, Check: check, Serial: serial}
	if _, err := tx.Exec(ctx, `insert into workflow_task_ci_failures (issue_key, source, fix, round, repo, head, check_id, serial)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, w.Issue, failure.Source, failure.Fix, failure.Round,
		failure.Repository, failure.Head, failure.Check, failure.Serial); err != nil {
		return err
	}
	w.CIFailures = append(w.CIFailures, failure)
	return nil
}
