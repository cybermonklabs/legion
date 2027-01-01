-- 20270101052002_design_gates_step_check.up.sql
--
-- design_gates_step_check admits the steps criteria and spec, and no longer the removed step decisions. Every build that
-- can serve beside this one drops that step from a daemon's list of gates before it writes the list, and reads past a
-- stored row of it, so such a row goes here. Production held none of 2,333 on 1 January 2027.
--
-- Locks: ACCESS EXCLUSIVE on design_gates alone, to the commit. The table has at most one row for each step of an issue, so
-- the delete and the check's read of it end at once.
--
-- A rollback is an image rollback.
set local lock_timeout = '3s';

-- squawk-ignore ban-drop-constraint
alter table public.design_gates drop constraint design_gates_step_check;

delete from public.design_gates where step = 'decisions';

-- squawk-ignore constraint-missing-not-valid
alter table public.design_gates add constraint design_gates_step_check
  check (step in ('criteria', 'spec'));
