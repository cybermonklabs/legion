CREATE OR REPLACE VIEW events.artifact_versions
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, event_id, kept.1 AS artifact_id, kept.2 AS name, kept.3 AS version, kept.4 AS body,
    kept.5 AS body_stored, kept.6 AS at, kept.7 AS author
FROM (
    SELECT project, issue_key, event_id,
        argMax(CAST((JSONExtractString(payload, 'artifact_id'), JSONExtractString(payload, 'name'),
                toUInt32(JSONExtractUInt(payload, 'version', 'number')), JSONExtractString(payload, 'body'),
                toUInt8(JSONHas(payload, 'body')),
                ifNull(parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'version', 'created_at'), 3, 'UTC'), issued_at),
                concat(toString(actor_kind), ':', actor_id))
            AS Tuple(String, String, UInt32, String, UInt8, DateTime64(3, 'UTC'), String)),
            JSONHas(payload, 'body')) AS kept
    FROM events.dispatch_events
    WHERE type = 'artifact.version' AND NOT JSONHas(payload, 'version', 'mime')
    GROUP BY project, issue_key, event_id
);

CREATE OR REPLACE VIEW events.artifact_versions_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.artifact_versions
WHERE project IN (SELECT project_key FROM events.public_projects);

GRANT ON CLUSTER events SELECT ON events.artifact_versions TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.artifact_versions_public TO legion_reader, legion_dispatch_reader;
