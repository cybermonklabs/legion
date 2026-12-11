-- pgmigrate:non-transactional
-- New whole-issue events carry needs. Historical events retain their original blocked_by
-- payloads and index; the cut's candidate read probes either spelling in those immutable rows.
-- Match asof.IssueStateTypes exactly. Build outside a transaction so ordinary event writes
-- continue while PostgreSQL scans the existing log.
create index concurrently if not exists events_issue_needs
    on events using gin ((payload->'needs') jsonb_path_ops) with (fastupdate = off)
    where type in ('issue.created', 'issue.updated', 'issue.closed');
