-- 20270101052001_projects_gated_steps_check.up.sql
--
-- projects_gated_steps_check admits the two steps a deployment can gate, criteria and spec, and no longer the removed step
-- decisions. Every build that can serve beside this one drops that step from a list before it writes it.
--
-- A stored list loses the step first, as every read before this release showed it: a list of that step alone becomes
-- {spec}, since {} says that the project gates nothing. Production held no such list of 30 on 1 January 2027.
--
-- Locks: ACCESS EXCLUSIVE on projects alone, to the commit. The table has one row for each project, so the update and the
-- check's read of it end at once. Each later read and write of projects waits behind the request for this lock, so after
-- half a second this migration gives up, having applied nothing, and the runner tries it again. Its own migration, since
-- projects is in busy_tables.txt.
--
-- A rollback is an image rollback.
set local lock_timeout = '500ms';

-- squawk-ignore ban-drop-constraint
alter table public.projects drop constraint projects_gated_steps_check;

update public.projects
  set gated_steps = case when cardinality(array_remove(gated_steps, 'decisions')) = 0 then array['spec']::text[]
    else array_remove(gated_steps, 'decisions') end
  where 'decisions' = any(gated_steps);

-- squawk-ignore constraint-missing-not-valid
alter table public.projects add constraint projects_gated_steps_check
  check (gated_steps <@ array['criteria', 'spec']::text[]);
