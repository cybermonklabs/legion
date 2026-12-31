package workflowstore

import (
	"context"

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
// tasks whose start rests on that approval, and the generated merger, retro and production checks of those that
// merge separately. It answers the id of each slot whose readiness it moved (TaskReadinessMoved), or none where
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
	rows, err := q.Query(ctx, inboxsql.GateArtifactsTerms+`
		select required.step, coalesce((select d.id::text from gate_artifacts d where d.key = i.key
			and case when required.step = $2 then d.is_primary else d.is_verification end
			order by d.id limit 1), '')
		from gate_issues i, unnest(i.steps) required(step)`, []string{issue}, model.GatedStepSpec)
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

// TaskApprovalDocumentLive reports whether artifact is a document of issue that is neither
// retired nor deleted: only such a document's approval counts for the issue's tasks.
func TaskApprovalDocumentLive(ctx context.Context, q store.Queryer, issue, artifact string) (bool, error) {
	var live bool
	err := q.QueryRow(ctx, `select exists (select 1 from artifacts a where a.issue_key = $1
		and a.id::text = $2 and a.kind = 'doc'
		and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
		and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null))`,
		issue, artifact).Scan(&live)
	return live, err
}

// TaskDesignReady answers design readiness for a pull request of issue from Dispatch's own
// records. taskForm is false, and ready means nothing, unless issue's newest plan is in task form.
// For such an issue, ready means that work whose start rests on the design approval has started
// (a task that RequiresSourceApproval has an attempt, whatever became of it since) and that each
// document ConfiguredTaskApprovalDocuments names is live and has had its first authorized
// approval: an approved review of any of its versions by the authority a task's start reads
// (docs.DesignReviewAuthoritySQL). A later draft, or a later version that waits for its approval or
// was sent back, does not end that readiness. Where the project gates no step, the start alone
// makes the issue ready.
func TaskDesignReady(ctx context.Context, q store.Queryer, issue string) (taskForm, ready bool, err error) {
	plan, err := NewestPlan(ctx, q, issue)
	if err != nil || !plan.TaskForm() {
		return false, false, err
	}
	if started, err := sourceApprovedWorkStarted(ctx, q, issue); err != nil || !started {
		return true, false, err
	}
	documents, err := ConfiguredTaskApprovalDocuments(ctx, q, issue)
	if err != nil {
		return true, false, err
	}
	for _, artifact := range documents {
		if artifact == "" {
			return true, false, nil
		}
		live, err := TaskApprovalDocumentLive(ctx, q, issue, artifact)
		if err != nil || !live {
			return true, false, err
		}
		if approved, err := designEverApproved(ctx, q, artifact); err != nil || !approved {
			return true, false, err
		}
	}
	return true, true, nil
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
