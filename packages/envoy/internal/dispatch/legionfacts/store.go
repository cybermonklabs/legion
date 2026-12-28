package legionfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type ProjectWrite struct {
	Project string
	Rows    []Row
	Stated  []string
	Whole   bool
	Build   string
	Yielded bool
}

func WriteProject(ctx context.Context, q store.Queryer, write ProjectWrite) ([]string, error) {
	written, err := upsert(ctx, q, write.Project, write.Build, write.Rows)
	if err != nil {
		return nil, err
	}
	kept := computedKeys(write.Rows)
	deleted := []string{}
	if write.Whole {
		deleted, err = deleteStaleProjectRows(ctx, q, write, kept)
	} else {
		deleted, err = deleteStaleRows(ctx, q, write, kept)
	}
	if err != nil {
		return nil, err
	}
	return append(written, deleted...), nil
}

type FilingsWrite struct {
	Project string
	Filings []Filing
	Stated  []string
	Whole   bool
	Build   string
	Yielded bool
}

func WriteFilings(ctx context.Context, q store.Queryer, write FilingsWrite) error {
	if err := upsertFilings(ctx, q, write.Project, write.Build, write.Filings); err != nil {
		return err
	}
	return deleteStaleFilings(ctx, q, write)
}

func computedKeys(rows []Row) []string {
	keys := make([]string, len(rows))
	for index, row := range rows {
		keys[index] = row.Issue
	}
	return keys
}

func upsert(ctx context.Context, q store.Queryer, project, build string, rows []Row) ([]string, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	started := time.Now().UTC()
	keys := computedKeys(rows)
	openedAt := make([]time.Time, len(rows))
	closedAt := make([]*time.Time, len(rows))
	hoursByPhase := make([]string, len(rows))
	workHours := make([]float64, len(rows))
	reviewRounds := make([]int32, len(rows))
	rootKeys := make([]string, len(rows))
	treeDepth := make([]int32, len(rows))
	slotHours := make([]float64, len(rows))
	waitingReason := make([]string, len(rows))
	workFirstAt := make([]*time.Time, len(rows))
	workLastAt := make([]*time.Time, len(rows))
	updatedAt := make([]time.Time, len(rows))
	backlogOrIceboxHours := make([]float64, len(rows))
	queuedHours := make([]float64, len(rows))
	startedAt := make([]*time.Time, len(rows))
	mergedAt := make([]*time.Time, len(rows))
	bars := make([]string, len(rows))
	idleByRole := make([]string, len(rows))
	slotWaitHours := make([]float64, len(rows))
	sentBack := make([]bool, len(rows))
	implementingAfter := make([]float64, len(rows))
	testingAfter := make([]float64, len(rows))
	children := make([]int32, len(rows))
	repos := make([]string, len(rows))
	asOf := make([]*time.Time, len(rows))
	growth := make([]string, len(rows))
	planTuples := make([]int64, len(rows))
	runTuples := make([]int64, len(rows))
	for index, row := range rows {
		if row.Project != project {
			return nil, fmt.Errorf("write the Legion facts: %s and %s are two projects in one write", project, row.Project)
		}
		hours, err := json.Marshal(storedMap(row.PhaseHours))
		if err != nil {
			return nil, fmt.Errorf("write the Legion facts of %s: %w", row.Issue, err)
		}
		barParts, err := json.Marshal(storedMap(row.Bars))
		if err != nil {
			return nil, fmt.Errorf("write the Legion facts of %s: %w", row.Issue, err)
		}
		idle, err := json.Marshal(storedMap(row.IdleByRole))
		if err != nil {
			return nil, fmt.Errorf("write the Legion facts of %s: %w", row.Issue, err)
		}
		rates, err := json.Marshal(storedMap(row.Growth))
		if err != nil {
			return nil, fmt.Errorf("write the Legion facts of %s: %w", row.Issue, err)
		}
		openedAt[index] = row.OpenedAt
		closedAt[index] = row.ClosedAt
		hoursByPhase[index] = string(hours)
		workHours[index] = row.WorkHours
		reviewRounds[index] = int32(row.ReviewRounds)
		rootKeys[index] = row.Tree
		treeDepth[index] = int32(row.TreeDepth)
		slotHours[index] = row.SlotHours
		waitingReason[index] = row.WaitingReason
		workFirstAt[index] = row.WorkFirstAt
		workLastAt[index] = row.WorkLastAt
		updatedAt[index] = row.UpdatedAt
		if row.UpdatedAt.IsZero() {
			updatedAt[index] = started
		}
		if !row.AsOf.IsZero() {
			asOf[index] = &row.AsOf
		}
		backlogOrIceboxHours[index] = row.ParkedHours
		queuedHours[index] = row.QueuedHours
		startedAt[index] = row.StartedAt
		mergedAt[index] = row.MergedAt
		bars[index] = string(barParts)
		idleByRole[index] = string(idle)
		slotWaitHours[index] = row.SlotWaitHours
		sentBack[index] = row.SentBack
		implementingAfter[index] = row.ImplementingHoursAfterFirstReview
		testingAfter[index] = row.TestingHoursAfterFirstReview
		children[index] = int32(row.Children)
		repos[index] = row.Repo
		growth[index] = string(rates)
		planTuples[index] = row.PlanTuples
		runTuples[index] = row.RunTuples
	}
	result, err := q.Query(ctx, `
		insert into issue_facts (
			project_key, issue_key, opened_at, closed_at, hours_by_phase, work_hours,
			review_rounds, root_key, tree_depth, slot_hours, waiting_reason,
			work_first_at, work_last_at, updated_at,
			backlog_or_icebox_hours, queued_hours, started_at, merged_at, bars, idle_by_role,
			slot_wait_hours, sent_back, implementing_after_first_review,
			testing_after_first_review, children, repo, as_of, growth, plan_tuples, run_tuples, written_build)
		select $1, given.issue_key, given.opened_at, given.closed_at, given.hours_by_phase::jsonb,
		       given.work_hours, given.review_rounds, given.root_key, given.tree_depth,
		       given.slot_hours, nullif(given.waiting_reason, ''), given.work_first_at,
		       given.work_last_at, given.updated_at,
		       given.backlog_or_icebox_hours, given.queued_hours, given.started_at, given.merged_at,
		       given.bars::jsonb, given.idle_by_role::jsonb, given.slot_wait_hours,
		       given.sent_back, given.implementing_after_first_review,
		       given.testing_after_first_review, given.children, nullif(given.repo, ''),
		       given.as_of, given.growth::jsonb, given.plan_tuples, given.run_tuples, $31::text
		from unnest($2::text[], $3::timestamptz[], $4::timestamptz[], $5::text[],
		            $6::double precision[], $7::integer[], $8::text[], $9::integer[],
		            $10::double precision[], $11::text[], $12::timestamptz[], $13::timestamptz[],
		            $14::timestamptz[],
		            $15::double precision[], $16::double precision[], $17::timestamptz[],
		            $18::timestamptz[], $19::text[], $20::text[], $21::double precision[],
		            $22::boolean[], $23::double precision[], $24::double precision[],
		            $25::integer[], $26::text[], $27::timestamptz[], $28::text[], $29::bigint[],
		            $30::bigint[])
			as given(issue_key, opened_at, closed_at, hours_by_phase, work_hours, review_rounds,
			         root_key, tree_depth, slot_hours, waiting_reason, work_first_at, work_last_at,
			         updated_at,
			         backlog_or_icebox_hours, queued_hours, started_at, merged_at, bars, idle_by_role,
			         slot_wait_hours, sent_back, implementing_after_first_review,
			         testing_after_first_review, children, repo, as_of, growth, plan_tuples, run_tuples)
		on conflict (project_key, issue_key) do update set
			opened_at = excluded.opened_at,
			closed_at = excluded.closed_at,
			hours_by_phase = excluded.hours_by_phase,
			work_hours = excluded.work_hours,
			review_rounds = excluded.review_rounds,
			root_key = excluded.root_key,
			tree_depth = excluded.tree_depth,
			slot_hours = excluded.slot_hours,
			waiting_reason = excluded.waiting_reason,
			work_first_at = excluded.work_first_at,
			work_last_at = excluded.work_last_at,
			backlog_or_icebox_hours = excluded.backlog_or_icebox_hours,
			queued_hours = excluded.queued_hours,
			started_at = excluded.started_at,
			merged_at = excluded.merged_at,
			bars = excluded.bars,
			idle_by_role = excluded.idle_by_role,
			slot_wait_hours = excluded.slot_wait_hours,
			sent_back = excluded.sent_back,
			implementing_after_first_review = excluded.implementing_after_first_review,
			testing_after_first_review = excluded.testing_after_first_review,
			children = excluded.children,
			repo = excluded.repo,
			as_of = excluded.as_of,
			growth = excluded.growth,
			plan_tuples = excluded.plan_tuples,
			run_tuples = excluded.run_tuples,
			written_build = excluded.written_build,
			updated_at = greatest(excluded.updated_at, issue_facts.updated_at + interval '1 microsecond')
		where (issue_facts.opened_at, issue_facts.closed_at, issue_facts.hours_by_phase,
		       issue_facts.work_hours, issue_facts.review_rounds, issue_facts.root_key,
		       issue_facts.tree_depth, issue_facts.slot_hours, issue_facts.waiting_reason,
		       issue_facts.work_first_at, issue_facts.work_last_at,
		       issue_facts.backlog_or_icebox_hours, issue_facts.queued_hours, issue_facts.started_at,
		       issue_facts.merged_at, issue_facts.bars, issue_facts.idle_by_role,
		       issue_facts.slot_wait_hours, issue_facts.sent_back,
		       issue_facts.implementing_after_first_review, issue_facts.testing_after_first_review,
		       issue_facts.children, issue_facts.repo, issue_facts.as_of, issue_facts.growth,
		       issue_facts.plan_tuples, issue_facts.run_tuples, issue_facts.written_build)
		  is distinct from
		      (excluded.opened_at, excluded.closed_at, excluded.hours_by_phase,
		       excluded.work_hours, excluded.review_rounds, excluded.root_key,
		       excluded.tree_depth, excluded.slot_hours, excluded.waiting_reason,
		       excluded.work_first_at, excluded.work_last_at,
		       excluded.backlog_or_icebox_hours, excluded.queued_hours, excluded.started_at,
		       excluded.merged_at, excluded.bars, excluded.idle_by_role,
		       excluded.slot_wait_hours, excluded.sent_back,
		       excluded.implementing_after_first_review, excluded.testing_after_first_review,
		       excluded.children, excluded.repo, excluded.as_of, excluded.growth,
		       excluded.plan_tuples, excluded.run_tuples, excluded.written_build)
		returning issue_key
	`, project, keys, openedAt, closedAt, hoursByPhase, workHours, reviewRounds, rootKeys,
		treeDepth, slotHours, waitingReason, workFirstAt, workLastAt, updatedAt,
		backlogOrIceboxHours, queuedHours, startedAt, mergedAt, bars, idleByRole, slotWaitHours, sentBack,
		implementingAfter, testingAfter, children, repos, asOf, growth, planTuples, runTuples, build)
	if err != nil {
		return nil, fmt.Errorf("write the Legion facts of %s: %w", project, err)
	}
	changed, err := pgx.CollectRows(result, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("write the Legion facts of %s: %w", project, err)
	}
	return changed, nil
}

func deleteStaleRows(ctx context.Context, q store.Queryer, write ProjectWrite, computed []string) ([]string, error) {
	if len(write.Stated) == 0 {
		return nil, nil
	}
	args := []any{write.Project, write.Stated, computed}
	if write.Yielded {
		args = append(args, write.Build)
	}
	return deleteRows(ctx, q, write.Project, staleRowsStatement(write.Yielded), args...)
}

func staleRowsStatement(yielded bool) string {
	return staleFactsStatement(`with gone as materialized (
		select issue_key from issue_facts where project_key = $1 and issue_key = any($2)
		except
		select * from unnest($3::text[]) as computed(issue_key)
	)`, yielded, "$4") + ` returning f.issue_key`
}

func deleteStaleProjectRows(ctx context.Context, q store.Queryer, write ProjectWrite, computed []string) ([]string, error) {
	args := []any{write.Project, computed}
	if write.Yielded {
		args = append(args, write.Build)
	}
	return deleteRows(ctx, q, write.Project, staleProjectRowsStatement(write.Yielded), args...)
}

func staleProjectRowsStatement(yielded bool) string {
	return staleFactsStatement(`with gone as materialized (
		select f.issue_key from issue_facts f
		where f.project_key = $1
		  and exists (select 1 from issues where issues.project_key = $1 and issues.key = f.issue_key)
		except
		select * from unnest($2::text[]) as computed(issue_key)
	)`, yielded, "$3") + ` returning f.issue_key`
}

func staleFactsStatement(gone string, yielded bool, build string) string {
	if yielded {
		return gone + `
	update issue_facts f set written_build = ` + build + ` from gone
	where f.project_key = $1 and f.issue_key = gone.issue_key and f.written_build <> ` + build
	}
	return gone + `
	delete from issue_facts f using gone
	where f.project_key = $1 and f.issue_key = gone.issue_key`
}

func deleteRows(ctx context.Context, q store.Queryer, project, statement string, args ...any) ([]string, error) {
	result, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("delete or stamp the stale Legion facts of %s: %w", project, err)
	}
	deleted, err := pgx.CollectRows(result, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("delete or stamp the stale Legion facts of %s: %w", project, err)
	}
	return deleted, nil
}

func storedMap[V any](values map[string]V) map[string]V {
	if values == nil {
		return map[string]V{}
	}
	return values
}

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

func ReadClosedIn(ctx context.Context, q store.Queryer, project string, from, to, at time.Time) ([]Row, error) {
	rows, err := readRows(ctx, q, project, true, closedInWhere, project, from, to)
	if err != nil {
		return nil, err
	}
	for index := range rows {
		rows[index] = rows[index].At(at)
	}
	return rows, nil
}

const closedInWhere = `
	where project_key = $1 and closed_at >= $2 and closed_at < $3
	order by closed_at desc, issue_key`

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

func upsertFilings(ctx context.Context, q store.Queryer, project, build string, filings []Filing) error {
	if len(filings) == 0 {
		return nil
	}
	keys := make([]string, len(filings))
	filedAt := make([]time.Time, len(filings))
	roles := make([]string, len(filings))
	filers := make([]string, len(filings))
	phases := make([]string, len(filings))
	classes := make([]string, len(filings))
	roots := make([]string, len(filings))
	for index, filing := range filings {
		if filing.Project != project {
			return fmt.Errorf("write the Legion filings: %s and %s are two projects in one write", project, filing.Project)
		}
		keys[index] = filing.Key
		filedAt[index] = filing.At
		roles[index] = filing.Filer
		filers[index] = filing.FilerIssue
		phases[index] = filing.FilerPhase
		classes[index] = filing.Class
		roots[index] = filing.Root
	}
	if err := exec(ctx, q, `
		insert into issue_filings (issue_key, project_key, filed_at, filer_role, filer_issue,
			filer_phase, class, root_key, written_build)
		select given.issue_key, $1, given.filed_at, given.filer_role, given.filer_issue,
		       given.filer_phase, given.class, given.root_key, $9
		from unnest($2::text[], $3::timestamptz[], $4::text[], $5::text[], $6::text[],
		            $7::text[], $8::text[])
			as given(issue_key, filed_at, filer_role, filer_issue, filer_phase, class, root_key)
		on conflict (issue_key) do update set
			project_key = excluded.project_key,
			filed_at = excluded.filed_at,
			filer_role = excluded.filer_role,
			filer_issue = excluded.filer_issue,
			filer_phase = excluded.filer_phase,
			class = excluded.class,
			root_key = excluded.root_key,
			written_build = excluded.written_build
		where (issue_filings.project_key, issue_filings.filed_at, issue_filings.filer_role,
		       issue_filings.filer_issue, issue_filings.filer_phase, issue_filings.class,
		       issue_filings.root_key, issue_filings.written_build)
		  is distinct from
		      (excluded.project_key, excluded.filed_at, excluded.filer_role,
		       excluded.filer_issue, excluded.filer_phase, excluded.class, excluded.root_key,
		       excluded.written_build)
	`, project, keys, filedAt, roles, filers, phases, classes, roots, build); err != nil {
		return fmt.Errorf("write the Legion filings of %s: %w", project, err)
	}
	return nil
}

func exec(ctx context.Context, q store.Queryer, statement string, args ...any) error {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

func deleteStaleFilings(ctx context.Context, q store.Queryer, write FilingsWrite) error {
	if !write.Whole && len(write.Stated) == 0 {
		return nil
	}
	kept := make([]string, len(write.Filings))
	for index, filing := range write.Filings {
		kept[index] = filing.Key
	}
	args := []any{write.Project, kept}
	if !write.Whole {
		args = append(args, write.Stated)
	}
	if write.Yielded {
		args = append(args, write.Build)
	}
	if err := exec(ctx, q, staleFilingsStatement(!write.Whole, write.Yielded), args...); err != nil {
		return fmt.Errorf("delete or stamp the stale Legion filings of %s: %w", write.Project, err)
	}
	return nil
}

func staleFilingsStatement(stated, yielded bool) string {
	filter, build := "", "$3"
	if stated {
		filter, build = " and issue_key = any($3)", "$4"
	}
	gone := `with gone as materialized (
		select issue_key from issue_filings where project_key = $1` + filter + `
		except
		select * from unnest($2::text[]) as kept(issue_key)
	)`
	if yielded {
		return gone + `
	update issue_filings f set written_build = ` + build + ` from gone
	where f.project_key = $1 and f.issue_key = gone.issue_key and f.written_build <> ` + build
	}
	return gone + `
	delete from issue_filings f using gone
	where f.project_key = $1 and f.issue_key = gone.issue_key`
}

func ReadFilingsIn(ctx context.Context, q store.Queryer, project string, from, to time.Time) ([]Filing, error) {
	return readFilings(ctx, q, project, `
		where project_key = $1 and filed_at >= $2 and filed_at < $3
		order by filed_at, issue_key`, project, from, to)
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
