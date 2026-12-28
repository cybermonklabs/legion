-- pgmigrate:non-transactional
-- The projects that are not public. Each request's transaction and each search coverage report first asks whether there
-- is one, and in the usual case the index answers that from no row. Its condition is written as
-- dispatch_role_for_build and dispatch_privacy_active write theirs, since PostgreSQL uses it only for the same words.
create index concurrently if not exists projects_not_public
    on public.projects (key) where visibility is distinct from 'public';
