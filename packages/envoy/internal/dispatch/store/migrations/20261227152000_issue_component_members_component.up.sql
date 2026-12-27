-- pgmigrate:non-transactional
-- A plain component key keeps the read of the issues that affect a component indexed under row security.
create index concurrently if not exists issue_component_members_component
    on public.issue_component_members (project_key, component_id);
