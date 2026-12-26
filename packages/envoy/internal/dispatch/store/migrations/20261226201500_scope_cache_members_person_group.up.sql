-- pgmigrate:non-transactional
-- Person-to-group expansion resumes after a group name. The existing person-only index
-- cannot bound that ordered range. A concurrent build leaves old writers serving; an invalid
-- interrupted build is retried by the migration runner, and readers retain nothing until valid.
create index concurrently if not exists scope_cache_members_person_group
  on public.access_group_members(person,group_name);
