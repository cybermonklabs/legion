package workflowstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// SelectedPlanVersion names the plan that the issue's tasks have now, with the version of its
// document. Both are empty for an issue with no plan, and the version is 0 for a plan with no document.
func (w *TaskWorkflow) SelectedPlanVersion() (id string, version int) {
	if w.Plan == nil {
		return "", 0
	}
	if w.Plan.Document != nil {
		version = w.Plan.Document.Version
	}
	return w.Plan.ID, version
}

// ReadTaskText reads the task text that a launch has, and answers an empty value for one that has none.
func ReadTaskText(ctx context.Context, q store.Queryer, issue, attempt string, launch int64) (report.SavedTaskText, error) {
	return readTaskText(ctx, q, "text", issue, attempt, launch)
}

// ReadTaskTextTimes reads when a launch's text was saved and first read, without the text.
func ReadTaskTextTimes(ctx context.Context, q store.Queryer, issue, attempt string, launch int64) (report.SavedTaskText, error) {
	return readTaskText(ctx, q, "''", issue, attempt, launch)
}

func readTaskText(ctx context.Context, q store.Queryer, text, issue, attempt string, launch int64) (report.SavedTaskText, error) {
	var saved report.SavedTaskText
	err := q.QueryRow(ctx, `select `+text+`, bound_at, read_at from workflow_launch_task_texts
		where issue_key = $1 and run_id = $2 and launch = $3`, issue, attempt, launch).Scan(&saved.Text, &saved.BoundAt, &saved.ReadAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return report.SavedTaskText{}, nil
	}
	return saved, err
}

// SaveTaskText saves the text of a launch that has none. The caller holds the issue's lock.
func SaveTaskText(ctx context.Context, tx pgx.Tx, issue, attempt string, launch int64, text report.TaskText) (report.SavedTaskText, error) {
	saved := report.SavedTaskText{Text: text.Text}
	err := tx.QueryRow(ctx, `insert into workflow_launch_task_texts (issue_key, run_id, launch, text, plan_id, plan_version)
		values ($1, $2, $3, $4, $5, $6) returning bound_at`, issue, attempt, launch, text.Text, text.PlanID, text.PlanVersion).Scan(&saved.BoundAt)
	return saved, err
}

// RecordTaskTextRead answers a launch's saved text and records the time of its first read. It
// answers pgx.ErrNoRows for a launch that has no text.
func RecordTaskTextRead(ctx context.Context, tx pgx.Tx, issue, attempt string, launch int64) (report.TaskTextRead, error) {
	var read report.TaskTextRead
	err := tx.QueryRow(ctx, `update workflow_launch_task_texts set read_at = coalesce(read_at, now())
		where issue_key = $1 and run_id = $2 and launch = $3 returning text, read_at`, issue, attempt, launch).Scan(&read.Text, &read.ReadAt)
	return read, err
}
