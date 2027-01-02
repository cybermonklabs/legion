-- 20261229080401_issues_open_role.up.sql - dispatch_open reads and writes every issue.
--
-- The policies of issues came with an earlier file, before the role. The other tables get this policy beside their own.
-- It stands before every file that locks other tables. A run that starts after a failed one makes the roles equal in the
-- transaction of each file, and would otherwise wait for issues with those tables locked: PostgreSQL would then end a
-- save that has read an issue and writes one of them.
-- A run that ended with the file before this one has made the policy already, by dispatch_equal_request_roles().
set local lock_timeout = '3s';
drop policy if exists dispatch_open_role on public.issues;
create policy dispatch_open_role on public.issues to dispatch_open using (true) with check (true);
