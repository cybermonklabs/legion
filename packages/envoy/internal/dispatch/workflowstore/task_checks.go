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

func (w *TaskWorkflow) SettleTaskChecks(ctx context.Context, tx pgx.Tx, heads []model.CheckStateChangedEventPayload) error {
	changed := []string{}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		if latest == nil || latest.Placement == nil || a.Report == nil {
			continue
		}
		p := latest.Placement
		head := w.TestedHead(p.Repository, p.PullRequest, a.Report.Commit)
		if !slices.ContainsFunc(heads, func(state model.CheckStateChangedEventPayload) bool {
			return strings.EqualFold(state.Repo, p.Repository) && state.Head == head
		}) {
			continue
		}
		changed = append(changed, a.Task)
		if a.Definition.ProducesWork() {
			for _, state := range heads {
				if state.Check == nil || state.State == nil || *state.State != model.PassStandsNo ||
					state.Reason != model.PassSubjectReasonFail || !cicase.Ended(state.CICase) || state.Head != head ||
					!strings.EqualFold(state.Repo, p.Repository) || !slices.Contains(state.PullRequests, p.PullRequest) {
					continue
				}
				if err := w.recordCIFailure(ctx, tx, a, state); err != nil {
					return err
				}
			}
		}
		if !a.Current || !a.Definition.Testing() || a.CheckSerial != 0 && a.Decision == "fail" {
			continue
		}
		decision, serial := w.TestingDecision(p.Repository, head)
		if decision == "waiting" || serial < a.CheckSerial {
			continue
		}
		if a.Decision == decision && serial == a.CheckSerial {
			continue
		}
		failed, valid := TaskFailureTargets(w, a, a.Report.FailedTasks)
		if decision == "fail" && !valid {
			continue
		}
		if err := w.RecordTaskDecision(ctx, tx, a, *a.Report, decision, serial, failed); err != nil {
			return err
		}
	}
	return TaskReadinessChanged(ctx, tx, w.Plan, changed)
}

func (w *TaskWorkflow) recordCIFailure(ctx context.Context, tx pgx.Tx, source *TaskAttempt, state model.CheckStateChangedEventPayload) error {
	slot := w.Slot(source.TaskKey)
	if !w.Open || slot == nil || slot.Cancelled || slot.ClosedAt != nil || source.Delivered {
		return nil
	}
	placement := source.LatestLaunch().Placement
	pull := w.Pull(placement.Repository, placement.PullRequest)
	if pull == nil || pull.State != "open" || pull.Head != state.Head {
		return nil
	}
	for _, failure := range w.CIFailures {
		if failure.Source == source.ID && failure.Repository == state.Repo && failure.Head == state.Head && failure.Check == *state.Check {
			return nil
		}
	}
	var fix, round string
	for _, active := range w.FailureRounds {
		if !slices.Contains(active.Failed, source.ID) {
			continue
		}
		round = active.ID
		for _, previous := range w.CIFailures {
			if previous.Source == source.ID && previous.Round == round {
				fix = previous.Fix
				break
			}
		}
		break
	}
	if fix == "" {
		if !source.Current || source.Report == nil || source.Decision != "pass" || source.FixCheck != "" {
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
		fix, err = w.newTaskAttempt(ctx, tx, slot, *task, source.TeamRun, source.TeamProject, source.Inputs, *state.Check)
		if err != nil {
			return err
		}
		if err := w.linkRound(ctx, tx, fix, round); err != nil {
			return err
		}
		slot.Attempt, source.Current = fix, false
		w.addAttempt(TaskAttempt{ID: fix, Task: source.Task, TaskKey: source.TaskKey, TeamRun: source.TeamRun,
			TeamProject: source.TeamProject, Definition: *task, Previous: source.ID, FixCheck: *state.Check, Current: true})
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
	failure := TaskCIFailure{Source: source.ID, Fix: fix, Round: round, Repository: state.Repo,
		Head: state.Head, Check: *state.Check, Serial: state.Serial}
	if _, err := tx.Exec(ctx, `insert into workflow_task_ci_failures (issue_key, source, fix, round, repo, head, check_id, serial)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, w.Issue, failure.Source, failure.Fix, failure.Round,
		failure.Repository, failure.Head, failure.Check, failure.Serial); err != nil {
		return err
	}
	w.CIFailures = append(w.CIFailures, failure)
	return nil
}
