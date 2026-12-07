-- 20261206113006_row_security_pull_request_deploys.up.sql
-- pull_request_deploys (20261203080541), a table main's migrations since 1b5ea0a0 add, in its class
-- of plan D4 (INFRA-6168, store.RowSecurityClasses): it follows its repository (class R-repo), as
-- the deploy it names does: it holds the repository in lower case (delivery's
-- attributePullRequest), which dispatch_repo_visible lower-cases too, so the rule of its row is the
-- rule of every deploy of that repository. The delivery reads join it beside a pull request they
-- read under row security (pullRequestShipJoin, earlierPullRequests); only the reconcile's
-- attribution writes it.
--
-- The policy is not forced and names no login: the owner, the previous release and read logins
-- keep their access. Only dispatch_app meets the viewer predicate, with the usual all-public fast
-- path. ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on pull_request_deploys for the moment it runs, bounded by the runner's lock_timeout
-- and tried again as every lock wait is, and no row is read or rewritten while they apply. The
-- table has a migration of its own because each of these migrations takes at most one lock of
-- SHARE or stronger (plan v140, rd-merge condition 10): the migration holds no table while it waits
-- for another. The role migration still sorts last and grants this table. An image rollback needs
-- no schema rollback.
alter table public.pull_request_deploys enable row level security;
create policy viewer on public.pull_request_deploys for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(pull_request_deploys.repo))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(pull_request_deploys.repo));
