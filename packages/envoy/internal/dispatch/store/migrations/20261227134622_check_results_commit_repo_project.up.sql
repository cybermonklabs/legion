-- pgmigrate:non-transactional
-- Whether a hidden project names a repository must take one search of public.check_results, however many rows name it.
create index concurrently if not exists check_results_commit_repo_project
    on public.check_results ((lower(commit_repo)), (split_part(check_issue_key, '-', 1)))
    where commit_repo is not null;
