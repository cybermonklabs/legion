-- pgmigrate:non-transactional
-- A changed pull request must find its rows of branch_commits without reading the rest.
create index concurrently if not exists branch_commits_sha
    on public.branch_commits (sha);
