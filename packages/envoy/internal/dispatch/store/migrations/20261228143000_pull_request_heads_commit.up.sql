-- pgmigrate:non-transactional
-- A policy keeps lower(repo) out of a request's search, so a request finds a head by its commit alone. Without this index
-- it searches pull_request_heads_repo_head once for each repository.
create index concurrently if not exists pull_request_heads_commit
    on public.pull_request_heads (head_sha);
