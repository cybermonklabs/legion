package workflowstore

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
	var records []MergeRecord
	for _, task := range w.mergeEvidenceChecks(*w.Plan.TaskByKey(producer.TaskKey), w.MergeContributors(producer), repo, number) {
		attempt := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		if attempt == nil || !attempt.PassStands || attempt.Report == nil {
			continue
		}
		records = append(records, MergeRecord{Task: task.ID, Attempt: attempt, Commit: checkedCommit(attempt), Acceptance: task.Role == RoleAcceptance})
	}
	return records
}
