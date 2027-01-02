package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func writeRulesetWake(ctx context.Context, tx pgx.Tx, source windowSource) error {
	if err := LockRepositoryHeadWrites(ctx, tx, source.wakes); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select from merge_window_repositories where repo = any($1::text[])
		order by repo for no key update`, source.wakes); err != nil {
		return err
	}
	const drop = `with owed as (
			select repo, number from pull_request_window_facts
			where repo = any($3::text[])
			order by repo, number for update),
		invalidated as (
			update pull_request_window_facts f
			set github_readiness = jsonb_set((case when (
				select h.state = 'merged' and h.head_sha = f.github_readiness->>'head'
					and h.base_ref = f.github_readiness->>'base_ref'
					and h.pull_repository_id::text = f.github_readiness->>'repository_id'
					and h.pull_request_id::text = f.github_readiness->>'pull_id'
				from pull_request_heads h where lower(h.repo) = f.repo and h.number = f.number
				order by h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C" limit 1
			) then f.github_readiness else jsonb_set(f.github_readiness, '{rules}', 'null'::jsonb) end)
				- 'non_candidate', '{review}', 'null'::jsonb),
				github_readiness_invalidated_at = clock_timestamp()
			from owed where f.repo = owed.repo and f.number = owed.number)
		select pg_notify($1, ''), pg_notify($2, '') where cardinality($3::text[]) > 0`
	if _, err := tx.Exec(ctx, drop, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel, source.wakes); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into merge_window_readiness_policy_fences as p (repo, ruleset_id, recorded_at, witness)
		select repo, $2::bigint, clock_timestamp(), jsonb_build_object('action', 'deleted', 'id', $2::bigint) from unnest($1::text[]) repo
		on conflict (repo, ruleset_id) do update set recorded_at = greatest(p.recorded_at, excluded.recorded_at)`,
		source.wakes, mergewindow.RulesetWakeFenceID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from merge_window_readiness_policy_fences where repo = any($1::text[]) and ruleset_id <> $2`,
		source.wakes, mergewindow.RulesetWakeFenceID); err != nil {
		return err
	}
	for _, repo := range source.wakes {
		if err := writeWindowEvent(ctx, tx, repo, windowEvent{kind: "ruleset_changed", id: source.delivery}); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `update merge_window_repositories set reviews_read = false where repo = any($1::text[]) and reviews_read`,
		source.wakes)
	return err
}
