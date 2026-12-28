-- Request freshness reads need hidden invalidations, not owner access to CI or file content.
set local lock_timeout = '3s';
create function public.dispatch_ci_head_generation(p_repo text, p_head text, p_repository_id bigint)
returns bigint language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
    select coalesce(named.generation, 0) + coalesce(aliased.generation, 0)
    from (values (1)) seed(n)
    left join public.ci_head_evidence named on named.repo = lower(p_repo) and named.head_sha = p_head
    left join public.ci_head_evidence aliased on aliased.repo = 'id:' || p_repository_id and aliased.head_sha = p_head
$$;
revoke all on function public.dispatch_ci_head_generation(text, text, bigint) from public, dispatch_row_limited;
grant execute on function public.dispatch_ci_head_generation(text, text, bigint) to dispatch_app;

create function public.dispatch_ci_receipts_current(p_repo text, p_head text)
returns boolean language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
    select not exists (
        select from public.ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head)
$$;
revoke all on function public.dispatch_ci_receipts_current(text, text) from public, dispatch_row_limited;
grant execute on function public.dispatch_ci_receipts_current(text, text) to dispatch_app;

create function public.dispatch_window_file_list_current(p_repo text, p_base text, p_read_at timestamptz)
returns boolean language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
    select not exists (
        select from public.merge_window_base_force_pushes p
        where p.repo = p_repo and p.base_ref = p_base
            and (p.invalidated_at is null or p_read_at > p.invalidated_at) is not true)
$$;
revoke all on function public.dispatch_window_file_list_current(text, text, timestamptz) from public, dispatch_row_limited;
grant execute on function public.dispatch_window_file_list_current(text, text, timestamptz) to dispatch_app;

-- A policy on ci_check_runs keeps a search by lower(repo) out of its index, so a request would read the runs one by one. This
-- id is no answer for a request: ci_evidence_repository_id gives it to one that can read a run of that name.
create function public.dispatch_ci_repository_id(p_repo text)
returns bigint language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
    select repository_id from public.ci_check_runs where lower(repo) = lower(p_repo) and repository_id <> 0
    order by lower(repo), head_sha limit 1
$$;
revoke all on function public.dispatch_ci_repository_id(text) from public, dispatch_row_limited;
grant execute on function public.dispatch_ci_repository_id(text) to dispatch_app;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        revoke all on function public.dispatch_ci_head_generation(text, text, bigint) from dispatch_reader;
        revoke all on function public.dispatch_ci_receipts_current(text, text) from dispatch_reader;
        revoke all on function public.dispatch_window_file_list_current(text, text, timestamptz) from dispatch_reader;
        revoke all on function public.dispatch_ci_repository_id(text) from dispatch_reader;
    end if;
end
$$;

create or replace function public.ci_evidence_repository_id(p_repo text)
returns bigint language plpgsql stable parallel safe security invoker
as $$
begin
    if row_security_active('public.ci_check_runs')
        and has_function_privilege(current_user, 'public.dispatch_ci_repository_id(text)', 'execute') then
        return (
            select r.repository_id from public.ci_check_runs r
            where r.repository_id = (select public.dispatch_ci_repository_id(p_repo)) and lower(r.repo) = lower(p_repo)
            limit 1
        );
    end if;
    return (
        select r.repository_id from public.ci_check_runs r where lower(r.repo) = lower(p_repo) and r.repository_id <> 0
        order by lower(r.repo), r.head_sha limit 1
    );
end
$$;

-- Each branch below asks for the right to the owner's function and not for the role. Every role of a request holds that right
-- and can lose the right to the table. The read login does not hold it, and reads the columns that it was given.
create or replace function public.ci_window_evidence_stamp(p_repo text, p_head text)
returns table (generation bigint, repository_id bigint, lane_generation bigint, gap_to timestamptz)
language plpgsql stable parallel safe security invoker
as $$
begin
    if has_function_privilege(current_user, 'public.dispatch_ci_head_generation(text, text, bigint)', 'execute') then
        return query
            select public.dispatch_ci_head_generation(p_repo, p_head, r.id), coalesce(r.id, 0),
                coalesce((select max(c.generation) from public.ci_lane_controls c), 0),
                (select max(g.gap_to) from public.ci_event_gaps g)
            from public.ci_evidence_repository_id(p_repo) as r(id);
    else
        return query
            select coalesce(named.generation, 0) + coalesce(aliased.generation, 0), coalesce(r.id, 0),
                coalesce((select max(c.generation) from public.ci_lane_controls c), 0),
                (select max(g.gap_to) from public.ci_event_gaps g)
            from public.ci_evidence_repository_id(p_repo) as r(id)
            left join public.ci_head_evidence named on named.repo = lower(p_repo) and named.head_sha = p_head
            left join public.ci_head_evidence aliased on aliased.repo = 'id:' || r.id and aliased.head_sha = p_head;
    end if;
end
$$;

create or replace function public.ci_window_evidence_current(p_repo text, p_head text, p_view jsonb)
returns boolean language plpgsql stable parallel safe security invoker
as $$
declare
    receipts_current boolean;
begin
    if has_function_privilege(current_user, 'public.dispatch_ci_receipts_current(text, text)', 'execute') then
        receipts_current := public.dispatch_ci_receipts_current(p_repo, p_head);
    else
        select not exists (select from public.ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head)
        into receipts_current;
    end if;
    return (
        select coalesce(
            (p_view #>> '{evidence,generation}')::bigint = e.generation
            and (p_view #>> '{evidence,repository_id}')::bigint = e.repository_id
            and (p_view #>> '{evidence,lane_generation}')::bigint = e.lane_generation
            and coalesce((
                select p.stream_epoch from public.ci_event_positions p
                where p.durable in ('dispatch-ci-copies', 'dispatch-ci') and p.worker = 0
                order by (p.durable = 'dispatch-ci-copies') desc limit 1
            ), 0) <= coalesce((p_view ->> 'stream_epoch')::bigint, 0)
            and not exists (
                select from public.ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head
                    and s.last_message_at >= coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity')
                    and s.last_message_at < e.gap_to)
            and receipts_current,
            false)
        from public.ci_window_evidence_stamp(p_repo, p_head) e
    );
end
$$;

create function public.merge_window_file_list_current(p_repo text, p_base text, p_read_at timestamptz)
returns boolean language plpgsql stable parallel safe security invoker
set search_path = pg_catalog, public, pg_temp
as $$
begin
    if has_function_privilege(current_user, 'public.dispatch_window_file_list_current(text, text, timestamptz)', 'execute') then
        return public.dispatch_window_file_list_current(p_repo, p_base, p_read_at);
    end if;
    return (
        select p.invalidated_at is null or p_read_at > p.invalidated_at
        from (values (1)) seed(n)
        left join public.merge_window_base_force_pushes p on p.repo = p_repo and p.base_ref = p_base
    );
end
$$;

create or replace view public.merge_window_current_file_lists with (security_invoker = true) as
    select f.repo, f.number, f.head_sha, f.base_ref, f.files, f.unread
    from public.pull_request_window_files f
    where public.merge_window_file_list_current(f.repo, f.base_ref, f.read_at);
