-- 20261225194954_issues_open_role.up.sql - dispatch_open reads and writes every issue.
--
-- The policies of issues came with an earlier file, before the role. The other tables get this policy beside their own.
-- A run that stopped between the two files has made it already, by dispatch_equal_request_roles().
set local lock_timeout = '3s';
drop policy if exists dispatch_open_role on public.issues;
create policy dispatch_open_role on public.issues to dispatch_open using (true) with check (true);
