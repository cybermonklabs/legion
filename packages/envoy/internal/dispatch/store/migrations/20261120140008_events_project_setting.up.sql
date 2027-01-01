-- pgmigrate:non-transactional
-- replaces: 20261120140008_events_project_setting.up.sql sha256:3b14b83e3355495ce1aab21f0db847e4dac98ea9bd27e90eb5aca1c530d3c0f6
-- replaces: 20261120140008_events_project_setting.up.sql sha256:bc9752d9bc182d746f1d8cda6ac018dc6ded5e1312144b5da89eb3a5a354fb0f
-- replaces: 20261120140008_events_project_setting.up.sql sha256:3fe1a3ce8e444384b304ef3bcdb8fd4d039048b3500bc723ed1952ae179c2856
-- 20261120140008_events_project_setting.up.sql: the index on events through which a read at a
-- cut finds the settings of each project, built concurrently.
create index concurrently if not exists events_project_setting
    on events (project_key, seq desc) include (created_at)
    where type in ('project.created', 'project.updated', 'settings.project_default_assignee.updated');
