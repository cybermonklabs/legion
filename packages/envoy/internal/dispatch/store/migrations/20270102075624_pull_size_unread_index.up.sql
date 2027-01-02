-- pgmigrate:non-transactional
-- Find repositories with unread merged pull sizes by seeking to the next lower-case repository key.
create index concurrently if not exists pull_request_heads_size_unread
    on public.pull_request_heads (lower(repo))
    where state = 'merged' and merged_at is not null
        and (file_counts is not null and file_counts_head_sha = head_sha
            and file_counts_base_ref = base_ref and pull_created_at is not null) is not true
        and pull_repository_id > 0 and pull_request_id > 0;
