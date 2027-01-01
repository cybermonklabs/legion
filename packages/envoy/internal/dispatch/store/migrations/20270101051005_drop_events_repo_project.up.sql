-- pgmigrate:non-transactional
-- 20270101051005_drop_events_repo_project.up.sql: no query reads the changes of repository mappings by their time.
drop index concurrently if exists events_repo_project;
