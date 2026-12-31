package workflowstore

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// PullAttestations projects settled decisions as durable daemon writes.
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
			(receipt.Commit != "" && receipt.Commit != place.Revision) {
			continue
		}
		failed := defects[receipt.ID]
		if check.Decision == report.TaskFail {
			if targets, ok := TaskFailureTargets(w, check, receipt.FailedTasks); ok {
				failed = unionTaskIDs(slices.Clone(failed), targets)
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
