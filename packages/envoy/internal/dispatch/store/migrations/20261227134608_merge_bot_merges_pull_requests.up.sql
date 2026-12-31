-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- A changed pull request must find its rows of merge_bot_merges without reading the rest.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_merges_pull_requests
    on public.merge_bot_merges using gin ((jsonb_path_query_array(layers, '$[*].number')) jsonb_path_ops);
