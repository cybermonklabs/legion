package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrContractionComparisonUnavailable means the caller cannot observe a complete owner snapshot.
var ErrContractionComparisonUnavailable = errors.New("contraction comparison is unavailable")

// ContractionComparisonCount compares complete answers as multisets, retaining both difference directions.
type ContractionComparisonCount struct {
	Comparison          string
	OldRows             int64
	ReplacementRows     int64
	OldMinusReplacement int64
	ReplacementMinusOld int64
}

// ContractionComparisonSnapshot identifies the database and snapshot of every comparison.
// Counts are observations, not authorization to drop tables or change data.
type ContractionComparisonSnapshot struct {
	ObservedAt           time.Time
	TransactionStartedAt time.Time
	Snapshot             string
	Database             string
	DatabaseOID          uint32
	EffectiveUser        string
	Login                string
	ServerAddress        *string
	ServerPort           *int32
	ServerStartedAt      time.Time
	ServerVersion        string
	TransactionIsolation string
	SearchPath           string
	Counts               []ContractionComparisonCount
}

// ReadContractionComparison observes merged delivery records, ordered queues and staging-prefix answers.
// The caller must supply one read-only repeatable-read or serializable transaction as the owner of
// every source and replacement table, with row policies bypassed and search_path resolving to
// pg_catalog, public. Every required table, column and helper must exist. The caller owns the
// transaction's lifetime; this function writes no data, executes no DDL and authorizes no drop.
func ReadContractionComparison(ctx context.Context, q Queryer) (ContractionComparisonSnapshot, error) {
	if _, ok := q.(pgx.Tx); !ok {
		return ContractionComparisonSnapshot{}, fmt.Errorf("%w: comparison requires one owner transaction", ErrContractionComparisonUnavailable)
	}
	var observed ContractionComparisonSnapshot
	var readOnly bool
	if err := q.QueryRow(ctx, `select pg_catalog.current_setting('transaction_read_only') = 'on',
		pg_catalog.current_setting('transaction_isolation'), pg_catalog.statement_timestamp(),
		pg_catalog.transaction_timestamp(), pg_catalog.pg_current_snapshot()::text,
		pg_catalog.current_database()::text,
		(select oid from pg_catalog.pg_database where datname = pg_catalog.current_database()),
		current_user::text, session_user::text, pg_catalog.inet_server_addr()::text,
		pg_catalog.inet_server_port(), pg_catalog.pg_postmaster_start_time(), pg_catalog.version(),
		pg_catalog.current_setting('search_path')`).Scan(
		&readOnly, &observed.TransactionIsolation, &observed.ObservedAt, &observed.TransactionStartedAt,
		&observed.Snapshot, &observed.Database, &observed.DatabaseOID, &observed.EffectiveUser,
		&observed.Login, &observed.ServerAddress, &observed.ServerPort, &observed.ServerStartedAt,
		&observed.ServerVersion, &observed.SearchPath); err != nil {
		return ContractionComparisonSnapshot{}, fmt.Errorf("read contraction comparison snapshot: %w", err)
	}
	if !readOnly || observed.TransactionIsolation != "repeatable read" && observed.TransactionIsolation != "serializable" {
		return ContractionComparisonSnapshot{}, fmt.Errorf("%w: comparison requires a read-only repeatable-read or serializable transaction", ErrContractionComparisonUnavailable)
	}
	if err := requireKeyCatalogSearchPath(ctx, q); err != nil {
		return ContractionComparisonSnapshot{}, fmt.Errorf("%w: %w", ErrContractionComparisonUnavailable, err)
	}
	var refused string
	if err := q.QueryRow(ctx, `with required(name) as (
		values ('pull_request_deploys'), ('delivery_pull_requests'),
			('merge_bot_judgements'), ('merge_bot_outcome_claims'), ('merge_bot_staging_claims'),
			('merge_bot_tree_claims'), ('merge_bot_marks'), ('merge_window_queues'),
			('merge_bot_queue_reads'), ('merge_bot_staging_prefixes'), ('merge_bot_stagings')
	)
	select coalesce((select 'public.' || r.name || case
		when c.oid is null then ' is absent'
		when c.relkind not in ('r', 'p') then ' is not a base table'
		else ' must be owned by the comparison reader with row policies bypassed' end
		from required r
		left join pg_catalog.pg_namespace n on n.nspname = 'public'
		left join pg_catalog.pg_class c on c.relnamespace = n.oid and c.relname = r.name
		where c.oid is null or c.relkind not in ('r', 'p')
			or c.relowner <> (select oid from pg_catalog.pg_roles where rolname = current_user)
			or pg_catalog.row_security_active(c.oid)
		order by r.name collate "C" limit 1), '')`).Scan(&refused); err != nil {
		return ContractionComparisonSnapshot{}, fmt.Errorf("read contraction comparison ownership: %w", err)
	}
	if refused != "" {
		return ContractionComparisonSnapshot{}, fmt.Errorf("%w: %s", ErrContractionComparisonUnavailable, refused)
	}
	rows, err := q.Query(ctx, contractionCompareSQL, pgx.QueryExecModeExec)
	if err != nil {
		return ContractionComparisonSnapshot{}, fmt.Errorf("read contraction comparison counts: %w", err)
	}
	observed.Counts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ContractionComparisonCount])
	if err != nil {
		return ContractionComparisonSnapshot{}, fmt.Errorf("read contraction comparison counts: %w", err)
	}
	return observed, nil
}

const contractionCompareSQL = `with
projected_prefixes as (
    select s.repo, k.prefix_key, s.id as staging, k.prefix_length::int as prefix_length,
        k.prefix_length = jsonb_array_length(s.members) as is_whole
    from public.merge_bot_stagings s
    cross join lateral unnest(public.merge_bot_member_keys(s.members))
        with ordinality as k(prefix_key, prefix_length)
    where s.sha is not null
),
prefix_inputs as (
    select repo, prefix_key from public.merge_bot_staging_prefixes
    union
    select repo, prefix_key from projected_prefixes
),
latest_ended as (
    select distinct on (repo) repo, id, base_sha, members, sha, started_mode, ended_mode
    from public.merge_bot_stagings
    where ended_at is not null and verdict in ('passed','lands','leaves','splits','conflict')
    order by repo, ended_at desc, id desc
),
latest_queue_reads as (
    select distinct on (repo) repo, read_at, entries
    from public.merge_bot_queue_reads
    where entries is not null
    order by repo, read_at desc
),
comparisons(comparison) as (
    values ('deploy_attributions'), ('latest_queue'), ('markers'), ('queue_groups'),
        ('staging_prefix_lookups'), ('staging_prefixes')
),
old_answers(comparison, answer) as (
    select 'deploy_attributions', jsonb_build_array(repo, number, deploy_id, merge_sha, attributed_at)
    from public.pull_request_deploys
    union all
    select 'markers', jsonb_build_array(repo, 'judgement', judgement, null, null, null, null)
    from public.merge_bot_judgements
    union all
    select 'markers', jsonb_build_array(repo, 'outcome', null, claimed_at, null, null, null)
    from public.merge_bot_outcome_claims
    union all
    select 'markers', jsonb_build_array(repo, 'staging', null, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
    from public.merge_bot_staging_claims
    union all
    select 'markers', jsonb_build_array(repo, 'tree', null, claimed_at, null, null, null)
    from public.merge_bot_tree_claims
    union all
    select 'latest_queue', jsonb_build_array(repo, read_at, entries) from public.merge_window_queues
    union all
    select 'queue_groups', jsonb_build_array(repo, read_at, groups)
    from public.merge_bot_queue_reads where entries is not null
    union all
    select 'staging_prefixes', jsonb_build_array(repo, prefix_key, staging, prefix_length, is_whole)
    from public.merge_bot_staging_prefixes
    union all
    select 'staging_prefix_lookups', jsonb_build_array(i.repo, i.prefix_key,
        coalesce((select jsonb_agg(p.staging order by p.staging)
            from public.merge_bot_staging_prefixes p
            where p.repo = i.repo and p.prefix_key = i.prefix_key), '[]'::jsonb),
        (select jsonb_build_array(e.id, e.base_sha, e.started_mode, e.ended_mode)
            from latest_ended e where e.repo = i.repo and exists (
                select from public.merge_bot_staging_prefixes p
                where p.repo = e.repo and p.staging = e.id and p.prefix_key = i.prefix_key and p.is_whole)))
    from prefix_inputs i
),
replacement_answers(comparison, answer) as (
    select 'deploy_attributions', jsonb_build_array(lower(repo), number, deploy_id, deploy_merge_sha, deploy_attributed_at)
    from public.delivery_pull_requests where deploy_id is not null
    union all
    select 'markers', jsonb_build_array(repo, kind, judgement, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal)
    from public.merge_bot_marks
    union all
    select 'latest_queue', jsonb_build_array(repo, read_at, entries) from latest_queue_reads
    union all
    select 'queue_groups', jsonb_build_array(repo, read_at, public.merge_window_queue_groups(entries))
    from public.merge_bot_queue_reads where entries is not null
    union all
    select 'staging_prefixes', jsonb_build_array(repo, prefix_key, staging, prefix_length, is_whole)
    from projected_prefixes
    union all
    select 'staging_prefix_lookups', jsonb_build_array(i.repo, i.prefix_key,
        coalesce((select jsonb_agg(s.id order by s.id) from public.merge_bot_stagings s
            where s.repo = i.repo and s.sha is not null
                and public.merge_bot_member_keys(s.members) @> array[i.prefix_key]::text[]), '[]'::jsonb),
        (select jsonb_build_array(e.id, e.base_sha, e.started_mode, e.ended_mode)
            from latest_ended e where e.repo = i.repo and e.sha is not null and
                (select jsonb_agg(jsonb_build_array(m->'number', m->'head') order by ord)
                    from jsonb_array_elements(e.members) with ordinality x(m, ord))::text = i.prefix_key))
    from prefix_inputs i
),
old_copies as (
    select comparison, answer, count(*) as copies from old_answers group by comparison, answer
),
replacement_copies as (
    select comparison, answer, count(*) as copies from replacement_answers group by comparison, answer
),
differences as (
    select comparison, coalesce(o.copies, 0) as old_rows, coalesce(r.copies, 0) as replacement_rows,
        greatest(coalesce(o.copies, 0) - coalesce(r.copies, 0), 0) as old_minus_replacement,
        greatest(coalesce(r.copies, 0) - coalesce(o.copies, 0), 0) as replacement_minus_old
    from old_copies o full join replacement_copies r using (comparison, answer)
)
select comparison,
    coalesce(sum(old_rows), 0)::bigint as old_rows,
    coalesce(sum(replacement_rows), 0)::bigint as replacement_rows,
    coalesce(sum(old_minus_replacement), 0)::bigint as old_minus_replacement,
    coalesce(sum(replacement_minus_old), 0)::bigint as replacement_minus_old
from comparisons left join differences using (comparison)
group by comparison order by comparison collate "C"`
