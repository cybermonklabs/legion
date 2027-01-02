-- Repository-wide inputs can be read once for a snapshot of several heads.
-- A null repository ID leaves the ID-based generation join empty.
create function ci_window_evidence_context(p_repo text)
returns table (repository_id bigint, lane_generation bigint, gap_to timestamptz, stream_epoch bigint)
language sql stable rows 1 as $$
    select r.id, coalesce((select max(generation) from ci_lane_controls), 0),
        (select max(gap_to) from ci_event_gaps),
        coalesce((
            select p.stream_epoch from ci_event_positions p
            where p.durable in ('dispatch-ci-copies', 'dispatch-ci') and p.worker = 0
            order by (p.durable = 'dispatch-ci-copies') desc limit 1
        ), 0)
    from ci_evidence_repository_id(p_repo) as r(id)
$$;

create function ci_window_evidence_current_in_context(p_repo text, p_head text, p_view jsonb,
    p_repository_id bigint, p_lane_generation bigint, p_gap_to timestamptz, p_stream_epoch bigint)
returns table (is_current boolean) language sql stable rows 1 as $$
    select coalesce(
        (p_view #>> '{evidence,generation}')::bigint = coalesce(named.generation, 0) + coalesce(aliased.generation, 0)
        and (p_view #>> '{evidence,repository_id}')::bigint = coalesce(p_repository_id, 0)
        and (p_view #>> '{evidence,lane_generation}')::bigint = p_lane_generation
        and p_stream_epoch <= coalesce((p_view ->> 'stream_epoch')::bigint, 0)
        and not exists (
            select from ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head
                and ((p_view -> 'passed') ? s.context or (p_view -> 'failed') ? s.context or (p_view -> 'running') ? s.context)
                and p_gap_to is not null
                and coalesce(ci_status_proved_at(s.newer_at, s.status_read_at, exists (
                    select from pull_request_heads h
                    where lower(h.repo) = lower(p_repo) and h.head_sha = p_head and h.state = 'open')) < p_gap_to, true))
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head),
        false)
    from (select 1) anchor
    left join ci_head_evidence named on named.repo = lower(p_repo) and named.head_sha = p_head
    left join ci_head_evidence aliased on aliased.repo = 'id:' || p_repository_id and aliased.head_sha = p_head
$$;

create or replace function ci_window_evidence_current(p_repo text, p_head text, p_view jsonb)
returns boolean language sql stable as $$
    select checked.is_current
    from ci_window_evidence_context(p_repo) e
    cross join lateral ci_window_evidence_current_in_context(p_repo, p_head, p_view,
        e.repository_id, e.lane_generation, e.gap_to, e.stream_epoch) checked
$$;
