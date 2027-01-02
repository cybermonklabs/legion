package workflowstore

import (
	"context"
	"iter"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func (w *TaskWorkflow) unidentifiedImports() iter.Seq2[*TaskAttempt, *report.ResultPullRequest] {
	return func(yield func(*TaskAttempt, *report.ResultPullRequest) bool) {
		for i := range w.Attempts {
			attempt := &w.Attempts[i]
			state, pull := w.byAttempt[attempt.ID], ResultPullRequest(attempt)
			if !state.imported || state.pullRepositoryID != 0 || state.pullRequestID != 0 || pull == nil {
				continue
			}
			if repositoryID, pullID := launchAnchor(attempt); repositoryID != 0 || pullID != 0 {
				continue
			}
			if !yield(attempt, pull) {
				return
			}
		}
	}
}

// ImportsUnidentifiedPull reports whether an imported report names a pull request of which neither
// its row nor its launch holds GitHub's ids (RecordMergeInclusions).
func (w *TaskWorkflow) ImportsUnidentifiedPull() bool {
	for range w.unidentifiedImports() {
		return true
	}
	return false
}

func (w *TaskWorkflow) recordImportedPulls(ctx context.Context, tx pgx.Tx) (recorded []string, err error) {
	var names []ImportedPullName
	for attempt, pull := range w.unidentifiedImports() {
		names = append(names, ImportedPullName{Record: attempt.Report.ID, Pull: *pull})
	}
	identities, err := ReadImportedPullIdentities(ctx, tx, w.Issue, w.Project, names)
	if err != nil {
		return nil, err
	}
	for attempt := range w.unidentifiedImports() {
		id, proved := identities[attempt.Report.ID]
		if !proved {
			continue
		}
		written, err := tx.Exec(ctx, `
			update workflow_run_reports r set pull_repository_id = $3, pull_request_id = $4, pull_identity_checked = true
			from workflow_task_imports i
			where r.issue_key = $1 and r.id = $2::uuid and i.issue_key = r.issue_key
			  and (not r.pull_identity_checked or r.received_at <= i.imported_at)`,
			w.Issue, attempt.Report.ID, id.RepositoryID, id.PullID)
		if err != nil {
			return nil, err
		}
		if written.RowsAffected() != 0 && !slices.Contains(recorded, attempt.Task) {
			recorded = append(recorded, attempt.Task)
		}
	}
	return recorded, nil
}
