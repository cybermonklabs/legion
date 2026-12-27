-- pgmigrate:non-transactional
-- A changed pull request must find its rows of deploys without reading the rest.
create index concurrently if not exists deploys_commit
    on public.deploys (commit_sha);
