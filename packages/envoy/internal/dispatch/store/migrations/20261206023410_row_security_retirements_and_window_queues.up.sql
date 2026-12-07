-- 20261206023410_row_security_retirements_and_window_queues.up.sql
-- artifact_retirements follows its artifact_id (class D): document lists, admission and the
-- decisions read consume it under the request viewer. merge_window_queues follows repo (R-repo):
-- the tail route reads the recorded queue; only the background reconcile writes it.
-- The two refs_decisions_forms_*_owed queues carry indexing work, not project content (class N).
--
-- Policies are not forced and name no login: the owner, the previous release and read logins
-- keep their access. Only dispatch_app meets the viewer predicate, with the usual all-public
-- fast path. No row is read or rewritten while these catalog changes apply. The role migration
-- still sorts last and grants these tables. An image rollback needs no schema rollback.
alter table public.artifact_retirements enable row level security;
create policy viewer on public.artifact_retirements for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_artifact_visible(artifact_retirements.artifact_id))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_artifact_visible(artifact_retirements.artifact_id));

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
