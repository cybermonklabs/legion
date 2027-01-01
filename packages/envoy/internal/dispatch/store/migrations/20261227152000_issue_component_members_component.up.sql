-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- A plain component key keeps the read of the issues that affect a component indexed under row security.
-- squawk-ignore require-concurrent-index-creation
create index issue_component_members_component
    on public.issue_component_members (project_key, component_id);
