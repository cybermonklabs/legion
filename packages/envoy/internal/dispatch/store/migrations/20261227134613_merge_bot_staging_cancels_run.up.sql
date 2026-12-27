-- pgmigrate:non-transactional
-- A changed pull request must find its rows of merge_bot_staging_cancels without reading the rest.
create index concurrently if not exists merge_bot_staging_cancels_run
    on public.merge_bot_staging_cancels (run);
