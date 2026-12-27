CREATE OR REPLACE VIEW events.dispatch_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH public_result_ids AS (
    SELECT JSONExtractString(payload, 'result_id') AS result_id
    FROM events.dispatch_events
    WHERE type = 'result.recorded' AND result_id != ''
    GROUP BY result_id
    HAVING countIf(project_key NOT IN (SELECT project_key FROM events.public_projects)
        OR if(JSONExtractString(payload, 'issue') = '', project_key,
            splitByChar('-', JSONExtractString(payload, 'issue'))[1]) NOT IN (SELECT project_key FROM events.public_projects)) = 0
)
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_events
WHERE project_key IN (SELECT project_key FROM events.public_projects)
    AND (type NOT IN ('result.recorded', 'result.retracted') OR JSONExtractString(payload, 'issue') = ''
        OR splitByChar('-', JSONExtractString(payload, 'issue'))[1] IN (SELECT project_key FROM events.public_projects))
    AND (type != 'result.superseded' OR (
        JSONExtractString(payload, 'result_id') IN (SELECT result_id FROM public_result_ids)
        AND JSONExtractString(payload, 'supersedes') IN (SELECT result_id FROM public_result_ids)));

CREATE OR REPLACE VIEW events.issue_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_events
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (source != 'github' OR ((SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
        AND repository NOT IN (SELECT repository FROM events.private_repositories)))
    AND (source != 'dispatch' OR kind NOT IN ('result.recorded', 'result.retracted')
        OR ref NOT IN (SELECT toString(event_id) FROM events.issue_facts
            WHERE type IN ('result.recorded', 'result.retracted')
                AND splitByChar('-', result_issue)[1] NOT IN (SELECT project_key FROM events.public_projects)))
    AND (source != 'dispatch' OR kind != 'result.superseded'
        OR ref IN (SELECT toString(event_id) FROM events.dispatch_events_public WHERE type = 'result.superseded'));
