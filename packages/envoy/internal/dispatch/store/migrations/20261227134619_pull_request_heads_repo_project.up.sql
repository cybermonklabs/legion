-- pgmigrate:non-transactional
-- Whether a hidden project names a repository must take one search of public.pull_request_heads, however many rows name it.
create index concurrently if not exists pull_request_heads_repo_project
    on public.pull_request_heads ((lower(repo)), (split_part(issue_key, '-', 1)))
    where issue_key is not null;
