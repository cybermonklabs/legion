-- pgmigrate:non-transactional
-- The private projects. Each search coverage report first asks whether there is one, and in the usual
-- case the index answers that from no row.
create index concurrently if not exists projects_private
    on public.projects (key) where visibility = 'private';
