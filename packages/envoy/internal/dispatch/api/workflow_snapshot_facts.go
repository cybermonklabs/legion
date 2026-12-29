package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func readWorkflowIssueFacts(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow) (report.WorkflowIssueFacts, error) {
	if _, carried := carriedViewer(ctx, true); carried {
		var err error
		if ctx, _, err = snapshotViewerOf(ctx, tx); err != nil {
			return report.WorkflowIssueFacts{}, err
		}
	}
	facts := report.WorkflowIssueFacts{Children: []report.WorkflowChildSnapshot{}, Admission: report.WorkflowAdmissionFacts{BlockedBy: []string{}}}
	var parent *string
	var unmet []*string
	if err := tx.QueryRow(ctx, `
		select i.status, exists(select 1 from unnest(i.labels) as label where `+legion.LabelSQL+`), nullif(i.rank, ''), i.parent_key,
		       `+store.RequestUnmetBlockersOf("i.key", asof.CutArgument)+`
		from issues i where i.key = $1`, workflow.Issue).
		Scan(&facts.Status, &facts.Labeled, &facts.Admission.Rank, &parent, &unmet); err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	facts.Admission.Eligible = workflowAdmissionEligible(workflow.Open, facts.Labeled, facts.Status, unmet)
	visible, err := seenIssueKeys(ctx, tx, summaryEligibility(unmet).UnmetBlockers)
	if err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	facts.Admission.BlockedBy = append(facts.Admission.BlockedBy, visible...)
	if err := workflow.ReadTaskRoles(ctx, tx); err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	if err := readWorkflowChildren(ctx, tx, workflow, parent, &facts); err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	return facts, nil
}

func workflowAdmissionEligible(open, handedOver bool, status string, unmet []*string) bool {
	return open && handedOver && len(unmet) == 0 &&
		(status == "todo" || slices.Contains(model.IssueStatusesInFlight, status))
}

func checkIssueAdmission(ctx context.Context, tx pgx.Tx, issue model.Issue, writer issueWriter) error {
	if !writer.provesProjectDaemon(issue.Project) {
		return errorf(apicode.StatusWriteNotPermitted, "only the issue project's daemon can check admission for a slot")
	}
	var unmet []*string
	if err := tx.QueryRow(ctx, `select `+store.RequestUnmetBlockersOf("$1", asof.CutArgument), issue.Key).Scan(&unmet); err != nil {
		return err
	}
	if !workflowAdmissionEligible(issue.ClosedAt == nil, carriesLegion(issue.Labels), issue.Status, unmet) {
		return errorf(apicode.IssueChanged, "the issue no longer qualifies for admission")
	}
	return nil
}

// readAdmissionBlockerKeys answers the keys of the issues key is blocked by, the issues whose
// owner locks a checked admission write takes beside its own before checkIssueAdmission reads them.
func readAdmissionBlockerKeys(ctx context.Context, q queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, `select target_key from issue_links where issue_key = $1 and kind = 'blocked_by' order by target_key`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func readWorkflowChildren(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, parent *string, facts *report.WorkflowIssueFacts) error {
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
			facts.Parent = &report.WorkflowParentTask{Issue: parentPlan.Issue, TaskKey: key}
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
		var child report.WorkflowChildSnapshot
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
