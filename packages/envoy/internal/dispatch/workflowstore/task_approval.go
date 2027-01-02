package workflowstore

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequiresSourceApproval reports whether the task's start rests on the issue's design approval.
func (task PlanTask) RequiresSourceApproval() bool {
	return task.ProducesWork()
}

// TaskDesignReadinessChanged advances the current slots that depend on a change to the issue's design gate: the
// tasks whose start rests on that approval, and the generated merger and retro checks of those that merge
// separately. It answers the id of each slot whose readiness it moved (TaskReadinessMoved), or none where
// the issue has no task-form plan.
func TaskDesignReadinessChanged(ctx context.Context, tx pgx.Tx, issue string) ([]string, error) {
	selected, err := NewestPlan(ctx, tx, issue)
	if err != nil || !selected.TaskForm() {
		return nil, err
	}
	plan := *selected
	plan.Tasks = nil
	var gated []string
	for _, task := range selected.Tasks {
		if task.RequiresSourceApproval() {
			plan.Tasks = append(plan.Tasks, task)
			gated = append(gated, task.ID)
		}
	}
	return TaskReadinessMoved(ctx, tx, &plan, gated)
}

// ConfiguredTaskApprovalDocuments names, for each step the issue's project gates, the issue's
// document whose approval that step needs, or "" where the issue has no such document. It is empty
// where the project gates no step and for an issue under a parent of its own project.
func ConfiguredTaskApprovalDocuments(ctx context.Context, q store.Queryer, issue string) (map[string]string, error) {
	return scanTaskApprovalDocuments(q.Query(ctx, inboxsql.GateArtifactsTerms+configuredTaskApprovalDocuments, []string{issue}, model.GatedStepSpec))
}

const configuredTaskApprovalDocuments = `
	select required.step, coalesce((select d.id::text from gate_artifacts d where d.key = i.key
		and case when required.step = $2 then d.is_primary else d.is_verification end
		order by d.id limit 1), '') as artifact
	from gate_issues i, unnest(i.steps) required(step)`

// EffectiveTaskApprovalDocuments applies the issue's published holds on top of the project gates.
func EffectiveTaskApprovalDocuments(ctx context.Context, q store.Queryer, issue string) (map[string]string, error) {
	return scanTaskApprovalDocuments(q.Query(ctx, inboxsql.GateArtifactsTerms+`
		select distinct on (step) step, artifact from (
			select step, artifact, false as published from (`+configuredTaskApprovalDocuments+`) configured
			union all
			select step, artifact_id::text, true from design_gates where issue = any($1::text[])
				and step = any($3::text[]) and coalesce(holds, true)
		) gates order by step, published desc`, []string{issue}, model.GatedStepSpec, model.GatedStepsKnown))
}

func scanTaskApprovalDocuments(rows pgx.Rows, err error) (map[string]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gates := make(map[string]string)
	for rows.Next() {
		var step, artifact string
		if err := rows.Scan(&step, &artifact); err != nil {
			return nil, err
		}
		gates[step] = artifact
	}
	return gates, rows.Err()
}

// TaskDesignReady answers whether the pull belongs to Legion and whether its task-form design is ready.
func TaskDesignReady(ctx context.Context, q store.Queryer, issue, repo string, number int, branch string) (taskForm, legion, ready bool, err error) {
	legion, err = IsLegionPR(ctx, q, issue, repo, number, branch)
	if err != nil {
		return false, false, false, err
	}
	plan, err := NewestPlan(ctx, q, issue)
	if err != nil || !plan.TaskForm() {
		return false, legion, false, err
	}
	started, err := sourceApprovedWorkStarted(ctx, q, issue)
	if err != nil {
		return true, legion, false, err
	}
	if !legion || !started {
		native, checked, err := nativePullDesignWork(ctx, q, issue, repo, number)
		if err != nil {
			return true, legion, false, err
		}
		legion, started = legion || native, started || checked
	}
	if !legion || !started {
		return true, legion, false, nil
	}
	ready, err = FirstDesignApprovalStands(ctx, q, issue)
	return true, true, ready, err
}

// FirstDesignApprovalStands reports whether each current required document has an authorized
// approval. A later draft does not revoke that approval.
func FirstDesignApprovalStands(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	documents, err := EffectiveTaskApprovalDocuments(ctx, q, issue)
	if err != nil {
		return false, err
	}
	for _, artifact := range documents {
		if artifact == "" {
			return false, nil
		}
		live, err := docs.IssueDocumentLive(ctx, q, issue, artifact)
		if err != nil || !live {
			return false, err
		}
		if approved, err := designEverApproved(ctx, q, artifact); err != nil || !approved {
			return false, err
		}
	}
	return true, nil
}

func nativePullDesignWork(ctx context.Context, q store.Queryer, issue, repo string, number int) (bound, started bool, err error) {
	owner, _, err := TaskPullBinding(ctx, q, strings.ToLower(repo), number)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, false, err
	}
	bound = owner == issue
	workflow, err := ReadTaskWorkflow(ctx, q, issue)
	if err != nil {
		return false, false, err
	}
	pull := workflow.Pull(repo, number)
	known := pull != nil && pull.RepositoryID > 0 && pull.PullID > 0
	if known {
		if attempt := workflow.MergeProducer(repo, number); workflow.OwnsMergeDuty(attempt, pull) {
			return true, true, nil
		}
	}
	for i := range workflow.Attempts {
		attempt := &workflow.Attempts[i]
		if workflow.currentResultBindsPull(attempt, repo, number) && !workflow.TaskForAttempt(attempt).ProducesWork() &&
			(!known || !workflow.savedResultPullIdentity(attempt).Known()) {
			bound = true
		}
		if !known {
			continue
		}
		for _, launch := range attempt.Launches {
			if place := launch.Placement; place != nil && place.RepositoryID == pull.RepositoryID && place.PullID == pull.PullID {
				if attempt.Current {
					return true, true, nil
				}
				bound = true
			}
		}
	}
	return bound, false, nil
}

func sourceApprovedWorkStarted(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	rows, err := q.Query(ctx, `select task from workflow_task_attempts where issue_key = $1`, issue)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var stored storedTaskDefinition
		if err := rows.Scan(&stored); err != nil {
			return false, err
		}
		if stored.RequiresSourceApproval() {
			return true, nil
		}
	}
	return false, rows.Err()
}

func designEverApproved(ctx context.Context, q store.Queryer, artifact string) (bool, error) {
	var approved bool
	err := q.QueryRow(ctx, `select exists (select 1 from artifact_reviews
		where artifact_id = $1::uuid and state = 'approved' and `+docs.DesignReviewAuthoritySQL+`)`, artifact).Scan(&approved)
	return approved, err
}
