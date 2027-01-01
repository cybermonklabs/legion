-- 20270101051003_drop_project_role_holder_marks.up.sql
--
-- The table points to projects, so its drop takes ACCESS EXCLUSIVE on projects too, for a catalog-only change. nowait
-- asks for both at once: no read or write of a project queues behind this migration, and the runner tries again where
-- another transaction holds either.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
lock table public.projects, public.project_role_holder_marks in access exclusive mode nowait;
-- legion-envoy-v42.3.0 stopped using project_role_holder_marks.
-- squawk-ignore ban-drop-table
drop table public.project_role_holder_marks;
