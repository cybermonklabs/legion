-- 20261229100005_drop_project_access_trigger.up.sql
--
-- Drops the trigger on project_access that writes session_reached_projects. It would make the removal
-- of a grant fail once 20261229100006_drop_session_tables has dropped that table. Requests read
-- project_access all the time, so this locks it and no other existing table.
--
-- The pair that a later removal no longer records is one that no rule reads
-- (20261229100003_session_restrictions_kept).
set local lock_timeout = '3s';

drop trigger project_access_grant_removed_reached on public.project_access;
drop function public.record_project_grant_removed();
