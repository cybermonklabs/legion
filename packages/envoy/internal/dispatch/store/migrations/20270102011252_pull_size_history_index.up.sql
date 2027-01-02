-- pgmigrate:non-transactional
-- Read each repository's latest merged pull requests with positive file counts for the size model.
create index concurrently if not exists pull_request_heads_size_history
    on public.pull_request_heads (
        coalesce(pull_repository_id, 0),
        (case when pull_repository_id > 0 then '' else lower(repo) end),
        merged_at desc, number desc)
    where state = 'merged' and merged_at is not null
        and file_counts is not null and file_counts_head_sha = head_sha
        and file_counts_base_ref = base_ref and pull_created_at is not null
        and file_counts[1] + file_counts[2] > 0 and file_counts[3] > 0;
