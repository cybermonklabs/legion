-- The projects that are not public. The server's access checks ask for each request whether there is one, and so do the
-- row policies and each search coverage report (dispatch_privacy_active). In the usual case the index answers that from
-- no row. Its condition is written as that function writes it, since PostgreSQL uses it only for the same words.
--
-- The build holds back each write to projects, for a moment: the table has one row for each project.
set local lock_timeout = '500ms';
-- squawk-ignore require-concurrent-index-creation
create index projects_not_public
    on public.projects (key) where visibility is distinct from 'public';
