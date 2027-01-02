-- 20270102073000_drop_projects_made_private_trigger.up.sql: the trigger calls a function that does nothing since
-- 20270101080200, so no write changes with it.
--
-- drop trigger takes ACCESS EXCLUSIVE on projects, which every request reads, for a change of the catalog alone. Open
-- transactions can delay that lock and queue later readers and writers behind it, so the wait ends after 500 ms and the
-- runner tries again. The table that the function read goes in a file of its own, so that this one locks projects alone.
--
-- No .down.sql: no release at or above the rollback floor needs the trigger.
set local lock_timeout = '500ms';
drop trigger projects_made_private_reached on public.projects;
-- squawk-ignore ban-drop-function
drop function public.record_project_made_private();
