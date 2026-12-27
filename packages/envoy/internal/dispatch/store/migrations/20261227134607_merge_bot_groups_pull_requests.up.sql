-- pgmigrate:non-transactional
-- A changed pull request must find its rows of merge_bot_groups without reading the rest.
create index concurrently if not exists merge_bot_groups_pull_requests
    on public.merge_bot_groups using gin ((jsonb_path_query_array(members, '$[*].number') || jsonb_path_query_array(members, '$[*].lower') || jsonb_path_query_array(left_out, '$[*].number') || jsonb_path_query_array(left_out, '$[*].behind') || jsonb_path_query_array(verdicts, '$[*].number')) jsonb_path_ops);
