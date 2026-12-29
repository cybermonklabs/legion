-- pgmigrate:non-transactional
-- replaces: 20261205233000_events_issue_parent.up.sql sha256:7aa29df0ca2acdd173b269c32615198355edfd1121efe6a9d1afa8b269ae9bf4
-- replaces: 20261205233000_events_issue_parent.up.sql sha256:8197c50dcc2d7966ec43402c623d909cd1c7b376aa431e17bda158c3284531ce
-- Serves asof.IssuesNamingParent for the children read and issue progress count at a cut.
create index concurrently if not exists events_issue_parent
    on events ((payload->>'parent'), created_at)
    where type in ('issue.created', 'issue.updated', 'issue.closed') and payload->>'parent' is not null;
