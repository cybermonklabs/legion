-- 20270101052004_artifacts_role_check.up.sql
--
-- artifacts_role_check admits the roles verification and plan, and no longer decisions. No build that can serve beside this
-- one writes that role, and 20270101052003 cleared it.
--
-- The check is not valid, so it reads no stored row and refuses every row written after it. 20270101052005 makes it valid.
--
-- Locks: ACCESS EXCLUSIVE on artifacts alone, to the commit, for a change of the catalog. Half a second, shorter than
-- deadlock_timeout, makes this migration give up first, having applied nothing, and the runner tries it again. Its own
-- migration, since artifacts is in busy_tables.txt.
--
-- A rollback is an image rollback.
set local lock_timeout = '500ms';

-- squawk-ignore ban-drop-constraint
alter table public.artifacts drop constraint artifacts_role_check;

alter table public.artifacts add constraint artifacts_role_check
  check (role is null or role in ('verification', 'plan')) not valid;
