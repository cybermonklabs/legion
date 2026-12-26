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

func (w *TaskWorkflow) testingInputsMatchPlan(a *TaskAttempt) bool {
	slot := w.Slot(a.TaskKey)
	if slot == nil {
		return false
	}
	task := w.PlanTask(slot.ID)
	if task == nil || task.TaskKey() != a.TaskKey || !task.Testing() {
		return false
	}
	selected := make(map[string]bool, len(a.Inputs))
	if !w.visitLocalTaskInputs(*task, func(input *PlanTask, attests bool) bool {
		key := input.TaskKey()
		if input.ChildIssue == "" && !w.completedWithoutCommitSatisfies(*task, *input, w.Slot(key), attests) {
			selected[key] = selected[key] || attests
		}
		return true
	}) || len(selected) != len(a.Inputs) {
		return false
	}
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil {
			return false
		}
		attests, ok := selected[input.TaskKey]
		if !ok || attests != edge.Attests {
			return false
		}
		delete(selected, input.TaskKey)
	}
	return true
}

type protectedTestDelivery struct {
	Repository, Head, Base, Merge string
	Number                        int
}

type protectedTestInput struct {
	Attempt, Receipt string
	Attests          bool
}

type protectedTestEvidence struct {
	Delivery       protectedTestDelivery
	Finalization   string
	Serial         int64
	Agent, Session string
	Inputs         []protectedTestInput
}

func (w *TaskWorkflow) protectedTestBasis(a *TaskAttempt) (protectedTestEvidence, *TaskAttempt) {
	launch := a.LatestLaunch()
	if a.storedDecision != "pass" || a.CheckSerial <= 0 || a.Report == nil || launch == nil ||
		launch.Placement == nil || launch.Retired || launch.Agent == "" ||
		!a.Report.ForLaunch(w.Issue, a.ID, uint64(launch.Number), launch.Session) ||
		w.TaskResultAttempt(w.Slot(a.TaskKey)) != a {
		return protectedTestEvidence{}, nil
	}
	placement := launch.Placement
	head := TestedHead(placement, a.Report.Commit)
	if head == "" || placement.Revision != "" && placement.Revision != head {
		return protectedTestEvidence{}, nil
	}
	basis := protectedTestEvidence{Serial: a.CheckSerial, Agent: launch.Agent, Session: launch.Session}
	var delivered *TaskAttempt
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil || input.Report == nil || w.TaskResultAttempt(w.Slot(input.TaskKey)) != input {
			return protectedTestEvidence{}, nil
		}
		basis.Inputs = append(basis.Inputs, protectedTestInput{Attempt: edge.Attempt, Receipt: input.Report.ID, Attests: edge.Attests})
		if !edge.Attests {
			continue
		}
		pull := w.ReportedPull(input)
		if !input.Definition.ProducesWork() || !input.Delivered || !w.IndependentOf(a, input) ||
			pull == nil || pull.State != "merged" || pull.Merge == "" || !pull.Protected ||
			pull.Head != head || !strings.EqualFold(pull.Repository, placement.Repository) ||
			placement.PullRequest > 0 && placement.PullRequest != pull.Number {
			return protectedTestEvidence{}, nil
		}
		merge := protectedTestDelivery{Repository: strings.ToLower(pull.Repository), Head: pull.Head,
			Base: pull.Base, Merge: pull.Merge, Number: pull.Number}
		if delivered != nil && merge != basis.Delivery {
			return protectedTestEvidence{}, nil
		}
		basis.Delivery, delivered = merge, input
	}
	return basis, delivered
}

func (w *TaskWorkflow) protectedTestPassStands(a *TaskAttempt) bool {
	saved := a.protectedTestEvidence
	if saved == nil || saved.Finalization == "" || w.checkSet(saved.Delivery.Repository, saved.Delivery.Head) != nil {
		return false
	}
	basis, delivered := w.protectedTestBasis(a)
	return delivered != nil && basis.Delivery == saved.Delivery && basis.Serial == saved.Serial &&
		basis.Agent == saved.Agent && basis.Session == saved.Session && slices.Equal(basis.Inputs, saved.Inputs)
}

// RetainProtectedTestEvidence keeps a standing test only when settlement removes
// the exact check set of a protected delivery. A newly published set supersedes
// that evidence, even if it names the same head.
func (w *TaskWorkflow) RetainProtectedTestEvidence(ctx context.Context, tx pgx.Tx, keepsSet func(repo, head string) bool) error {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !a.Definition.Testing() || a.Report == nil {
			continue
		}
		if saved := a.protectedTestEvidence; saved != nil {
			if keepsSet(saved.Delivery.Repository, saved.Delivery.Head) {
				if _, err := tx.Exec(ctx, `update workflow_run_reports set protected_test_evidence = null
					where issue_key = $1 and id = $2`, w.Issue, a.Report.ID); err != nil {
					return err
				}
			}
			continue
		}
		if !a.PassStands {
			continue
		}
		basis, delivered := w.protectedTestBasis(a)
		if delivered == nil || keepsSet(basis.Delivery.Repository, basis.Delivery.Head) {
			continue
		}
		set := w.checkSet(basis.Delivery.Repository, basis.Delivery.Head)
		if set == nil || !set.Current || set.Serial != basis.Serial || !slices.Contains(set.pullRequests, basis.Delivery.Number) {
			continue
		}
		reader := &dependencyResultsReader{q: tx}
		delivery, err := reader.protectedTaskFinalization(ctx, w, delivered)
		if err != nil {
			return err
		}
		if delivery == nil {
			continue
		}
		basis.Finalization = delivery.Evidence
		if _, err := tx.Exec(ctx, `update workflow_run_reports set protected_test_evidence = $3
			where issue_key = $1 and id = $2`, w.Issue, a.Report.ID, basis); err != nil {
			return err
		}
	}
	return nil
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
		if decision == "waiting" || serial < a.CheckSerial || a.storedDecision == decision && serial == a.CheckSerial ||
			!w.testingInputsMatchPlan(a) {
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
		task := w.PlanTask(slot.ID)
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
