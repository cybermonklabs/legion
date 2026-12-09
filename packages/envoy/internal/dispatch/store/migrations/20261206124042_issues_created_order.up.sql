-- pgmigrate:non-transactional
-- The index for an issue list ordered by creation time, then key, newest first. The key makes
-- the order total when issues share a creation timestamp, and is in byte order (collate "C"),
-- whatever the database's collation, as the list's creation orders compare it
-- (issueListOrdering.fields, internal/dispatch/api/issue_queries.go): the planner reads an index
-- in an order only where each of its columns is in the order's own collation. Its reverse scan
-- serves the exact reverse order. No index column is one the event append updates, so this index
-- does not prevent that update from being heap-only.
--
-- It is built concurrently because every issue write updates issues: a plain build holds SHARE
-- while it scans the table and blocks ordinary writes. A concurrent build takes SHARE UPDATE
-- EXCLUSIVE, which no ordinary read or write waits on. A failed build leaves an INVALID index of
-- this name, which the runner drops with DROP INDEX CONCURRENTLY and builds again on its next
-- attempt or boot. No constraint depends on this index.
create index concurrently if not exists issues_created_order
    on issues (created_at desc, key collate "C" desc);
