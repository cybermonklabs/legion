-- pgmigrate:non-transactional
-- replaces: 20261120004315_events_issue_state.up.sql sha256:327eda6c7e4a4d496d5ae85a4498d22bbfcdc399c610a8ea51b45a4338293b53
-- replaces: 20261120004315_events_issue_state.up.sql sha256:08591105c523c4c81b37a76c30f9966f27090dc0fdebe92150f84c333cac97a2
-- replaces: 20261120004315_events_issue_state.up.sql sha256:547ba98f4499a0c75f6d546c83f1174abfe9cc60c4b43dadfb4e7a2758004833
-- 20261120004315_events_issue_state.up.sql: the index on events through which a read at a cut
-- finds the state of each issue, built concurrently.
create index concurrently if not exists events_issue_state
    on events (issue_key, seq desc) include (created_at)
    where type in ('issue.created', 'issue.updated', 'issue.closed');
