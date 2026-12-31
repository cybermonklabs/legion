package legionfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func readWhole(ctx context.Context, q store.Queryer, project string) (map[string]Row, error) {
	result, err := q.Query(ctx, `
		select issue_key, opened_at, closed_at, hours_by_phase, work_hours, review_rounds,
		       root_key, tree_depth, slot_hours, coalesce(waiting_reason, ''),
		       work_first_at, work_last_at, updated_at, coalesce(as_of, updated_at), growth,
		       backlog_or_icebox_hours, queued_hours, started_at, merged_at, bars, idle_by_role,
		       slot_wait_hours, sent_back, implementing_after_first_review,
		       testing_after_first_review, children, coalesce(repo, ''), plan_tuples, run_tuples
		from issue_facts where project_key = $1`, project)
	if err != nil {
		return nil, fmt.Errorf("read the Legion facts of %s: %w", project, err)
	}
	defer result.Close()
	rows := map[string]Row{}
	for result.Next() {
		row, err := scanRow(result, project)
		if err != nil {
			return nil, err
		}
		rows[row.Issue] = row
	}
	if err := result.Err(); err != nil {
		return nil, fmt.Errorf("read the Legion facts of %s: %w", project, err)
	}
	return rows, nil
}

func scanRow(result pgx.Rows, project string) (Row, error) {
	row := Row{Project: project}
	var opened *time.Time
	var hours, growth, bars, idle []byte
	if err := result.Scan(&row.Issue, &opened, &row.ClosedAt, &hours, &row.WorkHours, &row.ReviewRounds,
		&row.Tree, &row.TreeDepth, &row.SlotHours, &row.WaitingReason,
		&row.WorkFirstAt, &row.WorkLastAt, &row.UpdatedAt, &row.AsOf, &growth,
		&row.ParkedHours, &row.QueuedHours, &row.StartedAt, &row.MergedAt, &bars, &idle,
		&row.SlotWaitHours, &row.SentBack, &row.ImplementingHoursAfterFirstReview,
		&row.TestingHoursAfterFirstReview, &row.Children, &row.Repo, &row.PlanTuples, &row.RunTuples); err != nil {
		return Row{}, fmt.Errorf("read the Legion facts of %s: %w", project, err)
	}
	if opened != nil {
		row.OpenedAt = *opened
	}
	row.Root = row.Tree == row.Issue
	for _, column := range []struct {
		name   string
		stored []byte
		into   any
	}{
		{"hours_by_phase", hours, &row.PhaseHours}, {"growth", growth, &row.Growth},
		{"bars", bars, &row.Bars}, {"idle_by_role", idle, &row.IdleByRole},
	} {
		if err := json.Unmarshal(column.stored, column.into); err != nil {
			return Row{}, fmt.Errorf("read the Legion facts of %s: %s: %w", row.Issue, column.name, err)
		}
	}
	return row, nil
}

func readStored(ctx context.Context, q store.Queryer, project string, at time.Time) (map[string]Row, error) {
	rows, err := readWhole(ctx, q, project)
	if err != nil {
		return nil, err
	}
	for key, row := range rows {
		rows[key] = row.At(at)
	}
	return rows, nil
}

func (row Row) At(now time.Time) Row {
	if len(row.Growth) == 0 || !now.After(row.AsOf) {
		return row
	}
	row.IssueFacts = row.Grown(row.Growth, now.Sub(row.AsOf))
	row.AsOf = now
	return row
}

func readFilings(ctx context.Context, q store.Queryer, project, where string, args ...any) ([]Filing, error) {
	result, err := q.Query(ctx, `
		select issue_key, filed_at, filer_role, filer_issue, filer_phase, class, root_key
		from issue_filings `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the Legion filings of %s: %w", project, err)
	}
	defer result.Close()
	var filings []Filing
	for result.Next() {
		filing := Filing{Project: project}
		if err := result.Scan(&filing.Key, &filing.At, &filing.Filer, &filing.FilerIssue,
			&filing.FilerPhase, &filing.Class, &filing.Root); err != nil {
			return nil, fmt.Errorf("read the Legion filings of %s: %w", project, err)
		}
		filings = append(filings, filing)
	}
	if err := result.Err(); err != nil {
		return nil, fmt.Errorf("read the Legion filings of %s: %w", project, err)
	}
	return filings, nil
}

func CursorAge(ctx context.Context, q store.Queryer, now time.Time) (time.Duration, bool, error) {
	var oldest *time.Time
	if err := q.QueryRow(ctx, `select min(updated_at) from issue_facts_cursor`).Scan(&oldest); err != nil {
		return 0, false, fmt.Errorf("read the age of the Legion facts' cursors: %w", err)
	}
	if oldest == nil {
		return 0, false, nil
	}
	return now.Sub(*oldest), true, nil
}
