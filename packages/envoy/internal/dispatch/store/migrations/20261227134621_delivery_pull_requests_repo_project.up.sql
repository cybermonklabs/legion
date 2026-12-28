-- pgmigrate:non-transactional
-- Whether a hidden project names a repository must take one search of public.delivery_pull_requests, however many rows name it.
create index concurrently if not exists delivery_pull_requests_repo_project
    on public.delivery_pull_requests ((lower(repo)), (split_part(issue_key, '-', 1)))
    where issue_key is not null;
