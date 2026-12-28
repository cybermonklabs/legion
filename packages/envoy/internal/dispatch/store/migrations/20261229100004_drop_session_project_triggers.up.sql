-- 20261229100004_drop_session_project_triggers.up.sql
--
-- Drops the three triggers on projects that write session_projects and session_reached_projects, so that the
-- migration that drops those tables does not need projects. Requests read projects all the time, so this locks
-- it and no other existing table.
--
-- A pair that a write records between 20261229100003 and this one is not copied and need not be: it is later than
-- 20261225202759_historical_session_restrictions, so it records only that a person lost access, which no rule reads.
set local lock_timeout = '3s';

drop trigger projects_made_private_reached on public.projects;
drop trigger projects_session_projects_swept on public.projects;
drop trigger projects_owner_changed_reached on public.projects;
