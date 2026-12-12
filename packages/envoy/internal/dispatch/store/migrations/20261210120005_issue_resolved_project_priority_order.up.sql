-- pgmigrate:non-transactional
-- The index of issue_resolved for a page of GET /api/v2/issues of every project: the
-- project in byte order, as the project group orders its groups, then the priority, none last,
-- rank, creation time and key, as issue_resolved_priority_order. It serves sort=priority
-- group=project.
--
-- issue_key is in the database's collation and rank in byte order, as in
-- issue_resolved_priority_order: 20261210120004 says why, and what the six indexes of the copies
-- share (their expressions, the readiness test of their pages and their concurrent build).
create index concurrently if not exists issue_resolved_project_priority_order
    on issue_resolved ((project_key collate "C"), (coalesce(priority, 4)), rank, created_at, issue_key);
