CREATE TABLE IF NOT EXISTS events.artifact_version_rows (
    project LowCardinality(String),
    issue_key String,
    event_id UInt64,
    artifact_id String,
    name String,
    version UInt32,
    body String,
    body_stored UInt8,
    at DateTime64(3, 'UTC'),
    author String
) ENGINE = ReplicatedReplacingMergeTree(body_stored)
ORDER BY (project, issue_key, event_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.artifact_version_rows_mv TO events.artifact_version_rows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, event_id,
    JSONExtractString(payload, 'artifact_id') AS artifact_id,
    JSONExtractString(payload, 'name') AS name,
    toUInt32(JSONExtractUInt(payload, 'version', 'number')) AS version,
    JSONExtractString(payload, 'body') AS body,
    toUInt8(JSONHas(payload, 'body')) AS body_stored,
    ifNull(parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'version', 'created_at'), 3, 'UTC'), issued_at) AS at,
    concat(toString(actor_kind), ':', actor_id) AS author
FROM events.dispatch_events
WHERE type = 'artifact.version' AND NOT JSONHas(payload, 'version', 'mime');

INSERT INTO events.artifact_version_rows (project, issue_key, event_id, artifact_id, name, version, body, body_stored, at, author)
SELECT project, issue_key, event_id,
    JSONExtractString(payload, 'artifact_id'),
    JSONExtractString(payload, 'name'),
    toUInt32(JSONExtractUInt(payload, 'version', 'number')),
    JSONExtractString(payload, 'body'),
    toUInt8(JSONHas(payload, 'body')),
    ifNull(parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'version', 'created_at'), 3, 'UTC'), issued_at),
    concat(toString(actor_kind), ':', actor_id)
FROM events.dispatch_events
WHERE type = 'artifact.version' AND NOT JSONHas(payload, 'version', 'mime');

CREATE OR REPLACE VIEW events.artifact_versions
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, event_id, artifact_id, name, version, body, body_stored, at, author
FROM events.artifact_version_rows FINAL;

-- The rule stands in PREWHERE on the table, as in the raw lanes' public views
-- (20261227173000_public_views_prewhere): ClickHouse takes no PREWHERE on a view.
CREATE OR REPLACE VIEW events.artifact_versions_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, event_id, artifact_id, name, version, body, body_stored, at, author
FROM events.artifact_version_rows FINAL
PREWHERE project IN (SELECT project_key FROM events.public_projects);

GRANT ON CLUSTER events SELECT ON events.artifact_version_rows, SELECT ON events.artifact_versions TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.artifact_versions_public TO legion_reader, legion_dispatch_reader;
