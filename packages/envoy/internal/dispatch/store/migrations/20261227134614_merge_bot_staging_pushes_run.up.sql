-- pgmigrate:non-transactional
-- A changed pull request must find its rows of merge_bot_staging_pushes without reading the rest.
create index concurrently if not exists merge_bot_staging_pushes_run
    on public.merge_bot_staging_pushes (run);
