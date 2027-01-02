-- 20270101052002_design_gates_step_check.up.sql
--
-- design_gates_step_check admits the steps criteria and spec, and no longer the removed step decisions. Every build that
-- can serve beside this one drops that step from a daemon's list of gates before it writes the list, and reads past a
-- stored row of it, so such a row goes here. Production held none of 2,333 on 1 January 2027.
--
-- Locks: ACCESS EXCLUSIVE on design_gates alone, to the commit. The table has at most one row for each step of an issue, so
-- the delete and the check's read of it end at once. Each later read and write of design_gates waits behind the request
-- for this lock, so after half a second this migration gives up, having applied nothing, and the runner tries it again.
--
-- A rollback is an image rollback.
set local lock_timeout = '500ms';

-- squawk-ignore ban-drop-constraint
alter table public.design_gates drop constraint design_gates_step_check;

delete from public.design_gates where step = 'decisions';

-- squawk-ignore constraint-missing-not-valid
alter table public.design_gates add constraint design_gates_step_check
  check (step in ('criteria', 'spec'));
