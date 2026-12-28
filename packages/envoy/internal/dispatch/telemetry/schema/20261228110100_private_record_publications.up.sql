CREATE TABLE IF NOT EXISTS events.dispatch_record_publications (
    project String,
    project_key String,
    issue_key String,
    event_id UInt64,
    type String,
    subject String
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, event_id, type, subject)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE OR REPLACE VIEW events.dispatch_records_public_eligible
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_records
PREWHERE startsWith(subject, 'notifications.dispatch.record.')
    OR (project_key = project
        AND match(project, '^[A-Z][A-Z0-9]{1,9}$')
        AND match(issue_key, '^[A-Z][A-Z0-9]*-[0-9]+$')
        AND type IN ('plan.recorded', 'step.recorded')
        AND subject = concat('private.', project, '.notifications.dispatch.record.', project, '.', issue_key, '.', type)
        AND (project, project_key, issue_key, event_id, type, subject) IN (
            SELECT project, project_key, issue_key, event_id, type, subject FROM events.dispatch_record_publications));

CREATE OR REPLACE VIEW events.dispatch_records_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_records
PREWHERE project_key IN (SELECT project_key FROM events.public_projects)
    AND (startsWith(subject, 'notifications.dispatch.record.')
        OR (project_key = project
            AND match(project, '^[A-Z][A-Z0-9]{1,9}$')
            AND match(issue_key, '^[A-Z][A-Z0-9]*-[0-9]+$')
            AND type IN ('plan.recorded', 'step.recorded')
            AND subject = concat('private.', project, '.notifications.dispatch.record.', project, '.', issue_key, '.', type)
            AND (project, project_key, issue_key, event_id, type, subject) IN (
                SELECT project, project_key, issue_key, event_id, type, subject FROM events.dispatch_record_publications)));
