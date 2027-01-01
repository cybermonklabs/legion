-- 20270101142003_drop_project_role_holder_marks.up.sql
--
-- The table points to projects, so its drop takes ACCESS EXCLUSIVE on projects too, for a catalog-only change. At each
-- try the migration first waits half a second at most for projects alone, and then does not wait for the table that goes. So a
-- read or write of a project queues behind it for half a second at most, and the runner tries again where another transaction
-- holds either.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.projects in access exclusive mode;
lock table public.project_role_holder_marks in access exclusive mode nowait;
-- legion-envoy-v42.3.0 stopped using project_role_holder_marks.
-- squawk-ignore ban-drop-table
drop table public.project_role_holder_marks;
