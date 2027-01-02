-- pull_request_head_in_repo reads the row of the pull request alone, by the rule of HeadFromFork: only an answer for the
-- present commit and event says that the branch is not in the repository, and a branch that nobody knows counts as in it.
-- It runs as its owner, because the policies can hide that row from the request that asks.
--
-- It stands in a file of its own because the server makes the rights of its request roles equal after each file that names a
-- right, and 20270102050012 would hold its locks meanwhile.
create or replace function public.pull_request_head_in_repo(p_repo text, p_number integer) returns boolean
    language sql stable security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
    select not exists (
        select from public.pull_request_heads h
        where lower(h.repo) = lower(p_repo) and h.number = p_number
            and h.verified_repository_head_sha = h.head_sha
            and h.verified_repository_event_at is not distinct from h.event_at
            and lower(h.verified_head_repository) not in (lower(h.repo), lower(coalesce(h.read_via, h.repo))))
$$;
revoke all on function public.pull_request_head_in_repo(text, integer) from public;
grant execute on function public.pull_request_head_in_repo(text, integer) to dispatch_app;
