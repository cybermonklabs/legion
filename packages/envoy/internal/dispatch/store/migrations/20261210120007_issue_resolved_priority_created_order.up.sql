-- pgmigrate:non-transactional
-- The index of issue_resolved for a page of GET /api/v2/issues of every project: the
-- priority, none last, then creation time and key, newest first, the key in byte order as every
-- creation order breaks its tie (issueKeyByteOrder). It serves sort=-created group=priority, whose
-- group ascends and whose sort descends.
--
-- 20261210120004 says what the six indexes of the copies share (their expressions, the readiness
-- test of their pages and their concurrent build).
create index concurrently if not exists issue_resolved_priority_created_order
    on issue_resolved ((coalesce(priority, 4)), created_at desc, issue_key collate "C" desc);
