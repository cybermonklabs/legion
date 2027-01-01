-- pgmigrate:non-transactional
-- PostgreSQL accepts a foreign key on an issue and its project only where a unique index covers exactly
-- these two columns, and the primary key of issues is key alone. It accepts them in either order. With
-- key first, PostgreSQL would read every issue by its key through this wider index and not through
-- issues_pkey.
--
-- No migration may add such a foreign key: where issues is large, the background job builds this index
-- after the run. A task of the store adds the keys, once the catalog reads the index valid.
--
-- The index refuses no write: key is unique by itself, so no two rows can hold the same pair.
create unique index concurrently if not exists issues_project_and_key
    on public.issues (project_key, key);
