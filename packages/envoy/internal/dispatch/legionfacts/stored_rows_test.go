package legionfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ReadOpen(ctx context.Context, pool *store.Pool, project string, at time.Time) (map[string]Row, time.Duration, error) {
	return readBoardRows(ctx, pool, project, at, openWhere, project)
}

func ReadShownClosed(ctx context.Context, pool *store.Pool, project string, keys, roots []string, at time.Time) (map[string]Row, time.Duration, error) {
	if keys == nil {
		keys = []string{}
	}
	if roots == nil {
		roots = []string{}
	}
	return readBoardRows(ctx, pool, project, at, shownClosedWhere, project, keys, roots)
}

func Join(open, closed map[string]Row) map[string]Row {
	for key, row := range closed {
		if held, both := open[key]; !both || row.UpdatedAt.After(held.UpdatedAt) {
			open[key] = row
		}
	}
	return open
}

func readBoardRows(ctx context.Context, pool *store.Pool, project string, at time.Time, where string, args ...any) (map[string]Row, time.Duration, error) {
	var read []Row
	if err := readByIndex(ctx, pool, func(tx pgx.Tx) (err error) {
		read, err = readRows(ctx, tx, project, false, where, args...)
		return err
	}); err != nil {
		return nil, 0, err
	}
	closing := time.Now()
	rows := make(map[string]Row, len(read))
	for _, row := range read {
		rows[row.Issue] = row.At(at).narrow()
	}
	return rows, time.Since(closing), nil
}

func readByIndex(ctx context.Context, pool *store.Pool, read func(tx pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin the board's read of the Legion facts: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, BoardReadSettings); err != nil {
		return fmt.Errorf("turn sequential scans off and force the generic plan for the board's read of the Legion facts: %w", err)
	}
	if err := read(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the board's read of the Legion facts: %w", err)
	}
	return nil
}

const BoardReadSettings = `set local enable_seqscan = off; set local plan_cache_mode = force_generic_plan`

const (
	openWhere        = `where project_key = $1 and closed_at is null`
	shownClosedWhere = `where project_key = $1 and root_key = any($3) and closed_at is not null
	union all ` + boardSelect + `where project_key = $1 and issue_key = any($2) and closed_at is not null
		and not (root_key = any($3))`
)

const (
	boardColumns = `issue_key, opened_at, closed_at, hours_by_phase, work_hours, review_rounds,
	       root_key, tree_depth, slot_hours, coalesce(waiting_reason, ''),
	       work_first_at, work_last_at, updated_at, coalesce(as_of, updated_at), growth`
	wideColumns = `backlog_or_icebox_hours, queued_hours, started_at, merged_at, bars, idle_by_role,
	       slot_wait_hours, sent_back, implementing_after_first_review,
	       testing_after_first_review, children, coalesce(repo, ''), plan_tuples, run_tuples`
	boardSelect = `select ` + boardColumns + ` from issue_facts `
	wideSelect  = `select ` + boardColumns + `, ` + wideColumns + ` from issue_facts `
)

func readRows(ctx context.Context, q store.Queryer, project string, wide bool, where string, args ...any) ([]Row, error) {
	selected := boardSelect
	if wide {
		selected = wideSelect
	}
	result, err := q.Query(ctx, selected+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the Legion facts of %s: %w", project, err)
	}
	defer result.Close()
	var rows []Row
	for result.Next() {
		row, err := scanRow(result, project, wide)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	if err := result.Err(); err != nil {
		return nil, fmt.Errorf("read the Legion facts of %s: %w", project, err)
	}
	return rows, nil
}

func scanRow(result pgx.Rows, project string, wide bool) (Row, error) {
	row := Row{Project: project}
	var opened *time.Time
	var hours, growth, bars, idle []byte
	into := []any{&row.Issue, &opened, &row.ClosedAt, &hours, &row.WorkHours,
		&row.ReviewRounds, &row.Tree, &row.TreeDepth, &row.SlotHours, &row.WaitingReason,
		&row.WorkFirstAt, &row.WorkLastAt, &row.UpdatedAt, &row.AsOf, &growth}
	if wide {
		into = append(into, &row.ParkedHours, &row.QueuedHours, &row.StartedAt, &row.MergedAt, &bars, &idle,
			&row.SlotWaitHours, &row.SentBack, &row.ImplementingHoursAfterFirstReview,
			&row.TestingHoursAfterFirstReview, &row.Children, &row.Repo, &row.PlanTuples, &row.RunTuples)
	}
	if err := result.Scan(into...); err != nil {
		return Row{}, fmt.Errorf("read the Legion facts of %s: %w", project, err)
	}
	if opened != nil {
		row.OpenedAt = *opened
	}
	row.Root = row.Tree == row.Issue
	var err error
	if row.PhaseHours, err = decodeNumbers(hours); err != nil {
		return Row{}, fmt.Errorf("read the Legion facts of %s: hours_by_phase: %w", row.Issue, err)
	}
	if row.Growth, err = decodeNumbers(growth); err != nil {
		return Row{}, fmt.Errorf("read the Legion facts of %s: growth: %w", row.Issue, err)
	}
	if !wide {
		return row, nil
	}
	for _, column := range []struct {
		stored []byte
		into   any
	}{{bars, &row.Bars}, {idle, &row.IdleByRole}} {
		if err := json.Unmarshal(column.stored, column.into); err != nil {
			return Row{}, fmt.Errorf("read the Legion facts of %s: %w", row.Issue, err)
		}
	}
	return row, nil
}

func (row Row) narrow() Row {
	row.ParkedHours, row.QueuedHours, row.StartedAt, row.MergedAt = 0, 0, nil, nil
	row.Bars, row.IdleByRole, row.SlotWaitHours, row.SentBack = nil, nil, 0, false
	row.ImplementingHoursAfterFirstReview, row.TestingHoursAfterFirstReview = 0, 0
	row.Children, row.Repo, row.PlanTuples, row.RunTuples = 0, "", 0, 0
	return row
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
