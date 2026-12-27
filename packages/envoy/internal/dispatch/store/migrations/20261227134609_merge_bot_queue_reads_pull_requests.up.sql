-- pgmigrate:non-transactional
-- A changed pull request must find its rows of merge_bot_queue_reads without reading the rest.
create index concurrently if not exists merge_bot_queue_reads_pull_requests
    on public.merge_bot_queue_reads using gin ((jsonb_path_query_array(groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(entries, '[]'::jsonb), '$[*].number')) jsonb_path_ops);
