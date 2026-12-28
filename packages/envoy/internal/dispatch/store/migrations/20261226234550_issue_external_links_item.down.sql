-- pgmigrate:non-transactional
drop index concurrently if exists public.issue_external_links_item;
