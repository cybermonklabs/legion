-- pull_request_head_in_repo reads the row of the pull request where no claim says whether its branch is in its own repository.
-- It runs as its owner, because the policies can hide that row from the request that asks.
--
-- It stands in a file of its own because the server makes the rights of its request roles equal after each file that names a
-- right, and 20270102050012 would hold its locks meanwhile.
create or replace function public.pull_request_head_in_repo(p_repo text, p_number integer) returns boolean
    language sql stable security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
    select coalesce(
        (select c.head_in_repo from public.merge_bot_pull_request_claims c
         where c.repo = p_repo and c.number = p_number),
        (select lower(h.verified_head_repository) = lower(h.repo)
         from public.merge_window_repositories w
         join public.pull_request_heads h on lower(h.repo) = lower(w.repo) and h.number = p_number
         where lower(w.repo) = lower(p_repo)
         limit 1),
        true)
$$;
revoke all on function public.pull_request_head_in_repo(text, integer) from public;
grant execute on function public.pull_request_head_in_repo(text, integer) to dispatch_app;
