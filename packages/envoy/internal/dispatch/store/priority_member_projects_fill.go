package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
)

var ErrPriorityMemberProjectsProgressGone = errors.New("the priority member projects fill has no progress row to read")

const priorityMemberProjectsRetry = time.Second

type priorityMemberProjectKey struct {
	Priority string
	Issue    string
}

type priorityMemberProjectPage struct {
	keys []priorityMemberProjectKey
	due  []priorityMemberProjectKey
	last bool
}

type priorityMemberProjectDebt struct {
	ID             string
	Issue          *string
	PriorityCursor *string
	IssueCursor    *string
}

type priorityMemberProjectsAttempt struct {
	kind        string
	transaction string
	table       string
	mode        string
	tries       int
}

func (a *priorityMemberProjectsAttempt) refused(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || (pgErr.Code != "55P03" && pgErr.Code != "40P01") {
		return false
	}
	a.tries++
	if pgErr.Code == "55P03" {
		slog.Info("dispatch: a priority member projects batch was refused a table lock", "batch", a.kind,
			"transaction", a.transaction, "table", a.table, "mode", a.mode, "tries", a.tries)
	} else {
		slog.Info("dispatch: a priority member projects batch met a deadlock", "batch", a.kind,
			"transaction", a.transaction, "tries", a.tries)
	}
	return true
}

func (s *Store) PriorityMemberProjectsFillDone(ctx context.Context) (bool, error) {
	var done bool
	err := s.Pool.QueryRow(ctx, `select done from public.priority_member_projects_fill where singleton`).Scan(&done)
	return done, progressRowGone(ErrPriorityMemberProjectsProgressGone, err)
}

// PriorityMemberFillsDone deliberately reads both records in one statement, without a false cache.
func (s *Store) PriorityMemberFillsDone(ctx context.Context) (bool, error) {
	var done bool
	err := s.Pool.QueryRow(ctx, `select m.done and p.done
		from public.priority_members_fill m cross join public.priority_member_projects_fill p
		where m.singleton and p.singleton`).Scan(&done)
	return done, progressRowGone(ErrPriorityMemberProjectsProgressGone, err)
}

func (s *Store) waitPriorityMemberProjectsMigration(ctx context.Context) error {
	for {
		var ready bool
		if err := s.Pool.QueryRow(ctx, `select done or pg_snapshot_xmin(pg_current_snapshot()) > migration_xid
			from public.priority_member_projects_fill where singleton`).Scan(&ready); err != nil {
			return progressRowGone(ErrPriorityMemberProjectsProgressGone, err)
		}
		if ready {
			return nil
		}
		if err := clock.Real().Sleep(ctx, cursorFillXidPoll); err != nil {
			return err
		}
	}
}

// FillPriorityMemberProjects starts at the first member on every start, including after done.
// It never takes the recompute's advisory lock: a holder can be committing a deferred recompute.
func (s *Store) FillPriorityMemberProjects(ctx context.Context) (int64, error) {
	ctx = WithTransactionTracking(ctx)
	if err := s.waitPriorityMemberProjectsMigration(ctx); err != nil {
		return 0, err
	}
	started := time.Now()
	attempt := priorityMemberProjectsAttempt{kind: "pass"}
	var cursor *priorityMemberProjectKey
	var retry []priorityMemberProjectKey
	var examined, batches, rewritten int64
	for {
		page, skipped, changed, err := s.fillPriorityMemberProjectsBatch(ctx, cursor, nil, false, &attempt)
		if err != nil {
			if !attempt.refused(err) {
				return rewritten, err
			}
			if err := clock.Real().Sleep(ctx, priorityMemberProjectsRetry); err != nil {
				return rewritten, err
			}
			continue
		}
		attempt.tries = 0
		batches++
		examined += int64(len(page.keys))
		rewritten += changed
		retry = append(retry, skipped...)
		fromKey := ""
		if cursor != nil {
			fromKey = cursor.Priority + "/" + cursor.Issue
		}
		slog.Info("dispatch: the priority member projects pass rewrote a batch", "from_key", fromKey,
			"batch", len(page.keys), "rewritten", changed, "skipped", len(skipped))
		if page.last {
			break
		}
		last := page.keys[len(page.keys)-1]
		cursor = &last
	}
	for len(retry) > 0 {
		slog.Info("dispatch: the priority member projects pass retries skipped rows", "skipped", len(retry))
		if err := clock.Real().Sleep(ctx, priorityMemberProjectsRetry); err != nil {
			return rewritten, err
		}
		var next []priorityMemberProjectKey
		for len(retry) > 0 {
			n := min(len(retry), PriorityMembersBatch)
			_, skipped, changed, err := s.fillPriorityMemberProjectsBatch(ctx, nil, retry[:n], false, &attempt)
			if err != nil {
				if !attempt.refused(err) {
					return rewritten, err
				}
				next = append(next, retry[:n]...)
			} else {
				attempt.tries = 0
				rewritten += changed
				batches++
				next = append(next, skipped...)
				slog.Info("dispatch: the priority member projects pass rewrote a batch", "from_key", retry[0].Priority+"/"+retry[0].Issue,
					"batch", n, "rewritten", changed, "skipped", len(skipped))
			}
			retry = retry[n:]
		}
		retry = next
	}
	for {
		page, _, _, err := s.fillPriorityMemberProjectsBatch(ctx, nil, nil, true, &attempt)
		if err == nil && page.last {
			break
		}
		if err != nil && !attempt.refused(err) {
			return rewritten, err
		}
		if err := clock.Real().Sleep(ctx, priorityMemberProjectsRetry); err != nil {
			return rewritten, err
		}
	}
	slog.Info("dispatch: the priority member projects pass ended", "rows", examined, "batches", batches,
		"rewritten", rewritten, "duration", time.Since(started))
	return rewritten, nil
}

const priorityMemberProjectsPageQuery = `
	select m.priority_id, m.issue_key,
	       m.rule_projects is distinct from public.priority_members_chain_projects(m.priority_id, m.issue_key)
	from public.priority_members m
	where ($1::text is null or (m.priority_id, m.issue_key) > ($1, $2))
	order by m.priority_id, m.issue_key limit $3`

func readPriorityMemberProjectsPage(ctx context.Context, tx pgx.Tx, query string, args ...any) (priorityMemberProjectPage, error) {
	var page priorityMemberProjectPage
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var key priorityMemberProjectKey
		var due bool
		if err := rows.Scan(&key.Priority, &key.Issue, &due); err != nil {
			return page, err
		}
		page.keys = append(page.keys, key)
		if due {
			page.due = append(page.due, key)
		}
	}
	page.last = len(page.keys) < PriorityMembersBatch
	return page, rows.Err()
}

func priorityMemberProjectArrays(keys []priorityMemberProjectKey) ([]string, []string) {
	priorities, issues := make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		priorities[i], issues[i] = key.Priority, key.Issue
	}
	return priorities, issues
}

func (s *Store) fillPriorityMemberProjectsBatch(ctx context.Context, cursor *priorityMemberProjectKey, retry []priorityMemberProjectKey, markDone bool, attempt *priorityMemberProjectsAttempt) (priorityMemberProjectPage, []priorityMemberProjectKey, int64, error) {
	var page priorityMemberProjectPage
	if markDone {
		attempt.transaction, attempt.table, attempt.mode = "write", "priority_member_projects_fill", "row exclusive"
		err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `lock table public.priority_member_projects_fill in row exclusive mode nowait`); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `update public.priority_member_projects_fill set done = true, completed_at = coalesce(completed_at, now())
				where singleton in (select singleton from public.priority_member_projects_fill where singleton for update skip locked)`)
			if err != nil {
				return err
			}
			page.last = tag.RowsAffected() == 1
			if !page.last {
				var present bool
				if err := tx.QueryRow(ctx, `select exists(select from public.priority_member_projects_fill where singleton)`).Scan(&present); err != nil {
					return err
				}
				if !present {
					return progressRowGone(ErrPriorityMemberProjectsProgressGone, pgx.ErrNoRows)
				}
			}
			return nil
		})
		return page, nil, 0, err
	}
	type lockStep struct{ table, mode, sql string }
	attempt.transaction = "read"
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		for _, step := range []lockStep{
			{"priority_members", "access share", `lock table public.priority_members in access share mode nowait`},
			{"issues", "access share", `lock table public.issues in access share mode nowait`},
			{"priority_tuples", "access share", `lock table public.priority_tuples in access share mode nowait`},
		} {
			attempt.table, attempt.mode = step.table, step.mode
			if _, err := tx.Exec(ctx, step.sql); err != nil {
				return err
			}
		}
		var err error
		if retry != nil {
			priorities, issues := priorityMemberProjectArrays(retry)
			page, err = readPriorityMemberProjectsPage(ctx, tx, `select m.priority_id, m.issue_key,
				m.rule_projects is distinct from public.priority_members_chain_projects(m.priority_id, m.issue_key)
				from public.priority_members m join unnest($1::text[], $2::text[]) k(priority_id, issue_key)
				on (m.priority_id, m.issue_key) = (k.priority_id, k.issue_key)
				order by m.priority_id, m.issue_key`, priorities, issues)
		} else {
			var priority, issue *string
			if cursor != nil {
				priority, issue = &cursor.Priority, &cursor.Issue
			}
			page, err = readPriorityMemberProjectsPage(ctx, tx, priorityMemberProjectsPageQuery, priority, issue, PriorityMembersBatch)
		}
		return err
	})
	if err != nil || len(page.due) == 0 {
		return page, nil, 0, err
	}
	attempt.transaction = "write"
	var skipped []priorityMemberProjectKey
	var changed int64
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		for _, step := range []lockStep{
			{"priority_members", "row exclusive", `lock table public.priority_members in row exclusive mode nowait`},
			{"priority_member_projects_owed", "row exclusive", `lock table public.priority_member_projects_owed in row exclusive mode nowait`},
			{"issues", "access share", `lock table public.issues in access share mode nowait`},
			{"priority_tuples", "access share", `lock table public.priority_tuples in access share mode nowait`},
		} {
			attempt.table, attempt.mode = step.table, step.mode
			if _, err := tx.Exec(ctx, step.sql); err != nil {
				return err
			}
		}
		var err error
		skipped, changed, err = writePriorityMemberProjectsBatch(ctx, tx, page.due)
		return err
	})
	return page, skipped, changed, err
}

// The chain predicate and SKIP LOCKED share one snapshot. Joining only the rows it returned
// cannot overwrite a replacement inserted by a recompute after that snapshot.
func writePriorityMemberProjectsBatch(ctx context.Context, tx pgx.Tx, due []priorityMemberProjectKey) ([]priorityMemberProjectKey, int64, error) {
	if _, err := tx.Exec(ctx, `select set_config('dispatch.priority_member_upkeep', 'on', true)`); err != nil {
		return nil, 0, err
	}
	priorities, issues := priorityMemberProjectArrays(due)
	rows, err := tx.Query(ctx, `with locked as materialized (
		select m.priority_id, m.issue_key from public.priority_members m
		join unnest($1::text[], $2::text[]) k(priority_id, issue_key)
		  on (m.priority_id, m.issue_key) = (k.priority_id, k.issue_key)
		where m.rule_projects is distinct from public.priority_members_chain_projects(m.priority_id, m.issue_key)
		order by m.priority_id, m.issue_key for update of m skip locked
	)
	update public.priority_members m set rule_projects = m.rule_projects
	from locked l where (m.priority_id, m.issue_key) = (l.priority_id, l.issue_key)
	returning m.priority_id, m.issue_key, old.rule_projects is distinct from new.rule_projects`, priorities, issues)
	if err != nil {
		return nil, 0, err
	}
	locked := make(map[priorityMemberProjectKey]bool, len(due))
	written := make([]string, 0, len(due))
	var rewritten int64
	for rows.Next() {
		var key priorityMemberProjectKey
		var changed bool
		if err := rows.Scan(&key.Priority, &key.Issue, &changed); err != nil {
			rows.Close()
			return nil, 0, err
		}
		locked[key] = true
		written = append(written, key.Issue)
		if changed {
			rewritten++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, 0, err
	}
	if len(written) > 0 {
		if _, err := tx.Exec(ctx, `select public.priority_members_owe(k) from unnest($1::text[]) as written(k)`, written); err != nil {
			return nil, 0, err
		}
	}
	var skipped []priorityMemberProjectKey
	for _, key := range due {
		if !locked[key] {
			skipped = append(skipped, key)
		}
	}
	return skipped, rewritten, nil
}

const priorityMemberProjectsDebtPageQuery = `with recursive subtree(key, depth, path, is_cycle) as (
	select $1::text, 0, array[$1::text], false
	union all select i.key, s.depth + 1, s.path || i.key, i.key = any(s.path)
	from subtree s join public.issues i on i.parent_key = s.key
	where not s.is_cycle and s.depth < 32
)
select m.priority_id, m.issue_key,
       m.rule_projects is distinct from public.priority_members_chain_projects(m.priority_id, m.issue_key)
from public.priority_members m
where ($1::text is null or m.issue_key in (select key from subtree))
  and ($2::text is null or (m.priority_id, m.issue_key) > ($2, $3))
order by m.priority_id, m.issue_key limit $4`

func advancePriorityMemberProjectDebt(ctx context.Context, tx pgx.Tx, debt priorityMemberProjectDebt, page priorityMemberProjectPage) error {
	if page.last {
		_, err := tx.Exec(ctx, `delete from public.priority_member_projects_owed where id = $1::uuid`, debt.ID)
		return err
	}
	last := page.keys[len(page.keys)-1]
	_, err := tx.Exec(ctx, `update public.priority_member_projects_owed set cursor_priority = $2, cursor_issue = $3 where id = $1::uuid`, debt.ID, last.Priority, last.Issue)
	return err
}

// DrainPriorityMemberProjects processes one bounded page. Every rewritten or skipped key is
// checked at a later tick, so changes committed while this batch was open cannot be lost.
func (s *Store) DrainPriorityMemberProjects(ctx context.Context) (int64, error) {
	attempt := priorityMemberProjectsAttempt{kind: "drain"}
	rewritten, err := s.drainPriorityMemberProjectsBatch(WithTransactionTracking(ctx), &attempt)
	if err != nil {
		attempt.refused(err)
	}
	return rewritten, err
}

func (s *Store) drainPriorityMemberProjectsBatch(ctx context.Context, attempt *priorityMemberProjectsAttempt) (int64, error) {
	type lockStep struct{ table, mode, sql string }
	var debt priorityMemberProjectDebt
	var page priorityMemberProjectPage
	found := false
	attempt.transaction = "read"
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		attempt.table, attempt.mode = "priority_member_projects_owed", "row exclusive"
		if _, err := tx.Exec(ctx, `lock table public.priority_member_projects_owed in row exclusive mode nowait`); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `select id::text, issue_key, cursor_priority, cursor_issue
			from public.priority_member_projects_owed order by owed_at, id limit 1 for update skip locked`).
			Scan(&debt.ID, &debt.Issue, &debt.PriorityCursor, &debt.IssueCursor)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		for _, step := range []lockStep{
			{"priority_members", "access share", `lock table public.priority_members in access share mode nowait`},
			{"issues", "access share", `lock table public.issues in access share mode nowait`},
			{"priority_tuples", "access share", `lock table public.priority_tuples in access share mode nowait`},
		} {
			attempt.table, attempt.mode = step.table, step.mode
			if _, err := tx.Exec(ctx, step.sql); err != nil {
				return err
			}
		}
		page, err = readPriorityMemberProjectsPage(ctx, tx, priorityMemberProjectsDebtPageQuery,
			debt.Issue, debt.PriorityCursor, debt.IssueCursor, PriorityMembersBatch)
		if err != nil {
			return err
		}
		if len(page.due) == 0 {
			return advancePriorityMemberProjectDebt(ctx, tx, debt, page)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, nil
	}
	var rewritten int64
	var skipped []priorityMemberProjectKey
	if len(page.due) > 0 {
		attempt.transaction = "write"
		err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			for _, step := range []lockStep{
				{"priority_members", "row exclusive", `lock table public.priority_members in row exclusive mode nowait`},
				{"priority_member_projects_owed", "row exclusive", `lock table public.priority_member_projects_owed in row exclusive mode nowait`},
				{"issues", "access share", `lock table public.issues in access share mode nowait`},
				{"priority_tuples", "access share", `lock table public.priority_tuples in access share mode nowait`},
			} {
				attempt.table, attempt.mode = step.table, step.mode
				if _, err := tx.Exec(ctx, step.sql); err != nil {
					return err
				}
			}
			var id string
			err := tx.QueryRow(ctx, `select id::text from public.priority_member_projects_owed
				where id = $1::uuid and cursor_priority is not distinct from $2::text and cursor_issue is not distinct from $3::text
				for update skip locked`, debt.ID, debt.PriorityCursor, debt.IssueCursor).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				found = false
				return nil
			}
			if err != nil {
				return err
			}
			skipped, rewritten, err = writePriorityMemberProjectsBatch(ctx, tx, page.due)
			if err != nil {
				return err
			}
			if len(skipped) > 0 {
				_, issues := priorityMemberProjectArrays(skipped)
				if _, err := tx.Exec(ctx, `select public.priority_members_owe(k) from unnest($1::text[]) as skipped(k)`, issues); err != nil {
					return err
				}
			}
			return advancePriorityMemberProjectDebt(ctx, tx, debt, page)
		})
		if err != nil {
			return 0, err
		}
	}
	if found {
		key := ""
		if debt.Issue != nil {
			key = *debt.Issue
		}
		slog.Info("dispatch: the priority member projects drain rewrote a batch", "key", key,
			"rows", len(page.keys), "rewritten", rewritten, "skipped", len(skipped))
	}
	return rewritten, nil
}

// RunPriorityMemberProjectsDrain keeps refusal counts across ticks of the same process.
func (s *Store) RunPriorityMemberProjectsDrain(ctx context.Context) error {
	attempt := priorityMemberProjectsAttempt{kind: "drain"}
	for {
		_, err := s.drainPriorityMemberProjectsBatch(WithTransactionTracking(ctx), &attempt)
		if err != nil && !attempt.refused(err) {
			return fmt.Errorf("drain priority member projects: %w", err)
		}
		if err == nil {
			attempt.tries = 0
		}
		if err := clock.Real().Sleep(ctx, priorityMemberProjectsRetry); err != nil {
			return err
		}
	}
}
