package workflowstore

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (w *TaskWorkflow) readImportedReportPulls(ctx context.Context, q store.Queryer) error {
	var receipts, repositories []string
	var numbers []int
	var repositoryIDs, pullIDs []int64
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
		receipts = append(receipts, a.Report.ID)
		repositories = append(repositories, strings.ToLower(pull.Repository))
		numbers = append(numbers, pull.Number)
		repositoryIDs = append(repositoryIDs, pull.RepositoryID)
		pullIDs = append(pullIDs, pull.PullID)
	}
	if len(receipts) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, importedReportPullsQuery, w.Issue, w.Project, receipts, repositories, numbers, repositoryIDs, pullIDs)
	if err != nil {
		return err
	}
	var run string
	var repositoryID, pullID int64
	_, err = pgx.ForEachRow(rows, []any{&run, &repositoryID, &pullID}, func() error {
		state := w.byAttempt[run]
		state.pullRepositoryID, state.pullRequestID, state.identityChecked = repositoryID, pullID, true
		w.byAttempt[run] = state
		return nil
	})
	return err
}

var importedReportPullsQuery = `
	select r.run_id::text, h.pull_repository_id, min(h.pull_request_id)
	from unnest($3::text[], $4::text[], $5::integer[], $6::bigint[], $7::bigint[])
		named(receipt, repo, number, repository_id, pull_id)
	join workflow_task_imports i on i.issue_key = $1
	join workflow_run_reports r on r.issue_key = $1 and r.id = named.receipt::uuid and r.received_at <= i.imported_at
	join project_repository_ids p on p.project = $2 and p.repo = named.repo and p.recorded_at <= i.imported_at
	join pull_request_heads h on h.number = named.number and h.pull_repository_id = p.repository_id and h.pull_request_id > 0
	where named.repository_id in (0, h.pull_repository_id)
	group by r.run_id, named.pull_id, h.pull_repository_id
	having count(distinct h.pull_request_id) = 1 and named.pull_id in (0, min(h.pull_request_id))
		and bool_or(not ` + commitReadMarked("h") + `)`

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

func (w *TaskWorkflow) convertedMergerOccupies(source *TaskAttempt) bool {
	pull := w.RecordedResultPull(source)
	if pull == nil {
		return false
	}
	for i := range w.Attempts {
		merger := &w.Attempts[i]
		launch := merger.LatestLaunch()
		if launch == nil || merger.Definition.PullRequest != pull.Number ||
			!strings.EqualFold(merger.Definition.Repository, pull.Repository) || !w.ConvertedMerger(merger) {
			continue
		}
		if p := launch.Placement; p != nil && !(report.ResultPullRequest{RepositoryID: p.RepositoryID, PullID: p.PullID}).MatchesIdentity(pull.RepositoryID, pull.PullID) {
			continue
		}
		slot := w.Slot(merger.TaskKey)
		held := slot != nil && slot.Attempt == merger.ID && slot.ClosedAt == nil && !slot.Cancelled &&
			(merger.Report == nil || merger.Decision == report.TaskWaiting)
		if held || !launch.Retired && launch.EndedAt == nil && launch.ScopeEndedAt == nil {
			return true
		}
	}
	return false
}
