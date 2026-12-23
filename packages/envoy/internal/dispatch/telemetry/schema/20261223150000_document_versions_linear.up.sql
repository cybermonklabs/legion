-- events.document_versions in linear time and memory (INFRA-979 row 54, R7's plan and spec versions per
-- issue; the speed bar of 2026-12-23 04:07Z: one issue in under 100 ms, one project in under 1 s).
-- 20261222063651_versions_prompts_blockers gathered each issue's events into one array and worked out
-- each event's document with has() over three arrays of the issue's document ids, the ids created, of
-- the spec and of the plan, inside a lambda over the issue's events. ClickHouse 26.8 runs such a
-- lambda over a copy of each captured array for each element, so an issue cost the product of its
-- events and its documents. Once runbook section 8 filled the document columns of the stored events
-- (14:17Z), project INFRA's issues INFRA-7443 and INFRA-7445, whose sessions upload 9,805 and 8,970
-- documents of no role, made one project read of events.document_versions_public take 7.47 s and
-- 18.0 GB as ts_team (125 ms and 87 MB before the fill).
--
-- The view now works each document out once, by grouping: the events of each issue and document id,
-- whether any of them created the document or names it the spec or the plan, and each event's
-- document from those three flags, its type and its name, as before; then each version once, the
-- first event that names it in the order Dispatch wrote them (issued_at, then event_id), as before.
-- No lambda captures an array, so a read costs the issue's events once. Each grouping keeps project
-- and issue_key, so a reader's filter on them still reaches events.issue_facts by its sort key. Its
-- name, columns, types and rows do not change, nor do events.document_versions_by_issue's and the two
-- _public views', which read it, nor their grants.
--
-- Every statement can run again over what it made: CREATE OR REPLACE VIEW.

-- Each version of each issue's spec and plan, once (20261222063651_versions_prompts_blockers says which
-- event is which document): a document id is the spec's where the issue's issue.created or a primary
-- document's artifact.created names it, the plan's where an artifact.created of role plan does, and
-- neither where another artifact.created or issue.created names it; an id none of them names (a
-- document older than the store, or an event that names no id) is the spec or the plan by its name,
-- spec.md or plan.md. The tuples hold, by position: an event (at, event_id, type, name, version,
-- author, authors); a version's first event (at, event_id, name, author, authors).
CREATE OR REPLACE VIEW events.document_versions
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, document, artifact_id, version, first.1 AS at, first.3 AS name, first.4 AS author, first.5 AS authors,
    first.2 AS event_id
FROM (
    SELECT project, issue_key, document, artifact_id, version,
        argMin((at, event_id, name, author, authors), (at, event_id)) AS first
    FROM (
        SELECT project, issue_key, artifact_id, e.1 AS at, e.2 AS event_id, e.4 AS name, e.5 AS version, e.6 AS author, e.7 AS authors,
            multiIf(e.3 = 'issue.created' OR spec, 'spec', plan, 'plan', created, '', e.4 = 'spec.md', 'spec', e.4 = 'plan.md', 'plan', '') AS document
        FROM (
            SELECT project, issue_key, artifact_id,
                artifact_id != '' AND countIf(type IN ('issue.created', 'artifact.created')) > 0 AS created,
                artifact_id != '' AND countIf(artifact_role = 'spec') > 0 AS spec,
                artifact_id != '' AND countIf(artifact_role = 'plan') > 0 AS plan,
                groupArray(CAST((issued_at, event_id, toString(type), artifact_name, version_number, concat(toString(actor_kind), ':', actor_id),
                        version_authors)
                    AS Tuple(DateTime64(3, 'UTC'), UInt64, String, String, UInt32, String, Array(String)))) AS events
            FROM events.issue_facts FINAL
            WHERE issue_key != '' AND type IN ('issue.created', 'artifact.created', 'artifact.version')
            GROUP BY project, issue_key, artifact_id
        )
        ARRAY JOIN events AS e
    )
    WHERE document != ''
    GROUP BY project, issue_key, document, artifact_id, version
);
