-- 20261206113007_row_security_search_text_versions_spec.up.sql
-- search_text_versions_spec (20261202072449), a table main's migrations since 1b5ea0a0 add, in its
-- class of plan D4 (INFRA-6168, store.RowSecurityClasses), and the owner lookup main's new read of
-- deploys by lower(repo) needs:
--
-- - search_text_versions_spec follows the issue its id names (class I): each mark is of an issue
--   version of search_text_versions (kind 'issue'), which the keyword fill writes on the system
--   pool (textversions' sweepNarrowQuery), and a request reads it only beside the version row it
--   marks (store.TextVersionSearch).
-- - applied_deliveries (20261203075924) is class N: a GitHub delivery's id and a fixed effect name
--   (delivery's appliedOnce), no content of a project.
-- - dispatch_repository_first_deploy, after the policy, reads deploys and no table this migration
--   locks.
--
-- The policy is not forced and names no login: the owner, the previous release and read logins
-- keep their access. Only dispatch_app meets the viewer predicate, with the usual all-public fast
-- path. ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on search_text_versions_spec for the moment it runs, bounded by the runner's
-- lock_timeout and tried again as every lock wait is, and no row is read or rewritten while these
-- catalog changes apply. The table has a migration of its own because each of these migrations
-- takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10): the migration
-- holds no table while it waits for another. The role migration still sorts last and grants this
-- table. An image rollback needs no schema rollback.
alter table public.search_text_versions_spec enable row level security;
create policy viewer on public.search_text_versions_spec for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_issue_visible(search_text_versions_spec.id))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_issue_visible(search_text_versions_spec.id));

-- The first deploy of a repository in lower case (deploys_repository_deployed), given the
-- repository of a deploy the caller read under row security (plan D6, form F2): delivery's
-- pullRequestShipColumns, whose lead-time test compares a shipped pull request's merge with it.
-- lower is not leakproof, so the request role reads deploys whole through the comparison. Every
-- deploy of that repository, in any case, passes the rule of the deploy the caller read
-- (dispatch_repo_visible lower-cases its repository), so the answer reveals nothing the caller
-- cannot read. It reads no rule, writes nothing and answers one time or null.
create function public.dispatch_repository_first_deploy(repository text)
returns table (deployed_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select min(d.deployed_at) from public.deploys d where lower(d.repo) = lower($1)
$$;
