package workflowstore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (w *TaskWorkflow) readImportedReportPulls(ctx context.Context, q store.Queryer) error {
	var names []ImportedPullName
	for i := range w.Attempts {
		a := &w.Attempts[i]
		state := w.byAttempt[a.ID]
		pull := ResultPullRequest(a)
		if !state.imported || state.pullRepositoryID != 0 || state.pullRequestID != 0 || pull == nil {
			continue
		}
		if repositoryID, pullID := launchAnchor(a); repositoryID != 0 || pullID != 0 {
			continue
		}
		var before bool
		if err := q.QueryRow(ctx, `
			select exists (select from workflow_run_reports r join workflow_task_imports i on i.issue_key = r.issue_key
				where r.issue_key = $1 and r.id = $2::uuid and (not r.pull_identity_checked or r.received_at <= i.imported_at))`,
			w.Issue, a.Report.ID).Scan(&before); err != nil {
			return err
		}
		if before {
			names = append(names, ImportedPullName{Record: a.ID, Pull: *pull})
		}
	}
	identities, err := ReadImportedPullIdentities(ctx, q, w.Issue, w.Project, names)
	for attempt, id := range identities {
		state := w.byAttempt[attempt]
		state.pullRepositoryID, state.pullRequestID, state.identityChecked = id.RepositoryID, id.PullID, true
		w.byAttempt[attempt] = state
	}
	return err
}

// ImportedPullsToRead returns the address of each merged pull request that an imported report of issue names
// and whose stored observation lacks GitHub's ids or the proof of its own repository.
func ImportedPullsToRead(ctx context.Context, q store.Queryer, issue string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select distinct 'https://github.com/' || h.repo || '/pull/' || h.number
		from workflow_task_imports i
		join workflow_run_reports r on r.issue_key = i.issue_key and r.received_at <= i.imported_at
		join workflow_run_launches l on l.issue_key = r.issue_key and l.run_id = r.run_id and l.launch = r.launch
		cross join lateral (select case when jsonb_typeof(r.result_pull_request) = 'object' then r.result_pull_request
			else jsonb_build_object('repository', l.placement->>'repository', 'number', l.placement->'pull_request') end as pull) named
		join pull_request_heads h on lower(h.repo) = lower(named.pull->>'repository') and h.number = (named.pull->>'number')::integer`+
		store.PullRequestRepositoryProofJoins+`
		where i.issue_key = $1 and h.state = 'merged'
		  and (coalesce(h.pull_repository_id, 0) = 0 or coalesce(h.pull_request_id, 0) = 0
		       or (`+store.PullRequestRepositoryProof+`) is null)
		order by 1`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
