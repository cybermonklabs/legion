-- pgmigrate:non-transactional
-- A changed pull request must find its rows of merge_bot_merges without reading the rest.
create index concurrently if not exists merge_bot_merges_pull_requests
    on public.merge_bot_merges using gin ((jsonb_path_query_array(layers, '$[*].number')) jsonb_path_ops);
