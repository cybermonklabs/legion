-- pgmigrate:non-transactional
-- 20261203094527_issues_project_last_event_id_index.up.sql: partial index on issues
-- (project_key, last_event_id, key) where last_event_id is not null, built concurrently
-- (INFRA-7548).
--
-- Serves project-scoped changed_after reads (GET /api/v2/projects/{key}/issues?changed_after= and
-- GET /api/v2/issues?project=...&changed_after=) in (last_event_id, key) order without scanning
-- other projects or issues with no event. Built concurrently outside a transaction so ordinary
-- reads and writes of issues do not wait on the build (SHARE UPDATE EXCLUSIVE).
create index concurrently if not exists issues_project_last_event_id
  on issues (project_key, last_event_id, key)
  where last_event_id is not null;
