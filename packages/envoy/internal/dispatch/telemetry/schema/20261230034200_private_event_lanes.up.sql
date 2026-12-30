ALTER TABLE events.dispatch_events
    ADD COLUMN IF NOT EXISTS sent_visibility LowCardinality(String) DEFAULT '',
    ADD COLUMN IF NOT EXISTS sent_revision Nullable(UInt64) DEFAULT NULL;

ALTER TABLE events.dispatch_events_mv MODIFY QUERY
WITH JSONExtractString(body, 'payload') AS event
SELECT
    toUInt64OrZero(JSONExtractString(body, 'source_event_id')) AS event_id,
    JSONExtractString(event, 'type') AS type,
    JSONExtractString(event, 'project') AS project,
    JSONExtractString(event, 'issue_key') AS issue_key,
    JSONExtractString(event, 'artifact_id') AS artifact_id,
    JSONExtractString(event, 'actor', 'kind') AS actor_kind,
    JSONExtractString(event, 'actor', 'id') AS actor_id,
    fromUnixTimestamp64Milli(JSONExtractInt(body, 'issued_at'), 'UTC') AS issued_at,
    JSONExtractRaw(event, 'payload') AS payload,
    subject,
    JSONExtractString(event, 'project') AS project_key,
    if(project_key != '', '', multiIf(
        actor_kind = 'user' AND actor_id != '', concat('person:', lower(trimBoth(actor_id))),
        actor_kind = 'session' AND actor_id != '', concat('session:', actor_id),
        JSONExtractString(event, 'actor', 'owner') != '', concat('person:', lower(trimBoth(JSONExtractString(event, 'actor', 'owner')))),
        '')) AS owner,
    if(owner = '', emptyArrayString(), [owner]) AS parties,
    written_at,
    JSONExtractString(event, 'sent_visibility') AS sent_visibility,
    if(sent_visibility = '', NULL, JSONExtract(event, 'sent_revision', 'Nullable(UInt64)')) AS sent_revision
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND (startsWith(subject, 'notifications.dispatch.issue.')
        OR startsWith(subject, 'notifications.dispatch.document.')
        OR startsWith(subject, 'notifications.dispatch.project.')
        OR (match(project, '^[A-Z][A-Z0-9]{1,9}$')
            AND type != ''
            AND JSONExtractInt(event, 'id') = event_id
            AND ((match(issue_key, '^[A-Z][A-Z0-9]*-[0-9]+$')
                    AND subject = concat('private.', project, '.notifications.dispatch.issue.', project, '.', issue_key, '.', type))
                OR (issue_key = '' AND artifact_id = ''
                    AND subject = concat('private.', project, '.notifications.dispatch.project.', project, '.', type))
                OR (artifact_id != '' AND splitByChar('.', subject)[7] != ''
                    AND subject = concat('private.', project, '.notifications.dispatch.document.', project, '.', splitByChar('.', subject)[7], '.', type)))))
    AND JSONExtractString(body, 'source') = 'dispatch'
    AND event_id > 0;
