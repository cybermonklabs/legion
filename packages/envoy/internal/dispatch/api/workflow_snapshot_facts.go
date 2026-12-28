package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func readWorkflowIssueFacts(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow) (report.WorkflowIssueFacts, error) {
	if _, carried := viewerFrom(ctx); carried {
		var err error
		if ctx, _, err = snapshotViewerOf(ctx, tx); err != nil {
			return report.WorkflowIssueFacts{}, err
		}
	}
	// An issue parent is not a recorded task binding. There is no task-binding
	// writer for this projection, so the relationship fields remain empty.
	facts := report.WorkflowIssueFacts{Children: []report.WorkflowChildSnapshot{}, Admission: report.WorkflowAdmissionFacts{BlockedBy: []string{}}}
	var blockedBy []string
	if err := tx.QueryRow(ctx, `
		select i.status, exists(select 1 from unnest(i.labels) as label where `+legion.LabelSQL+`), nullif(i.rank, ''),
		       array(select l.target_key from issue_links l join issues b on b.key = l.target_key
		             where l.issue_key = i.key and l.kind = 'blocked_by' and b.closed_at is null order by l.target_key)
		from issues i where i.key = $1`, workflow.Issue).
		Scan(&facts.Status, &facts.Labeled, &facts.Admission.Rank, &blockedBy); err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	facts.Admission.Eligible = workflow.Open && facts.Labeled && len(blockedBy) == 0 &&
		(facts.Status == "todo" || slices.Contains(model.IssueStatusesInFlight, facts.Status))
	visible, err := seenIssueKeys(ctx, tx, blockedBy)
	if err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	facts.Admission.BlockedBy = append(facts.Admission.BlockedBy, visible...)
	if err := workflow.ReadTaskRoles(ctx, tx); err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	return facts, nil
}
