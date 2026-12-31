-- pgmigrate:non-transactional
-- replaces: 20261120140002_events_issue_activity.up.sql sha256:20ad66f0847a6d2ae691663d3fe5e4772bd31c0bf06a015a2db12ed7b3efa80d
-- replaces: 20261120140002_events_issue_activity.up.sql sha256:11e9359e5d99eb66de216aea3fee724325e3717ce88681fa1cbc00bee17aea88
-- replaces: 20261120140002_events_issue_activity.up.sql sha256:c755b98117037d7afd14c99dbbcf115fd8d2e86f621e7fbe40588cd885f5aa85
-- 20261120140002_events_issue_activity.up.sql: the index on events through which a read at a cut
-- finds when each issue last changed, built concurrently.
create index concurrently if not exists events_issue_activity
    on events (issue_key, created_at) include (seq)
    where type not in ('issue.created', 'issue.updated', 'issue.closed') and issue_key is not null;
