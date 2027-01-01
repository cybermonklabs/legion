package workflowstore

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullAttestations projects the settled decisions on the original attested inputs.
// Each attempt uses task order. AttestationRecords computes visible Step numbers for readers.
func (w *TaskWorkflow) PullAttestations() []report.TaskPullAttestation {
	if w.Plan == nil || w.Plan.Generation < 1 {
		return nil
	}
	defects := make(map[string][]string)
	for _, defect := range w.Defects {
		defects[defect.Receipt] = append(defects[defect.Receipt], defect.Attempt)
	}
	ordinals := make(map[string]int)
	var decisions []report.TaskPullAttestation
	for i := range w.Attempts {
		check := &w.Attempts[i]
		ordinals[check.TaskKey]++
		if len(check.Inputs) == 0 || (check.Decision != report.TaskPass && check.Decision != report.TaskFail) {
			continue
		}
		task := w.Plan.TaskByKey(check.TaskKey)
		launch := w.acceptedReportLaunch(check)
		if task == nil || launch == nil || launch.Placement == nil || !attestingLaunch(check, launch) {
			continue
		}
		receipt, place := check.Report, launch.Placement
		if place.Repository == "" || place.PullRequest < 1 || place.Revision == "" ||
			(receipt.Commit != "" && receipt.Commit != place.Revision) ||
			(check.TestedCommit != "" && check.TestedCommit != place.Revision) {
			continue
		}
		failed := w.byAttempt[check.ID].failedAttempts
		if failed == nil {
			failed = defects[receipt.ID]
			if check.Decision == report.TaskFail {
				if targets, ok := TaskFailureTargets(w, check, receipt.FailedTasks); ok {
					failed = unionTaskIDs(slices.Clone(failed), targets)
				}
			}
		}
		for _, input := range check.Inputs {
			if !input.Attests {
				continue
			}
			producer := w.Attempt(input.Attempt)
			if w.acceptedReportLaunch(producer) == nil || producer.Report.Commit == "" {
				continue
			}
			source := w.Plan.TaskByKey(producer.TaskKey)
			if source == nil {
				continue
			}
			var verdict report.TaskDecision
			switch {
			case slices.Contains(failed, producer.ID):
				verdict = report.TaskFail
			case check.Decision == report.TaskPass && len(failed) == 0 && slices.Contains(check.Independent, producer.TaskKey):
				verdict = report.TaskPass
			default:
				continue
			}
			decisions = append(decisions, report.TaskPullAttestation{
				Generation: uint64(w.Plan.Generation), Task: source.ID, Attester: task.ID,
				TaskBlockID: source.BlockID, AttesterBlockID: task.BlockID,
				Step: check.ID, Attempt: ordinals[check.TaskKey], CheckSerial: check.CheckSerial,
				Receipt: receipt.ID, Producer: producer.ID, Handoff: receipt.HandoffID,
				SourceHead: producer.Report.Commit, ReadHead: place.Revision, Verdict: verdict,
				Repository: place.Repository, PullRequest: place.PullRequest,
			})
		}
	}
	return decisions
}

func currentTaskPullAttestations(ctx context.Context, q store.Queryer, issue string) (map[string]Attestation, error) {
	w, err := ReadTaskWorkflow(ctx, q, issue)
	if err != nil || !w.Plan.TaskForm() {
		return nil, err
	}
	decisions := w.PullAttestations()
	decisions = slices.DeleteFunc(decisions, func(decision report.TaskPullAttestation) bool {
		check := w.Attempt(decision.Step)
		task := w.Plan.TaskByKey(check.TaskKey)
		producer := w.Attempt(decision.Producer)
		pull := w.Pull(decision.Repository, decision.PullRequest)
		if w.TaskResultAttempt(w.Slot(check.TaskKey)) != check ||
			check.Definition.BlockID != decision.AttesterBlockID || producer.Definition.BlockID != decision.TaskBlockID ||
			task.Role != check.Definition.Role || task.Type != check.Definition.Type ||
			pull == nil || pull.Head != decision.ReadHead || pull.State != "open" && pull.State != "merged" ||
			!w.localInputsMatchPlan(check, *task) ||
			task.PullRequest > 0 && task.PullRequest != pull.Number ||
			(task.PullRequest > 0 || task.Repository != "") && !w.taskBindsRepository(*task, pull.Repository) {
			return true
		}
		place := w.acceptedReportLaunch(check).Placement
		facts := w.pullFacts(pull)
		return (place.RepositoryID != 0 && place.RepositoryID != facts.repositoryID) ||
			(place.PullID != 0 && place.PullID != facts.pullRequestID)
	})
	if len(decisions) == 0 {
		return nil, nil
	}
	receipts := make([]string, 0, len(decisions))
	for _, decision := range decisions {
		receipts = append(receipts, decision.Receipt)
	}
	rows, err := q.Query(ctx, `
		select r.id::text, r.received_at from workflow_task_attempts target
		join workflow_run_reports r on r.issue_key = target.issue_key and r.run_id = target.id
		join workflow_nodes original_plan on original_plan.kind = '`+KindPlan+`' and original_plan.id = target.plan_id
		where target.issue_key = $1 and r.id::text = any($2::text[])
			and original_plan.attributes->>'`+AttributeGeneration+`' = $3::bigint::text`+nativeAttestationAttempt, issue, receipts, w.Plan.Generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	received := make(map[string]time.Time, len(receipts))
	for rows.Next() {
		var receipt string
		var at time.Time
		if err := rows.Scan(&receipt, &at); err != nil {
			return nil, err
		}
		received[receipt] = at
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	current := make(map[string]Attestation, len(received))
	for _, decision := range decisions {
		at, native := received[decision.Receipt]
		if !native {
			continue
		}
		generation := int64(decision.Generation)
		pull := attestationPull(&StepPullRequest{Repo: decision.Repository, Number: decision.PullRequest})
		id := attestationID(issue, generation, decision.Task, decision.Attester, 1, decision.TaskBlockID, decision.AttesterBlockID, pull)
		current[id] = Attestation{
			ID: id, Issue: issue, Project: w.Project, Generation: generation,
			Task: decision.Task, Attester: decision.Attester, Place: 1,
			TaskBlockID: decision.TaskBlockID, AttesterBlockID: decision.AttesterBlockID, PullRequest: pull,
			Step: decision.Step, Entry: decision.CheckSerial, Attempt: int64(decision.Attempt),
			SourceHead: decision.SourceHead, ReadHead: decision.ReadHead, Verdict: string(decision.Verdict), Report: decision.Handoff,
			Writer: model.Actor{Kind: "system", ID: "dispatch-task-workflow"}, WrittenAt: at,
		}
	}
	return current, nil
}

func attestingLaunch(check *TaskAttempt, launch *AttemptLaunch) bool {
	task := PlanTask(check.Definition)
	if task.Role == RoleAcceptance {
		return false
	}
	task.Type = cmp.Or(launch.RoleType, task.Type)
	return task.Testing() || report.IsReviewTaskRole(task.Role, task.Type)
}

func (w *TaskWorkflow) acceptedReportLaunch(attempt *TaskAttempt) *AttemptLaunch {
	if attempt == nil || attempt.Report == nil {
		return nil
	}
	receipt := attempt.Report
	if receipt.Status != report.Accepted && receipt.Status != report.Applied || receipt.Launch == 0 || receipt.Session == "" {
		return nil
	}
	for i := range attempt.Launches {
		launch := &attempt.Launches[i]
		if receipt.ForLaunch(w.Issue, attempt.ID, uint64(launch.Number), launch.Session) {
			return launch
		}
	}
	return nil
}
