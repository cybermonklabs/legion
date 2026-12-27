-- pgmigrate:non-transactional
-- A changed pull request must find its rows of commit_holds without reading the rest.
create index concurrently if not exists commit_holds_commit
    on public.commit_holds (commit_sha);
