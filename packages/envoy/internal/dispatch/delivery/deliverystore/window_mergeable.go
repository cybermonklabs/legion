package deliverystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowMergeableWrite = store.NewStatement("delivery.windowMergeableWrite", `update pull_request_window_facts
	set conflicting_head = case $5::text when 'CONFLICTING' then $3 when 'MERGEABLE' then null else conflicting_head end,
		conflicting_base_ref = case $5::text when 'CONFLICTING' then $4 when 'MERGEABLE' then null else conflicting_base_ref end,
		mergeable_head = case $5::text when 'MERGEABLE' then $3 else null end,
		mergeable_base_ref = case $5::text when 'MERGEABLE' then $4 else null end,
		mergeable_read_at = $6 where repo = $1 and number = $2 and head_sha = $3`, store.Write)
var windowMergeableTargets = store.NewStatement("delivery.windowMergeableTargets", `with cutoff as materialized (
		select greatest($2::timestamptz, (select max(b.read_since) from server_processes p
			join server_process_mergeable_barriers b on b.instance = p.instance
			where p.heartbeat_at > now() - make_interval(secs => $4))) as read_since)
	select f.repo, h.number, h.head_sha, h.base_ref from pull_request_heads h
	join pull_request_window_facts f on lower(f.repo) = lower(h.repo) and f.number = h.number
	left join merge_window_mergeable_attempts a on a.repo = f.repo and a.number = f.number and a.head_sha = f.head_sha
	cross join cutoff where cutoff.read_since is not null
		and lower(h.repo) in (select lower(unnest($1::text[]))) and h.state = 'open' and f.head_sha = h.head_sha
		and (f.mergeable_read_at is null or f.mergeable_read_at < cutoff.read_since)
	-- The stalest observation or repair attempt first, so an answer GitHub omitted waits
	-- behind heads nobody tried since, and an ordinary head keeps its observation's place.
	-- Every head row of one facts row shares its rank.
	order by greatest(a.attempted_at, f.mergeable_read_at) nulls first, f.repo, h.number limit $3`, store.Read)
var windowMergeableAttempts = store.NewStatement("delivery.windowMergeableAttempts", `insert into merge_window_mergeable_attempts (repo, number, head_sha, attempted_at)
	select distinct on (target.number) $1, target.number, target.head, clock_timestamp()
	from unnest($2::integer[], $3::text[]) as target(number, head) order by target.number
	on conflict (repo, number) do update set head_sha = excluded.head_sha, attempted_at = excluded.attempted_at`, store.Write)
var windowMergeableLock = store.NewStatement("delivery.windowMergeableLock", `select updated_at < $3, head_sha from pull_request_window_facts where repo = $1 and number = $2 for update`, store.Lock)
var windowMergeableCurrent = store.NewStatement("delivery.windowMergeableCurrent", `select exists (select from pull_request_heads where lower(repo) = lower($1) and number = $2 and state = 'open' and head_sha = $3 and base_ref = $4)`, store.Read)

func WriteWindowMergeable(ctx context.Context, tx pgx.Tx, repo string, number int, head, base, answer string, started time.Time) error {
	_, err := windowMergeableWrite.Exec(ctx, tx, repo, number, head, base, answer, started)
	return err
}
func ListStaleWindowMergeability(ctx context.Context, db any, repos []string, ownCutoff *time.Time, limit int, liveSeconds float64) ([]deliverydata.WindowMergeableTarget, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, windowMergeableTargets, repos, ownCutoff, limit, liveSeconds)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.WindowMergeableTarget, error) {
		var t deliverydata.WindowMergeableTarget
		err := row.Scan(&t.Repo, &t.Number, &t.Head, &t.Base)
		return t, err
	})
}
func RecordWindowMergeableAttempts(ctx context.Context, db any, repo string, numbers []int, heads []string) error {
	_, err := store.RunOn(db).ExecStatement(ctx, windowMergeableAttempts, repo, numbers, heads)
	return err
}
func LockWindowMergeableFacts(ctx context.Context, tx pgx.Tx, repo string, number int, started time.Time) (found, older bool, head string, err error) {
	err = windowMergeableLock.QueryRow(ctx, tx, repo, number, started).Scan(&older, &head)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, "", nil
	}
	return err == nil, older, head, err
}
func WindowMergeableHeadCurrent(ctx context.Context, tx pgx.Tx, repo string, number int, head, base string) (bool, error) {
	var current bool
	err := windowMergeableCurrent.QueryRow(ctx, tx, repo, number, head, base).Scan(&current)
	return current, err
}
