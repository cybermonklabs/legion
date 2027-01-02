package workflowstore

import (
	"slices"
	"strings"
)

// MergeRecord is a standing pass that the merge of a pull request rests on: the architect's acceptance, or the pass of a
// task that attests the work the pull request delivers. Task is the task's ID, and Commit the commit that it passed.
type MergeRecord struct {
	Task       string
	Attempt    *TaskAttempt
	Commit     string
	Acceptance bool
}

// MergeRecords answers the standing passes that MergeEvidence compares with the head of the pull request. It compares
// none of them, so it also holds a pass that the head does not carry.
func (w *TaskWorkflow) MergeRecords(repo string, number int) []MergeRecord {
	if !w.Plan.TaskForm() {
		return nil
	}
	producer := w.MergeProducer(repo, number)
	if producer == nil {
		return nil
	}
	contributors := w.MergeContributors(producer)
	var records []MergeRecord
	for _, task := range w.Plan.Tasks {
		attempt := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		if attempt == nil || !attempt.PassStands || attempt.Report == nil {
			continue
		}
		acceptance := task.Role == RoleAcceptance
		if acceptance && w.acceptsMerge(task, attempt, producer, contributors, repo, number) ||
			!acceptance && slices.ContainsFunc(task.Attests, func(name string) bool { return w.contributionNamed(contributors, name) }) {
			records = append(records, MergeRecord{Task: task.ID, Attempt: attempt, Commit: checkedCommit(attempt), Acceptance: acceptance})
		}
	}
	return records
}

func (w *TaskWorkflow) acceptsMerge(acceptance PlanTask, attempt, producer *TaskAttempt, contributors map[string]*TaskAttempt, repo string, number int) bool {
	if w.Plan.Group == "owner-alone" {
		return true
	}
	if attempt != nil {
		if launch := attempt.LatestLaunch(); launch != nil && launch.Placement != nil && launch.Placement.PullRequest == number &&
			strings.EqualFold(launch.Placement.Repository, repo) {
			return true
		}
	}
	if slices.ContainsFunc(w.MergePlanChecks(*w.Plan.TaskByKey(producer.TaskKey)), func(check PlanTask) bool { return check.TaskKey() == acceptance.TaskKey() }) {
		return true
	}
	contributed := make(map[string]bool, len(contributors))
	for _, task := range w.Plan.Tasks {
		contributed[task.ID] = contributors[task.TaskKey()] != nil
	}
	return acceptanceNeedsMerge(w.Plan, acceptance, contributed)
}
