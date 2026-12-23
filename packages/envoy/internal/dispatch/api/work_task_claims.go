package api

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
)

const qualifiedTaskStateSQL = `
	with recursive ancestors(root, key, parent_key) as (
	    select key, key, parent_key from issues where key in ($1, $2) and project_key = $4 and mode = $5
	    union all
	    select a.root, p.key, p.parent_key from ancestors a join issues p on p.key = a.parent_key
	)
	select t.state from work_tasks t
	where t.issue_key = $2 and t.task_id = $3 and exists (
	    select 1 from ancestors a join ancestors b on a.key = b.key where a.root = $1 and b.root = $2
	)
	for update of t`

func sourceTaskNeedsHold(ctx context.Context, tx pgx.Tx, issueKey, taskID string) (bool, error) {
	var ready bool
	err := tx.QueryRow(ctx, `select not exists (
		select 1 from work_plans p
		cross join lateral jsonb_array_elements(p.tasks) task
		cross join lateral jsonb_array_elements(task->'needs') need
		left join work_tasks prerequisite on prerequisite.issue_key = coalesce(need->>'issue_key', p.issue_key)
		    and prerequisite.task_id = need->>'task_id'
		where p.issue_key = $1 and task->>'task_id' = $2 and prerequisite.state is distinct from 'done'
	)`, issueKey, taskID).Scan(&ready)
	return ready, err
}

func claimQualifiedWorkNeeds(ctx context.Context, tx pgx.Tx, issue engineIssue, needs []engineevent.EnginePlanNeed) (string, error) {
	for _, need := range needs {
		if need.IssueKey == nil || *need.IssueKey == issue.Key {
			continue
		}
		source := *need.IssueKey
		var state string
		err := tx.QueryRow(ctx, qualifiedTaskStateSQL, issue.Key, source, need.TaskID, issue.Project, issue.Mode).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return "plan_cannot_run", nil
		}
		if err != nil {
			return "", err
		}
		if state != "open" {
			continue
		}
		ready, err := sourceTaskNeedsHold(ctx, tx, source, need.TaskID)
		if err != nil {
			return "", err
		}
		if !ready {
			continue
		}
		if _, err := tx.Exec(ctx, `
			insert into work_task_claims (source_issue, task_id, claimant_issue)
			select $1, $2, $3 where not exists (
			    select 1 from work_session_requests r join issues i on i.key = r.issue_key
			    where coalesce(r.task_issue_key, r.issue_key) = $1 and r.task_id = $2
			      and r.run_epoch = i.run_epoch and r.mode_epoch = i.mode_epoch and r.state in ('wanted','reported')
			)
			on conflict do nothing
		`, source, need.TaskID, issue.Key); err != nil {
			return "", err
		}
		var other bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from work_task_claims where source_issue = $1 and task_id = $2 and claimant_issue <> $3
		)`, source, need.TaskID, issue.Key).Scan(&other); err != nil {
			return "", err
		}
		if other {
			return "plan_cannot_run", nil
		}
	}
	return "", nil
}

func workRequestTaskIssue(ctx context.Context, tx pgx.Tx, issue engineIssue, action engineevent.EngineSessionRequestAction) (*string, bool, error) {
	source := issue.Key
	var qualified *string
	if len(action.TaskIssueKey) != 0 {
		if err := json.Unmarshal(action.TaskIssueKey, &qualified); err != nil {
			return nil, false, errorf(apicode.StatusWriteInput, "task_issue_key must name an issue")
		}
		if qualified != nil {
			source = *qualified
		}
	}
	if legionProjectOf(source) != issue.Project {
		return nil, false, nil
	}
	query := `select state from work_tasks where issue_key = $1 and task_id = $2 for update`
	args := []any{source, action.TaskID}
	if source != issue.Key {
		query = qualifiedTaskStateSQL
		args = []any{issue.Key, source, action.TaskID, issue.Project, issue.Mode}
	}
	var state string
	err := tx.QueryRow(ctx, query, args...).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, source == issue.Key, nil
	}
	if err != nil {
		return nil, false, err
	}
	var holder string
	err = tx.QueryRow(ctx, `select claimant_issue from work_task_claims where source_issue = $1 and task_id = $2`, source, action.TaskID).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, source == issue.Key, nil
	}
	if err != nil || holder != issue.Key {
		return nil, false, err
	}
	if source == issue.Key {
		return nil, true, nil
	}
	if state != "open" {
		return nil, false, nil
	}
	ready, err := sourceTaskNeedsHold(ctx, tx, source, action.TaskID)
	if err != nil || !ready {
		return nil, false, err
	}
	batch := &pgx.Batch{}
	gates := queueApprovalGatesFrom(ctx, batch, []string{source}, inboxsql.WorkSourceApprovalQueries)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, false, err
	}
	for _, gate := range gates[source] {
		if gate.Step != "" && (gate.Approval == nil || gate.Approval.State != "approved") {
			return nil, false, nil
		}
	}
	return &source, true, nil
}
