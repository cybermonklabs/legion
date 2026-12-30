-- The projects that are not public. Each request's transaction and each search coverage report first asks whether there
-- is one, and in the usual case the index answers that from no row. Its condition is written as
-- dispatch_role_for_build and dispatch_privacy_active write theirs, since PostgreSQL uses it only for the same words.
--
-- The build holds back each write to projects, for a moment: the table has one row for each project.
set local lock_timeout = '500ms';
-- squawk-ignore require-concurrent-index-creation
create index projects_not_public
    on public.projects (key) where visibility is distinct from 'public';
