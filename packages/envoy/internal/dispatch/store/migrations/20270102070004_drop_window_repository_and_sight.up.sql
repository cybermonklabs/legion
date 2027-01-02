-- Drops the repository of the branch and the sight of a closed pull request from the facts of the merge window. It stops, and
-- names the pull requests, if the row of one lacks what these columns have.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the columns.
set local lock_timeout = '1s';
lock table public.pull_request_window_facts in access exclusive mode;

do $$
declare
    apart text;
begin
    select string_agg(f.repo || '#' || f.number, ', ' order by f.repo, f.number) into apart
    from public.pull_request_window_facts f
    join public.pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number
    -- An answer of the record that is as new as the one of the merge window decides. A pull request without a record is no
    -- reason to stop: nobody reads the facts of it here. The steps say how to look for one before the merge.
    where f.cross_repository is not null
            and (h.verified_head_repository is null
                or f.cross_repository <> (lower(h.verified_head_repository) <> lower(h.repo)) and f.event_at > h.verified_repository_event_at)
        or f.closed_head is distinct from h.closed_seen_head_sha;
    if apart is not null then
        raise exception 'the record lacks the repository of the branch, or a pull request seen closed, that the merge window has: %', apart;
    end if;
end
$$;

drop trigger pull_request_window_facts_lock_head on public.pull_request_window_facts;
drop trigger pull_request_window_facts_from_head on public.pull_request_window_facts;
drop trigger pull_request_window_facts_to_head on public.pull_request_window_facts;
drop trigger check_scope_owe_fork_window_insert on public.pull_request_window_facts;
drop trigger check_scope_owe_fork_window_update on public.pull_request_window_facts;
drop trigger check_scope_owe_fork_window_delete on public.pull_request_window_facts;
-- squawk-ignore ban-drop-function
drop function public.pull_request_window_facts_lock_head();
-- squawk-ignore ban-drop-function
drop function public.pull_request_window_facts_from_head();
-- squawk-ignore ban-drop-function
drop function public.pull_request_window_facts_to_head();
alter table public.pull_request_window_facts
    -- squawk-ignore ban-drop-column
    drop column cross_repository,
    -- squawk-ignore ban-drop-column
    drop column verified_cross_repository,
    -- squawk-ignore ban-drop-column
    drop column verified_pull_repository_id,
    -- squawk-ignore ban-drop-column
    drop column verified_pull_request_id,
    -- squawk-ignore ban-drop-column
    drop column verified_repository_head_sha,
    -- squawk-ignore ban-drop-column
    drop column verified_repository_event_at,
    -- squawk-ignore ban-drop-column
    drop column verified_repository_received_at,
    -- squawk-ignore ban-drop-column
    drop column closed_head;
