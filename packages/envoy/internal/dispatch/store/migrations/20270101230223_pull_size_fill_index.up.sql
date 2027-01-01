-- pgmigrate:non-transactional
-- Read the latest merged pull requests when choosing which unread sizes to fill.
create index concurrently if not exists delivery_pull_requests_size_fill
    on public.delivery_pull_requests
        (lower(repo), merged_at desc, number desc, (changed_files is not null) desc, repo collate "C" desc)
    where created_at is not null and merged_at is not null and not partial
        and additions::bigint + deletions > 0 and (changed_files is null or changed_files > 0);
