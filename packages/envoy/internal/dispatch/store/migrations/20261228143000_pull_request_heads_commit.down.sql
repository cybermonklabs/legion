-- pgmigrate:non-transactional
-- Without this index a request finds a head by its commit with one search for each repository.
drop index concurrently if exists public.pull_request_heads_commit;
