package deliverystore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowChecksFactsCreate = store.NewStatement("delivery.windowChecksFactsCreate", `insert into pull_request_window_facts (repo, number, head_sha, unread, updated_at)
	values ($1, $2, $3, $4, clock_timestamp())
	on conflict (repo, number) do update set updated_at = pull_request_window_facts.updated_at where false returning true`, store.Write)
var windowMergeableOwe = store.NewStatement("delivery.windowMergeableOwe", `insert into merge_window_repairs (repo, number, reason, owed_at)
	select f.repo, f.number, $3, clock_timestamp() from pull_request_window_facts f
	where f.repo = $1 and f.number = $2
		and not (f.mergeable_head is not distinct from f.head_sha and f.mergeable_base_ref is not distinct from f.stack_base)
		and not (f.conflicting_head is not distinct from f.head_sha and f.conflicting_base_ref is not distinct from f.stack_base)
	on conflict (repo, number) do nothing`, store.Write)
var windowOverdueOwe = store.NewStatement("delivery.windowOverdueOwe", `insert into merge_window_repairs (repo, number, reason, owed_at)
	select $1, $2, $4, clock_timestamp()
	where ($6 or not exists (select from pull_request_window_facts f where f.repo = $1 and f.number = $2 and f.head_sha = $3))
		and not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2
			and (h.state <> 'open' or h.head_sha = $3 or ($5 and h.head_before_sha = $3)))
	on conflict (repo, number) do nothing`, store.Write)
var windowRepairOwe = store.NewStatement("delivery.windowRepairOwe", `insert into merge_window_repairs (repo, number, reason, owed_at) values ($1, $2, $3, clock_timestamp()) on conflict (repo, number) do nothing`, store.Write)
var windowPositionWrite = store.NewStatement("delivery.windowPositionWrite", `insert into merge_window_event_positions (repo, stream_seq, applied_at) values ($1, $2, clock_timestamp())
	on conflict (repo) do update set stream_seq = greatest(merge_window_event_positions.stream_seq, excluded.stream_seq), applied_at = excluded.applied_at`, store.Write)
var windowBaseMoveOwe = store.NewStatement("delivery.windowBaseMoveOwe", `insert into merge_window_base_moves_owed (repo, base_ref, owed_at) values ($1, $2, clock_timestamp()) on conflict (repo, base_ref) do update set owed_at = excluded.owed_at`, store.Write)
var windowGapWrite = store.NewStatement("delivery.windowGapWrite", `insert into merge_window_event_gaps (repo, reason, recorded_at) values (nullif($1, ''), $2, clock_timestamp())`, store.Write)
var windowNotify = store.NewStatement("delivery.windowNotify", `select pg_notify($1, $2)`, store.Read)

func CreateWindowChecksFacts(ctx context.Context, tx pgx.Tx, args ...any) (bool, error) {
	var created bool
	err := windowChecksFactsCreate.QueryRow(ctx, tx, args...).Scan(&created)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return created, err
}
func OweWindowMergeable(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowMergeableOwe.Exec(ctx, tx, args...)
	return err
}
func OweWindowOverdue(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowOverdueOwe.Exec(ctx, tx, args...)
	return err
}
func OweWindowRepair(ctx context.Context, db any, repo string, number int, reason string) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := windowRepairOwe.Exec(ctx, tx, repo, number, reason); return err })
}
func RecordWindowPosition(ctx context.Context, tx pgx.Tx, repo string, sequence int64) error {
	_, err := windowPositionWrite.Exec(ctx, tx, repo, sequence)
	return err
}
func OweWindowBaseMove(ctx context.Context, tx pgx.Tx, repo, base string) error {
	_, err := windowBaseMoveOwe.Exec(ctx, tx, repo, base)
	return err
}
func RecordWindowGap(ctx context.Context, db any, repo, reason string) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := windowGapWrite.Exec(ctx, tx, repo, reason); return err })
}
func NotifyWindow(ctx context.Context, db any, channel, repo string) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := windowNotify.Exec(ctx, tx, channel, repo); return err })
}
