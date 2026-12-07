-- 20261206113005_row_security_session_holders_deploys_and_spec_marks.up.sql
-- The tables main's migrations since 1b5ea0a0 add, each in its class of plan D4 (INFRA-6168,
-- store.RowSecurityClasses), and the owner lookup main's new read of deploys by lower(repo) needs:
--
-- - issue_role_session_holders (20261203183106) follows the issue it names (class I), as
--   issue_role_holders does: the role-holder routes read and write it in the request's
--   transaction (api's readIssueRoleHolderSet, putIssueRoleHoldersFrom), the collaborators and
--   results reads and the spec writer's check join it beside the issue they read, and
--   role_holders_mirror writes it as its invoker from a write of issue_role_holders, which passes
--   the same rule.
-- - pull_request_deploys (20261203080541) follows its repository (class R-repo), as the deploy it
--   names does: it holds the repository in lower case (delivery's attributePullRequest), which
--   dispatch_repo_visible lower-cases too, so the rule of its row is the rule of every deploy of
--   that repository. The delivery reads join it beside a pull request they read under row
--   security (pullRequestShipJoin, earlierPullRequests); only the reconcile's attribution writes it.
-- - search_text_versions_spec (20261202072449) follows the issue its id names (class I): each
--   mark is of an issue version of search_text_versions (kind 'issue'), which the keyword fill
--   writes on the system pool (textversions' sweepNarrowQuery), and a request reads it only beside
--   the version row it marks (store.TextVersionSearch).
-- - applied_deliveries (20261203075924) is class N: a GitHub delivery's id and a fixed effect name
--   (delivery's appliedOnce), no content of a project.
--
-- Policies are not forced and name no login: the owner, the previous release and read logins
-- keep their access. Only dispatch_app meets the viewer predicate, with the usual all-public fast
-- path. No row is read or rewritten while these catalog changes apply. The role migration still
-- sorts last and grants these tables. An image rollback needs no schema rollback.
alter table public.issue_role_session_holders enable row level security;
create policy viewer on public.issue_role_session_holders for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_issue_visible(issue_role_session_holders.issue_key))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_issue_visible(issue_role_session_holders.issue_key));

alter table public.pull_request_deploys enable row level security;
create policy viewer on public.pull_request_deploys for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(pull_request_deploys.repo))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_repo_visible(pull_request_deploys.repo));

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
