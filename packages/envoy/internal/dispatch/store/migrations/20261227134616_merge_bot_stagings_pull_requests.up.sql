-- pgmigrate:non-transactional
-- A changed pull request must find its rows of merge_bot_stagings without reading the rest.
create index concurrently if not exists merge_bot_stagings_pull_requests
    on public.merge_bot_stagings using gin ((jsonb_path_query_array(members, '$[*].number') || jsonb_path_query_array(members, '$[*].lower')) jsonb_path_ops);
