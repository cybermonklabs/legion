-- pgmigrate:non-transactional
-- Find repositories with unread merged pull sizes by seeking to the next lower-case repository key.
create index concurrently if not exists delivery_pull_requests_size_unread
    on public.delivery_pull_requests (lower(repo))
    where created_at is not null and merged_at is not null and not partial
        and additions::bigint + deletions > 0 and changed_files is null;
