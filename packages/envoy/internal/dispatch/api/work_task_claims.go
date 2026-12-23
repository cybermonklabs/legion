package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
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
		cross join lateral jsonb_array_elements(coalesce(nullif(task->'needs','null'),'[]')) need
		left join work_tasks prerequisite on prerequisite.issue_key = coalesce(need->>'issue_key', p.issue_key)
		    and prerequisite.task_id = need->>'task_id'
		where p.issue_key = $1 and task->>'task_id' = $2 and prerequisite.state is distinct from 'done'
	)`, issueKey, taskID).Scan(&ready)
	return ready, err
}

func claimQualifiedWorkNeeds(ctx context.Context, tx pgx.Tx, issue engineIssue, needs []engineevent.EnginePlanNeed) (bool, error) {
	for _, need := range needs {
		if need.IssueKey == nil || *need.IssueKey == issue.Key {
			continue
		}
		source := *need.IssueKey
		var state string
		err := tx.QueryRow(ctx, qualifiedTaskStateSQL, issue.Key, source, need.TaskID, issue.Project, issue.Mode).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if state != "open" {
			continue
		}
		ready, err := sourceTaskNeedsHold(ctx, tx, source, need.TaskID)
		if err != nil {
			return false, err
		}
		if !ready {
			continue
		}
		if err := tryClaimWorkTask(ctx, tx, issue, source, need.TaskID); err != nil {
			return false, err
		}
	}
	return true, nil
}

func tryClaimWorkTask(ctx context.Context, tx pgx.Tx, issue engineIssue, source, task string) error {
	_, err := tx.Exec(ctx, `insert into work_task_claims (source_issue,task_id,claimant_issue,claimant_run_epoch)
		select $1,$2,$3,$4 where not exists (
		    select 1 from work_session_requests r join issues i on i.key=r.issue_key
		    where r.owning_issue=$1 and r.task_id=$2 and i.closed_at is null
		      and r.run_epoch=i.run_epoch and r.mode_epoch=i.mode_epoch and r.state in ('wanted','reported')
		)
		on conflict (source_issue,task_id) do update
		set claimant_issue=excluded.claimant_issue,claimant_run_epoch=excluded.claimant_run_epoch
		where not exists (select 1 from live_work_task_claims c where c.source_issue=$1 and c.task_id=$2)`,
		source, task, issue.Key, issue.RunEpoch)
	return err
}

func workTaskHolder(ctx context.Context, tx pgx.Tx, source, task, claimant string) (string, error) {
	var holder string
	err := tx.QueryRow(ctx, `select coalesce(
		(select claimant_issue from live_work_task_claims where source_issue=$1 and task_id=$2),
		(select r.issue_key from work_session_requests r join issues i on i.key=r.issue_key
		 where r.owning_issue=$1 and r.task_id=$2 and r.issue_key<>$3 and i.closed_at is null
		   and r.run_epoch=i.run_epoch and r.mode_epoch=i.mode_epoch and r.state in ('wanted','reported')
		 order by r.issue_key limit 1),'')`, source, task, claimant).Scan(&holder)
	return holder, err
}

func heldWorkClaimRefusal(holder string) *workActionRefusal {
	return &workActionRefusal{reason: "writer_not_permitted", result: engineevent.EngineRequestWorkClaimRefusalResult{HolderIssue: &holder}}
}

func releaseDroppedWorkClaims(ctx context.Context, tx pgx.Tx, issue engineIssue) error {
	_, err := tx.Exec(ctx, `delete from work_task_claims c where c.claimant_issue=$1
		and not exists (
		    select 1 from work_plans p
		    cross join lateral jsonb_array_elements(p.tasks) task
		    cross join lateral jsonb_array_elements(coalesce(nullif(task->'needs','null'),'[]')) need
		    where p.issue_key=$1 and need->>'issue_key'=c.source_issue and need->>'task_id'=c.task_id
		)
		and not exists (
		    select 1 from work_session_requests r where r.issue_key=$1 and r.owning_issue=c.source_issue and r.task_id=c.task_id
		    and r.run_epoch=$2 and r.state='wanted'
		)`, issue.Key, issue.RunEpoch)
	return err
}

func workRequestTaskIssue(ctx context.Context, tx pgx.Tx, issue engineIssue, action engineevent.EngineSessionRequestAction) (*string, *workActionRefusal, error) {
	source := issue.Key
	if action.TaskIssueKey != nil {
		source = *action.TaskIssueKey
	}
	denied := &workActionRefusal{reason: "writer_not_permitted"}
	if legionProjectOf(source) != issue.Project {
		return nil, denied, nil
	}
	query := `select state from work_tasks where issue_key=$1 and task_id=$2 for update`
	args := []any{source, action.TaskID}
	if source != issue.Key {
		query = qualifiedTaskStateSQL
		args = []any{issue.Key, source, action.TaskID, issue.Project, issue.Mode}
	}
	var state string
	err := tx.QueryRow(ctx, query, args...).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) && source == issue.Key {
		return nil, nil, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, denied, nil
	}
	if err != nil {
		return nil, nil, err
	}
	holder, err := workTaskHolder(ctx, tx, source, action.TaskID, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	if holder != "" && holder != issue.Key {
		return nil, heldWorkClaimRefusal(holder), nil
	}
	if source == issue.Key {
		return nil, nil, nil
	}
	if state != "open" {
		denied.result = engineevent.EngineRequestWorkClaimRefusalResult{Condition: new("task_not_open")}
		return nil, denied, nil
	}
	ready, err := sourceTaskNeedsHold(ctx, tx, source, action.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if !ready {
		denied.result = engineevent.EngineRequestWorkClaimRefusalResult{Condition: new("prerequisites_not_done")}
		return nil, denied, nil
	}
	// A qualified claim executes the source's original task, so it reads the source
	// project's gates even when the source is a child and the enclosing issue is approved.
	batch := &pgx.Batch{}
	gates := queueApprovalGatesFrom(ctx, batch, []string{source}, inboxsql.WorkSourceApprovalQueries)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, nil, err
	}
	for _, gate := range gates[source] {
		if gate.Step != "" && (gate.Approval == nil || gate.Approval.State != "approved") {
			denied.result = engineevent.EngineRequestWorkClaimRefusalResult{Condition: new("source_approval_pending")}
			return nil, denied, nil
		}
	}
	if holder == "" {
		var planned bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from work_plans p
			cross join lateral jsonb_array_elements(p.tasks) task
			cross join lateral jsonb_array_elements(coalesce(nullif(task->'needs','null'),'[]')) need
			where p.issue_key=$1 and need->>'issue_key'=$2 and need->>'task_id'=$3)`,
			issue.Key, source, action.TaskID).Scan(&planned); err != nil {
			return nil, nil, err
		}
		if !planned {
			return nil, denied, nil
		}
		if err := tryClaimWorkTask(ctx, tx, issue, source, action.TaskID); err != nil {
			return nil, nil, err
		}
		holder, err = workTaskHolder(ctx, tx, source, action.TaskID, issue.Key)
		if err != nil {
			return nil, nil, err
		}
		if holder == "" {
			return nil, denied, nil
		}
		if holder != issue.Key {
			return nil, heldWorkClaimRefusal(holder), nil
		}
	}
	return &source, nil, nil
}
