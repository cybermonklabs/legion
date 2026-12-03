-- pgmigrate:non-transactional
-- 20261203094526_issues_last_event_id_index.up.sql: partial index on issues (last_event_id, key)
-- where last_event_id is not null, built concurrently (INFRA-7548).
--
-- Serves GET /api/v2/issues?changed_after= in (last_event_id, key) order without scanning issues
-- that have no event or issues outside the cursor window. Built concurrently outside a transaction
-- so ordinary reads and writes of issues do not wait on the build (SHARE UPDATE EXCLUSIVE).
create index concurrently if not exists issues_last_event_id
  on issues (last_event_id, key)
  where last_event_id is not null;
