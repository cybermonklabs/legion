package workflowstore

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type pullAttestationOrdinal struct {
	generation int64
	taskKey    string
}

// PullAttestations projects settled decisions as durable daemon writes.
// Ordinals count attempts within their original generation and block so that a rename cannot reorder verdicts.
func (w *TaskWorkflow) PullAttestations(plans IssuePlans) []report.TaskPullAttestation {
	if w.Plan == nil || w.Plan.Generation < 1 {
		return nil
	}
	defects := make(map[string][]string)
	for _, defect := range w.Defects {
		defects[defect.Receipt] = append(defects[defect.Receipt], defect.Attempt)
	}
	generations := make(map[string]int64, len(plans.Versions))
	for _, made := range plans.Versions {
		generations[made.Plan.ID] = made.Plan.Generation
	}
	ordinals := make(map[pullAttestationOrdinal]int)
	var decisions []report.TaskPullAttestation
	for i := range w.Attempts {
		check := &w.Attempts[i]
		generation := generations[check.PlanID]
		if generation <= 0 {
			continue
		}
		key := pullAttestationOrdinal{generation, check.TaskKey}
		ordinals[key]++
		if len(check.Inputs) == 0 || (check.Decision != report.TaskPass && check.Decision != report.TaskFail) ||
			w.Plan.TaskByKey(check.TaskKey) == nil {
			continue
		}
		historical := plans.latestByGeneration[generation]
		task := historical.Plan.TaskByKey(check.TaskKey)
		launch := w.acceptedReportLaunch(check)
		if task == nil || launch == nil || launch.Placement == nil {
			continue
		}
		role, _ := TaskForLaunch(check, launch.RoleType)
		if role.Role == RoleAcceptance || !role.Testing() && !role.ReviewsWork() {
			continue
		}
		receipt, place := check.Report, launch.Placement
		if place.Repository == "" || place.Revision == "" {
			continue
		}
		head := place.Revision
		if role.Testing() && check.TestedCommit != "" {
			head = check.TestedCommit
		} else if receipt.Commit != "" && receipt.Commit != place.Revision {
			continue
		}
		failed := defects[receipt.ID]
		if check.Decision == report.TaskFail {
			if targets, ok := w.reportFailureTargets(check); ok {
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
			if w.Plan.TaskByKey(producer.TaskKey) == nil {
				continue
			}
			source := historical.Plan.TaskByKey(producer.TaskKey)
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
			pull := w.attestedPullNumber(place, check, producer, head)
			if pull == 0 {
				continue
			}
			decisions = append(decisions, report.TaskPullAttestation{
				Generation: uint64(generation), Task: source.ID, Attester: task.ID,
				TaskBlockID: source.BlockID, AttesterBlockID: task.BlockID,
				Step: check.ID, Attempt: ordinals[key], CheckSerial: check.CheckSerial,
				Receipt: receipt.ID, Producer: producer.ID, Handoff: receipt.HandoffID,
				SourceHead: producer.Report.Commit, ReadHead: head, Verdict: verdict,
				Repository: place.Repository, PullRequest: pull,
			})
		}
	}
	return decisions
}

func (w *TaskWorkflow) attestedPullNumber(place *report.Placement, check, producer *TaskAttempt, head string) int {
	if place.PullRequest > 0 {
		return place.PullRequest
	}
	named := check.Report.PullRequest
	checked := w.byAttempt[check.ID]
	if named == nil || named.Number <= 0 || !strings.EqualFold(place.Repository, named.Repository) ||
		place.RepositoryID <= 0 || !checked.identityChecked || checked.pullRepositoryID != place.RepositoryID ||
		checked.pullRequestID <= 0 || !named.MatchesIdentity(checked.pullRepositoryID, checked.pullRequestID) {
		return 0
	}
	source := ResultPullRequest(producer)
	produced := w.byAttempt[producer.ID]
	if source == nil || source.Number != named.Number || !strings.EqualFold(source.Repository, named.Repository) ||
		producer.Report.Commit != head || !produced.identityChecked ||
		produced.pullRepositoryID != checked.pullRepositoryID || produced.pullRequestID != checked.pullRequestID {
		return 0
	}
	return named.Number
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
