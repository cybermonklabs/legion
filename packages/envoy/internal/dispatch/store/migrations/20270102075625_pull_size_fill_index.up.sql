-- pgmigrate:non-transactional
-- Read the latest merged pull requests when choosing which unread sizes to fill.
create index concurrently if not exists pull_request_heads_size_fill
    on public.pull_request_heads (lower(repo), merged_at desc, number desc)
    where state = 'merged' and merged_at is not null
        and ((file_counts is not null and file_counts_head_sha = head_sha
            and file_counts_base_ref = base_ref and pull_created_at is not null
            and file_counts[1] + file_counts[2] > 0 and file_counts[3] > 0)
        or (file_counts is not null and file_counts_head_sha = head_sha
            and file_counts_base_ref = base_ref and pull_created_at is not null) is not true);
