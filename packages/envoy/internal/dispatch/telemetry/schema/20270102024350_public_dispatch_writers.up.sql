ALTER TABLE events.dispatch_events ADD COLUMN IF NOT EXISTS actor_projects Array(String);
ALTER TABLE events.dispatch_records ADD COLUMN IF NOT EXISTS actor_projects Array(String);
ALTER TABLE events.dispatch_records ADD COLUMN IF NOT EXISTS run_session String;
ALTER TABLE events.dispatch_records ADD COLUMN IF NOT EXISTS run_project String;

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
    if(actor_kind = 'session' AND NOT JSONExtractBool(event, 'actor', 'proven'), [],
        arrayFilter(p -> p != '', [JSONExtractString(event, 'actor', 'project')])) AS actor_projects,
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
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND (startsWith(subject, 'notifications.dispatch.issue.')
        OR startsWith(subject, 'notifications.dispatch.document.')
        OR startsWith(subject, 'notifications.dispatch.project.'))
    AND JSONExtractString(body, 'source') = 'dispatch'
    AND event_id > 0;

ALTER TABLE events.dispatch_records_mv MODIFY QUERY
WITH
    JSONExtractString(body, 'payload') AS event,
    JSONExtractRaw(event, 'payload') AS event_payload
SELECT
    toUInt64OrZero(JSONExtractString(body, 'source_event_id')) AS event_id,
    JSONExtractString(event, 'type') AS type,
    JSONExtractString(event, 'project') AS project,
    JSONExtractString(event, 'issue_key') AS issue_key,
    JSONExtractString(event, 'actor', 'kind') AS actor_kind,
    JSONExtractString(event, 'actor', 'id') AS actor_id,
    if(actor_kind = 'session' AND NOT JSONExtractBool(event, 'actor', 'proven'), [],
        arrayFilter(p -> p != '', [JSONExtractString(event, 'actor', 'project')])) AS actor_projects,
    if(type = 'step.recorded', replaceRegexpOne(JSONExtractString(event_payload, 'session'), '^session:', ''), '') AS run_session,
    if(type = 'step.recorded', JSONExtractString(event_payload, 'agent_project'), '') AS run_project,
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
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.dispatch.record.')
    AND JSONExtractString(body, 'source') = 'dispatch'
    AND event_id > 0;

CREATE TABLE IF NOT EXISTS events.session_project_evidence (
    session_key String,
    project LowCardinality(String),
    proves_ownership Bool
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (session_key, project, proves_ownership)
SETTINGS replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.dispatch_event_session_projects_mv TO events.session_project_evidence
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT concat(actor_kind, ':', actor_id) AS session_key,
    arrayJoin(arrayFilter(p -> p != '', actor_projects)) AS project, true AS proves_ownership
FROM events.dispatch_events
WHERE actor_id != '' AND (actor_kind = 'session' OR (actor_kind = 'system' AND actor_id != 'dispatch'));

CREATE MATERIALIZED VIEW IF NOT EXISTS events.dispatch_record_session_projects_mv TO events.session_project_evidence
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    if(actor_id != '' AND (actor_kind = 'session' OR (actor_kind = 'system' AND actor_id != 'dispatch')),
        arrayMap(p -> (concat(actor_kind, ':', actor_id), p), actor_projects), []) AS writers,
    if(run_session != '' AND run_project != '', [(concat('session:', run_session), run_project)], []) AS runs
SELECT DISTINCT pair.1 AS session_key, pair.2 AS project, true AS proves_ownership
FROM events.dispatch_records
ARRAY JOIN arrayConcat(writers, runs) AS pair
WHERE pair.2 != '';

CREATE MATERIALIZED VIEW IF NOT EXISTS events.worker_launch_session_projects_mv TO events.session_project_evidence
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT concat('session:', session) AS session_key, upper(deployment) AS project, false AS proves_ownership
FROM events.legion_worker_events
WHERE kind = 'launch' AND session != '' AND match(deployment, '^[a-z][a-z0-9]{1,9}$');

CREATE OR REPLACE VIEW events.public_session_keys
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH minIf(project, proves_ownership) AS claimed_project
SELECT session_key
FROM events.session_project_evidence
GROUP BY session_key
HAVING claimed_project != '' AND claimed_project = maxIf(project, proves_ownership)
    AND countIf(project NOT IN (SELECT project_key FROM events.public_projects)) = 0;

INSERT INTO events.session_project_evidence (session_key, project, proves_ownership)
SELECT DISTINCT session_key, evidence_project, proves_ownership
FROM (
    SELECT concat(actor_kind, ':', actor_id) AS session_key,
        arrayJoin(arrayFilter(p -> p != '', actor_projects)) AS evidence_project, true AS proves_ownership
    FROM events.dispatch_events
    WHERE actor_id != '' AND (actor_kind = 'session' OR (actor_kind = 'system' AND actor_id != 'dispatch'))
    UNION ALL
    SELECT concat(actor_kind, ':', actor_id), arrayJoin(arrayFilter(p -> p != '', actor_projects)), true
    FROM events.dispatch_records
    WHERE actor_id != '' AND (actor_kind = 'session' OR (actor_kind = 'system' AND actor_id != 'dispatch'))
    UNION ALL
    SELECT concat('session:', run_session), run_project, true FROM events.dispatch_records
    WHERE run_session != '' AND run_project != ''
    UNION ALL
    SELECT concat('session:', session), upper(deployment), false FROM events.legion_worker_events
    WHERE kind = 'launch' AND session != '' AND match(deployment, '^[a-z][a-z0-9]{1,9}$')
    UNION ALL
    WITH
        JSONExtractString(body, 'payload') AS item,
        JSONExtractString(item, 'actor', 'kind') AS writer_kind,
        JSONExtractString(item, 'actor', 'id') AS writer_id,
        JSONExtractString(item, 'actor', 'project') AS writer_project,
        replaceRegexpOne(JSONExtractString(item, 'payload', 'session'), '^session:', '') AS recorded_run,
        JSONExtractString(item, 'payload', 'agent_project') AS recorded_project,
        if(writer_id != '' AND writer_project != '' AND (
                (writer_kind = 'session' AND JSONExtractBool(item, 'actor', 'proven'))
                OR (writer_kind = 'system' AND writer_id != 'dispatch')),
            [(concat(writer_kind, ':', writer_id), writer_project)], []) AS writers,
        if(startsWith(subject, 'notifications.dispatch.record.') AND JSONExtractString(item, 'type') = 'step.recorded'
                AND recorded_run != '' AND recorded_project != '',
            [(concat('session:', recorded_run), recorded_project)], []) AS runs
    SELECT pair.1, pair.2, true
    FROM events.bus
    ARRAY JOIN arrayConcat(writers, runs) AS pair
    PREWHERE stream = 'ENVOY_NOTIFICATIONS'
        AND (startsWith(subject, 'notifications.dispatch.issue.') OR startsWith(subject, 'notifications.dispatch.document.')
            OR startsWith(subject, 'notifications.dispatch.project.') OR startsWith(subject, 'notifications.dispatch.record.'))
    WHERE JSONExtractString(body, 'source') = 'dispatch'
        AND toUInt64OrZero(JSONExtractString(body, 'source_event_id')) > 0
)
SETTINGS max_threads = 4, max_insert_threads = 1, async_insert = 0,
    insert_quorum = {event_store_replica_count:UInt32}, insert_quorum_timeout = 30000;

GRANT ON CLUSTER events SELECT ON events.public_session_keys TO legion_dispatch_reader;

CREATE OR REPLACE VIEW events.github_deliveries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    if(kind IN ('comment', 'review'), JSONExtractString(payload, 'body'), '') AS delivery_body,
    '(?s)<!--\\s*legion:.*?(?:-->|$)' AS footer_pattern,
    extractAll(delivery_body, '<!--\\s*legion:\\s*(\\{[^<>]*\\})\\s*-->') AS footers,
    length(footers) = countMatches(delivery_body, footer_pattern)
        AND arrayAll(f -> concat('session:', JSONExtractString(f, 'session')) IN (SELECT session_key FROM events.public_session_keys)
            AND arrayAll(k -> k IN ('session', 'phase', 'head', 'entry'), JSONExtractKeys(f)), footers) AS show_footers,
    if(show_footers, delivery_body, replaceRegexpAll(delivery_body, footer_pattern, '')) AS shown_body
SELECT * REPLACE (if(delivery_body = shown_body, payload,
    JSONMergePatch(payload, concat('{"body":', toJSONString(shown_body), '}'))) AS payload)
FROM events.github_deliveries
PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND named_repository != ''
    AND named_repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.dispatch_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT groupArray(project_key) FROM events.public_projects) AS public_keys,
    (p -> p != '' AND has(public_keys, p)) AS public_project,
    ((kind, id) -> concat(kind, ':', id) IN (SELECT session_key FROM events.public_session_keys)) AS shows_writer,
    shows_writer(lane.actor_kind, lane.actor_id) AS public_writer,
    (lane.actor_kind = 'session' OR (lane.actor_kind = 'system' AND lane.actor_id NOT IN ('', 'dispatch'))) AS needs_writer_proof,
    if(type = 'artifact.created', JSONExtractArrayRaw(lane.payload, 'artifact', 'versions', 1, 'authors'),
        if(type = 'artifact.version', JSONExtractArrayRaw(lane.payload, 'version', 'authors'), [])) AS document_authors,
    arrayCount(a -> JSONExtractString(a, 'kind') IN ('session', 'system')
        AND shows_writer(JSONExtractString(a, 'kind'), JSONExtractString(a, 'id')), document_authors) AS public_document_authors,
    (s -> replaceRegexpOne(s, '^(?:session:|agent:|notifications\\.agent\\.(?:[A-Z][A-Z0-9]+\\.)?|(?:dispatch://)?agent/)', '')) AS session_id,
    (s -> s = '' OR shows_writer('session', s)) AS public_session,
    extractAll(lane.payload, '"(?:session|session_id|previous_session|previous_session_id|suppressed_route_session_id|step_session|route_holder)"\\s*:\\s*"([^"]*)"') AS direct_sessions,
    extractAll(lane.payload, '"((?:session:|agent:|notifications\\.agent\\.|(?:dispatch://)?agent/|subagent~|legion-daemon:|ses_)[^"\\\\]*)"') AS references,
    '"(?:ask_sessions|conversation_sessions|named_targets|topics)"\\s*:' AS list_key,
    extractAll(lane.payload, concat(list_key,
        '\\s*(null|\\[\\s*(?:"(?:[^"\\\\]|\\\\.)*"\\s*(?:,\\s*"(?:[^"\\\\]|\\\\.)*"\\s*)*)?\\])')) AS lists,
    JSONExtractRaw(lane.payload, 'author') AS author,
    JSONExtractString(author, 'project') AS author_project,
    JSONExtractString(author, 'id') AS author_id,
    (JSONExtractString(author, 'kind') = 'session' AND JSONExtractBool(author, 'proven')
        AND author_id != '' AND public_session(author_id) AND (author_project = '' OR public_project(author_project))
        AND (JSONExtractString(author, 'act', 'session') = '' OR JSONExtractBool(author, 'act', 'session_proven'))) AS public_author,
    if(type = 'comment.created', JSONExtractString(lane.payload, 'body'), '') AS body,
    extractAll(body, '(?m)^Session:[ \\t]*(\\S+)') AS stage_sessions,
    (NOT needs_writer_proof OR public_writer) AND (lane.actor_kind != 'user' OR hasAll(public_keys, actor_projects))
        AND arrayAll(p -> p = '' OR public_project(p),
            extractAll(lane.payload, '"(?:project|agent_project)"\\s*:\\s*"([^"]*)"'))
        AND NOT match(lane.payload, '"(?:[^"\\\\]|\\\\.)*\\\\u[0-9a-fA-F]{4}(?:[^"\\\\]|\\\\.)*"\\s*:')
        AND NOT (position(lane.payload, '\\"kind\\"') > 0 AND position(lane.payload, '\\"session\\"') > 0)
        AND countMatches(lane.payload, list_key) = length(lists)
        AND countMatches(lane.payload, '"kind"\\s*:\\s*"(?:session|system)"') <= toUInt8(public_author) + public_document_authors
            + toUInt8(JSONExtractString(author, 'kind') = 'system'
                AND (author_id = 'dispatch' OR shows_writer('system', author_id)))
        AND arrayAll(id -> public_session(session_id(id)), arrayConcat(direct_sessions, references, stage_sessions,
            arrayFlatten(arrayMap(list -> JSONExtract(list, 'Array(String)'), lists))))
        AND (notEmpty(stage_sessions) OR NOT match(body, '(?m)^Model:')) AS row_ok
SELECT event_id, type, project, issue_key, artifact_id,
    if(public_writer OR NOT needs_writer_proof, lane.actor_kind, toLowCardinality('system')) AS actor_kind,
    if(public_writer OR NOT needs_writer_proof, lane.actor_id, 'dispatch') AS actor_id,
    issued_at, if(row_ok, lane.payload, '{}') AS payload, subject, project_key,
    if(row_ok, lane.owner, '') AS owner, if(row_ok, lane.parties, emptyArrayString()) AS parties, written_at
FROM events.dispatch_events AS lane
PREWHERE project_key IN (SELECT project_key FROM events.public_projects)
    AND (type NOT IN ('result.recorded', 'result.retracted') OR JSONExtractString(lane.payload, 'issue') = ''
        OR splitByChar('-', JSONExtractString(lane.payload, 'issue'))[1] IN (SELECT project_key FROM events.public_projects))
    AND (type NOT IN ('issue.updated', 'issue.closed') OR JSONExtractString(lane.payload, 'cause', 'kind') != 'status'
        OR splitByChar('-', JSONExtractString(lane.payload, 'cause', 'issue'))[1] IN (SELECT project_key FROM events.public_projects))
    AND (type != 'result.superseded' OR JSONExtractString(lane.payload, 'commit_sha') = '');

CREATE OR REPLACE VIEW events.dispatch_records_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT groupArray(project_key) FROM events.public_projects) AS public_keys,
    (p -> p != '' AND has(public_keys, p)) AS public_project,
    ((kind, id) -> concat(kind, ':', id) IN (SELECT session_key FROM events.public_session_keys)) AS shows_writer,
    shows_writer(lane.actor_kind, lane.actor_id) AS public_writer,
    (lane.actor_kind = 'session' OR (lane.actor_kind = 'system' AND lane.actor_id NOT IN ('', 'dispatch'))) AS needs_writer_proof,
    (s -> replaceRegexpOne(s, '^(?:session:|agent:|notifications\\.agent\\.(?:[A-Z][A-Z0-9]+\\.)?|(?:dispatch://)?agent/)', '')) AS session_id,
    JSONExtractString(lane.payload, 'session') AS run,
    session_id(run) AS run_id,
    JSONExtractString(lane.payload, 'agent_project') AS run_project,
    shows_writer('session', run_id) AND (run_project = '' OR public_project(run_project)) AS show_run,
    (s -> s = '' OR shows_writer('session', s)) AS public_session,
    extractAll(lane.payload, '"(?:session|session_id|previous_session|previous_session_id|suppressed_route_session_id|step_session|route_holder)"\\s*:\\s*"([^"]*)"') AS direct_sessions,
    extractAll(lane.payload, '"((?:session:|agent:|notifications\\.agent\\.|(?:dispatch://)?agent/|subagent~|legion-daemon:|ses_)[^"\\\\]*)"') AS references,
    '"(?:ask_sessions|conversation_sessions|named_targets|topics)"\\s*:' AS list_key,
    extractAll(lane.payload, concat(list_key,
        '\\s*(null|\\[\\s*(?:"(?:[^"\\\\]|\\\\.)*"\\s*(?:,\\s*"(?:[^"\\\\]|\\\\.)*"\\s*)*)?\\])')) AS lists,
    position(lane.payload, '\\"kind\\"') > 0 AND position(lane.payload, '\\"session\\"') > 0 AS escaped_actor,
    (NOT needs_writer_proof OR public_writer) AND (type != 'step.recorded' OR show_run)
        AND (lane.actor_kind != 'user' OR hasAll(public_keys, actor_projects))
        AND arrayAll(p -> p = '' OR public_project(p),
            extractAll(lane.payload, '"(?:project|agent_project)"\\s*:\\s*"([^"]*)"'))
        AND NOT match(lane.payload, '"(?:[^"\\\\]|\\\\.)*\\\\u[0-9a-fA-F]{4}(?:[^"\\\\]|\\\\.)*"\\s*:')
        AND NOT escaped_actor
        AND countMatches(lane.payload, list_key) = length(lists)
        AND NOT match(lane.payload, '"kind"\\s*:\\s*"(?:session|system)"')
        AND arrayAll(id -> public_session(session_id(id)), arrayConcat(direct_sessions, references,
            arrayFlatten(arrayMap(list -> JSONExtract(list, 'Array(String)'), lists)))) AS row_ok,
    (s -> concat('[', arrayStringConcat(arrayMap(a -> concat('{"model":',
        toJSONString(if(show_run, JSONExtractString(a, 'model'), '')), ',"calls":',
        toString(JSONExtractUInt(a, 'calls')), '}'), JSONExtractArrayRaw(s)), ','), ']')) AS answer_counts,
    concat('{', arrayStringConcat(arrayMap(m -> concat(toJSONString(m.1), ':', multiIf(
        m.1 = 'session', toJSONString(if(show_run, run, '')),
        m.1 IN ('agent', 'model', 'set_model', 'profile', 'experiment', 'variant', 'rating', 'rating_reason',
            'repo', 'pull_request', 'start_commit', 'end_commit', 'startCommit', 'endCommit', 'fix_check'),
            if(show_run, m.2, 'null'),
        m.1 = 'answers', answer_counts(m.2), m.2)),
        arrayFilter(m -> m.1 IN ('id', 'issue', 'task', 'step', 'kind', 'role', 'type', 'agent', 'session', 'model', 'set_model',
                'answers', 'profile', 'experiment', 'variant', 'rating', 'rating_reason', 'repo', 'pull_request',
                'start_commit', 'end_commit', 'startCommit', 'endCommit', 'fix_check',
                'generation', 'attempt', 'started_at', 'ended_at', 'result', 'returned_to')
            AND (m.1 = 'answers' OR NOT startsWith(m.2, '[') AND NOT startsWith(m.2, '{')),
            JSONExtractKeysAndValuesRaw(lane.payload))), ','), '}') AS step_facts
SELECT event_id, type, project, issue_key,
    if(public_writer OR NOT needs_writer_proof, lane.actor_kind, toLowCardinality('system')) AS actor_kind,
    if(public_writer OR NOT needs_writer_proof, lane.actor_id, 'dispatch') AS actor_id,
    issued_at, multiIf(row_ok, lane.payload, type = 'step.recorded' AND NOT escaped_actor, step_facts, '{}') AS payload, subject, project_key,
    if(row_ok, lane.owner, '') AS owner, if(row_ok, lane.parties, emptyArrayString()) AS parties, written_at
FROM events.dispatch_records AS lane
PREWHERE project_key IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.public_legion_deployments
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT lower(project_key) AS token
FROM events.public_projects
WHERE token != '';

CREATE OR REPLACE VIEW events.legion_state_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    lane.deployment IN (SELECT token FROM events.public_legion_deployments) AS show_deployment,
    arrayAll(id -> id = '' OR concat('session:', id) IN (SELECT session_key FROM events.public_session_keys),
        extractAll(lane.event, '"(?:session|session_id|previous_session|resumes|loaded_from)"\\s*:\\s*"([^"]*)"')) AS show_sessions
SELECT lane.* REPLACE (
    toLowCardinality(if(show_deployment, toString(lane.deployment), '')) AS deployment,
    if(show_deployment, lane.state_id, '') AS state_id,
    if(show_deployment, lane.run, '') AS run,
    if(show_deployment AND show_sessions, lane.event,
        concat('{', arrayStringConcat(arrayMap(m -> concat(toJSONString(m.1), ':', m.2),
            arrayFilter(m -> m.1 IN ('kind', 'seq', 'issue') OR (m.1 = 'changes' AND show_sessions),
                JSONExtractKeysAndValuesRaw(lane.event))), ','), '}')) AS event)
FROM events.legion_state_events AS lane
PREWHERE (project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects))
    AND (issue_key = '' OR splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects));

CREATE OR REPLACE VIEW events.legion_worker_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    lane.deployment IN (SELECT token FROM events.public_legion_deployments) AS show_deployment,
    show_deployment AND concat('session:', lane.session) IN (SELECT session_key FROM events.public_session_keys) AS show_session,
    arrayAll(id -> id = '' OR concat('session:', id) IN (SELECT session_key FROM events.public_session_keys),
        extractAll(lane.event, '"(?:session|session_id|previous_session|resumes|loaded_from)"\\s*:\\s*"([^"]*)"')) AS show_references
SELECT lane.* REPLACE (
    toLowCardinality(if(show_deployment, toString(lane.deployment), '')) AS deployment,
    if(show_session, lane.run, '') AS run,
    if(show_session, lane.outbox_key, '') AS outbox_key,
    if(show_session, lane.session, '') AS session,
    if(show_session AND show_references, lane.event,
        concat('{', arrayStringConcat(arrayMap(m -> concat(toJSONString(m.1), ':', m.2),
            arrayFilter(m -> m.1 IN ('kind', 'issue', 'role', 'start', 'reason', 'outcome'), JSONExtractKeysAndValuesRaw(lane.event))), ','), '}')) AS event)
FROM events.legion_worker_events AS lane
PREWHERE (project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects))
    AND (issue_key = '' OR splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects));

CREATE OR REPLACE VIEW events.envoy_delivery_ends_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH concat('session:', lane.session_id) IN (SELECT session_key FROM events.public_session_keys) AS show_session
SELECT lane.* REPLACE (
    if(show_session, lane.session_id, '') AS session_id,
    if(show_session, lane.dispatch_delivery, '') AS dispatch_delivery,
    if(show_session, lane.event, '{}') AS event)
FROM events.envoy_delivery_ends AS lane
PREWHERE project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.prompts_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (
    (prompts.project, prompts.issue_key, prompts.delivery) IN (
        SELECT project, issue_key, JSONExtractString(event, 'delivery') AS delivery
        FROM events.legion_worker_events FINAL
        PREWHERE project IN (SELECT project_key FROM events.public_projects)
            AND splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects)
            AND kind IN ('prompt', 'prompt_result', 'prompt_confirmed', 'prompt_refused')
        WHERE delivery != '' AND JSONExtractString(event, 'send') != ''
        GROUP BY project, issue_key, delivery
        HAVING countIf(deployment NOT IN (SELECT token FROM events.public_legion_deployments)) = 0)
    AND concat('session:', prompts.session) IN (SELECT session_key FROM events.public_session_keys)
) AS show_session
SELECT prompts.* REPLACE (
    if(show_session, prompts.session, '') AS session,
    if(show_session, prompts.delivery, '') AS delivery)
FROM events.prompts AS prompts
WHERE prompts.project IN (SELECT project_key FROM events.public_projects)
    AND splitByChar('-', prompts.issue_key)[1] IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.prompts_by_session_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, role, session,
    count() AS prompts,
    min(delivered_at) AS first_delivered_at,
    max(delivered_at) AS last_delivered_at,
    sumMap(map(reason, toUInt64(1))) AS reasons
FROM events.prompts_public
GROUP BY project, issue_key, role, session;

CREATE OR REPLACE VIEW events.session_releases_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (id -> concat('session:', id) IN (SELECT session_key FROM events.public_session_keys)
        AND (releases.project, releases.issue_key, id) IN (
            SELECT project, issue_key, session
            FROM events.legion_worker_events FINAL
            PREWHERE project IN (SELECT project_key FROM events.public_projects)
                AND splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects)
                AND kind IN ('launch', 'release', 'end') AND session != ''
            GROUP BY project, issue_key, session
            HAVING countIf(deployment NOT IN (SELECT token FROM events.public_legion_deployments)) = 0)) AS shows_session,
    shows_session(releases.session) AS show_session,
    show_session AND shows_session(releases.loaded_from) AS show_loaded_release
SELECT releases.* REPLACE (
    if(show_session, releases.session, '') AS session,
    if(show_session AND shows_session(releases.resumes), releases.resumes, '') AS resumes,
    if(show_session, releases.launch_release, '') AS launch_release,
    if(show_loaded_release, releases.loaded_release, '') AS loaded_release,
    if(show_loaded_release, releases.loaded_from, '') AS loaded_from,
    if(show_loaded_release, releases.loaded_at, NULL) AS loaded_at,
    if(show_session, releases.pods, arrayMap(pod -> '', releases.pods)) AS pods)
FROM events.session_releases AS releases
WHERE releases.project IN (SELECT project_key FROM events.public_projects)
    AND splitByChar('-', releases.issue_key)[1] IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_state_spans_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, s.field AS field, s.role AS role, s.step AS step, s.value AS value,
    s.started_at AS started_at, s.ended_at AS ended_at
FROM events.issue_timeline_rows FINAL
ARRAY JOIN spans AS s
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    ((kind, id) -> kind = 'session' OR (kind = 'system' AND id NOT IN ('', 'dispatch'))) AS needs_writer_proof,
    ((kind, id) -> needs_writer_proof(kind, id)
        AND concat(kind, ':', id) NOT IN (SELECT session_key FROM events.public_session_keys)) AS hides_writer,
    splitByChar('\n', body)[1] AS comment_head,
    replaceRegexpOne(comment_head, '^(?:session:|agent:)', '') AS head_session,
    if(startsWith(comment_head, 'Session:'), extract(comment_head, '^Session:[ \\t]*(\\S+)'), '') AS stated_session,
    replaceRegexpOne(stated_session, '^(?:session:|agent:|notifications\\.agent\\.(?:[A-Z][A-Z0-9]+\\.)?|(?:dispatch://)?agent/)', '') AS stated_session_id
SELECT project, issue_key, issued_at AS at, 'dispatch' AS source, toString(type) AS kind,
    if(hidden, 'system', toString(source_kind)) AS actor_kind, if(hidden, 'dispatch', source_id) AS actor_id,
    if(source_kind = 'session' AND NOT hidden, source_id, '') AS session, '' AS role, '' AS repository, toString(event_id) AS ref,
    multiIf(type = 'comment.created',
        if(startsWith(comment_head, 'Model:')
            OR (stated_session_id != '' AND concat('session:', stated_session_id) NOT IN (SELECT session_key FROM events.public_session_keys))
            OR (hidden AND head_session = source_id)
            OR ((head_session != comment_head OR match(head_session, '^(?:ses_|subagent~|legion-daemon:)\\S+$'))
                AND concat('session:', head_session) NOT IN (SELECT session_key FROM events.public_session_keys)
                AND NOT (source_kind = 'user' AND head_session = source_id)), '', comment_head),
        status != '', toString(status), type = 'handoff.recorded', toString(phase),
        startsWith(type, 'ask.'), toString(ask_state), '') AS detail
FROM (
    SELECT actor_kind AS source_kind, actor_id AS source_id, hides_writer(actor_kind, actor_id) AS hidden,
        project, issue_key, event_id, type, issued_at, body, status, phase, ask_state
    FROM events.issue_facts FINAL
    PREWHERE project IN (SELECT project_key FROM events.public_projects)
        AND event_id NOT IN (SELECT event_id FROM events.issue_facts WHERE type IN ('result.recorded', 'result.retracted')
            AND splitByChar('-', result_issue)[1] NOT IN (SELECT project_key FROM events.public_projects))
        AND issue_key != ''
)
UNION ALL
SELECT project, issue_key, issued_at, 'record', toString(type),
    if(hidden, 'system', toString(source_kind)), if(hidden, 'dispatch', source_id),
    if(source_kind = 'session' AND NOT hidden, source_id, ''), JSONExtractString(payload, 'role'), '', toString(event_id),
    trimBoth(concat(JSONExtractString(payload, 'kind'), ' ', JSONExtractString(payload, 'role'), ' ', JSONExtractString(payload, 'result')))
FROM (
    SELECT actor_kind AS source_kind, actor_id AS source_id, hides_writer(actor_kind, actor_id) AS hidden,
        project, issue_key, event_id, type, issued_at, payload
    FROM events.dispatch_records FINAL
    PREWHERE project IN (SELECT project_key FROM events.public_projects) AND issue_key != ''
)
UNION ALL
SELECT project, issue_key, at, 'state', toString(kind), 'daemon',
    if(deployment IN (SELECT token FROM events.public_legion_deployments), toString(deployment), ''), '', '', '',
    if(deployment IN (SELECT token FROM events.public_legion_deployments), concat(state_id, ':', run, ':', toString(seq)), ''),
    if(kind = 'change',
        arrayStringConcat(arrayMap(c -> concat(JSONExtractString(c, 'field'),
            if(JSONExtractString(c, 'role') != '', concat('[', JSONExtractString(c, 'role'), ']'), ''),
            '=', JSONExtractRaw(c, 'new')), arrayFilter(c -> arrayAll(id -> id = ''
                OR concat('session:', id) IN (SELECT session_key FROM events.public_session_keys),
                extractAll(c, '"(?:session|session_id|previous_session|resumes|loaded_from)"\\s*:\\s*"([^"]*)"')),
                JSONExtractArrayRaw(event, 'changes'))), ' '),
        '')
FROM events.legion_state_events FINAL
PREWHERE project IN (SELECT project_key FROM events.public_projects) AND issue_key != ''
    AND splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects)
UNION ALL
SELECT project, issue_key, at, 'worker', toString(kind), 'daemon',
    if(worker_deployment_public, toString(deployment), ''),
    if(worker_session_public, session, ''), toString(role), '',
    if(worker_session_public, concat(run, ':', outbox_key, ':', toString(event_index)), ''),
    multiIf(kind = 'launch', trimBoth(concat(JSONExtractString(event, 'start'), ' ',
            if(worker_session_public, JSONExtractString(event, 'model'), ''))),
        kind IN ('prompt', 'prompt_refused'), JSONExtractString(event, 'reason'),
        kind = 'prompt_result', JSONExtractString(event, 'outcome'),
        '')
FROM (
    SELECT *, deployment IN (SELECT token FROM events.public_legion_deployments) AS worker_deployment_public,
        worker_deployment_public AND concat('session:', session) IN (SELECT session_key FROM events.public_session_keys) AS worker_session_public
    FROM events.legion_worker_events FINAL
    PREWHERE project IN (SELECT project_key FROM events.public_projects) AND issue_key != ''
        AND splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects)
)
UNION ALL
SELECT project, issue_key, min(x.received_at), 'github', concat(any(x.kind), '.', any(x.action)), 'github', '', '', '', repo,
    x.fact_key, trimBoth(concat(repo, '#', toString(number), ' ', any(x.state)))
FROM (
    SELECT c.project AS project, c.issue_key AS issue_key, toString(d.repository) AS repo, d.number AS number,
        groupUniqArrayMerge(d.deliveries) AS rows
    FROM (
        SELECT repository, number, deliveries FROM events.pull_request_deliveries
        PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
            AND repository NOT IN (SELECT repository FROM events.private_repositories)
    ) AS d
    INNER JOIN (
        SELECT project, repo, number, argMax(to_issue, (issued_at, event_id)) AS issue_key
        FROM (
            SELECT project, repo, number, event_id,
                argMax(issued_at, (source_rank, is_deleted)) AS issued_at,
                argMax(to_issue, (source_rank, is_deleted)) AS to_issue,
                argMax(is_deleted, (source_rank, is_deleted)) AS deleted
            FROM events.pull_request_credit_events
            PREWHERE project IN (SELECT project_key FROM events.public_projects)
                AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
                AND repo NOT IN (SELECT repository FROM events.private_repositories)
            GROUP BY project, repo, number, event_id
        )
        WHERE deleted = 0
        GROUP BY project, repo, number
        HAVING startsWith(issue_key, concat(toString(project), '-'))
    ) AS c ON c.repo = d.repository AND c.number = d.number
    GROUP BY project, issue_key, repo, number
)
ARRAY JOIN rows AS x
GROUP BY project, issue_key, repo, number, x.fact_key;

CREATE OR REPLACE VIEW events.review_rounds_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    JSONExtractString(v.12, 'session') AS footer_session,
    concat('session:', footer_session) IN (SELECT session_key FROM events.public_session_keys) AS show_session
SELECT project, issue_key, v.1 AS repo, v.2 AS number, v.3 AS review_id, toUInt32(k) AS round,
    v.4 AS reviewer, v.5 AS state, v.6 AS head, v.7 AS pr_head, v.8 AS submitted_at, v.9 AS dismissed_at,
    multiIf(v.12 != '', 'read', v.11 = 1, 'cut', 'none') AS footer_state,
    if(show_session, footer_session, '') AS session,
    if(show_session, JSONExtractString(v.12, 'phase'), '') AS phase,
    if(show_session, JSONExtractString(v.12, 'head'), '') AS footer_head,
    if(show_session, toUInt32OrZero(trim(BOTH '"' FROM JSONExtractRaw(v.12, 'entry'))), toUInt32(0)) AS entry,
    replaceRegexpAll(v.13, '(?s)<!--\\s*legion:.*?(?:-->|$)', '') AS body, v.10 AS body_truncated, v.14 AS url
FROM (
    SELECT project, issue_key,
        arraySort(x -> (x.8, x.3), groupArray(CAST((repo, number, review_id, reviewer, state, head, pr_head, submitted_at, dismissed_at,
                body_truncated, legion_footer, footer, body, url),
            'Tuple(String, UInt64, UInt64, String, String, String, String, DateTime64(3, \'UTC\'), Nullable(DateTime64(3, \'UTC\')), UInt8, UInt8, String, String, String)'))) AS reviews
    FROM (
        SELECT c.project AS project, c.issue_key AS issue_key, toString(r.repository) AS repo, r.number AS number, r.review_id AS review_id,
            argMinIf(r.reviewer, r.received_at, r.action = 'submitted') AS reviewer,
            toString(argMinIf(r.state, r.received_at, r.action = 'submitted')) AS state,
            argMinIf(r.commit_id, r.received_at, r.action = 'submitted') AS head,
            argMinIf(r.head_sha, r.received_at, r.action = 'submitted') AS pr_head,
            argMinIf(ifNull(r.submitted_at, r.received_at), r.received_at, r.action = 'submitted') AS submitted_at,
            if(countIf(r.action = 'dismissed') > 0, toNullable(minIf(r.received_at, r.action = 'dismissed')), NULL) AS dismissed_at,
            argMinIf(r.body_truncated, r.received_at, r.action = 'submitted') AS body_truncated,
            argMinIf(r.legion_footer, r.received_at, r.action = 'submitted') AS legion_footer,
            argMinIf(r.footer, r.received_at, r.action = 'submitted') AS footer,
            argMinIf(r.body, r.received_at, r.action = 'submitted') AS body,
            argMinIf(r.url, r.received_at, r.action = 'submitted') AS url
        FROM events.pull_request_reviews AS r
        INNER JOIN (
            SELECT project, repo, number, argMax(to_issue, (issued_at, event_id)) AS issue_key
            FROM (
                SELECT project, repo, number, event_id,
                    argMax(issued_at, (source_rank, is_deleted)) AS issued_at,
                    argMax(to_issue, (source_rank, is_deleted)) AS to_issue,
                    argMax(is_deleted, (source_rank, is_deleted)) AS deleted
                FROM events.pull_request_credit_events
                PREWHERE project IN (SELECT project_key FROM events.public_projects)
                    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
                    AND repo NOT IN (SELECT repository FROM events.private_repositories)
                GROUP BY project, repo, number, event_id
            )
            WHERE deleted = 0
            GROUP BY project, repo, number
            HAVING startsWith(issue_key, concat(toString(project), '-'))
        ) AS c ON c.repo = r.repository AND c.number = r.number
        GROUP BY project, issue_key, repo, number, review_id
        HAVING countIf(r.action = 'submitted') > 0
    )
    GROUP BY project, issue_key
)
ARRAY JOIN reviews AS v, arrayEnumerate(reviews) AS k;

CREATE OR REPLACE VIEW events.document_versions_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (a -> startsWith(a, 'session:') OR (startsWith(a, 'system:') AND a NOT IN ('system:', 'system:dispatch'))) AS needs_writer_proof
SELECT documents.* REPLACE (
    if(needs_writer_proof(documents.author) AND documents.author NOT IN (SELECT session_key FROM events.public_session_keys),
        'system:dispatch', documents.author) AS author,
    arrayFilter(author -> NOT needs_writer_proof(author) OR author IN (SELECT session_key FROM events.public_session_keys), documents.authors) AS authors)
FROM events.document_versions AS documents
WHERE documents.project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_check_results_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (a -> startsWith(a, 'session:') OR (startsWith(a, 'system:') AND a NOT IN ('system:', 'system:dispatch'))) AS needs_writer_proof
SELECT * REPLACE (
    if(needs_writer_proof(recorded_by) AND recorded_by NOT IN (SELECT session_key FROM events.public_session_keys),
        'system:dispatch', recorded_by) AS recorded_by,
    if(needs_writer_proof(retracted_by) AND retracted_by NOT IN (SELECT session_key FROM events.public_session_keys),
        'system:dispatch', retracted_by) AS retracted_by)
FROM events.issue_check_results
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND if(recorded_on = '', project, splitByChar('-', recorded_on)[1]) IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_deploys_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (a -> startsWith(a, 'session:') OR (startsWith(a, 'system:') AND a NOT IN ('system:', 'system:dispatch'))) AS needs_writer_proof
SELECT * REPLACE (
    if(needs_writer_proof(recorded_by) AND recorded_by NOT IN (SELECT session_key FROM events.public_session_keys),
        'system:dispatch', recorded_by) AS recorded_by)
FROM events.issue_deploys
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.project_deploys_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (a -> startsWith(a, 'session:') OR (startsWith(a, 'system:') AND a NOT IN ('system:', 'system:dispatch'))) AS needs_writer_proof
SELECT * REPLACE (
    if(needs_writer_proof(recorded_by) AND recorded_by NOT IN (SELECT session_key FROM events.public_session_keys),
        'system:dispatch', recorded_by) AS recorded_by)
FROM events.project_deploys
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_blocked_by_edges_public_of_snapshot
SQL SECURITY INVOKER AS
WITH
    {snapshot:Tuple(DateTime64(3, 'UTC'), String)} AS snapshot,
    (SELECT throwIf(snapshot.2 = '', 'events.issue_blocked_by_edge_rows holds no whole snapshot: see events.issue_blocked_by_edge_rows_refresh in system.view_refreshes')) AS missing,
    rowNumberInAllBlocks() AS apart,
    (a -> startsWith(a, 'session:') OR (startsWith(a, 'system:') AND a NOT IN ('system:', 'system:dispatch'))) AS needs_writer_proof,
    (id -> NOT needs_writer_proof(id) OR id IN (SELECT session_key FROM events.public_session_keys)) AS shows_writer
SELECT project, issue_key, blocker_key, blocker_project, from_at, to_at, open,
    added_event_id, if(shows_writer(added_by), added_by, 'system:dispatch') AS added_by,
    removed_event_id, if(shows_writer(removed_by), removed_by, 'system:dispatch') AS removed_by,
    source, repo, pull_request, blocker_pull_request
FROM events.issue_blocked_by_edge_rows
PREWHERE project IN (SELECT project_key FROM events.public_projects)
    AND blocker_project IN (SELECT project_key FROM events.public_projects)
    AND snapshot_at = snapshot.1 AND snapshot_id = snapshot.2 AND snapshot_rows = 0 AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
    AND missing = 0;

ALTER TABLE events.tree_fact_rows ADD COLUMN IF NOT EXISTS start_event_id UInt64;

ALTER TABLE events.tree_fact_rows_refresh MODIFY QUERY
WITH RECURSIVE
    toDateTime64(0, 3, 'UTC') AS no_time,
    (SELECT groupArray((issue_key, project, segments, started, first))
     FROM (
        SELECT project, issue_key,
            arraySort(fact -> (fact.1, fact.2), groupArrayIf((issued_at, event_id, parent), whole AND project = splitByChar('-', issue_key)[1])) AS facts,
            arrayFilter((fact, i) -> i = length(facts) OR fact.1 != facts[i + 1].1, facts, arrayEnumerate(facts)) AS lasts,
            arrayFilter((fact, i) -> i = 1 OR fact.3 != lasts[i - 1].3, lasts, arrayEnumerate(lasts)) AS changes,
            arrayMap((fact, i) -> (fact.1, if(i = length(changes), NULL, changes[i + 1].1), fact.3), changes, arrayEnumerate(changes)) AS segments,
            argMinIf((type, status), (issued_at, event_id), status != '') AS starting_state,
            countIf(status = 'in_progress') > 0 AND NOT (starting_state.2 = 'in_progress' AND starting_state.1 != 'issue.created') AS started,
            argMinIf((issued_at, actor_kind, actor_id, event_id), (issued_at, event_id), status = 'in_progress') AS first
        FROM events.issue_facts FINAL
        GROUP BY project, issue_key
        HAVING notEmpty(segments) OR started
     )) AS issues,
    arrayFilter(issue -> notEmpty(issue.3), issues) AS tree,
    arrayMap(issue -> issue.1, tree) AS tree_keys,
    pieces AS (
        SELECT issue.1 AS issue_key, issue.2 AS project, segment.1 AS from_at, segment.2 AS to_at, segment.3 AS parent,
            [issue.1] AS path, segment.3 AS next
        FROM (SELECT arrayJoin(tree) AS issue)
        ARRAY JOIN issue.3 AS segment
        UNION ALL
        SELECT p.issue_key, p.project, greatest(p.from_at, n.from_at),
            if(p.to_at IS NULL, n.to_at, if(n.to_at IS NULL, p.to_at, least(p.to_at, n.to_at))),
            p.parent, arrayPushBack(p.path, p.next), n.parent
        FROM pieces AS p
        INNER JOIN (
            SELECT issue.1 AS issue_key, segment.1 AS from_at, segment.2 AS to_at, segment.3 AS parent
            FROM (SELECT arrayJoin(tree) AS issue)
            ARRAY JOIN issue.3 AS segment
        ) AS n ON n.issue_key = p.next
        WHERE (p.to_at IS NULL OR n.from_at < p.to_at) AND (n.to_at IS NULL OR n.to_at > p.from_at)
            AND NOT has(p.path, p.next) AND length(p.path) < 33
    )
SELECT now64(3, 'UTC') AS snapshot_at, queryID() AS snapshot_id, if(header = 1, count() OVER (), 0) AS snapshot_rows,
    project, issue_key, from_at, to_at, parent, root, depth, ancestors, started, start_at, start_actor_kind, start_actor_id, start_event_id
FROM (
    SELECT 1 AS header, '' AS project, '' AS issue_key, no_time AS from_at, CAST(no_time, 'Nullable(DateTime64(3, \'UTC\'))') AS to_at,
        '' AS parent, '' AS root, toUInt8(0) AS depth, CAST([], 'Array(String)') AS ancestors, false AS started, no_time AS start_at,
        '' AS start_actor_kind, '' AS start_actor_id, toUInt64(0) AS start_event_id
    UNION ALL
    SELECT 0, project, issue_key, from_at, until, parent, path[-1], toUInt8(length(path) - 1), arrayPopFront(path), false, no_time, '', '', 0
    FROM (
        SELECT project, issue_key, from_at, parent, path,
            if(next != '' AND NOT has(path, next) AND length(path) < 33
                    AND transform(next, tree_keys, arrayMap(key -> toUInt8(1), tree_keys), toUInt8(0)) = 1,
                if(to_at IS NULL, greatest(from_at, first_next), least(to_at, greatest(from_at, first_next))),
                to_at) AS until,
            transform(next, tree_keys, arrayMap(issue -> issue.3[1].1, tree), no_time) AS first_next
        FROM pieces
    )
    WHERE until IS NULL OR until > from_at
    UNION ALL
    SELECT 0, issue.2, issue.1, no_time, no_time, '', '', toUInt8(0), [], true, issue.5.1, toString(issue.5.2), issue.5.3, issue.5.4
    FROM (SELECT arrayJoin(issues) AS issue)
    WHERE issue.4
)
SETTINGS max_threads = 2;

CREATE OR REPLACE VIEW events.first_starts_public_of_snapshot
SQL SECURITY INVOKER AS
WITH
    {snapshot:Tuple(DateTime64(3, 'UTC'), String)} AS snapshot,
    (SELECT throwIf(snapshot.2 = '', 'events.tree_fact_rows holds no whole snapshot: see events.tree_fact_rows_refresh in system.view_refreshes')) AS missing,
    rowNumberInAllBlocks() AS apart,
    (start_actor_kind = 'session' OR (start_actor_kind = 'system' AND start_actor_id NOT IN ('', 'dispatch')))
        AND concat(start_actor_kind, ':', start_actor_id) NOT IN (SELECT session_key FROM events.public_session_keys) AS hidden
SELECT project, issue_key, start_at AS at, toLowCardinality(if(hidden, 'system', start_actor_kind)) AS actor_kind,
    if(hidden, 'dispatch', start_actor_id) AS actor_id
FROM events.tree_fact_rows
PREWHERE project IN (SELECT project_key FROM events.public_projects)
    AND snapshot_at = snapshot.1 AND snapshot_id = snapshot.2 AND snapshot_rows = 0 AND started AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
    AND missing = 0;

CREATE OR REPLACE VIEW events.stage_visits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    toDateTime64(0, 3, 'UTC') AS no_time,
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    'Array(Array(Tuple(visit UInt32, is_result UInt8, at DateTime64(3, \'UTC\'), id String, attempt_id String)))' AS next_rows,
    'Tuple(at DateTime64(3, \'UTC\'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool, request_id String, attempt_id String, ran Nullable(Bool))' AS check_row,
    (SELECT groupArray(project_key) FROM events.public_projects) AS public_keys,
    (id -> concat('session:', replaceRegexpOne(id, '^session:', '')) IN (SELECT session_key FROM events.public_session_keys)) AS shows_session,
    if(shows_session(v.session), v.session, '') AS shown_session,
    v.start_record IN ('step', 'stage_started') AND shown_session = '' AS hide_run_links
SELECT project, issue_key, v.issue_type AS issue_type, v.issue_done AS issue_done, v.stage AS stage, v.visit AS visit,
    v.vid AS vid, v.started_at AS started_at, v.start_record AS start_record, v.ended_at AS ended_at,
    v.end_record AS end_record, v.open AS open, v.minutes AS minutes,
    if(v.open AND v.started_at IS NOT NULL, dateDiff('millisecond', assumeNotNull(v.started_at), as_of) / 60000, NULL) AS age_minutes,
    shown_session AS session,
    arrayFilter(id -> shows_session(id), v.sessions) AS sessions,
    if(shown_session = '', '', v.model) AS model, v.attempt AS attempt, if(hide_run_links, '', v.slug) AS slug,
    v.exit_code AS exit_code, v.step_id AS step_id, v.result AS result, v.returned_to AS returned_to,
    v.handoff_id AS handoff_id, v.handoff_phase AS handoff_phase, v.handoff_at AS handoff_at, v.return_row AS return_row,
    v.return_number AS return_number, v.return_reason AS return_reason, v.return_at AS return_at,
    v.returned_to_stage AS returned_to_stage, v.working_source AS working_source, v.working_minutes AS working_minutes,
    v.idle_minutes AS idle_minutes, v.starting_minutes AS starting_minutes, v.wait_at AS wait_at, v.waits_for AS waits_for,
    v.handoff_ids AS handoff_ids,
    arrayMap(c -> CAST((c.at, c.id, c.stage, if(shows_session(c.session), c.session, ''),
            c.check_issue, c.check, if(hide_run_links, '', c.commit), c.verdict, c.retracted, c.request_id, c.attempt_id, c.ran), check_row),
        arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]), v.checks)) AS checks,
    CAST(multiIf(v.ended_at IS NULL, ('open', '', NULL), hide_run_links OR empty(keys), ('no_head', '', NULL), empty(successors), ('none', '', NULL),
            length(successors) > 1 AND successors[2].at = successors[1].at, ('ambiguous', '', NULL),
            ('linked', if(successors[1].attempt_id != '', successors[1].attempt_id, successors[1].id),
                toNullable(successors[1].at))),
        'Tuple(state String, id String, at Nullable(DateTime64(3, \'UTC\')))') AS next_check
FROM (
    SELECT project, issue_key, visits, visit_keys,
        arraySort(e -> (e.1, e.2, e.3), arrayConcat(
            arrayMap((c, n) -> ((c.check_issue, c.check, c.commit), c.at, -toInt64(n), c.id, c.attempt_id),
                public_results, arrayEnumerateUniq(arrayMap(c -> (c.check_issue, c.check, c.commit, c.at), public_results))),
            arrayFlatten(arrayMap((ended, ks, j) -> arrayMap(k -> (k, ended, toInt64(j), '', ''), ks),
                arrayMap(y -> ifNull(y.ended_at, no_end), visits), visit_keys, arrayEnumerate(visits))))) AS next_sweep,
        CAST(arrayMap(rows -> arrayPopFront(rows), arraySplit(x -> x.2 = 0, arraySort(x -> (x.1, x.2, x.3), arrayConcat(
            arrayMap(j -> (j, toUInt8(0), no_time, '', ''), arrayEnumerate(visits)),
            arrayFlatten(arrayMap((e, n) -> arrayWithConstant(if(e.3 > 0 AND n.3 < 0 AND n.1 = e.1, least(-n.3, 2), 0),
                    (toUInt32(greatest(e.3, 0)), toUInt8(1), n.2, n.4, n.5)),
                next_sweep, arrayReverseFill(e -> e.3 < 0, next_sweep))))))), next_rows) AS visit_successors
    FROM (
        SELECT project, issue_key, visits,
            arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]),
                arrayFlatten(arrayMap(y -> y.checks, visits))) AS public_results,
            arrayMap(y -> arrayDistinct(arrayMap(c -> (c.check_issue, c.check, c.commit),
                arrayFilter(c -> c.commit != '' AND has(public_keys, splitByChar('-', c.check_issue)[1]), y.checks))), visits) AS visit_keys
        FROM events.issue_timeline_rows FINAL
        WHERE project IN (SELECT project_key FROM events.public_projects)
            AND splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects)
    )
)
ARRAY JOIN visits AS v, visit_keys AS keys, visit_successors AS successors
WHERE NOT startsWith(v.vid, 'check/') OR has(public_keys, splitByChar('-', v.checks[1].check_issue)[1]);

CREATE OR REPLACE VIEW events.stage_visit_segments_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (private_repo_count) REPLACE (
    arrayFilter(id -> concat('session:', replaceRegexpOne(id, '^session:', '')) IN (SELECT session_key FROM events.public_session_keys),
        sessions) AS sessions)
FROM events.stored_visit_segments
WHERE private_repo_count = 0 AND project IN (SELECT project_key FROM events.public_projects)
    AND splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0;
