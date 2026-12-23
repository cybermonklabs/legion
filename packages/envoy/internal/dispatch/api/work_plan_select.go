package api

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func selectA2WorkPlan(ctx context.Context, tx pgx.Tx, issue engineIssue, plan engineevent.EnginePlanSelectAction) (string, error) {
	if plan.PlanRevision < 1 || plan.Source == "" {
		return "", errorf(apicode.StatusWriteInput, "plan_select needs a plan revision and source")
	}
	if _, err := tx.Exec(ctx, `
		insert into work_plans (issue_key, plan_revision, source, document_ref, roles, tasks)
		values ($1, $2, $3, $4::jsonb, $5::jsonb, $6::jsonb)
		on conflict (issue_key) do update set plan_revision = excluded.plan_revision, source = excluded.source,
		    document_ref = excluded.document_ref, roles = excluded.roles, tasks = excluded.tasks
	`, issue.Key, plan.PlanRevision, plan.Source, plan.DocumentRef, workList(plan.Roles), workList(plan.Tasks)); err != nil {
		return "", err
	}
	var keep []string
	for _, task := range plan.Tasks {
		if task.TaskID == "" {
			return "", errorf(apicode.StatusWriteInput, "each selected task needs a task ID")
		}
		if _, err := tx.Exec(ctx, `insert into work_tasks (issue_key, task_id) values ($1, $2) on conflict do nothing`, issue.Key, task.TaskID); err != nil {
			return "", err
		}
		if reason, err := claimQualifiedWorkNeeds(ctx, tx, issue, task.Needs); reason != "" || err != nil {
			return reason, err
		}
		if task.SubOwner == nil {
			continue
		}
		var requestID string
		err := tx.QueryRow(ctx, `select r.request_id::text
			from work_session_requests r join issues c on c.key = r.sub_owner_issue
			where r.issue_key = $1 and r.task_id = $2 and c.key = $3 and c.parent_key = $1 and c.project_key = $4
			  and r.run_epoch = $5 and r.mode_epoch = $6 and r.state <> 'cancelled'`,
			issue.Key, task.TaskID, task.SubOwner.ChildIssue, issue.Project, issue.RunEpoch, issue.ModeEpoch).Scan(&requestID)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `
				insert into work_session_requests (request_id, issue_key, task_id, role, run_epoch, mode_epoch, sub_owner_issue)
				select $1::text::uuid, $2, $3, 'architect', $6, $7, c.key
				from issues c where c.key = $4 and c.parent_key = $2 and c.project_key = $5
				returning request_id::text
			`, uuid.NewString(), issue.Key, task.TaskID, task.SubOwner.ChildIssue, issue.Project, issue.RunEpoch, issue.ModeEpoch).Scan(&requestID)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return "plan_cannot_run", nil
		}
		if err != nil {
			return "", err
		}
		keep = append(keep, requestID)
	}
	_, err := tx.Exec(ctx, `update work_session_requests set state = 'cancelled'
		where issue_key = $1 and sub_owner_issue is not null and state = 'wanted'
		  and not (request_id::text = any($2::text[]))`, issue.Key, workList(keep))
	return "", err
}
