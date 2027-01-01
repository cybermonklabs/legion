-- pgmigrate:non-transactional
-- Read each repository's latest merged pull requests with positive file counts for the size model.
create index concurrently if not exists delivery_pull_requests_size_history
    on public.delivery_pull_requests
        (lower(repo), merged_at desc, number desc, (changed_files is not null) desc, repo collate "C" desc)
    where created_at is not null and merged_at is not null and not partial
        and additions::bigint + deletions > 0 and changed_files > 0;
