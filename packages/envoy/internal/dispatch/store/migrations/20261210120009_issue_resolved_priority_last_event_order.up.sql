-- pgmigrate:non-transactional
-- The index of issue_resolved for a page of GET /api/v2/issues of every project: the
-- priority, none last, then the copy of the issue's newest event id newest first, 0 for none, and
-- the key in byte order newest first. It serves sort=-updated group=priority.
--
-- 20261210120004 says what the six indexes of the copies share (their expressions, the readiness
-- test of their pages and their concurrent build).
create index concurrently if not exists issue_resolved_priority_last_event_order
    on issue_resolved ((coalesce(priority, 4)), (coalesce(last_event_id, 0)) desc, issue_key collate "C" desc);
