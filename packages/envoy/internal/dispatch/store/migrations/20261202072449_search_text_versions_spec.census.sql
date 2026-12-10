-- 20261202072449 creates search_text_versions_spec and server_process_keyword_spec_vectors, which
-- hold no row at this schema, and adds token, with the volatile default gen_random_uuid(), to
-- search_text_versions_fill, which holds the keyword fill's one cursor row or none: PostgreSQL
-- rewrites that row to give it a token, and no value it holds changes. No statement names
-- search_text_versions or server_processes, and no row is refused or has a value changed. It
-- cannot name the new tables, which do not exist when the census is taken.
select 0;
