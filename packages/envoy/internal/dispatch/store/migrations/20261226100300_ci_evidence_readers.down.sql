create or replace view public.merge_window_current_file_lists with (security_invoker = true) as
    select f.repo, f.number, f.head_sha, f.base_ref, f.files, f.unread
    from public.pull_request_window_files f
    left join public.merge_window_base_force_pushes p on p.repo = f.repo and p.base_ref = f.base_ref
    where p.invalidated_at is null or f.read_at > p.invalidated_at;

drop function public.merge_window_file_list_current(text, text, timestamptz);

create or replace function public.ci_window_evidence_current(p_repo text, p_head text, p_view jsonb)
returns boolean language sql stable security invoker as $$
    select coalesce(
        (p_view #>> '{evidence,generation}')::bigint = e.generation
        and (p_view #>> '{evidence,repository_id}')::bigint = e.repository_id
        and (p_view #>> '{evidence,lane_generation}')::bigint = e.lane_generation
        and coalesce((
            select p.stream_epoch from ci_event_positions p
            where p.durable in ('dispatch-ci-copies', 'dispatch-ci') and p.worker = 0
            order by (p.durable = 'dispatch-ci-copies') desc limit 1
        ), 0) <= coalesce((p_view ->> 'stream_epoch')::bigint, 0)
        and not exists (
            select from ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head
                and s.last_message_at >= coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity')
                and s.last_message_at < e.gap_to)
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head),
        false)
    from ci_window_evidence_stamp(p_repo, p_head) e
$$;

create or replace function public.ci_window_evidence_stamp(p_repo text, p_head text)
returns table (generation bigint, repository_id bigint, lane_generation bigint, gap_to timestamptz)
language sql stable security invoker as $$
    select coalesce(named.generation, 0) + coalesce(aliased.generation, 0), coalesce(r.id, 0),
        coalesce((select max(generation) from ci_lane_controls), 0), (select max(gap_to) from ci_event_gaps)
    from ci_evidence_repository_id(p_repo) as r(id)
    left join ci_head_evidence named on named.repo = lower(p_repo) and named.head_sha = p_head
    left join ci_head_evidence aliased on aliased.repo = 'id:' || r.id and aliased.head_sha = p_head
$$;

create or replace function public.ci_evidence_repository_id(p_repo text) returns bigint language sql stable as $$
    select repository_id from ci_check_runs where lower(repo) = lower(p_repo) and repository_id <> 0
    order by lower(repo), head_sha limit 1
$$;

drop function public.dispatch_ci_repository_id(text);
drop function public.dispatch_window_file_list_current(text, text, timestamptz);
drop function public.dispatch_ci_receipts_current(text, text);
drop function public.dispatch_ci_head_generation(text, text, bigint);
