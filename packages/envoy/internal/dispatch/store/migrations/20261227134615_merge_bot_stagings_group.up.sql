-- pgmigrate:non-transactional
-- A changed pull request must find its rows of merge_bot_stagings without reading the rest.
create index concurrently if not exists merge_bot_stagings_group
    on public.merge_bot_stagings (group_id);
