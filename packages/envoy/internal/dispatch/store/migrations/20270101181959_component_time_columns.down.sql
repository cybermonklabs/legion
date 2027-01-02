-- 20270101181959_component_time_columns.down.sql: the way back from the migration of the same version. Run it after
-- 20270101182001_components_hold_their_facts.down.sql, once no process serves a build that reads the three columns.
set local lock_timeout = '500ms';

alter table public.components drop column made_at, drop column changed_at, drop column digest;

delete from schema_migrations where version = 20270101181959;
