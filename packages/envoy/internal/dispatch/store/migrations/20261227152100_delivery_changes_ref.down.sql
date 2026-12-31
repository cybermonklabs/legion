-- pgmigrate:non-transactional
-- Without this index the propagation reads the whole change log for each changed run or pull request.
drop index concurrently if exists public.delivery_changes_ref;
