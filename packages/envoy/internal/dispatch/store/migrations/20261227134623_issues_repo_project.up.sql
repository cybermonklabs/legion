-- pgmigrate:non-transactional
-- Whether a hidden project names a repository must take one search of public.issues, however many rows name it.
create index concurrently if not exists issues_repo_project
    on public.issues ((lower(repo)), (project_key))
    where repo is not null;
