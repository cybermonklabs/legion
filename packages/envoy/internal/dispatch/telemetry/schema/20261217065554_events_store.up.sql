-- The event store: the raw table events.bus and the Null table events.bus_in the reader inserts
-- into, the typed tables that keep one row for each event under its owner's id, each project's
-- visibility, the views that keep a private project's rows out of what legion_reader reads, and the
-- roles. REFERENCE.md says what each table, view and column holds.
--
-- The objects are made in the order rows flow backwards: each target before the view that inserts
-- into it, and events.bus_in's view after every view below it, so no message the reader inserts is
-- written before every view under it exists. Every statement can run again over the objects it
-- made: a migration is recorded only once each of its statements has run, so a run that stopped
-- part way runs the whole file again.
--
-- Every target table sets fsync_after_insert and fsync_part_directory: the reader acknowledges a
-- message once its insert, with every view under it, returns, so a part still in the page cache
-- when the acknowledgement goes is a row a crash could lose with no redelivery to bring it back.
--
-- Every target table sets replicated_deduplication_window = 0: the store keeps every delivery the
-- reader inserts and counts each event once by its typed table's key, never by a Replicated
-- table's block dedup. The block a view writes takes its dedup token from the block inserted into
-- events.bus_in, which holds no written_at, so with the default window a message the bus delivered
-- again, inserted alone, was dropped as a copy of its first insert (Job harness-diag-5wt5j: three
-- deliveries, three inserts, one row of events.bus).
--
-- Every view runs as its definer, the login the migrations run as (DEFINER = CURRENT_USER SQL
-- SECURITY DEFINER). The reader's role, legion_bus_writer, may insert into events.bus_in alone, so
-- each materialized view under its insert must read and insert with its definer's rights. The
-- clause is written out, not left to the server's defaults: on DeploySchema's two-replica rig a
-- view made with none ran as the inserting login and ClickHouse 26.8 refused the insert for want of
-- SELECT on the view's source (Job linux-ts-role-grant-rig-mqh7h), while on the tests' one server
-- such a view ran as its creator (Job schemareader-tests2-qsjvr). legion_reader reads the views
-- below that keep a private project's rows out, and none of the tables they read.

CREATE TABLE IF NOT EXISTS events.bus (
    stream LowCardinality(String),
    subject String,
    written_at DateTime64(3, 'UTC') DEFAULT now64(3, 'UTC'),
    body String
) ENGINE = ReplicatedMergeTree
PARTITION BY toYYYYMM(written_at)
ORDER BY (stream, subject, written_at)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

-- Dispatch's event log rows, by Dispatch's event id. The outbox publishes one event on its owner's
-- legacy subject and on its project's form of an issue's subject, with one envelope: both copies
-- are one row. project_key is the event's project, '' for an event of none. A row of no project
-- carries instead, as Dispatch's own rows of no project do (graph_nodes.parties), its owner and
-- parties: the writer the event records, a person as person:<login> folded as Dispatch folds it,
-- a session as session:<id>, a personal token with no session as the person it belongs to
-- (graphstore.AuthorOf); its parties are that writer. A writer that names nobody (the shared
-- token, a system actor) leaves both empty, and so does a row of a project.
CREATE TABLE IF NOT EXISTS events.dispatch_events (
    event_id UInt64,
    type LowCardinality(String),
    project LowCardinality(String),
    issue_key String,
    artifact_id String,
    actor_kind LowCardinality(String),
    actor_id String,
    issued_at DateTime64(3, 'UTC'),
    payload String,
    subject String,
    project_key String,
    owner String,
    parties Array(String),
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, event_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.dispatch_events_mv TO events.dispatch_events
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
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
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND (startsWith(subject, 'notifications.dispatch.issue.')
        OR startsWith(subject, 'notifications.dispatch.document.')
        OR startsWith(subject, 'notifications.dispatch.project.'))
    AND JSONExtractString(body, 'source') = 'dispatch'
    AND event_id > 0;

-- The Legion records of a run of an issue (step.recorded, plan.recorded): rows of Dispatch's event
-- log that no issue owns, published on notifications.dispatch.record.<PROJECT>.<KEY>.<type> alone.
-- A row of no project carries its owner and parties as events.dispatch_events' rows do.
CREATE TABLE IF NOT EXISTS events.dispatch_records (
    event_id UInt64,
    type LowCardinality(String),
    project LowCardinality(String),
    issue_key String,
    actor_kind LowCardinality(String),
    actor_id String,
    issued_at DateTime64(3, 'UTC'),
    payload String,
    subject String,
    project_key String,
    owner String,
    parties Array(String),
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, event_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.dispatch_records_mv TO events.dispatch_records
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH JSONExtractString(body, 'payload') AS event
SELECT
    toUInt64OrZero(JSONExtractString(body, 'source_event_id')) AS event_id,
    JSONExtractString(event, 'type') AS type,
    JSONExtractString(event, 'project') AS project,
    JSONExtractString(event, 'issue_key') AS issue_key,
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
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.dispatch.record.')
    AND JSONExtractString(body, 'source') = 'dispatch'
    AND event_id > 0;

-- Each event of a daemon's state message, by the deployment (the subject's token), the project, the
-- store (stateId), the run and the event's own seq, all read from the subject and the payload. The
-- listener's publish route gives a daemon's message a new event_id, source_event_id and issued_at
-- at every publish, so no envelope field names the event.
CREATE TABLE IF NOT EXISTS events.legion_state_events (
    deployment LowCardinality(String),
    project LowCardinality(String),
    state_id String,
    run String,
    seq UInt64,
    first_seq UInt64,
    last_seq UInt64,
    at DateTime64(3, 'UTC'),
    more UInt8,
    kind LowCardinality(String),
    issue_key String,
    event String,
    project_key String,
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, deployment, state_id, run, seq, written_at)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.legion_state_events_mv TO events.legion_state_events
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    JSONExtractString(body, 'payload') AS message,
    arrayJoin(JSONExtractArrayRaw(message, 'events')) AS state_event
SELECT
    splitByChar('.', subject)[3] AS deployment,
    JSONExtractString(message, 'project') AS project,
    JSONExtractString(message, 'stateId') AS state_id,
    JSONExtractString(message, 'run') AS run,
    JSONExtractUInt(state_event, 'seq') AS seq,
    JSONExtractUInt(message, 'firstSeq') AS first_seq,
    JSONExtractUInt(message, 'seq') AS last_seq,
    parseDateTime64BestEffortOrZero(JSONExtractString(message, 'at'), 3, 'UTC') AS at,
    toUInt8(JSONExtractBool(message, 'more')) AS more,
    JSONExtractString(state_event, 'kind') AS kind,
    JSONExtractString(state_event, 'issue') AS issue_key,
    state_event AS event,
    JSONExtractString(message, 'project') AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.legion.')
    AND endsWith(subject, '.state')
    AND length(splitByChar('.', subject)) = 4
    AND state_id != ''
    AND seq > 0;

-- Each event of a daemon's worker lane message, by the deployment, the project, the run, the
-- outbox key the daemon publishes the row under (the envelope's dedupe_key, which every publish of
-- the row repeats) and the event's place in the message.
CREATE TABLE IF NOT EXISTS events.legion_worker_events (
    deployment LowCardinality(String),
    project LowCardinality(String),
    run String,
    outbox_key String,
    event_index UInt32,
    kind LowCardinality(String),
    issue_key String,
    role LowCardinality(String),
    session String,
    at DateTime64(3, 'UTC'),
    event String,
    project_key String,
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, deployment, run, outbox_key, event_index)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.legion_worker_events_mv TO events.legion_worker_events
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    JSONExtractString(body, 'payload') AS message,
    JSONExtractArrayRaw(message, 'events') AS worker_events,
    arrayJoin(arrayEnumerate(worker_events)) AS place
SELECT
    splitByChar('.', subject)[3] AS deployment,
    JSONExtractString(message, 'project') AS project,
    JSONExtractString(message, 'run') AS run,
    JSONExtractString(body, 'dedupe_key') AS outbox_key,
    toUInt32(place - 1) AS event_index,
    JSONExtractString(worker_events[place], 'kind') AS kind,
    JSONExtractString(worker_events[place], 'issue') AS issue_key,
    JSONExtractString(worker_events[place], 'role') AS role,
    JSONExtractString(worker_events[place], 'session') AS session,
    parseDateTime64BestEffortOrZero(JSONExtractString(message, 'at'), 3, 'UTC') AS at,
    worker_events[place] AS event,
    JSONExtractString(message, 'project') AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.legion.')
    AND endsWith(subject, '.worker')
    AND length(splitByChar('.', subject)) = 4
    AND outbox_key != '';

-- GitHub's lane, by its fact key: a webhook delivery (source github, dedupe_key github.<delivery
-- GUID>) is its delivery on any subject, since the listener mints a new event_id for each request
-- GitHub sends and publishes one delivery under several subjects (a default-branch run's copy, the
-- mention copies of a comment); any other message of the lane, a checks settlement Envoy makes,
-- is its event_id. project_key is '': the listener's payload names a repository (repo) and no
-- project, so legion_reader's view of the lane keeps a row by its repository.
CREATE TABLE IF NOT EXISTS events.github_deliveries (
    fact_key String,
    delivery_id String,
    event_id String,
    repository String,
    kind LowCardinality(String),
    action LowCardinality(String),
    number UInt64,
    received_at DateTime64(3, 'UTC'),
    payload String,
    subject String,
    project_key String,
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, fact_key)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_deliveries_mv TO events.github_deliveries
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    JSONExtractString(body, 'payload') AS github,
    JSONExtractString(body, 'dedupe_key') = concat('github.', JSONExtractString(body, 'source_event_id')) AS is_delivery
SELECT
    if(is_delivery, JSONExtractString(body, 'dedupe_key'), concat('event.', JSONExtractString(body, 'event_id'))) AS fact_key,
    if(is_delivery, JSONExtractString(body, 'source_event_id'), '') AS delivery_id,
    JSONExtractString(body, 'event_id') AS event_id,
    lower(JSONExtractString(github, 'repo')) AS repository,
    JSONExtractString(github, 'kind') AS kind,
    JSONExtractString(github, 'action') AS action,
    toUInt64OrZero(trim(BOTH '"' FROM JSONExtractRaw(github, 'number'))) AS number,
    fromUnixTimestamp64Milli(JSONExtractInt(body, 'issued_at'), 'UTC') AS received_at,
    github AS payload,
    subject,
    '' AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.github.')
    AND JSONExtractString(body, 'source') = 'github'
    AND (is_delivery OR JSONExtractString(body, 'event_id') != '');

-- GitHub Actions jobs, from the CI stream alone, one row for each job: its repository, run id,
-- attempt and job id. Each workflow_job action GitHub sends replaces the row of an earlier action
-- (queued, waiting, in_progress, completed, by action_rank), and the same action delivered again
-- is the same row. GitHub's own payload names no project of Legion's, so project_key is ''.
CREATE TABLE IF NOT EXISTS events.ci_jobs (
    repository String,
    run_id UInt64,
    run_attempt UInt32,
    job_id UInt64,
    action LowCardinality(String),
    action_rank UInt8,
    status LowCardinality(String),
    conclusion LowCardinality(String),
    name String,
    workflow_name String,
    head_branch String,
    head_sha String,
    labels Array(String),
    runner_name String,
    created_at Nullable(DateTime64(3, 'UTC')),
    started_at Nullable(DateTime64(3, 'UTC')),
    completed_at Nullable(DateTime64(3, 'UTC')),
    delivery_id String,
    received_at DateTime64(3, 'UTC'),
    project_key String,
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(action_rank)
ORDER BY (repository, run_id, run_attempt, job_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_jobs_mv TO events.ci_jobs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    JSONExtractString(body, 'payload') AS github,
    JSONExtractString(github, 'action') AS job_action
SELECT
    lower(JSONExtractString(github, 'repository', 'full_name')) AS repository,
    JSONExtractUInt(github, 'workflow_job', 'run_id') AS run_id,
    toUInt32(JSONExtractUInt(github, 'workflow_job', 'run_attempt')) AS run_attempt,
    JSONExtractUInt(github, 'workflow_job', 'id') AS job_id,
    job_action AS action,
    toUInt8(multiIf(job_action = 'queued', 1, job_action = 'waiting', 2, job_action = 'in_progress', 3, job_action = 'completed', 4, 0)) AS action_rank,
    JSONExtractString(github, 'workflow_job', 'status') AS status,
    JSONExtractString(github, 'workflow_job', 'conclusion') AS conclusion,
    JSONExtractString(github, 'workflow_job', 'name') AS name,
    JSONExtractString(github, 'workflow_job', 'workflow_name') AS workflow_name,
    JSONExtractString(github, 'workflow_job', 'head_branch') AS head_branch,
    JSONExtractString(github, 'workflow_job', 'head_sha') AS head_sha,
    JSONExtract(github, 'workflow_job', 'labels', 'Array(String)') AS labels,
    JSONExtractString(github, 'workflow_job', 'runner_name') AS runner_name,
    parseDateTime64BestEffortOrNull(JSONExtractString(github, 'workflow_job', 'created_at'), 3, 'UTC') AS created_at,
    parseDateTime64BestEffortOrNull(JSONExtractString(github, 'workflow_job', 'started_at'), 3, 'UTC') AS started_at,
    parseDateTime64BestEffortOrNull(JSONExtractString(github, 'workflow_job', 'completed_at'), 3, 'UTC') AS completed_at,
    JSONExtractString(body, 'source_event_id') AS delivery_id,
    fromUnixTimestamp64Milli(JSONExtractInt(body, 'issued_at'), 'UTC') AS received_at,
    '' AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_CI_EVENTS'
    AND endsWith(subject, '.workflow_job')
    AND NOT JSONHas(github, 'body_omitted')
    AND job_id > 0;

-- GitHub Actions workflow runs, from the CI stream alone, one row for each run attempt: its
-- repository, run id and attempt. Each workflow_run action GitHub sends replaces the row of an
-- earlier action (requested, in_progress, completed, by action_rank), and the same action
-- delivered again is the same row; a new attempt of a run is a row of its own.
CREATE TABLE IF NOT EXISTS events.ci_runs (
    repository String,
    run_id UInt64,
    run_attempt UInt32,
    action LowCardinality(String),
    action_rank UInt8,
    status LowCardinality(String),
    conclusion LowCardinality(String),
    workflow_id UInt64,
    name String,
    path String,
    event LowCardinality(String),
    head_branch String,
    head_sha String,
    pull_requests Array(UInt64),
    created_at Nullable(DateTime64(3, 'UTC')),
    run_started_at Nullable(DateTime64(3, 'UTC')),
    updated_at Nullable(DateTime64(3, 'UTC')),
    delivery_id String,
    received_at DateTime64(3, 'UTC'),
    project_key String,
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(action_rank)
ORDER BY (repository, run_id, run_attempt)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_runs_mv TO events.ci_runs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    JSONExtractString(body, 'payload') AS github,
    JSONExtractString(github, 'action') AS run_action
SELECT
    lower(JSONExtractString(github, 'repository', 'full_name')) AS repository,
    JSONExtractUInt(github, 'workflow_run', 'id') AS run_id,
    toUInt32(JSONExtractUInt(github, 'workflow_run', 'run_attempt')) AS run_attempt,
    run_action AS action,
    toUInt8(multiIf(run_action = 'requested', 1, run_action = 'in_progress', 2, run_action = 'completed', 3, 0)) AS action_rank,
    JSONExtractString(github, 'workflow_run', 'status') AS status,
    JSONExtractString(github, 'workflow_run', 'conclusion') AS conclusion,
    JSONExtractUInt(github, 'workflow_run', 'workflow_id') AS workflow_id,
    JSONExtractString(github, 'workflow_run', 'name') AS name,
    JSONExtractString(github, 'workflow_run', 'path') AS path,
    JSONExtractString(github, 'workflow_run', 'event') AS event,
    JSONExtractString(github, 'workflow_run', 'head_branch') AS head_branch,
    JSONExtractString(github, 'workflow_run', 'head_sha') AS head_sha,
    arrayMap(pull_request -> JSONExtractUInt(pull_request, 'number'), JSONExtractArrayRaw(github, 'workflow_run', 'pull_requests')) AS pull_requests,
    parseDateTime64BestEffortOrNull(JSONExtractString(github, 'workflow_run', 'created_at'), 3, 'UTC') AS created_at,
    parseDateTime64BestEffortOrNull(JSONExtractString(github, 'workflow_run', 'run_started_at'), 3, 'UTC') AS run_started_at,
    parseDateTime64BestEffortOrNull(JSONExtractString(github, 'workflow_run', 'updated_at'), 3, 'UTC') AS updated_at,
    JSONExtractString(body, 'source_event_id') AS delivery_id,
    fromUnixTimestamp64Milli(JSONExtractInt(body, 'issued_at'), 'UTC') AS received_at,
    '' AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_CI_EVENTS'
    AND startsWith(subject, 'notifications.ci.')
    AND endsWith(subject, '.workflow_run')
    AND NOT JSONHas(github, 'body_omitted')
    AND run_id > 0;

-- The CI stream's markers: a workflow_job or workflow_run delivery too large for the hub, stored as
-- the delivery's name without its body. events.ci_jobs and events.ci_runs skip each, and this table
-- counts them, by delivery.
CREATE TABLE IF NOT EXISTS events.ci_markers (
    repository String,
    delivery_id String,
    event LowCardinality(String),
    object_id UInt64,
    action LowCardinality(String),
    head_sha String,
    body_bytes UInt64,
    reason String,
    received_at DateTime64(3, 'UTC'),
    project_key String,
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, delivery_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_markers_mv TO events.ci_markers
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH JSONExtractString(body, 'payload') AS marker
SELECT
    lower(JSONExtractString(marker, 'repository')) AS repository,
    JSONExtractString(marker, 'delivery') AS delivery_id,
    JSONExtractString(marker, 'event') AS event,
    toUInt64OrZero(JSONExtractString(marker, 'object_id')) AS object_id,
    JSONExtractString(marker, 'action') AS action,
    JSONExtractString(marker, 'head_sha') AS head_sha,
    JSONExtractUInt(marker, 'body_bytes') AS body_bytes,
    JSONExtractString(marker, 'body_omitted') AS reason,
    fromUnixTimestamp64Milli(JSONExtractInt(body, 'issued_at'), 'UTC') AS received_at,
    '' AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_CI_EVENTS'
    AND startsWith(subject, 'notifications.ci.')
    AND JSONHas(marker, 'body_omitted')
    AND delivery_id != '';

-- The listener's refused_message_end, on notifications.envoy.refused_message_end.<session token>:
-- the end of a stored message its session refused, or of one that became undeliverable, by
-- session, stream and stream sequence. Two listener pods that each emit an event for one message
-- give one row. The event is read from an envelope's payload where the message is an envelope, and
-- from the message itself where it is not, and its classes from a JSON array or from the
-- comma-separated string the listener's log line writes. project_key is the project the event
-- names, '' where it names none.
CREATE TABLE IF NOT EXISTS events.envoy_delivery_ends (
    session_id String,
    stream_id String,
    stream_seq UInt64,
    outcome LowCardinality(String),
    classes Array(String),
    first_refusal_at Nullable(DateTime64(3, 'UTC')),
    last_refusal_at Nullable(DateTime64(3, 'UTC')),
    dispatch_delivery String,
    event String,
    project_key String,
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (session_id, stream_id, stream_seq)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.envoy_delivery_ends_mv TO events.envoy_delivery_ends
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH if(JSONHas(body, 'payload'), JSONExtractString(body, 'payload'), body) AS ending
SELECT
    JSONExtractString(ending, 'session_id') AS session_id,
    JSONExtractString(ending, 'stream_id') AS stream_id,
    JSONExtractUInt(ending, 'stream_seq') AS stream_seq,
    JSONExtractString(ending, 'end') AS outcome,
    if(JSONType(ending, 'classes') = 'Array', JSONExtract(ending, 'classes', 'Array(String)'),
        arrayFilter(name -> name != '', splitByChar(',', JSONExtractString(ending, 'classes')))) AS classes,
    if(JSONHas(ending, 'first_refusal_at'), fromUnixTimestamp64Milli(JSONExtractInt(ending, 'first_refusal_at'), 'UTC'), NULL) AS first_refusal_at,
    if(JSONHas(ending, 'last_refusal_at'), fromUnixTimestamp64Milli(JSONExtractInt(ending, 'last_refusal_at'), 'UTC'), NULL) AS last_refusal_at,
    JSONExtractRaw(ending, 'dispatch_delivery') AS dispatch_delivery,
    ending AS event,
    JSONExtractString(ending, 'project') AS project_key,
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.envoy.refused_message_end.')
    AND session_id != ''
    AND stream_seq > 0;

-- Each project's visibility: a stream row (is_snapshot 0) from each Dispatch event that states it,
-- project.created's row and every project.access_changed, which carry the visibility after the
-- write; and a snapshot row (is_snapshot 1) for each project at each Dispatch boot, its visibility
-- read with the id of the newest of those events the read saw (telemetry.Run), and the project's
-- GitHub repositories as Dispatch counts them, its default repository and each repository one of
-- its issues names, in lower case; a stream row names no repository. A project's visibility is
-- that of its row with the greatest (event_id, is_snapshot, written_at): two boots' snapshots at
-- one event id, which a change made with no event gives, are told apart by the later insert, whose
-- written_at, the store's clock at the insert, is the greater. Its repositories are those of its
-- newest snapshot row, by (event_id, written_at), so a later visibility event leaves them as the
-- last boot read them. The sort key holds event_id and is_snapshot, so a snapshot row and a stream
-- row of one id are two rows no merge folds, and the newest row of each key is what a merge keeps.
CREATE TABLE IF NOT EXISTS events.project_visibility (
    project_key String,
    visibility LowCardinality(String),
    event_id UInt64,
    is_snapshot UInt8 DEFAULT 0,
    repositories Array(String) DEFAULT [],
    written_at DateTime64(3, 'UTC') DEFAULT now64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project_key, event_id, is_snapshot)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.project_visibility_mv TO events.project_visibility
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    project_key,
    JSONExtractString(payload, 'visibility') AS visibility,
    event_id,
    written_at
FROM events.dispatch_events
WHERE type IN ('project.created', 'project.access_changed')
    AND project_key != ''
    AND visibility IN ('public', 'private');

-- The projects marked public: each project whose row of events.project_visibility with the
-- greatest (event_id, is_snapshot, written_at) says public. Every view legion_reader reads keeps a
-- row that names a project only where the project is one of these: a private project's row is out,
-- and so is the row of a project the store holds no visibility of until a row marks it public, so
-- the window before the first boot snapshot shows nothing of a private project. legion_reader does
-- not read it.
CREATE VIEW IF NOT EXISTS events.public_projects
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project_key
FROM events.project_visibility
GROUP BY project_key
HAVING argMax(visibility, (event_id, is_snapshot, written_at)) = 'public';

-- The Dispatch-sourced rows legion_reader reads: a row of a project marked public. A row of no
-- project is left out too: its owner and parties say who may read it, which this view does not
-- decide.
CREATE VIEW IF NOT EXISTS events.dispatch_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_events
WHERE project_key IN (SELECT project_key FROM events.public_projects);

CREATE VIEW IF NOT EXISTS events.dispatch_records_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_records
WHERE project_key IN (SELECT project_key FROM events.public_projects);

-- The rows legion_reader reads of the lanes whose rows can name a project, the daemons' and the
-- listener's: a row that names a project marked public, and a row that names none (a daemon's
-- message of none).
CREATE VIEW IF NOT EXISTS events.legion_state_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.legion_state_events
WHERE project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects);

CREATE VIEW IF NOT EXISTS events.legion_worker_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.legion_worker_events
WHERE project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects);

-- The repositories of the projects not marked public: each project's repositories as its newest
-- snapshot row lists them. GitHub's and the CI lane's views keep a row only when its repository is
-- none of these, so a repository a private project names stays out even where a public project
-- names it too. legion_reader does not read it.
CREATE VIEW IF NOT EXISTS events.private_repositories
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT arrayJoin(repositories) AS repository
FROM (
    SELECT project_key, argMax(repositories, (event_id, written_at)) AS repositories
    FROM events.project_visibility
    WHERE is_snapshot = 1
    GROUP BY project_key
)
WHERE project_key NOT IN (SELECT project_key FROM events.public_projects);

-- The rows legion_reader reads of GitHub's and the CI lane's tables, whose rows name a repository
-- (owner/name, in lower case) and no project: a row of a repository that no project not marked
-- public names, a public project's repository and a repository of no project among them. Before
-- Dispatch's first snapshot the store knows no project's repositories, so these views keep no row,
-- as the Dispatch views keep none of a project not yet marked public. A repository set as a
-- project's default, or named by one of its issues, after the last boot is known from the next.
CREATE VIEW IF NOT EXISTS events.github_deliveries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.github_deliveries
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE VIEW IF NOT EXISTS events.ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_jobs
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE VIEW IF NOT EXISTS events.ci_runs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_runs
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE VIEW IF NOT EXISTS events.ci_markers_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_markers
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE VIEW IF NOT EXISTS events.envoy_delivery_ends_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.envoy_delivery_ends
WHERE project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects);

-- The store's freshness: for each stream, lane (the subject's second part, the one lane each typed
-- table's view reads) and minute, how many typed rows were written and the newest written_at. It
-- counts the rows the views above keep: a Dispatch row of a project marked public, a daemon's or
-- the listener's row that names a project marked public or names none, and a GitHub or CI row of a
-- repository no project not marked public names. It carries no subject and no body, only counts and
-- times, so a lane's rows of no project count: a count of a stream, lane and minute says nothing of
-- who may read them.
CREATE VIEW IF NOT EXISTS events.bus_freshness
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    stream,
    lane,
    toDateTime(toStartOfMinute(written_at), 'UTC') AS minute,
    count() AS row_count,
    max(written_at) AS newest_written_at
FROM (
    SELECT 'ENVOY_NOTIFICATIONS' AS stream, 'dispatch' AS lane, written_at FROM events.dispatch_events_public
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

-- What the reader inserts into: a Null table keeps no row, and its view writes each into
-- events.bus, where written_at takes its default, the store's clock at the insert. The reader does
-- not insert into events.bus itself because Redpanda Connect's sql_insert selects the columns of
-- the table it inserts into, LIMIT 0, when it connects (REFERENCE.md), and legion_bus_writer may
-- read no row of the bus; a SELECT of this table can only answer none.
CREATE TABLE IF NOT EXISTS events.bus_in (
    stream LowCardinality(String),
    subject String,
    body String
) ENGINE = Null;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.bus_in_mv TO events.bus
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT stream, subject, body
FROM events.bus_in;

-- The roles. legion_reader reads what a tailnet member may read: the store's versions, and the rows
-- of every lane only through the views above, which keep out the rows of a project not marked
-- public and of its repositories; it reads neither events.bus nor the tables those views read, nor
-- events.project_visibility, events.public_projects or events.private_repositories.
-- legion_dispatch_reader reads every table and view of this file under the limits of Dispatch's
-- reads: a page waits on its read, so a read past them fails rather than slow the page, the
-- importers or the dashboards; Dispatch filters each of its reads by the viewer's projects.
-- legion_bus_writer is the reader's: it may insert into events.bus_in and read that table, which
-- holds no row, and nothing else. The deployment makes the users and grants them these roles.
--
-- Each limit is written MIN 1 MAX <n>, never MAX alone: ClickHouse reads 0 as no limit, and 0 is
-- not above the maximum, so a query of the role could lift the limit with `SETTINGS <name> = 0`.
-- With the minimum, a query may lower a limit and no query may raise or remove one. The three
-- overflow modes are CONST: a query that may not raise a limit may not turn its overflow into an
-- empty answer either. max_threads keeps MAX alone, since ClickHouse reads its 0 as the server's
-- core count: the maximum refuses it on a server of more than 2 cores, and on one of 2 or fewer it
-- is no more than the maximum.
--
-- The limits are the role's own settings, not a settings profile's: a profile would need the
-- schema login to hold CREATE SETTINGS PROFILE, and on ClickHouse 26.8 that grant alone lets its
-- holder make a profile of readonly = 1 TO ALL, which makes every login read-only, is kept in
-- Keeper, and the default user cannot drop. A role's settings bind each user granted the role.
--
-- A role and a grant are the server's own, not the Replicated database's, so each statement runs
-- ON CLUSTER events, the cluster of that database, and reaches every replica the database has now.
-- A server that holds them in local_directory forgets them when a replica is added, so the
-- deployment keeps access entities in replicated storage (a <replicated> entry of
-- <user_directories>), as DISPATCH_CLICKHOUSE_URL's description and REFERENCE.md require.
CREATE ROLE IF NOT EXISTS legion_reader ON CLUSTER events;

CREATE ROLE IF NOT EXISTS legion_dispatch_reader ON CLUSTER events SETTINGS
    max_execution_time = 5 MIN 1 MAX 5,
    timeout_overflow_mode = 'throw' CONST,
    max_threads = 2 MAX 2,
    max_memory_usage = 2000000000 MIN 1 MAX 2000000000,
    max_bytes_to_read = 200000000 MIN 1 MAX 200000000,
    read_overflow_mode = 'throw' CONST,
    max_result_rows = 100000 MIN 1 MAX 100000,
    result_overflow_mode = 'throw' CONST;

CREATE ROLE IF NOT EXISTS legion_bus_writer ON CLUSTER events;

GRANT ON CLUSTER events INSERT, SELECT ON events.bus_in TO legion_bus_writer;

GRANT ON CLUSTER events SELECT ON events.legion_schema_versions TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_jobs_public TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_runs_public TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_markers_public TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.dispatch_events_public TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.dispatch_records_public TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.legion_state_events_public TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.legion_worker_events_public TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_deliveries_public TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.envoy_delivery_ends_public TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.bus_freshness TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.legion_state_events TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.legion_worker_events TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_deliveries TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.envoy_delivery_ends TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.public_projects TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.private_repositories TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_jobs TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_runs TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_markers TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.bus TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.bus_in TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.dispatch_events TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.dispatch_records TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.project_visibility TO legion_dispatch_reader;
