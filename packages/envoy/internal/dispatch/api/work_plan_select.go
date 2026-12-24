package api

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func planActionRefusal(detail string) error {
	return &workActionRefusal{reason: "plan_cannot_run", result: engineevent.EngineRequestPlanCannotRunResult{Detail: detail}}
}

func (s *server) selectA2WorkPlan(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, decision engineevent.EngineWorkDecision, plan engineevent.EnginePlanSelectAction) error {
	if plan.PlanRevision < 1 || plan.Source == "" {
		return errorf(apicode.StatusWriteInput, "plan_select needs a plan revision and source")
	}
	if _, err := tx.Exec(ctx, `
		insert into work_plans (issue_key, plan_revision, source, document_ref, roles, tasks)
		values ($1, $2, $3, $4::jsonb, $5::jsonb, $6::jsonb)
		on conflict (issue_key) do update set plan_revision = excluded.plan_revision, source = excluded.source,
		    document_ref = excluded.document_ref, roles = excluded.roles, tasks = excluded.tasks
	`, issue.Key, plan.PlanRevision, plan.Source, plan.DocumentRef, workList(plan.Roles), workList(plan.Tasks)); err != nil {
		return err
	}
	var keep []string
	var bindings []engineevent.EngineDeliveryPullRequest
	seen := make(map[engineevent.EngineEventPullRequest]string)
	selected := make(map[string]struct{}, len(plan.Tasks))
	for _, task := range plan.Tasks {
		if task.TaskID == "" {
			return errorf(apicode.StatusWriteInput, "each selected task needs a task ID")
		}
		selected[task.TaskID] = struct{}{}
		if _, err := tx.Exec(ctx, `insert into work_tasks (issue_key, task_id) values ($1, $2) on conflict do nothing`, issue.Key, task.TaskID); err != nil {
			return err
		}
		resolved, err := claimQualifiedWorkNeeds(ctx, tx, issue, task.Needs)
		if err != nil {
			return err
		}
		if !resolved {
			return planActionRefusal("unresolved_need")
		}
		for _, pr := range task.PullRequests {
			pr.Repo = strings.ToLower(pr.Repo)
			key := engineevent.EngineEventPullRequest{Repo: pr.Repo, Number: pr.Number}
			if previous, exists := seen[key]; exists {
				if previous != task.TaskID {
					return planActionRefusal("pull_request_bound_twice")
				}
				continue
			}
			seen[key] = task.TaskID
			bindings = append(bindings, engineevent.EngineDeliveryPullRequest{
				Repo: pr.Repo, Number: pr.Number, TaskID: task.TaskID, CarrierIssue: issue.Key, ContributingTasks: pr.ContributingTasks,
			})
		}
		if task.SubOwner == nil {
			continue
		}
		requestID, err := requestChildWork(ctx, tx, issue, task)
		if err != nil {
			return err
		}
		if requestID != "" {
			keep = append(keep, requestID)
		}
	}
	bound, err := bindPlannedPullRequests(ctx, tx, issue.Key, bindings)
	if err != nil {
		return err
	}
	if !bound {
		return planActionRefusal("pull_request_bound_twice")
	}
	for _, item := range plan.Dispositions {
		if item.TaskID == "" || strings.TrimSpace(item.Reason) == "" || (item.Disposition != "cancelled" && item.Disposition != "transferred") {
			return errorf(apicode.StatusWriteInput, "each disposition needs a task, disposition and reason")
		}
		if _, remains := selected[item.TaskID]; remains {
			return planActionRefusal("unresolved_need")
		}
		updated, err := tx.Exec(ctx, `update work_tasks set state='cancelled',disposition=$3,last_movement_at=clock_timestamp()
			where issue_key=$1 and task_id=$2 and state='open'`, issue.Key, item.TaskID, item)
		if err != nil {
			return err
		}
		if updated.RowsAffected() == 0 {
			var dispositionAlreadyRecorded bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from work_tasks where issue_key=$1 and task_id=$2
				and state='cancelled' and disposition=$3::jsonb)`, issue.Key, item.TaskID, item).Scan(&dispositionAlreadyRecorded); err != nil {
				return err
			}
			if dispositionAlreadyRecorded {
				continue
			}
			return planActionRefusal("unresolved_need")
		}
		architect := engineevent.WorkTaskTerminalArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		payload := &architect.Payload
		payload.DecisionID, payload.RecordRevision = decision.DecisionID, decision.RecordRevision
		payload.TaskID, payload.Outcome, payload.Reason = item.TaskID, "cancelled", item.Reason
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventWorkTaskTerminal, architect, nil); err != nil {
			return err
		}
	}
	if err := releaseDroppedWorkClaims(ctx, tx, issue); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `select request_id::text from work_session_requests where issue_key=$1 and sub_owner_issue is not null
		and state='wanted' and run_epoch=$2 and mode_epoch=$3 and not (request_id::text=any($4::text[])) order by request_id`, issue.Key, issue.RunEpoch, issue.ModeEpoch, workList(keep))
	if err != nil {
		return err
	}
	dropped, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range dropped {
		if err := s.cancelWorkSession(ctx, tx, issue, actor, decision, engineevent.EngineSessionCancelAction{RequestID: id, Reason: "The selected plan no longer asks for this child workflow."}); err != nil {
			return err
		}
	}
	return s.runBindingHooks(ctx, tx, issue, actor)
}

func requestChildWork(ctx context.Context, tx pgx.Tx, issue engineIssue, task engineevent.EnginePlanSelectionTask) (string, error) {
	var child bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues c where c.key=$2 and c.parent_key=$1 and c.project_key=$3)`,
		issue.Key, task.SubOwner.ChildIssue, issue.Project).Scan(&child); err != nil {
		return "", err
	}
	if !child {
		return "", planActionRefusal("unresolved_need")
	}
	holder, err := workTaskHolder(ctx, tx, issue.Key, task.TaskID, issue.Key)
	if err != nil {
		return "", err
	}
	if holder != "" && holder != issue.Key {
		return "", heldWorkClaimRefusal(holder)
	}
	var requestID string
	err = tx.QueryRow(ctx, `select request_id::text from work_session_requests
		where issue_key=$1 and task_id=$2 and sub_owner_issue=$3 and run_epoch=$4 and mode_epoch=$5 and state<>'cancelled'`,
		issue.Key, task.TaskID, task.SubOwner.ChildIssue, issue.RunEpoch, issue.ModeEpoch).Scan(&requestID)
	if !errors.Is(err, pgx.ErrNoRows) {
		return requestID, err
	}
	requestID = uuid.NewString()
	_, err = tx.Exec(ctx, `insert into work_session_requests (request_id,issue_key,task_id,role,run_epoch,mode_epoch,sub_owner_issue)
		values ($1,$2,$3,'architect',$4,$5,$6)`, requestID, issue.Key, task.TaskID, issue.RunEpoch, issue.ModeEpoch, task.SubOwner.ChildIssue)
	return requestID, err
}
