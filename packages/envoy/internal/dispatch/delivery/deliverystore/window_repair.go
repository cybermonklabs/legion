package deliverystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowReconcileAttempt = store.NewStatement("delivery.windowReconcileAttempt", `insert into merge_window_reconcile_attempts (repo, attempted_at, first_at)
	values ($1, clock_timestamp(), case when $2 then clock_timestamp() end)
	on conflict (repo) do update set attempted_at = excluded.attempted_at,
		first_at = case when $2 then excluded.first_at else merge_window_reconcile_attempts.first_at end`, store.Write)
var windowGapsPrune = store.NewStatement("delivery.windowGapsPrune", `delete from merge_window_event_gaps where recorded_at < clock_timestamp() - $1::interval`, store.Write)
var windowColdStartOwed = store.NewStatement("delivery.windowColdStartOwed", `select coalesce((select w.complete_read_at is null
	or exists (select from merge_window_event_gaps g where (g.repo is null or g.repo = w.repo) and g.recorded_at >= w.complete_read_at)
	or coalesce(w.base_moved_at >= w.complete_read_at, false)
	or (w.mergeable_unknown_reads between 1 and $4 and w.mergeable_unknown_base is not distinct from w.base_sha)
	or w.repair_passes + 1 >= $2 or coalesce(w.complete_read_at <= clock_timestamp() - $3::interval, false)
	from merge_window_repositories w where w.repo = $1), true)`, store.Read)
var windowEventStreamRead = store.NewStatement("delivery.windowEventStreamRead", `select stream_id from merge_window_event_stream where stream = $1`, store.Read)
var windowEventStreamWrite = store.NewStatement("delivery.windowEventStreamWrite", `insert into merge_window_event_stream (stream, stream_id) values ($1, $2) on conflict (stream) do update set stream_id = excluded.stream_id`, store.Write)
var windowEventStreamLock = store.NewStatement("delivery.windowEventStreamLock", `select caught_up_at from merge_window_event_stream where stream = $1 for update`, store.Lock)
var windowEventStreamFinish = store.NewStatement("delivery.windowEventStreamFinish", `update merge_window_event_stream set caught_up_at = case when $2 then $3::timestamptz when $4 then null else caught_up_at end where stream = $1`, store.Write)
var windowRepairsDuePlain = store.NewStatement("delivery.windowRepairsDuePlain", `with due as (
		select number, 0 as rank, owed_at from merge_window_repairs where repo = $1
		union all select h.number, 1, null from pull_request_heads h join pull_request_window_facts f on f.repo = $1 and f.number = h.number
			where lower(h.repo) = lower($1) and h.state = 'open' and f.head_sha <> h.head_sha
		union all select h.number, 1, null from pull_request_heads h where $2 and lower(h.repo) = lower($1) and h.state = 'open'
			and not exists (select from pull_request_window_facts f where f.repo = $1 and f.number = h.number)
		union all select number, 1, null from pull_request_window_facts where repo = $1 and unread && $3::text[])
	select number from due where not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = due.number and h.state <> 'open')
	group by number order by min(rank), min(owed_at) nulls last, number limit $4`, store.Read)
var windowRepairsDueCheckMode = store.NewStatement("delivery.windowRepairsDueCheckMode", `with due as (
		select number, 0 as rank, owed_at from merge_window_repairs where repo = $1
		union all select h.number, 1, null from pull_request_heads h join pull_request_window_facts f on f.repo = $1 and f.number = h.number
			where lower(h.repo) = lower($1) and h.state = 'open' and f.head_sha <> h.head_sha
		union all select h.number, 1, null from pull_request_heads h where $2 and lower(h.repo) = lower($1) and h.state = 'open'
			and not exists (select from pull_request_window_facts f where f.repo = $1 and f.number = h.number)
		union all select number, 1, null from pull_request_window_facts where repo = $1 and unread && $3::text[]
		union all select number, 1, null from (
			select number from pull_request_window_facts where repo = $1 and $4 = any(unread)
			union select f.number from pull_request_window_facts f
			join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			where f.repo = $1 and (f.approval_check_run_id is not null and (f.approval_check_head is distinct from h.head_sha or f.approval_check_name is distinct from $5)
				or exists (select from pull_request_serving_window_checks c
					cross join jsonb_array_elements(case jsonb_typeof(c.settlement->'check_runs') when 'array' then c.settlement->'check_runs' else '[]' end) run
					where c.repo = f.repo and c.number = f.number and c.head_sha = h.head_sha and run->>'name' = $5
						and not coalesce(f.approval_check_head = h.head_sha and f.approval_check_name = $5
							and f.approval_check_run_id = (run->>'id')::bigint
							and f.approval_check_conclusion is not distinct from run->>'conclusion', false)))
		) arms)
	select number from due where not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = due.number and h.state <> 'open')
	group by number order by min(rank), min(owed_at) nulls last, number limit $6`, store.Read)
var windowRepairsEnd = store.NewStatement("delivery.windowRepairsEnd", `delete from merge_window_repairs d where d.repo = $1 and d.number = any($2) and d.owed_at <= $3
	and exists (select from pull_request_window_facts f where f.repo = d.repo and f.number = d.number and f.mergeable_read_at >= $3
		and (d.reason <> $4 or f.mergeable_head = f.head_sha or f.conflicting_head = f.head_sha))`, store.Write)
var windowRepositoryBaseMatches = store.NewStatement("delivery.windowRepositoryBaseMatches", `select coalesce((select default_branch = $2 and base_sha = $3 from merge_window_repositories where repo = $1 for update), false)`, store.Lock)
var windowOwedBaseMovesLock = store.NewStatement("delivery.windowOwedBaseMovesLock", `select base_ref from merge_window_base_moves_owed where repo = $1 order by base_ref for update`, store.Lock)
var windowOwedBaseMovesDelete = store.NewStatement("delivery.windowOwedBaseMovesDelete", `delete from merge_window_base_moves_owed where repo = $1 and base_ref = any($2)`, store.Write)

func RecordWindowReconcileAttempt(ctx context.Context, db any, repo string, first bool) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := windowReconcileAttempt.Exec(ctx, tx, repo, first); return err })
}
func PruneWindowGaps(ctx context.Context, db any, keep time.Duration) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := windowGapsPrune.Exec(ctx, tx, keep); return err })
}
func WindowColdStartOwed(ctx context.Context, db any, repo string, periods int, age time.Duration, unknownReads int) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var cold bool
		err := windowColdStartOwed.QueryRow(ctx, tx, repo, periods, age, unknownReads).Scan(&cold)
		return cold, err
	})
}
func ReadWindowEventStream(ctx context.Context, db any, stream string) (*string, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (*string, error) {
		var id *string
		err := windowEventStreamRead.QueryRow(ctx, tx, stream).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return id, err
	})
}
func WriteWindowEventStream(ctx context.Context, db any, stream, id string) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := windowEventStreamWrite.Exec(ctx, tx, stream, id); return err })
}
func LockWindowEventStream(ctx context.Context, tx pgx.Tx, stream string) (*time.Time, error) {
	var at *time.Time
	err := windowEventStreamLock.QueryRow(ctx, tx, stream).Scan(&at)
	return at, err
}
func FinishWindowEventStream(ctx context.Context, tx pgx.Tx, stream string, caughtUp bool, at time.Time, outage bool) error {
	_, err := windowEventStreamFinish.Exec(ctx, tx, stream, caughtUp, at, outage)
	return err
}
func ReadWindowRepairsDue(ctx context.Context, db any, repo string, every bool, unread []string, checkMode bool, checkUnread, checkName string, limit int) ([]int, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]int, error) {
		var rows pgx.Rows
		var err error
		if checkMode {
			rows, err = windowRepairsDueCheckMode.Query(ctx, tx, repo, every, unread, checkUnread, checkName, limit)
		} else {
			rows, err = windowRepairsDuePlain.Query(ctx, tx, repo, every, unread, limit)
		}
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (int, error) {
			var number int
			err := row.Scan(&number)
			return number, err
		})
	})
}
func EndWindowRepairs(ctx context.Context, db any, repo string, numbers []int, started time.Time, mergeableReason string) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := windowRepairsEnd.Exec(ctx, tx, repo, numbers, started, mergeableReason)
		return err
	})
}
func LockWindowRepositoryBaseMatches(ctx context.Context, tx pgx.Tx, repo, branch, prior string) (bool, error) {
	var still bool
	err := windowRepositoryBaseMatches.QueryRow(ctx, tx, repo, branch, prior).Scan(&still)
	return still, err
}
func LockWindowOwedBaseMoves(ctx context.Context, tx pgx.Tx, repo string) ([]string, error) {
	rows, err := windowOwedBaseMovesLock.Query(ctx, tx, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var ref string
		err := row.Scan(&ref)
		return ref, err
	})
}
func DeleteWindowOwedBaseMoves(ctx context.Context, tx pgx.Tx, repo string, refs []string) error {
	_, err := windowOwedBaseMovesDelete.Exec(ctx, tx, repo, refs)
	return err
}
