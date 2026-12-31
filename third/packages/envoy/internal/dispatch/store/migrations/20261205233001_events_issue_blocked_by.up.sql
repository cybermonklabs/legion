-- pgmigrate:non-transactional
-- replaces: 20261205233001_events_issue_blocked_by.up.sql sha256:e975f0129cd9d5b3a0ddd4be25c7fe0f755fafcf1099437016d0ca4914493e89
-- replaces: 20261205233001_events_issue_blocked_by.up.sql sha256:739b7ae42f6507b4f6b293718aa2868fe5011e02987247051410b03c109463f1
-- Serves asof.IssuesNamingBlocker, which finds candidate issues that name a blocker at a cut.
create index concurrently if not exists events_issue_blocked_by
    on events using gin ((payload->'blocked_by') jsonb_path_ops) with (fastupdate = off)
    where type in ('issue.created', 'issue.updated', 'issue.closed');
