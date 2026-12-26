-- pgmigrate:non-transactional
-- A changed pull request must find its rows of commit_holds without reading the rest.
create index concurrently if not exists commit_holds_merge
    on public.commit_holds (merge_sha);
