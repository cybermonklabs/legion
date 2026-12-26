-- pgmigrate:non-transactional
drop index concurrently if exists public.issue_component_members_component;
