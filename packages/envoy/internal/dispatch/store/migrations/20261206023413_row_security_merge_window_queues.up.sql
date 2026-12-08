-- 20261206023413_row_security_merge_window_queues.up.sql
-- merge_window_queues follows repo (R-repo): the tail route reads the recorded queue; only the
-- background reconcile writes it. The two refs_decisions_forms_*_owed queues carry indexing work,
-- not project content (class N). After the policy it makes the read-only owner lookup
-- dispatch_pull_request_heads_in_repo, which reads pull_request_heads and no table this migration
-- locks.
--
-- The policy is not forced and names no login: the owner, the previous release and read logins
-- keep their access. Only dispatch_app meets the viewer predicate, with the usual all-public
-- fast path. ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes
-- ACCESS EXCLUSIVE on merge_window_queues for the moment it runs, bounded by the runner's
-- lock_timeout and tried again as every lock wait is, and no row is read or rewritten while
-- these catalog changes apply. The table has a migration of its own because each of these
-- migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10): the
-- migration holds no table while it waits for another. The role migration still sorts last and
-- grants this table. An image rollback needs no schema rollback.
alter table public.merge_window_queues enable row level security;
create policy viewer on public.merge_window_queues for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_window_queues.repo))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(merge_window_queues.repo));

-- ReadWindow lists open heads by lower(repo), whose expression index row security otherwise
-- cannot use. As with dispatch_pull_request_head_of, return only primary keys that pass the
-- head's own policy; the caller reads those rows again under the request role. This is read-only,
-- so PUBLIC may execute it without gaining any owner-write capability.
create function public.dispatch_pull_request_heads_in_repo(repository text)
returns table (repo text, number integer)
language sql stable security definer set search_path = pg_catalog, public
as $$
    select h.repo, h.number from public.pull_request_heads h
    where lower(h.repo) = lower($1) and h.state = 'open'
        and ((select public.dispatch_caller_reads_every_row())
            or public.dispatch_issue_or_repo_visible(h.issue_key, h.repo))
$$;
