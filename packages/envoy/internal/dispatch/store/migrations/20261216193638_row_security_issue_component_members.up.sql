-- 20261216193638_row_security_issue_component_members.up.sql — row security on public.issue_component_members, admitting every row.
--
-- public.issue_component_members is class P of store.RowSecurityClasses.
-- Its policies call public.dispatch_rule_p(project_key) and
-- public.dispatch_limited_rule_p(project_key), each `select true` until slice 2 writes the class's
-- rule (plan v192, "The rule functions and the slice whose policy first calls each"), so every row
-- is admitted and no answer changes.
--
-- viewer names dispatch_app alone, so no other role ever evaluates a request's rule, and a function
-- in a policy expression is checked for EXECUTE against the querying role. other_roles admits every
-- statement that is not the request role's, so the owner, the release before this one and the read
-- login read and write as they do. limited_reader is restrictive and for select alone, to
-- dispatch_row_limited, the role the read login is a member of.
--
-- One table per migration: `alter table … enable row level security` and `create policy` each take
-- ACCESS EXCLUSIVE on the table, so a wait is bounded to this one table, held at most
-- pgmigrate.LockTimeout and tried again within the run's budget
-- (store/README.md; store.TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation).
--
-- This enables row security and makes three policies. It reads, rewrites and refuses no row: every
-- predicate is true for every row and every role in this release. The release before this one runs as
-- the table's owner, which row security does not hold, so it reads and writes as it did. Rollback is
-- an image rollback.
alter table public.issue_component_members enable row level security;
create policy viewer on public.issue_component_members for all to dispatch_app
	using (public.dispatch_rule_p(project_key))
	with check (public.dispatch_rule_p(project_key));
create policy other_roles on public.issue_component_members for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.issue_component_members as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_p(project_key));
