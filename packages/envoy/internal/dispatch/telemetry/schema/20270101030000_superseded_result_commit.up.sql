CREATE OR REPLACE VIEW events.dispatch_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_events
PREWHERE project_key IN (SELECT project_key FROM events.public_projects)
    AND (type NOT IN ('result.recorded', 'result.retracted') OR JSONExtractString(payload, 'issue') = ''
        OR splitByChar('-', JSONExtractString(payload, 'issue'))[1] IN (SELECT project_key FROM events.public_projects))
    AND (type NOT IN ('issue.updated', 'issue.closed') OR JSONExtractString(payload, 'cause', 'kind') != 'status'
        OR splitByChar('-', JSONExtractString(payload, 'cause', 'issue'))[1] IN (SELECT project_key FROM events.public_projects))
    AND (type != 'result.superseded' OR JSONExtractString(payload, 'commit_sha') = '');
