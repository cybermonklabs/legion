-- The event store: the raw table events.bus, the typed tables that keep one row for each event
-- under its owner's id, the two NATS reader tables that fill events.bus, and the reader roles.
-- REFERENCE.md says what each table and column holds.
--
-- The objects are made in the order rows flow backwards: each target before the view that inserts
-- into it, and the NATS readers last, so no message is read before every view below it exists.
-- Every statement can run again over the objects it made: a migration is recorded only once each
-- of its statements has run, so a run that stopped part way runs the whole file again.
--
-- Every target table sets fsync_after_insert and fsync_part_directory: a NATS table acknowledges a
-- message once the insert into its views returns, so a part still in the page cache when the
-- acknowledgement goes is a row a crash could lose with no redelivery to bring it back.

CREATE TABLE IF NOT EXISTS events.bus (
    stream LowCardinality(String),
    subject String,
    written_at DateTime64(3, 'UTC'),
    body String
) ENGINE = ReplicatedMergeTree
PARTITION BY toYYYYMM(written_at)
ORDER BY (stream, subject, written_at)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

-- Dispatch's event log rows, by Dispatch's event id. The outbox publishes one event on its owner's
-- legacy subject and on its project's form of an issue's subject, with one envelope: both copies
-- are one row.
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
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, event_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.dispatch_events_mv TO events.dispatch_events AS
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
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, event_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.dispatch_records_mv TO events.dispatch_records AS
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
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, deployment, state_id, run, seq)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.legion_state_events_mv TO events.legion_state_events AS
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
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (project, issue_key, deployment, run, outbox_key, event_index)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.legion_worker_events_mv TO events.legion_worker_events AS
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
-- is its event_id.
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
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, fact_key)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.github_deliveries_mv TO events.github_deliveries AS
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
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.github.')
    AND JSONExtractString(body, 'source') = 'github'
    AND (is_delivery OR JSONExtractString(body, 'event_id') != '');

-- GitHub Actions jobs, from the CI stream alone, one row for each job: its repository, run id,
-- attempt and job id. Each workflow_job action GitHub sends replaces the row of an earlier action
-- (queued, waiting, in_progress, completed, by action_rank), and the same action delivered again
-- is the same row.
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
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(action_rank)
ORDER BY (repository, run_id, run_attempt, job_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_jobs_mv TO events.ci_jobs AS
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
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(action_rank)
ORDER BY (repository, run_id, run_attempt)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_runs_mv TO events.ci_runs AS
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
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (repository, delivery_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_markers_mv TO events.ci_markers AS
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
-- comma-separated string the listener's log line writes.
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
    written_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (session_id, stream_id, stream_seq)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.envoy_delivery_ends_mv TO events.envoy_delivery_ends AS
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
    written_at
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
    AND startsWith(subject, 'notifications.envoy.refused_message_end.')
    AND session_id != ''
    AND stream_seq > 0;

-- The reader roles. legion_reader reads every table of this file but the NATS tables, a SELECT of
-- which would take messages from the durable; legion_dispatch_reader reads the same under the limits of
-- Dispatch's reads: a page waits on its read, so a read past them fails rather than slow the page,
-- the importers or the dashboards. The deployment makes the users and grants them these roles.
--
-- Each limit is written MIN 1 MAX <n>, never MAX alone: ClickHouse reads 0 as no limit, and 0 is
-- not above the maximum, so a query of the role could lift the limit with `SETTINGS <name> = 0`.
-- With the minimum, a query may lower a limit and no query may raise or remove one. The two modes
-- are CONST: a query that may not raise a limit may not turn its overflow into an empty answer
-- either. max_threads keeps MAX alone, since ClickHouse reads its 0 as the core count, which the
-- maximum refuses.
--
-- A role, a settings profile and a grant are the server's own, not the Replicated database's, so
-- each statement runs ON CLUSTER events, the cluster of that database, and reaches every replica
-- the database has now. A server that holds them in local_directory forgets them when a replica is
-- added, so the deployment keeps access entities in replicated storage (a <replicated> entry of
-- <user_directories>), as DISPATCH_CLICKHOUSE_URL's description and REFERENCE.md require.
CREATE ROLE IF NOT EXISTS legion_reader ON CLUSTER events;

CREATE SETTINGS PROFILE IF NOT EXISTS legion_dispatch_reader ON CLUSTER events SETTINGS
    max_execution_time = 5 MIN 1 MAX 5,
    timeout_overflow_mode = 'throw' CONST,
    max_threads = 2 MAX 2,
    max_memory_usage = 2000000000 MIN 1 MAX 2000000000,
    max_bytes_to_read = 200000000 MIN 1 MAX 200000000,
    read_overflow_mode = 'throw' CONST,
    max_result_rows = 100000 MIN 1 MAX 100000,
    result_overflow_mode = 'throw' CONST;

CREATE ROLE IF NOT EXISTS legion_dispatch_reader ON CLUSTER events SETTINGS PROFILE 'legion_dispatch_reader';

GRANT ON CLUSTER events SELECT ON events.legion_schema_versions TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.bus TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.dispatch_events TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.dispatch_records TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.legion_state_events TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.legion_worker_events TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.github_deliveries TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_jobs TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_runs TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.ci_markers TO legion_reader, legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.envoy_delivery_ends TO legion_reader, legion_dispatch_reader;

-- The readers, last: a NATS table's CREATE needs the NATS servers to answer, and every statement
-- before it, the roles included, holds without them. Each NATS table pulls from its own JetStream
-- durable, which the deployment's NATS holds, and its view writes each message into events.bus as
-- it arrived. The named collection holds the NATS servers and the credential, so no secret is in a
-- migration.
CREATE TABLE IF NOT EXISTS events.nats_notifications (
    body String
) ENGINE = NATS({{nats_collection}},
    nats_stream = 'ENVOY_NOTIFICATIONS',
    nats_consumer_name = 'clickhouse-notifications',
    nats_subjects = 'notifications.dispatch.>,notifications.legion.*.state,notifications.legion.*.worker,notifications.github.>,notifications.envoy.refused_message_end.>',
    nats_format = 'RawBLOB');

CREATE MATERIALIZED VIEW IF NOT EXISTS events.nats_notifications_mv TO events.bus AS
SELECT
    'ENVOY_NOTIFICATIONS' AS stream,
    _subject AS subject,
    now64(3, 'UTC') AS written_at,
    body
FROM events.nats_notifications;

CREATE TABLE IF NOT EXISTS events.nats_ci (
    body String
) ENGINE = NATS({{nats_collection}},
    nats_stream = 'ENVOY_CI_EVENTS',
    nats_consumer_name = 'clickhouse-ci',
    nats_subjects = 'notifications.ci.>',
    nats_format = 'RawBLOB');

CREATE MATERIALIZED VIEW IF NOT EXISTS events.nats_ci_mv TO events.bus AS
SELECT
    'ENVOY_CI_EVENTS' AS stream,
    _subject AS subject,
    now64(3, 'UTC') AS written_at,
    body
FROM events.nats_ci;
