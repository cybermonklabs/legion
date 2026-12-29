package workflowstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
