-- pgmigrate:non-transactional
-- A changed pull request must find its rows of merge_bot_run_causes without reading the rest.
create index concurrently if not exists merge_bot_run_causes_group_sha
    on public.merge_bot_run_causes (group_sha);
