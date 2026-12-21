-- Dispatch history is written separately from the live reader. The read view prefers any live
-- copy of an event id, even where its project, subject, payload or written_at differs from history.

-- Candidate discovery needs the history rows by issue, but not their payloads.
-- Materialize old parts too; the history table may already hold rows at this migration.
ALTER TABLE events.dispatch_events_history MODIFY SETTING deduplicate_merge_projection_mode = 'rebuild';
ALTER TABLE events.dispatch_events_history ADD PROJECTION IF NOT EXISTS by_issue
    (SELECT project, issue_key, issued_at, event_id ORDER BY project, issue_key, issued_at, event_id);
ALTER TABLE events.dispatch_events_history MATERIALIZE PROJECTION by_issue SETTINGS mutations_sync = 2;

CREATE VIEW IF NOT EXISTS events.dispatch_events_all
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM (
    SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at, toUInt8(1) AS live_priority
    FROM events.dispatch_events FINAL
    UNION ALL
    SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at, toUInt8(0) AS live_priority
    FROM events.dispatch_events_history FINAL
)
ORDER BY event_id, live_priority DESC, project, issue_key, written_at DESC, subject
LIMIT 1 BY event_id;

-- Discover candidate IDs by issue, then choose between every live and history copy of those IDs.
-- The requested issue and time are applied again only after the global live-first choice.
CREATE VIEW IF NOT EXISTS events.dispatch_events_for_issue
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH candidates AS (
    SELECT event_id FROM events.dispatch_events
    WHERE project = {project:String} AND issue_key = {issue_key:String}
    UNION DISTINCT
    SELECT event_id FROM events.dispatch_events_history
    WHERE project = {project:String} AND issue_key = {issue_key:String}
)
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM (
    SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at, live_priority
    FROM (
        SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at, toUInt8(1) AS live_priority
        FROM events.dispatch_events FINAL PREWHERE event_id IN (SELECT event_id FROM candidates)
        UNION ALL
        SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at, toUInt8(0) AS live_priority
        FROM events.dispatch_events_history FINAL PREWHERE event_id IN (SELECT event_id FROM candidates)
    )
    ORDER BY event_id, live_priority DESC, project, issue_key, written_at DESC, subject
    LIMIT 1 BY event_id
)
WHERE project = {project:String} AND issue_key = {issue_key:String}
    AND issued_at >= {since:DateTime64(3, 'UTC')} AND issued_at < {until:DateTime64(3, 'UTC')};

CREATE VIEW IF NOT EXISTS events.dispatch_events_for_issue_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_events_for_issue(project = {project:String}, issue_key = {issue_key:String},
    since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project_key IN (SELECT project_key FROM events.public_projects);


CREATE OR REPLACE VIEW events.dispatch_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_events_all
WHERE project_key IN (SELECT project_key FROM events.public_projects);

-- Freshness measures live ingestion, not rows written by the history fill.
CREATE OR REPLACE VIEW events.bus_freshness
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT stream, lane, toDateTime(toStartOfMinute(written_at), 'UTC') AS minute,
       count() AS row_count, max(written_at) AS newest_written_at
FROM (
    SELECT 'ENVOY_NOTIFICATIONS' AS stream, 'dispatch' AS lane, written_at
    FROM events.dispatch_events WHERE project_key IN (SELECT project_key FROM events.public_projects)
    UNION ALL
    SELECT 'ENVOY_NOTIFICATIONS' AS stream, 'dispatch' AS lane, written_at FROM events.dispatch_records_public
    UNION ALL
    SELECT 'ENVOY_NOTIFICATIONS' AS stream, 'legion' AS lane, written_at FROM events.legion_state_events_public
    UNION ALL
    SELECT 'ENVOY_NOTIFICATIONS' AS stream, 'legion' AS lane, written_at FROM events.legion_worker_events_public
    UNION ALL
    SELECT 'ENVOY_NOTIFICATIONS' AS stream, 'github' AS lane, written_at FROM events.github_deliveries_public
    UNION ALL
    SELECT 'ENVOY_NOTIFICATIONS' AS stream, 'envoy' AS lane, written_at FROM events.envoy_delivery_ends_public
    UNION ALL
    SELECT 'ENVOY_CI_EVENTS' AS stream, 'ci' AS lane, written_at FROM events.ci_jobs_public
    UNION ALL
    SELECT 'ENVOY_CI_EVENTS' AS stream, 'ci' AS lane, written_at FROM events.ci_runs_public
    UNION ALL
    SELECT 'ENVOY_CI_EVENTS' AS stream, 'ci' AS lane, written_at FROM events.ci_markers_public
)
GROUP BY stream, lane, minute;

GRANT ON CLUSTER events SELECT ON events.dispatch_events_all TO legion_dispatch_reader;
GRANT ON CLUSTER events SELECT ON events.dispatch_events_for_issue TO legion_dispatch_reader;
GRANT ON CLUSTER events SELECT ON events.dispatch_events_for_issue_public TO legion_reader, legion_dispatch_reader;
GRANT ON CLUSTER events SELECT ON events.dispatch_events_public TO legion_reader, legion_dispatch_reader;
GRANT ON CLUSTER events SELECT ON events.bus_freshness TO legion_reader, legion_dispatch_reader;
