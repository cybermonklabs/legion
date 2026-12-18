# Legion's event store in ClickHouse

Dispatch's server applies the store's migrations (`schema/`) at boot when `DISPATCH_CLICKHOUSE_URL` is set.
The reader, Redpanda Connect, reads the bus and inserts each message into `events.bus_in`, whose materialized view writes it into `events.bus`.
A view on `events.bus` fills each typed table as rows arrive.

Each typed table keeps one row for each event under its owner's id, also when the bus delivers the event more than once.
It is a ReplacingMergeTree on that id, so until ClickHouse merges its parts a table can hold the same event twice.
Read it with `FINAL`, or count its owner ids, to count each event once.
The sort keys of `dispatch_events`, `dispatch_records`, `legion_state_events`, `legion_worker_events` and `github_deliveries` hold columns beside the owner's id (`project`, `issue_key`, `repository`), and ClickHouse keeps one row for each whole sort key.
Every copy of an event the bus carries holds one payload, so those columns hold one value for it; a later fill that writes an event again must give them the same values, or the event is two rows.

## The reader

The reader is Redpanda Connect 4.123.0 on `reader/redpanda-connect.yaml` (`telemetry.ReaderConfig`), which the envoy image ships at `/usr/local/share/legion/telemetry/redpanda-connect.yaml`.
It binds the JetStream durables `clickhouse-notifications` (stream `ENVOY_NOTIFICATIONS`) and `clickhouse-ci` (stream `ENVOY_CI_EVENTS`) as they are; it makes and changes no stream and no durable.
It inserts one batch at a time, of at most 100 messages or 100 ms of them, and acknowledges a message only once the insert, with every view under it, has returned, so the bus delivers again what a failed or unanswered insert did not store.
An insert unanswered for 60 s fails (the DSN's `read_timeout`, which bounds clickhouse-go's wait for the server's answer).
A durable that does not exist yet fails its input's connect, which Redpanda Connect tries again at a pause that doubles from 100 ms to at most 1 s, logging `Failed to connect to ...` at each try; the other input reads on, and the stream is read with no restart once the durable appears.

It reads its settings from the environment; each is required, and only the HTTP address has a default:

| Variable | Meaning |
| --- | --- |
| `LEGION_READER_NATS_URLS` | The NATS servers, comma-separated (`nats://host:4222,...`). |
| `LEGION_READER_NATS_USER` | The NATS user it reads the durables as. |
| `LEGION_READER_NATS_PASSWORD` | That user's password: the issuer-signed JWT the hub takes. |
| `LEGION_READER_CLICKHOUSE_ADDRESS` | ClickHouse's native interface, `host:port`. |
| `LEGION_READER_CLICKHOUSE_USER` | A ClickHouse user of the role `legion_bus_writer`. |
| `LEGION_READER_CLICKHOUSE_PASSWORD` | That user's password, URL-safe: it goes into a DSN as it is. |
| `LEGION_READER_HTTP_ADDRESS` | Where it answers `/ping`, `/ready` and `/metrics`; `0.0.0.0:4195` by default. |

The reader inserts into `events.bus_in`, a Null table, and not into `events.bus`, because Redpanda Connect's `sql_insert` output, with the `clickhouse` driver, selects the columns of the table it inserts into, `LIMIT 0`, when it connects, and fails the connect if the select is refused (connect v4.123.0 `internal/impl/sql/output_sql_insert.go` lines 218-219, `util.go` lines 164-166).
A select of `events.bus_in` can answer no row, so `legion_bus_writer` may select from it and insert into it, and may read nothing of the bus.

## Who reads what

Every view of the store runs as its definer, the login the migrations ran as (`DEFINER = CURRENT_USER SQL SECURITY DEFINER`): each materialized view inserts, and each view reads, with that login's rights.

- `legion_bus_writer`, the reader's role, may insert into `events.bus_in` and select from it, and nothing else.
- `legion_reader`, which every tailnet member reads as, reads `events.legion_schema_versions`, the typed tables of the daemons', GitHub's, the CI and the listener's lanes, and Dispatch's rows only through `events.dispatch_events_public`, `events.dispatch_records_public` and `events.bus_freshness`. It reads neither `events.bus`, `events.bus_in`, `events.dispatch_events`, `events.dispatch_records` nor `events.project_visibility`.
- `legion_dispatch_reader` reads every table and view below with Dispatch's read limits: 5 s, 2 threads, 2 GB of memory, 200 MB read and 100,000 result rows a query, and a query past one of them fails. A query of that role may lower a limit; it can neither raise one nor take it away by setting it to 0, which ClickHouse reads as no limit. Dispatch filters each of its reads by the viewer's projects.

The private rule: a Dispatch-sourced row reaches `legion_reader` only when `events.project_visibility` marks its project public, by the project's row with the greatest (`event_id`, `is_snapshot`).
A project the store holds no visibility of is left out until a row marks it public, so the window before Dispatch's first boot snapshot shows nothing of a private project; a row of no project is left out too, since nothing in it says who may read it.
At each boot, once the migrations apply, Dispatch reads every project's visibility and stores it as a snapshot row (`is_snapshot` 1, `telemetry.Run`). It reads them in one REPEATABLE READ, READ ONLY transaction, each project with Hp, the id of the newest of its `project.created` and `project.access_changed` events that transaction sees, 0 for none, as the row's `event_id`. Hp is the project's own, not the log's newest id: Dispatch's event ids are not in commit order, but each write of a project's visibility takes the project's lock before it takes its event's id, so the project's visibility events are in commit order, and a change the read did not see carries an id above Hp and outranks the snapshot when it lands.
`events.bus_freshness` leaves out a Dispatch-sourced row of no project and any row whose project is marked private, and counts the rest. It counts the rows of the GitHub, CI and listener lanes, which name no project, because it carries no subject and no body, only counts and times for each stream, lane and minute: such a row's count says nothing of a private project.

## What a deployment must provide

- The database `events`, made before the first migration, with the `Replicated` engine: the migrations' access statements run `ON CLUSTER events`, the cluster of that database.
- ClickHouse's access entities (roles, settings profiles and grants) in replicated storage, a `<replicated>` entry of `<user_directories>`. A server that keeps them in `local_directory` holds each one on the replica that made it alone, and the migrations run once, so a replica the autoscaler adds later has no role and refuses its users' queries.
- The schema login (`DISPATCH_CLICKHOUSE_SCHEMA_USER`) with, on `events.*`, SELECT and INSERT with the grant option and every CREATE, ALTER and DROP of tables and views; CREATE ROLE and CREATE SETTINGS PROFILE; and `GRANT CLUSTER ON *.*`, which an `ON CLUSTER` statement needs. It is the definer of every view, so it keeps those grants for as long as the store runs.
- A user of `legion_bus_writer` for the reader, with a URL-safe password, and the reader's network reach: the hub's NATS port and ClickHouse's native port.
- The users of `legion_reader` and `legion_dispatch_reader`.

## Tables

### events.legion_schema_versions

Each migration the store has applied, written by Dispatch's migration runner.

| Column | Type | Meaning |
| --- | --- | --- |
| `version` | `UInt64` | The migration's version, the UTC time its file was written, as `YYYYMMDDHHMMSS`. |
| `name` | `String` | The file's name, as the runner records it. |
| `checksum` | `String` | The SHA-256 of the file's text, as the runner records it. |
| `applied_checksum` | `String` | The SHA-256 of the text the runner applied. |
| `applied_at` | `DateTime64(3, 'UTC')` | When the runner recorded it. |

### events.bus

Each message the reader inserted, as it arrived: a message the bus delivered twice is two rows. Every table of the store sets `replicated_deduplication_window = 0`, so no Replicated block dedup drops a delivery; the typed tables count each event once by their keys.

| Column | Type | Meaning |
| --- | --- | --- |
| `stream` | `LowCardinality(String)` | The JetStream stream: `ENVOY_NOTIFICATIONS` or `ENVOY_CI_EVENTS`. |
| `subject` | `String` | The NATS subject the message was stored under. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row: its clock at the insert, one value for every row of one insert. |
| `body` | `String` | The message's bytes: an Envoy envelope for every lane but the listener's `refused_message_end`, which may be its bare event. |

### events.bus_in

The table the reader inserts into: a Null table that keeps no row, whose view writes each into `events.bus` (see "The reader").

| Column | Type | Meaning |
| --- | --- | --- |
| `stream` | `LowCardinality(String)` | The JetStream stream the message came from. |
| `subject` | `String` | The NATS subject the message was stored under. |
| `body` | `String` | The message's bytes. |

### events.dispatch_events

Dispatch's event log rows: every event of an issue, a document or a project, from its outbox, one row for each Dispatch event id.
`legion_reader` reads them through `events.dispatch_events_public`.

| Column | Type | Meaning |
| --- | --- | --- |
| `event_id` | `UInt64` | Dispatch's event id (the envelope's `source_event_id`). |
| `type` | `LowCardinality(String)` | The event's type, such as `issue.updated`. |
| `project` | `LowCardinality(String)` | The project key. |
| `issue_key` | `String` | The issue's key; empty for a document's or a project's event. |
| `artifact_id` | `String` | The document's id for a document's event; empty otherwise. |
| `actor_kind` | `LowCardinality(String)` | Who wrote it: `session`, `user` or another kind Dispatch records. |
| `actor_id` | `String` | The session id or the person's login. |
| `issued_at` | `DateTime64(3, 'UTC')` | The event's time in Dispatch's log: the start of the transaction that wrote it. |
| `payload` | `String` | The event's own payload, JSON. |
| `subject` | `String` | One subject the event arrived on. |
| `project_key` | `String` | The event's project, which the private rule reads; empty for an event of no project. |
| `owner` | `String` | The owner of a row of no project, which the bus does not carry yet: empty. |
| `parties` | `Array(String)` | The parties of a row of no project, which the bus does not carry yet: empty. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.dispatch_records

The Legion records of a run of an issue (`step.recorded`, `plan.recorded`), rows of Dispatch's event log that no issue owns, one row for each Dispatch event id.
`legion_reader` reads them through `events.dispatch_records_public`.

| Column | Type | Meaning |
| --- | --- | --- |
| `event_id` | `UInt64` | Dispatch's event id. |
| `type` | `LowCardinality(String)` | `step.recorded` or `plan.recorded`. |
| `project` | `LowCardinality(String)` | The project key. |
| `issue_key` | `String` | The issue the run is of. |
| `actor_kind` | `LowCardinality(String)` | Who wrote it. |
| `actor_id` | `String` | The session id or the person's login. |
| `issued_at` | `DateTime64(3, 'UTC')` | The event's time in Dispatch's log. |
| `payload` | `String` | The step or the plan, JSON. |
| `subject` | `String` | The subject it arrived on. |
| `project_key` | `String` | The record's project, which the private rule reads. |
| `owner` | `String` | The owner of a row of no project, which the bus does not carry yet: empty. |
| `parties` | `Array(String)` | The parties of a row of no project, which the bus does not carry yet: empty. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.legion_state_events

Each event of a Legion daemon's state messages, one row for each deployment, project, store, run and sequence, read from the subject and the payload: the listener gives a daemon's message a new envelope at each publish.

| Column | Type | Meaning |
| --- | --- | --- |
| `deployment` | `LowCardinality(String)` | The deployment's token, the third part of `notifications.legion.<token>.state`. |
| `project` | `LowCardinality(String)` | The project key the daemon works for. |
| `state_id` | `String` | The id of the daemon's store the event is counted in. |
| `run` | `String` | The id of the daemon run that wrote the event. |
| `seq` | `UInt64` | The event's own sequence in its store. |
| `first_seq` | `UInt64` | The first sequence of the message the event came in. |
| `last_seq` | `UInt64` | The last sequence of that message. |
| `at` | `DateTime64(3, 'UTC')` | When the daemon's transaction committed, on the daemon's clock. |
| `more` | `UInt8` | 1 where the message is a part of a transaction whose next part is still to come. |
| `kind` | `LowCardinality(String)` | `change`, `admission` or `boot`. |
| `issue_key` | `String` | The issue a `change` names; empty for the other kinds. |
| `event` | `String` | The event as the daemon sent it, JSON: a change's `changes`, an admission's block, a boot's settings. |
| `project_key` | `String` | The project the message names, as `project`. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.legion_worker_events

Each event of a Legion daemon's worker lane: worker launches, prompts and their outcomes, releases and ends, one row for each deployment, project, run, outbox key and place in the message.

| Column | Type | Meaning |
| --- | --- | --- |
| `deployment` | `LowCardinality(String)` | The deployment's token, the third part of `notifications.legion.<token>.worker`. |
| `project` | `LowCardinality(String)` | The project key. |
| `run` | `String` | The id of the daemon run that queued the event. |
| `outbox_key` | `String` | The key the daemon publishes the outbox row under, `legion-outbox:<row>`, which every publish of the row repeats. |
| `event_index` | `UInt32` | The event's place in its message, from 0. |
| `kind` | `LowCardinality(String)` | `launch`, `prompt`, `prompt_result`, `prompt_confirmed`, `prompt_refused`, `release` or `end`. |
| `issue_key` | `String` | The issue the worker works. |
| `role` | `LowCardinality(String)` | The worker's role. |
| `session` | `String` | The worker's session id, which the transcript store keys its sessions by. |
| `at` | `DateTime64(3, 'UTC')` | When the daemon queued the event. |
| `event` | `String` | The event as the daemon sent it, JSON. |
| `project_key` | `String` | The project the message names, as `project`. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.github_deliveries

GitHub's lane: one row for each webhook delivery, whatever subjects the listener published it under (a default-branch run's copy, a comment's mention copies), and one for each other message of the lane, such as a checks settlement Envoy makes.

| Column | Type | Meaning |
| --- | --- | --- |
| `fact_key` | `String` | `github.<delivery GUID>` for a webhook delivery; `event.<event_id>` for any other message of the lane. |
| `delivery_id` | `String` | GitHub's delivery GUID; empty for a message that is no delivery. |
| `event_id` | `String` | The envelope's event id, new for each request GitHub sends. |
| `repository` | `String` | `owner/name`, in lower case. |
| `kind` | `LowCardinality(String)` | The lane's kind: `pr`, `push`, `review`, `comment`, `checks`, `workflow`, `job` and the others the listener names. |
| `action` | `LowCardinality(String)` | GitHub's action, such as `opened` or `completed`. |
| `number` | `UInt64` | The pull request's or issue's number; 0 where the message names none. |
| `received_at` | `DateTime64(3, 'UTC')` | When Envoy's ingress took the delivery; GitHub's own times are in `payload`. |
| `payload` | `String` | The listener's payload, JSON. |
| `subject` | `String` | One subject it arrived on. |
| `project_key` | `String` | The project the listener's payload names; empty where it names none, as today. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.ci_jobs

GitHub Actions jobs, from the CI stream alone, one row for each job: each `workflow_job` action GitHub sends replaces the row of an earlier action, so a row holds the job's latest state with every time GitHub has given it.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | `owner/name`, in lower case. |
| `run_id` | `UInt64` | The workflow run's id. |
| `run_attempt` | `UInt32` | The run's attempt. |
| `job_id` | `UInt64` | The job's id. |
| `action` | `LowCardinality(String)` | The latest action: `queued`, `waiting`, `in_progress` or `completed`. |
| `action_rank` | `UInt8` | The action's place in that order, 1 to 4, which decides which row stays. |
| `status` | `LowCardinality(String)` | The job's status as GitHub gave it. |
| `conclusion` | `LowCardinality(String)` | The job's conclusion; empty until it completes. |
| `name` | `String` | The job's name. |
| `workflow_name` | `String` | The workflow's name. |
| `head_branch` | `String` | The branch the run is of. |
| `head_sha` | `String` | The commit the run is of. |
| `labels` | `Array(String)` | The runner labels the job asked for. |
| `runner_name` | `String` | The runner that took it; empty until one does. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | When the job was queued. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | When a runner started it. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | When it ended; null until it does. |
| `delivery_id` | `String` | The delivery of the latest action. |
| `received_at` | `DateTime64(3, 'UTC')` | When Envoy's ingress took that delivery. |
| `project_key` | `String` | Always empty: GitHub's own payload names no project of Legion's. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.ci_runs

GitHub Actions workflow runs, from the CI stream alone, one row for each run attempt: each `workflow_run` action GitHub sends replaces the row of an earlier action of the same attempt, and a new attempt is a row of its own.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | `owner/name`, in lower case. |
| `run_id` | `UInt64` | The workflow run's id. |
| `run_attempt` | `UInt32` | The run's attempt. |
| `action` | `LowCardinality(String)` | The latest action: `requested`, `in_progress` or `completed`. |
| `action_rank` | `UInt8` | The action's place in that order, 1 to 3, which decides which row stays. |
| `status` | `LowCardinality(String)` | The run's status as GitHub gave it. |
| `conclusion` | `LowCardinality(String)` | The run's conclusion; empty until it completes. |
| `workflow_id` | `UInt64` | The workflow's id. |
| `name` | `String` | The workflow's name. |
| `path` | `String` | The workflow's file, such as `.github/workflows/ci.yaml`. |
| `event` | `LowCardinality(String)` | What started the run: `push`, `pull_request`, `merge_group`, `schedule` and the others GitHub names. |
| `head_branch` | `String` | The branch the run is of. |
| `head_sha` | `String` | The commit the run is of. |
| `pull_requests` | `Array(UInt64)` | The numbers of the pull requests the run names. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | When GitHub made the run. |
| `run_started_at` | `Nullable(DateTime64(3, 'UTC'))` | When this attempt started. |
| `updated_at` | `Nullable(DateTime64(3, 'UTC'))` | When GitHub last changed the run; its end once it completes. |
| `delivery_id` | `String` | The delivery of the latest action. |
| `received_at` | `DateTime64(3, 'UTC')` | When Envoy's ingress took that delivery. |
| `project_key` | `String` | Always empty: GitHub's own payload names no project of Legion's. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.ci_markers

The CI stream's markers: a `workflow_job` or `workflow_run` delivery too large for the hub, stored as its name without its body, one row for each delivery. `events.ci_jobs` and `events.ci_runs` hold none of them.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | `owner/name`, in lower case. |
| `delivery_id` | `String` | GitHub's delivery GUID. |
| `event` | `LowCardinality(String)` | The delivery's GitHub event: `workflow_job` or `workflow_run`. |
| `object_id` | `UInt64` | The job's or the run's id. |
| `action` | `LowCardinality(String)` | The delivery's action. |
| `head_sha` | `String` | The commit the job's or the run's run is of. |
| `body_bytes` | `UInt64` | The size of the body GitHub sent. |
| `reason` | `String` | Why the body was left out. |
| `received_at` | `DateTime64(3, 'UTC')` | When Envoy's ingress took the delivery. |
| `project_key` | `String` | Always empty: a marker names no project of Legion's. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.envoy_delivery_ends

The listener's `refused_message_end`: the end of a stored message its session refused, or of one that became undeliverable, one row for each session, stream and stream sequence, however many listener pods emitted it.
Its rows come on `notifications.envoy.refused_message_end.<session>`, which the store reads once the listener's stream captures that lane; until then the table holds no row.

| Column | Type | Meaning |
| --- | --- | --- |
| `session_id` | `String` | The session the message was relayed to. |
| `stream_id` | `String` | The stream that stores the message. |
| `stream_seq` | `UInt64` | The message's sequence in that stream. |
| `outcome` | `LowCardinality(String)` | The event's `end`: `done`, `undeliverable`, `role_kept_lane`, `edge_withheld` or `too_large`. |
| `classes` | `Array(String)` | The refusal classes the relay heard, in the measurement's order; empty where no session refused it. |
| `first_refusal_at` | `Nullable(DateTime64(3, 'UTC'))` | The first refusal the relay heard; null for none. |
| `last_refusal_at` | `Nullable(DateTime64(3, 'UTC'))` | The last refusal the relay heard; null for none. |
| `dispatch_delivery` | `String` | The Dispatch item the message delivers (its resource, id and attempt), JSON; empty for any other message. |
| `event` | `String` | The event as the listener emitted it, JSON. |
| `project_key` | `String` | The project the event names; empty where it names none. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.project_visibility

Each project's visibility: a stream row (`is_snapshot` 0) for each of Dispatch's events that state it, `project.created`'s row and every `project.access_changed`, which carry the visibility after the write; and a snapshot row (`is_snapshot` 1) for each project at each Dispatch boot, at the project's Hp (see "Who reads what").
A project's visibility is that of its row with the greatest (`event_id`, `is_snapshot`): read it with `argMax(visibility, (event_id, is_snapshot))`.
It is a ReplacingMergeTree ordered by (`project_key`, `event_id`, `is_snapshot`), so a snapshot row and a stream row of one id are two rows no merge folds, and the same snapshot stored twice is one.
`legion_reader` does not read it; the views below do.

| Column | Type | Meaning |
| --- | --- | --- |
| `project_key` | `String` | The project's key. |
| `visibility` | `LowCardinality(String)` | `public` or `private`. |
| `event_id` | `UInt64` | For a stream row, Dispatch's id of the event that stated it; for a snapshot row, the project's Hp. |
| `is_snapshot` | `UInt8` | 1 for a row of a boot snapshot, 0 for a row of an event; at one `event_id` the snapshot row decides. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the event's bus row, or the snapshot row. |

## Views

### events.dispatch_events_public

`events.dispatch_events`' rows under the private rule: a row of a project marked public. `legion_reader` reads Dispatch's events here.
Until ClickHouse merges the table under it, the view can hold an event twice: count an event once with `uniqExact(event_id)`, or keep one row of each with `LIMIT 1 BY event_id`.

| Column | Type | Meaning |
| --- | --- | --- |
| `event_id` | `UInt64` | As `events.dispatch_events`. |
| `type` | `LowCardinality(String)` | As `events.dispatch_events`. |
| `project` | `LowCardinality(String)` | As `events.dispatch_events`. |
| `issue_key` | `String` | As `events.dispatch_events`. |
| `artifact_id` | `String` | As `events.dispatch_events`. |
| `actor_kind` | `LowCardinality(String)` | As `events.dispatch_events`. |
| `actor_id` | `String` | As `events.dispatch_events`. |
| `issued_at` | `DateTime64(3, 'UTC')` | As `events.dispatch_events`. |
| `payload` | `String` | As `events.dispatch_events`. |
| `subject` | `String` | As `events.dispatch_events`. |
| `project_key` | `String` | As `events.dispatch_events`; never empty here. |
| `owner` | `String` | As `events.dispatch_events`. |
| `parties` | `Array(String)` | As `events.dispatch_events`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.dispatch_events`. |

### events.dispatch_records_public

`events.dispatch_records`' rows under the private rule. `legion_reader` reads Dispatch's records here.

| Column | Type | Meaning |
| --- | --- | --- |
| `event_id` | `UInt64` | As `events.dispatch_records`. |
| `type` | `LowCardinality(String)` | As `events.dispatch_records`. |
| `project` | `LowCardinality(String)` | As `events.dispatch_records`. |
| `issue_key` | `String` | As `events.dispatch_records`. |
| `actor_kind` | `LowCardinality(String)` | As `events.dispatch_records`. |
| `actor_id` | `String` | As `events.dispatch_records`. |
| `issued_at` | `DateTime64(3, 'UTC')` | As `events.dispatch_records`. |
| `payload` | `String` | As `events.dispatch_records`. |
| `subject` | `String` | As `events.dispatch_records`. |
| `project_key` | `String` | As `events.dispatch_records`; never empty here. |
| `owner` | `String` | As `events.dispatch_records`. |
| `parties` | `Array(String)` | As `events.dispatch_records`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.dispatch_records`. |

### events.bus_freshness

How fresh the store is, with no subject and no body: one row for each stream, lane and minute that typed rows were written in, with their count and newest `written_at`. It reads the typed tables, each of which keeps its bus row's `written_at`. It leaves out a Dispatch-sourced row of no project and any row whose project is marked private, and counts the rest; a row of the GitHub, CI or listener lanes, which name no project, is counted, since a count of a stream, lane and minute says nothing of a private project. A copy the bus delivered twice counts twice until ClickHouse merges it.

| Column | Type | Meaning |
| --- | --- | --- |
| `stream` | `String` | `ENVOY_NOTIFICATIONS` or `ENVOY_CI_EVENTS`. |
| `lane` | `String` | The subject's second part: `dispatch`, `legion`, `github`, `envoy` or `ci`. |
| `minute` | `DateTime('UTC')` | The minute the rows were written in. |
| `row_count` | `UInt64` | How many typed rows were written in that minute. |
| `newest_written_at` | `DateTime64(3, 'UTC')` | The newest of their `written_at`. |

## Queries

Each Dispatch event of an issue, in the order Dispatch wrote them, as `legion_reader` reads them:

```sql
SELECT event_id, issued_at, type, actor_id, payload
FROM events.dispatch_events_public
WHERE project = 'ACME' AND issue_key = 'ACME-12'
ORDER BY event_id
LIMIT 1 BY event_id
```

Each phase an issue moved to, as its daemon committed it:

```sql
SELECT at, seq, JSONExtractString(change, 'new') AS phase
FROM events.legion_state_events FINAL
ARRAY JOIN JSONExtractArrayRaw(event, 'changes') AS change
WHERE project = 'ACME' AND issue_key = 'ACME-12' AND JSONExtractString(change, 'field') = 'phase'
ORDER BY state_id, seq
```

Each worker a daemon launched for an issue, with its session:

```sql
SELECT at, role, session, JSONExtractString(event, 'start') AS start
FROM events.legion_worker_events FINAL
WHERE project = 'ACME' AND issue_key = 'ACME-12' AND kind = 'launch'
ORDER BY at
```

The GitHub deliveries of one pull request:

```sql
SELECT received_at, kind, action, delivery_id
FROM events.github_deliveries FINAL
WHERE repository = 'acme/widgets' AND number = 7
ORDER BY received_at
```

Each job of a repository's last day, with the time it waited for a runner and the time it ran:

```sql
SELECT run_id, run_attempt, name, action, conclusion,
    dateDiff('second', created_at, started_at) AS queued_seconds,
    dateDiff('second', started_at, completed_at) AS ran_seconds
FROM events.ci_jobs FINAL
WHERE repository = 'acme/widgets' AND created_at > now() - INTERVAL 1 DAY
ORDER BY created_at
```

The jobs queued or running now:

```sql
SELECT repository, run_id, job_id, name, action, created_at
FROM events.ci_jobs FINAL
WHERE action != 'completed'
ORDER BY created_at
```

Each message a session refused before it ended, and how long the refusals lasted:

```sql
SELECT session_id, stream_seq, outcome, classes, dateDiff('second', first_refusal_at, last_refusal_at) AS refused_seconds
FROM events.envoy_delivery_ends FINAL
WHERE session_id = 'ses_example'
ORDER BY stream_seq
```

How far behind each lane is, by its newest row:

```sql
SELECT stream, lane, max(newest_written_at) AS newest, sum(row_count) AS typed_rows
FROM events.bus_freshness
WHERE minute > now() - INTERVAL 1 HOUR
GROUP BY stream, lane
```
