-- 20261206113005_row_security_issue_role_session_holders.up.sql
-- issue_role_session_holders (20261203183106), a table main's migrations since 1b5ea0a0 add, in its
-- class of plan D4 (INFRA-6168, store.RowSecurityClasses): it follows the issue it names (class I),
-- as issue_role_holders does: the role-holder routes read and write it in the request's
-- transaction (api's readIssueRoleHolderSet, putIssueRoleHoldersFrom), the collaborators and
-- results reads and the spec writer's check join it beside the issue they read, and
-- role_holders_mirror writes it as its invoker from a write of issue_role_holders, which passes the
-- same rule.
--
-- The policy is not forced and names no login: the owner, the previous release and read logins
-- keep their access. Only dispatch_app meets the viewer predicate, with the usual all-public fast
-- path. ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on issue_role_session_holders for the moment it runs, bounded by the runner's
-- lock_timeout and tried again as every lock wait is, and no row is read or rewritten while they
-- apply. The table has a migration of its own because each of these migrations takes at most one
-- lock of SHARE or stronger (plan v140, rd-merge condition 10): the migration holds no table while
-- it waits for another. The role migration still sorts last and grants this table. An image
-- rollback needs no schema rollback.
alter table public.issue_role_session_holders enable row level security;
create policy viewer on public.issue_role_session_holders for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_issue_visible(issue_role_session_holders.issue_key))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_issue_visible(issue_role_session_holders.issue_key));
