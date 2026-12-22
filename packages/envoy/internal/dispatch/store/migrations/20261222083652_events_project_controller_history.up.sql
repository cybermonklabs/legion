-- pgmigrate:non-transactional
-- The outbox checks past controller bindings after a role or binding ends.
-- Index only binding changes so the read does not walk the project's feed events.
create index concurrently if not exists events_project_controller_history
    on events (project_key)
    where type = 'project.controller_changed';
