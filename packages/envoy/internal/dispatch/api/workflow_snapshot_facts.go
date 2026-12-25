package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type workflowIssueFacts struct {
	Status    string                  `json:"status"`
	Labeled   bool                    `json:"labeled"`
	Parent    *workflowParentTask     `json:"parent"`
	Children  []workflowChildSnapshot `json:"children" nullable:"false"`
	Admission workflowAdmissionFacts  `json:"admission"`
}

type workflowParentTask struct {
	Issue   string `json:"issue"`
	TaskKey string `json:"task_key"`
}

type workflowChildSnapshot struct {
	workflowstore.TaskChild
	TaskKey string `json:"task_key"`
	Labeled bool   `json:"labeled"`
}

type workflowAdmissionFacts struct {
	Eligible  bool     `json:"eligible"`
	Rank      *string  `json:"rank"`
	BlockedBy []string `json:"blocked_by" nullable:"false"`
}

func readWorkflowIssueFacts(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow) (workflowIssueFacts, error) {
	if _, carried := viewerFrom(ctx); carried {
		var err error
		if ctx, _, err = snapshotViewerOf(ctx, tx); err != nil {
			return workflowIssueFacts{}, err
		}
	}
	facts := workflowIssueFacts{Children: []workflowChildSnapshot{}, Admission: workflowAdmissionFacts{BlockedBy: []string{}}}
	var parent *string
	var blockedBy []string
	if err := tx.QueryRow(ctx, `
		select i.status, exists(select 1 from unnest(i.labels) as label where `+legion.LabelSQL+`), nullif(i.rank, ''), i.parent_key,
		       array(select l.target_key from issue_links l join issues b on b.key = l.target_key
		             where l.issue_key = i.key and l.kind = 'blocked_by' and b.closed_at is null order by l.target_key)
		from issues i where i.key = $1`, workflow.Issue).
		Scan(&facts.Status, &facts.Labeled, &facts.Admission.Rank, &parent, &blockedBy); err != nil {
		return workflowIssueFacts{}, err
	}
	facts.Admission.Eligible = workflow.Open && facts.Labeled && len(blockedBy) == 0 &&
		(facts.Status == "todo" || slices.Contains(model.IssueStatusesInFlight, facts.Status))
	visible, err := seenIssueKeys(ctx, tx, blockedBy)
	if err != nil {
		return workflowIssueFacts{}, err
	}
	facts.Admission.BlockedBy = append(facts.Admission.BlockedBy, visible...)
	if err := readWorkflowTaskRoles(ctx, tx, workflow); err != nil {
		return workflowIssueFacts{}, err
	}
	if err := readWorkflowChildren(ctx, tx, workflow, parent, &facts); err != nil {
		return workflowIssueFacts{}, err
	}
	return facts, nil
}

func readWorkflowTaskRoles(ctx context.Context, q store.Queryer, workflow *workflowstore.TaskWorkflow) error {
	missing := make(map[string]*workflowstore.TaskSlot)
	for i := range workflow.Tasks {
		slot := &workflow.Tasks[i]
		if task := workflow.PlanTask(slot.ID); task != nil && task.TaskKey() == slot.Key {
			slot.Role = task.Role
		} else {
			missing[slot.Key] = slot
		}
	}
	if len(missing) == 0 {
		return nil
	}
	plans, err := workflowstore.IssuesPlans(ctx, q, []string{workflow.Issue})
	if err != nil {
		return err
	}
	for _, version := range slices.Backward(plans[workflow.Issue].Versions) {
		for _, task := range version.Plan.Tasks {
			key := task.TaskKey()
			if slot := missing[key]; slot != nil && task.Role != "" {
				slot.Role = task.Role
				delete(missing, key)
			}
		}
		if len(missing) == 0 {
			break
		}
	}
	for _, slot := range missing {
		if attempt := workflow.ReleaseOwner(slot); attempt != nil {
			slot.Role = attempt.Definition.Role
		}
	}
	return nil
}

func readWorkflowChildren(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, parent *string, facts *workflowIssueFacts) error {
	var parentPlan *workflowstore.Plan
	if parent != nil {
		seen, err := seenIssueKeys(ctx, tx, []string{*parent})
		if err != nil {
			return err
		}
		if len(seen) != 0 {
			parentPlan, err = workflowstore.NewestPlan(ctx, tx, *parent)
			if err != nil {
				return err
			}
		}
	}
	bindings, err := selectedWorkflowChildBindings(ctx, tx, workflow.Plan, parentPlan)
	if err != nil {
		return err
	}
	if parentPlan != nil {
		if key := bindings[parentPlan.ID][workflow.Issue]; key != "" {
			facts.Parent = &workflowParentTask{Issue: parentPlan.Issue, TaskKey: key}
		}
	}
	if !workflow.Plan.TaskForm() || len(bindings[workflow.Plan.ID]) == 0 {
		return nil
	}
	owned := bindings[workflow.Plan.ID]
	keys := make([]string, 0, len(owned))
	for child := range owned {
		keys = append(keys, child)
	}
	keys, err = seenIssueKeys(ctx, tx, keys)
	if err != nil || len(keys) == 0 {
		return err
	}
	rows, err := tx.Query(ctx, `
		select i.key, i.status, i.closed_at is null, exists(select 1 from unnest(i.labels) as label where `+legion.LabelSQL+`)
		from issues i where i.parent_key = $1 and i.key = any($2) order by i.key`, workflow.Issue, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var child workflowChildSnapshot
		if err := rows.Scan(&child.Issue, &child.Status, &child.Open, &child.Labeled); err != nil {
			return err
		}
		child.TaskKey = owned[child.Issue]
		if slot := workflow.Slot(child.TaskKey); slot != nil {
			slot.Child = &child.TaskChild
		}
		facts.Children = append(facts.Children, child)
	}
	return rows.Err()
}

func selectedWorkflowChildBindings(ctx context.Context, q store.Queryer, plans ...*workflowstore.Plan) (map[string]map[string]string, error) {
	ids := make([]string, 0, len(plans))
	taskKeys := make(map[string]map[string]string, len(plans))
	for _, plan := range plans {
		if !plan.TaskForm() {
			continue
		}
		ids = append(ids, plan.ID)
		taskKeys[plan.ID] = make(map[string]string, len(plan.Tasks))
		for _, task := range plan.Tasks {
			taskKeys[plan.ID][task.ID] = task.TaskKey()
		}
	}
	bindings := make(map[string]map[string]string, len(ids))
	if len(ids) == 0 {
		return bindings, nil
	}
	rows, err := q.Query(ctx, `
		select n.id, task->>'id', task->>'child_issue'
		from workflow_nodes n cross join lateral jsonb_array_elements(n.attributes->'tasks') task
		where n.kind = 'plan' and n.id = any($1) and nullif(task->>'child_issue', '') is not null`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var plan, task, child string
		if err := rows.Scan(&plan, &task, &child); err != nil {
			return nil, err
		}
		if key := taskKeys[plan][task]; key != "" {
			if bindings[plan] == nil {
				bindings[plan] = make(map[string]string)
			}
			bindings[plan][child] = key
		}
	}
	return bindings, rows.Err()
}
