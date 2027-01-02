-- pgmigrate:non-transactional
-- Find a merge that GitHub reported under a different name for the same repository and pull request.
create index concurrently if not exists pull_request_heads_size_merged_identity
    on public.pull_request_heads (pull_repository_id, pull_request_id)
    where state = 'merged' and pull_repository_id > 0 and pull_request_id > 0;
