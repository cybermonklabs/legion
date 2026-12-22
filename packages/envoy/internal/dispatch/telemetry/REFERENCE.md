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
- `legion_reader`, which every tailnet member reads as, reads `events.legion_schema_versions`, and every lane only through its view: `events.dispatch_events_public`, `events.dispatch_records_public`, `events.legion_state_events_public`, `events.legion_worker_events_public`, `events.envoy_delivery_ends_public`, `events.github_deliveries_public`, `events.ci_jobs_public`, `events.ci_runs_public`, `events.ci_markers_public`, and `events.bus_freshness`; the views of GitHub API use, `events.github_use_hourly`, `events.github_refused_hourly`, `events.github_quota` and `events.github_holds`, which leave out the messages of a project not marked public; and `events.github_rate_malformed`, which counts the malformed `github_rate` messages of no project and of a project marked public, and names no project. It reads neither `events.bus`, `events.bus_in`, the tables behind those views, `events.github_rate`, `events.project_visibility`, `events.public_projects` nor `events.private_repositories`.
- `legion_reader` also reads the step and repository CI views of "Repository CI" below, only through their `_public` views, which keep a repository out as `events.ci_jobs_public` does. Its role sets no read limit; `legion_dispatch_reader`'s 200 MB and 5 s are less than a week of a large repository's jobs reads.
- `legion_dispatch_reader` reads every table and view below with Dispatch's read limits: 5 s, 2 threads, 2 GB of memory, 200 MB read and 100,000 result rows a query, and a query past one of them fails. A query of that role may lower a limit; it can neither raise one nor take it away by setting it to 0, which ClickHouse reads as no limit. Dispatch filters each of its reads by the viewer's projects.

The private rule: a row that names a project reaches `legion_reader` only when the project is marked public, in `events.public_projects`: by the project's row of `events.project_visibility` with the greatest (`event_id`, `is_snapshot`, `written_at`).
A project the store holds no visibility of is left out until a row marks it public, so the window before Dispatch's first boot snapshot shows nothing of a private project.
A Dispatch row of no project is left out of the Dispatch views; its `owner` and `parties` say who may read it. A daemon's or the listener's row of no project is kept.
GitHub's and the CI lane's rows name a repository and no project: GitHub's payload names none, and no table of these lanes reads one. Their views keep a row only when its repository, `owner/name` in lower case, is none of `events.private_repositories`: the repositories of the projects not marked public, as Dispatch's newest snapshot of each project lists them. A project's repositories are those Dispatch counts as its own: its default repository (`projects.default_repo`) and each repository one of its issues names (`issues.repo`), the two every issue of the project resolves to. So a public project's repository and a repository of no project show, and a private project's repository does not, even where a public project names it too. Before Dispatch's first snapshot the store knows no project's repositories, so these views show no row. A repository set as a project's default, or named by one of its issues, after the last boot is unknown to the store until the next boot, and its rows show until then.
At each boot, once the migrations apply, Dispatch reads every project's visibility and stores it as a snapshot row (`is_snapshot` 1, `telemetry.Run`). It reads them in one REPEATABLE READ, READ ONLY transaction, each project with Hp, the id of the newest of its `project.created` and `project.access_changed` events that transaction sees, 0 for none, as the row's `event_id`. Hp is the project's own, not the log's newest id: Dispatch's event ids are not in commit order, but each write of a project's visibility takes the project's lock before it takes its event's id, so the project's visibility events are in commit order, and a change the read did not see carries an id above Hp and outranks the snapshot when it lands.
Two boots' snapshot rows of one project can share an `event_id`: a change of visibility made with no event between the boots (the SQL statement `internal/dispatch/access/store.go` supports) leaves Hp where it was. `written_at`, the store's clock at each insert, tells them apart, so the later boot's row decides even before ClickHouse merges the two.
`events.bus_freshness` counts what the views keep: a Dispatch row of a project marked public, a daemon's or the listener's row that names a project marked public or names none, and a GitHub or CI row of a repository no project not marked public names. It carries no subject and no body, only counts and times for each stream, lane and minute, so a lane's rows of no project count: such a count says nothing of who may read them.

## What a deployment must provide

- The database `events`, made before the first migration, with the `Replicated` engine: the migrations' access statements run `ON CLUSTER events`, the cluster of that database.
- ClickHouse's access entities (roles and grants) in replicated storage, a `<replicated>` entry of `<user_directories>`. A server that keeps them in `local_directory` holds each one on the replica that made it alone, and the migrations run once, so a replica the autoscaler adds later has no role and refuses its users' queries.
- The schema login (`DISPATCH_CLICKHOUSE_SCHEMA_USER`) with, on `events.*`, SELECT and INSERT with the grant option and every CREATE, ALTER and DROP of tables and views; CREATE ROLE; and `GRANT CLUSTER ON *.*`, which an `ON CLUSTER` statement needs. It holds no CREATE SETTINGS PROFILE: the readers' limits are their roles' own settings, and that grant alone would let a leaked schema password make every login read-only. It is the definer of every view, so it keeps those grants for as long as the store runs.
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

Each message the reader inserted, as it arrived: a message the bus delivered twice is two rows. Every table the migration makes sets `replicated_deduplication_window = 0`, so no Replicated block dedup drops a delivery; the typed tables count each event once by their keys. `events.legion_schema_versions`, which the runner makes, keeps the block dedup on purpose: its rows are the runner's record, one insert of each version under its key, read with `FINAL`, so no count rests on how many of its inserts were kept.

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
| `owner` | `String` | For a row of no project, who wrote the event, as Dispatch's own rows of no project name a party: `person:<login>` (the login trimmed and lowered), `session:<id>`, or for a personal token with no session the person it belongs to; empty for a writer that names nobody (the shared token, a system actor) and for a row of a project. |
| `parties` | `Array(String)` | For a row of no project, who the row is between: its `owner`, where it names one; empty otherwise. |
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
| `owner` | `String` | As `events.dispatch_events`' `owner`. |
| `parties` | `Array(String)` | As `events.dispatch_events`' `parties`. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.legion_state_events

Each event of a Legion daemon's state messages, one row for each deployment, project, store, run and sequence, read from the subject and the payload: the listener gives a daemon's message a new envelope at each publish.
`legion_reader` reads them through `events.legion_state_events_public`.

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
`legion_reader` reads them through `events.legion_worker_events_public`.

| Column | Type | Meaning |
| --- | --- | --- |
| `deployment` | `LowCardinality(String)` | The deployment's token, the third part of `notifications.legion.<token>.worker`. |
| `project` | `LowCardinality(String)` | The project key. |
| `run` | `String` | The id of the daemon run that queued the event. |
| `outbox_key` | `String` | The key the daemon publishes the outbox row under, `legion-outbox:<row>:<created_at in µs>` (`legion-outbox:<row>` from a daemon before INFRA-7852), which every publish of the row repeats. |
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
`legion_reader` reads them through `events.github_deliveries_public`, which keeps a row by its repository.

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
| `project_key` | `String` | Always empty: the listener's payload names the repository (`repo`) and no project. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.ci_jobs

GitHub Actions jobs, from the CI stream alone, one row for each job: each `workflow_job` action GitHub sends replaces the row of an earlier action, so a row holds the job's latest state with every time GitHub has given it.
`legion_reader` reads them through `events.ci_jobs_public`, which keeps a row by its repository.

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
| `runner_group_name` | `String` | The runner group of the runner that took it, such as `GitHub Actions`; empty until one does, and in a row of `steps_read` 0. |
| `default_branch` | `String` | The repository's default branch as the delivery named it; empty in a row of `steps_read` 0. |
| `steps` | `Array(Tuple(number UInt32, name String, status String, conclusion String, started_at Nullable(DateTime64(3, 'UTC')), completed_at Nullable(DateTime64(3, 'UTC'))))` | The job's steps as the latest action gave them, each with its number, name, status, conclusion and times; a step that did not run has null times. Empty until the job runs, and in a row of `steps_read` 0. |
| `steps_read` | `UInt8` | 1 where the row's delivery was read for its steps, runner group and default branch (migration `20261222064550_repository_ci` on); 0 for a row written before, whose steps and runner group read not collected. |

### events.ci_runs

GitHub Actions workflow runs, from the CI stream alone, one row for each run attempt: each `workflow_run` action GitHub sends replaces the row of an earlier action of the same attempt, and a new attempt is a row of its own.
`legion_reader` reads them through `events.ci_runs_public`, which keeps a row by its repository.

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
`legion_reader` reads them through `events.ci_markers_public`, which keeps a row by its repository.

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

### events.github_rate

GitHub API use: one row for each `github_rate` message a program publishes on the notification stream `ENVOY_NOTIFICATIONS`, keyed by its message id, with each field as published.
Dispatch, each Legion daemon and the broker publish one message every minute for each scope they call GitHub under (an installation, an App's own key, or the program's `none` scope), quiet minutes included, on `notifications.envoy.github_rate.<account>._`, `notifications.envoy.github_rate._app.<app id>` and `notifications.envoy.github_rate._none.<program>`, each part a subject token. A message on another stream or subject, the retired `notifications.ci.<scope>.<id>.github_rate` among them, is no row.
The message id, `github-rate.<program>.<deployment>.<process>.<process_started_at, unix ns>.<scope_kind>.<scope_id>.<seq>`, is the envelope's `source_event_id` and `dedupe_key` and the publish's Nats-Msg-Id. The stream's duplicate window covers every message it keeps, so it drops a publish again under the same id; a copy the store takes anyway, delivered again or published under a new `event_id`, is one row.
A message lost from its sequence is no row: its `seq` is missing from its (`program`, `deployment`, `process`, `process_started_at`, `scope_kind`, `scope_id`), and no row of zero calls stands in for it.
A row whose message breaks the contract names each field it breaks in `malformed`: a time that is not RFC 3339 in UTC with `Z` and 0 to 9 fraction digits (another offset, `+00:00` among them, a unix time as a string or a number, an empty string) holds null; `previous_read_at` set on seq 1 or null on a later seq; `leaving` absent; a value outside its closed set; a value of another JSON type than the lane's example of the kind gives it (`seq`, the ids, a window's numbers, a call's count are numbers; a hold's `detail` is a string); a source that is not the program; a message id that is not the one built from the payload. `events.github_rate_malformed` counts them, and the table's skip index `has_malformed` lets it read only the granules that hold a malformed row.
`legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `message_id` | `String` | The message id, the envelope's `source_event_id`: the row's key. |
| `scope_kind` | `LowCardinality(String)` | The message's scope: `installation`, `app` (the calls under the App's own key, which GitHub charges to no installation) or `none` (the calls with a person's token, and each hold of scope `user`). |
| `scope_id` | `String` | The installation id, the App id, or the program's name for `none`. |
| `app_id` | `UInt64` | The App the scope belongs to; 0 where the message names none. |
| `installation_id` | `UInt64` | The installation; 0 where the message names none. |
| `account` | `String` | The installation's account; empty where the message names none. |
| `deployment` | `String` | The Kubernetes Deployment the process runs in (Dispatch, the broker), or the daemon's box id. |
| `project` | `LowCardinality(String)` | The Legion project a daemon serves; empty for Dispatch and the broker. |
| `program` | `LowCardinality(String)` | `dispatch`, `legion-daemon` or `broker`. |
| `process` | `String` | The pod name or host, with the pid. |
| `process_started_at` | `Nullable(DateTime64(9, 'UTC'))` | When the process started; with the process, it tells a restart under the same name and pid apart. Null where the message's time is out of the form. |
| `seq` | `UInt64` | The message's number, from 1 for each process, start time and scope. |
| `read_at` | `Nullable(DateTime64(9, 'UTC'))` | When the process read its counter for the message: its calls belong to the minute and hour of this time. Null where the message's time is out of the form. |
| `previous_read_at` | `Nullable(DateTime64(9, 'UTC'))` | The `read_at` of the process's message before it for the scope; null on seq 1. |
| `leaving` | `UInt8` | 1 on the last message of a scope that leaves the process's set, after which the scope's `seq` is no longer expected. |
| `windows` | `Array(Tuple(resource String, limit UInt64, remaining UInt64, used UInt64, reset Nullable(DateTime64(9, 'UTC'))))` | Each live rate window of the scope at the reading, as GitHub's answers gave it: its resource, limit, remaining, used and reset. |
| `callers` | `Array(Tuple(caller String, calls Array(Tuple(resource String, status_class String, count UInt64))))` | Every caller kind of the program's caller list, with its calls since the previous message by rate resource (`none` where no answer named one) and status class (`2xx`, `304`, `3xx`, `4xx`, `5xx`, or `error` for no answer); a caller that made none is listed with no call. Status class `refused` counts the calls the program refused locally under a hold: they never reached GitHub, so they are no call to it. |
| `holds_set` | `Array(Tuple(hold_id String, scope_kind String, scope_id String, stops String, stops_name String, started_at Nullable(DateTime64(9, 'UTC')), until Nullable(DateTime64(9, 'UTC')), cause String, detail String))` | Each hold the process set or moved since its previous message: its id (`<scope>@<started_at, unix ms>`, one for two processes that set the same hold, and one for a hold whose end a later write moved, so a later message can carry it again with a later `until` and a new detail), its scope (`installation`, `app` or `user`) and scope id, what it stopped (`all`, `resource` or `caller`, with `stops_name`), its start and end, its cause (`primary_limit`, `secondary_limit`, `budget_floor` or `own_backoff`) and the detail the program recorded. |
| `malformed` | `Array(String)` | Each field the message breaks the contract on, such as `read_at`, `windows.reset` or `holds_set.cause`; empty for a message in the form. |
| `source` | `String` | The envelope's source, which is the program. |
| `payload` | `String` | The message's payload as published, JSON. |
| `subject` | `String` | The subject it arrived on. |
| `project_key` | `String` | The project the message names, as `project`. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.github_rate_hour_cells

The calls of GitHub API use, kept as each `github_rate` message in the form is written: for each process's scope and hour by `read_at`, its calls by caller, rate resource and status class (`row_kind` 1), and on a row of `row_kind` 0 the messages written.
The key begins with `row_kind` and `status_class`, so a read of the rows that count the messages, of the calls, or of the refused calls reads those rows alone.
A materialized view of `events.github_rate` adds a row for each insert; rows of one key merge into one (`AggregatingMergeTree`). A message that lists one caller, resource and status class more than once adds them up first.
A message written twice, a copy, adds its calls to `calls` twice, and counts twice in `messages`; `calls_by_seq` keeps each seq's count once.
`events.github_use_hourly` reads `calls` where `messages` equals the seqs `events.github_rate_stream_hours` holds for the process's scope and hour, and `calls_by_seq` where they differ.
`legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `hour` | `DateTime('UTC')` | The hour of the messages' `read_at`. |
| `row_kind` | `UInt8` | 0 on the row that counts the messages, 1 on a row of calls. |
| `scope_kind` | `LowCardinality(String)` | The messages' scope: `installation`, `app` or `none`. |
| `scope_id` | `LowCardinality(String)` | The installation id, the App id, or the program for `none`. |
| `program` | `LowCardinality(String)` | The program that published them. |
| `project` | `LowCardinality(String)` | The project the messages name; empty for Dispatch and the broker. |
| `deployment` | `LowCardinality(String)` | The process's deployment. |
| `process` | `LowCardinality(String)` | The process. |
| `process_started` | `DateTime64(9, 'UTC')` | When the process started. |
| `caller` | `LowCardinality(String)` | The caller kind; empty on the row that counts the messages. |
| `resource` | `LowCardinality(String)` | The rate resource of the calls; empty on the row that counts the messages. |
| `status_class` | `LowCardinality(String)` | The status class of the calls. |
| `messages` | `SimpleAggregateFunction(sum, UInt64)` | On the row that counts them, the messages written in the hour, each copy counted; on a row of calls, the messages written with that call. |
| `calls` | `SimpleAggregateFunction(sum, UInt64)` | The calls, each copy's added. |
| `calls_by_seq` | `SimpleAggregateFunction(maxMap, Tuple(Array(UInt32), Array(UInt32)))` | Each seq of the hour that carried the call, with its count, once however often the message was written; empty on the row that counts the messages. |

### events.github_rate_stream_hours

For each process's scope and hour by `read_at`, which seqs its messages in the form hold, each once, and the `previous_read_at` of its first message: `events.github_use_hourly` finds in them each seq missing, and its hour, and the number of messages `events.github_rate_hour_cells` should have counted. The seqs are kept as their first and last and a mask of the seqs modulo 256, so a count of them is exact while an hour spans fewer than 256 seqs (60 at one message a minute); an hour that spans more reads `not collected`, and its calls are read from `calls_by_seq`.
A materialized view of `events.github_rate` adds a row for each insert; rows of one key merge into one. A copy changes no value.
`legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `hour` | `DateTime('UTC')` | The hour of the messages' `read_at`. |
| `scope_kind` | `LowCardinality(String)` | The messages' scope. |
| `scope_id` | `LowCardinality(String)` | The installation id, the App id, or the program for `none`. |
| `program` | `LowCardinality(String)` | The program. |
| `project` | `LowCardinality(String)` | The project the messages name; empty for Dispatch and the broker. |
| `deployment` | `LowCardinality(String)` | The process's deployment. |
| `process` | `LowCardinality(String)` | The process. |
| `process_started` | `DateTime64(9, 'UTC')` | When the process started. |
| `seq_first` | `SimpleAggregateFunction(min, UInt64)` | The hour's first seq. |
| `seq_last` | `SimpleAggregateFunction(max, UInt64)` | The hour's last seq. |
| `seq_bits` | `SimpleAggregateFunction(groupBitOr, UInt256)` | The seqs modulo 256, a bit each. |
| `first_previous_read_at` | `SimpleAggregateFunction(min, DateTime64(9, 'UTC'))` | The `previous_read_at` of the hour's first seq, the least of the hour's, since it grows with the seq: the `read_at` of the message before it, sent or lost. 2105-12-31 where the hour holds seq 1 alone. |

### events.github_rate_stream_days

For each process's scope and day by `read_at`, its last seq and the hour of its last message: `events.github_use_hourly` reads, for each process's scope, the message before the hours it reads, so a seq lost across the start of those hours is found. It also keeps the read time and `leaving` of the highest seq, to find processes whose reports have stopped.
A materialized view of `events.github_rate` adds a row for each insert; rows of one key merge into one. A copy changes no value.
`legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `scope_kind` | `LowCardinality(String)` | The messages' scope. |
| `scope_id` | `LowCardinality(String)` | The installation id, the App id, or the program for `none`. |
| `program` | `LowCardinality(String)` | The program. |
| `project` | `LowCardinality(String)` | The project the messages name; empty for Dispatch and the broker. |
| `deployment` | `LowCardinality(String)` | The process's deployment. |
| `process` | `LowCardinality(String)` | The process. |
| `process_started` | `DateTime64(9, 'UTC')` | When the process started. |
| `day` | `Date` | The day of the messages' `read_at`. |
| `seq_last` | `SimpleAggregateFunction(max, UInt64)` | The day's last seq. |
| `hour_last` | `SimpleAggregateFunction(max, DateTime('UTC'))` | The hour of the day's last message. |
| `last_report` | `AggregateFunction(argMax, Tuple(DateTime64(9, 'UTC'), UInt8), UInt64)` | The `read_at` and `leaving` of the process's highest seq that day. |

### events.github_rate_hour_callers

For each program's scope and hour by `read_at`, every caller its messages in the form list, and whether the last of them carried `leaving`.
A materialized view of `events.github_rate` adds a row for each insert; rows of one key merge into one. A copy changes no value.
`legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `hour` | `DateTime('UTC')` | The hour of the messages' `read_at`. |
| `scope_kind` | `LowCardinality(String)` | The messages' scope. |
| `scope_id` | `LowCardinality(String)` | The installation id, the App id, or the program for `none`. |
| `program` | `LowCardinality(String)` | The program. |
| `project` | `LowCardinality(String)` | The project the messages name; empty for Dispatch and the broker. |
| `listed_callers` | `SimpleAggregateFunction(groupUniqArrayArray, Array(String))` | Every caller the hour's messages list, with calls or with none. |
| `last_leaving` | `AggregateFunction(argMax, UInt8, DateTime64(9, 'UTC'))` | The `leaving` of the hour's last message by `read_at`. |

### events.github_rate_listed_callers

For each program's scope, every caller its messages in the form have ever listed: `events.github_use_hourly` names each of them in an hour that is `not collected`.
A materialized view of `events.github_rate` adds a row for each insert; rows of one key merge into one. A copy changes no value.
`legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `scope_kind` | `LowCardinality(String)` | The messages' scope. |
| `scope_id` | `LowCardinality(String)` | The installation id, the App id, or the program for `none`. |
| `program` | `LowCardinality(String)` | The program. |
| `project` | `LowCardinality(String)` | The project the messages name; empty for Dispatch and the broker. |
| `listed_callers` | `SimpleAggregateFunction(groupUniqArrayArray, Array(String))` | Every caller the program's messages have listed on the scope. |

### events.github_rate_holds

Each hold of each process, from the `holds_set` of its messages in the form: what each process reported of it, a row for each end (`until`) it reported. A hold whose end a later write moved keeps its id and comes again with a later `until` and the detail of that write, so each detail stays with its end.
A materialized view of `events.github_rate` adds a row for each insert; rows of one key merge into one. A copy changes no value.
`legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `program` | `LowCardinality(String)` | The program that set it. |
| `hold_id` | `String` | `<scope>@<started_at, unix ms>`. |
| `project` | `LowCardinality(String)` | The project the messages name; empty for Dispatch and the broker. |
| `process` | `String` | The process that reported it. |
| `process_started` | `DateTime64(9, 'UTC')` | When that process started. |
| `until` | `DateTime64(9, 'UTC')` | When it ended, as one or more of the process's messages reported it. |
| `hold_scope_kind` | `SimpleAggregateFunction(any, String)` | The hold's scope: `installation`, `app` or `user`. |
| `hold_scope_id` | `SimpleAggregateFunction(any, String)` | The installation, App or user. |
| `stops` | `SimpleAggregateFunction(any, String)` | What it stopped: `all`, `resource` or `caller`. |
| `stops_name` | `SimpleAggregateFunction(any, String)` | The resource or the caller it stopped. |
| `started_at` | `SimpleAggregateFunction(min, DateTime64(9, 'UTC'))` | When it started. |
| `cause` | `SimpleAggregateFunction(any, String)` | `primary_limit`, `secondary_limit`, `budget_floor` or `own_backoff`. |
| `detail` | `SimpleAggregateFunction(any, String)` | The detail the program recorded with that end. |
| `first_reported_at` | `SimpleAggregateFunction(min, DateTime64(9, 'UTC'))` | The `read_at` of the process's first message that carried it with that end. |

### events.github_rate_readings

Each quota reading of an installation or an App: each window of each message in the form of scope `installation` or `app`, keyed by its scope and then its reading, so a copy replaces it (`ReplacingMergeTree`) and a read of one scope reads that scope's readings.
A materialized view of `events.github_rate` adds them. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `reading_at` | `DateTime64(9, 'UTC')` | The message's `read_at`. |
| `scope_kind` | `LowCardinality(String)` | `installation` or `app`. |
| `scope_id` | `String` | The installation id or the App id. |
| `program` | `LowCardinality(String)` | The program that read it. |
| `project` | `LowCardinality(String)` | The project the message names; empty for Dispatch and the broker. |
| `deployment` | `LowCardinality(String)` | The process's deployment. |
| `process` | `LowCardinality(String)` | The process. |
| `process_started` | `DateTime64(9, 'UTC')` | When the process started. |
| `window_index` | `UInt32` | The window's place in the message's `windows`, from 1. |
| `app_id` | `UInt64` | The App. |
| `installation_id` | `UInt64` | The installation; 0 for an App's own key. |
| `account` | `LowCardinality(String)` | The installation's account; empty for an App. |
| `resource` | `LowCardinality(String)` | The window's rate resource. |
| `window_limit` | `UInt64` | The window's limit. |
| `remaining` | `UInt64` | What was left of it. |
| `used` | `UInt64` | What was used of it. |
| `reset` | `DateTime64(9, 'UTC')` | When the window resets. |

### events.envoy_delivery_ends

The listener's `refused_message_end`: the end of a stored message its session refused, or of one that became undeliverable, one row for each session, stream and stream sequence, however many listener pods emitted it.
Its rows come on `notifications.envoy.refused_message_end.<session>`, which the store reads once the listener's stream captures that lane; until then the table holds no row.
`legion_reader` reads them through `events.envoy_delivery_ends_public`.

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

Each project's visibility: a stream row (`is_snapshot` 0) for each of Dispatch's events that state it, `project.created`'s row and every `project.access_changed`, which carry the visibility after the write; and a snapshot row (`is_snapshot` 1) for each project at each Dispatch boot, at the project's Hp (see "Who reads what"), with the project's repositories.
A project's repositories are those of its newest snapshot row, by (`event_id`, `written_at`): a later visibility event, which names no repository, leaves them as the last boot read them.
A project's visibility is that of its row with the greatest (`event_id`, `is_snapshot`, `written_at`): read it from `events.public_projects`, or with `argMax(visibility, (event_id, is_snapshot, written_at))`.
It is a ReplacingMergeTree ordered by (`project_key`, `event_id`, `is_snapshot`), so a snapshot row and a stream row of one id are two rows no merge folds; of two boots' snapshot rows at one id, a merge keeps the later, and `written_at` tells the later before a merge.
`legion_reader` does not read it; the views below do.

| Column | Type | Meaning |
| --- | --- | --- |
| `project_key` | `String` | The project's key. |
| `visibility` | `LowCardinality(String)` | `public` or `private`. |
| `event_id` | `UInt64` | For a stream row, Dispatch's id of the event that stated it; for a snapshot row, the project's Hp. |
| `is_snapshot` | `UInt8` | 1 for a row of a boot snapshot, 0 for a row of an event; at one `event_id` the snapshot row decides. |
| `repositories` | `Array(String)` | For a snapshot row, the project's GitHub repositories as Dispatch counts them: its default repository and each repository one of its issues names, `owner/name` in lower case; empty for a stream row. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the event's bus row, or the snapshot row: the store's clock at the insert, so of two boots' snapshot rows at one `event_id` the later decides. |

## Views

### events.public_projects

The projects marked public: each project whose row of `events.project_visibility` with the greatest (`event_id`, `is_snapshot`, `written_at`) says `public`. Each view `legion_reader` reads keeps a row that names a project only where the project is here. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project_key` | `String` | A project marked public. |

### events.private_repositories

The repositories of the projects not marked public, each project's as its newest snapshot row lists them. GitHub's and the CI lane's views keep a row only when its repository is not here. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | A repository, `owner/name` in lower case, that a project not marked public names. |

### events.dispatch_events_public

`events.dispatch_events`' rows under the private rule: a row of a project marked public; no row of no project. `legion_reader` reads Dispatch's events here.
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

### events.legion_state_events_public

`events.legion_state_events`' rows under the private rule: a row that names a project marked public, and a row that names none. `legion_reader` reads the daemons' state events here.

| Column | Type | Meaning |
| --- | --- | --- |
| `deployment` | `LowCardinality(String)` | As `events.legion_state_events`. |
| `project` | `LowCardinality(String)` | As `events.legion_state_events`. |
| `state_id` | `String` | As `events.legion_state_events`. |
| `run` | `String` | As `events.legion_state_events`. |
| `seq` | `UInt64` | As `events.legion_state_events`. |
| `first_seq` | `UInt64` | As `events.legion_state_events`. |
| `last_seq` | `UInt64` | As `events.legion_state_events`. |
| `at` | `DateTime64(3, 'UTC')` | As `events.legion_state_events`. |
| `more` | `UInt8` | As `events.legion_state_events`. |
| `kind` | `LowCardinality(String)` | As `events.legion_state_events`. |
| `issue_key` | `String` | As `events.legion_state_events`. |
| `event` | `String` | As `events.legion_state_events`. |
| `project_key` | `String` | As `events.legion_state_events`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.legion_state_events`. |

### events.legion_worker_events_public

`events.legion_worker_events`' rows under the private rule: a row that names a project marked public, and a row that names none. `legion_reader` reads the daemons' worker events here.

| Column | Type | Meaning |
| --- | --- | --- |
| `deployment` | `LowCardinality(String)` | As `events.legion_worker_events`. |
| `project` | `LowCardinality(String)` | As `events.legion_worker_events`. |
| `run` | `String` | As `events.legion_worker_events`. |
| `outbox_key` | `String` | As `events.legion_worker_events`. |
| `event_index` | `UInt32` | As `events.legion_worker_events`. |
| `kind` | `LowCardinality(String)` | As `events.legion_worker_events`. |
| `issue_key` | `String` | As `events.legion_worker_events`. |
| `role` | `LowCardinality(String)` | As `events.legion_worker_events`. |
| `session` | `String` | As `events.legion_worker_events`. |
| `at` | `DateTime64(3, 'UTC')` | As `events.legion_worker_events`. |
| `event` | `String` | As `events.legion_worker_events`. |
| `project_key` | `String` | As `events.legion_worker_events`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.legion_worker_events`. |

### events.github_deliveries_public

`events.github_deliveries`' rows of a repository that no project not marked public names, a repository of no project among them; no row before Dispatch's first snapshot. `legion_reader` reads GitHub's lane here.

| Column | Type | Meaning |
| --- | --- | --- |
| `fact_key` | `String` | As `events.github_deliveries`. |
| `delivery_id` | `String` | As `events.github_deliveries`. |
| `event_id` | `String` | As `events.github_deliveries`. |
| `repository` | `String` | As `events.github_deliveries`. |
| `kind` | `LowCardinality(String)` | As `events.github_deliveries`. |
| `action` | `LowCardinality(String)` | As `events.github_deliveries`. |
| `number` | `UInt64` | As `events.github_deliveries`. |
| `received_at` | `DateTime64(3, 'UTC')` | As `events.github_deliveries`. |
| `payload` | `String` | As `events.github_deliveries`. |
| `subject` | `String` | As `events.github_deliveries`. |
| `project_key` | `String` | As `events.github_deliveries`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.github_deliveries`. |

### events.ci_jobs_public

`events.ci_jobs`' rows of a repository that no project not marked public names, a repository of no project among them; no row before Dispatch's first snapshot. `legion_reader` reads the CI lane's jobs here.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.ci_jobs`. |
| `run_id` | `UInt64` | As `events.ci_jobs`. |
| `run_attempt` | `UInt32` | As `events.ci_jobs`. |
| `job_id` | `UInt64` | As `events.ci_jobs`. |
| `action` | `LowCardinality(String)` | As `events.ci_jobs`. |
| `action_rank` | `UInt8` | As `events.ci_jobs`. |
| `status` | `LowCardinality(String)` | As `events.ci_jobs`. |
| `conclusion` | `LowCardinality(String)` | As `events.ci_jobs`. |
| `name` | `String` | As `events.ci_jobs`. |
| `workflow_name` | `String` | As `events.ci_jobs`. |
| `head_branch` | `String` | As `events.ci_jobs`. |
| `head_sha` | `String` | As `events.ci_jobs`. |
| `labels` | `Array(String)` | As `events.ci_jobs`. |
| `runner_name` | `String` | As `events.ci_jobs`. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.ci_jobs`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.ci_jobs`. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.ci_jobs`. |
| `delivery_id` | `String` | As `events.ci_jobs`. |
| `received_at` | `DateTime64(3, 'UTC')` | As `events.ci_jobs`. |
| `project_key` | `String` | As `events.ci_jobs`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.ci_jobs`. |
| `runner_group_name` | `String` | As `events.ci_jobs`. |
| `default_branch` | `String` | As `events.ci_jobs`. |
| `steps` | `Array(Tuple(number UInt32, name String, status String, conclusion String, started_at Nullable(DateTime64(3, 'UTC')), completed_at Nullable(DateTime64(3, 'UTC'))))` | As `events.ci_jobs`. |
| `steps_read` | `UInt8` | As `events.ci_jobs`. |

### events.ci_runs_public

`events.ci_runs`' rows of a repository that no project not marked public names, a repository of no project among them; no row before Dispatch's first snapshot. `legion_reader` reads the CI lane's runs here.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.ci_runs`. |
| `run_id` | `UInt64` | As `events.ci_runs`. |
| `run_attempt` | `UInt32` | As `events.ci_runs`. |
| `action` | `LowCardinality(String)` | As `events.ci_runs`. |
| `action_rank` | `UInt8` | As `events.ci_runs`. |
| `status` | `LowCardinality(String)` | As `events.ci_runs`. |
| `conclusion` | `LowCardinality(String)` | As `events.ci_runs`. |
| `workflow_id` | `UInt64` | As `events.ci_runs`. |
| `name` | `String` | As `events.ci_runs`. |
| `path` | `String` | As `events.ci_runs`. |
| `event` | `LowCardinality(String)` | As `events.ci_runs`. |
| `head_branch` | `String` | As `events.ci_runs`. |
| `head_sha` | `String` | As `events.ci_runs`. |
| `pull_requests` | `Array(UInt64)` | As `events.ci_runs`. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.ci_runs`. |
| `run_started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.ci_runs`. |
| `updated_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.ci_runs`. |
| `delivery_id` | `String` | As `events.ci_runs`. |
| `received_at` | `DateTime64(3, 'UTC')` | As `events.ci_runs`. |
| `project_key` | `String` | As `events.ci_runs`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.ci_runs`. |

### events.ci_markers_public

`events.ci_markers`' rows of a repository that no project not marked public names, a repository of no project among them; no row before Dispatch's first snapshot. `legion_reader` reads the CI lane's markers here.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.ci_markers`. |
| `delivery_id` | `String` | As `events.ci_markers`. |
| `event` | `LowCardinality(String)` | As `events.ci_markers`. |
| `object_id` | `UInt64` | As `events.ci_markers`. |
| `action` | `LowCardinality(String)` | As `events.ci_markers`. |
| `head_sha` | `String` | As `events.ci_markers`. |
| `body_bytes` | `UInt64` | As `events.ci_markers`. |
| `reason` | `String` | As `events.ci_markers`. |
| `received_at` | `DateTime64(3, 'UTC')` | As `events.ci_markers`. |
| `project_key` | `String` | As `events.ci_markers`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.ci_markers`. |

### events.envoy_delivery_ends_public

`events.envoy_delivery_ends`' rows under the private rule: a row that names a project marked public, and a row that names none. `legion_reader` reads the listener's `refused_message_end` here.

| Column | Type | Meaning |
| --- | --- | --- |
| `session_id` | `String` | As `events.envoy_delivery_ends`. |
| `stream_id` | `String` | As `events.envoy_delivery_ends`. |
| `stream_seq` | `UInt64` | As `events.envoy_delivery_ends`. |
| `outcome` | `LowCardinality(String)` | As `events.envoy_delivery_ends`. |
| `classes` | `Array(String)` | As `events.envoy_delivery_ends`. |
| `first_refusal_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.envoy_delivery_ends`. |
| `last_refusal_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.envoy_delivery_ends`. |
| `dispatch_delivery` | `String` | As `events.envoy_delivery_ends`. |
| `event` | `String` | As `events.envoy_delivery_ends`. |
| `project_key` | `String` | As `events.envoy_delivery_ends`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.envoy_delivery_ends`. |

### events.bus_freshness

How fresh the store is, with no subject and no body: one row for each stream, lane and minute that typed rows were written in, with their count and newest `written_at`. It counts what the views above keep: a Dispatch row of a project marked public, a daemon's or the listener's row that names a project marked public or names none, and a GitHub or CI row of a repository no project not marked public names. A copy the bus delivered twice counts twice until ClickHouse merges it.

| Column | Type | Meaning |
| --- | --- | --- |
| `stream` | `String` | `ENVOY_NOTIFICATIONS` or `ENVOY_CI_EVENTS`. |
| `lane` | `String` | The subject's second part: `dispatch`, `legion`, `github`, `envoy` or `ci`. |
| `minute` | `DateTime('UTC')` | The minute the rows were written in. |
| `row_count` | `UInt64` | How many typed rows were written in that minute. |
| `newest_written_at` | `DateTime64(3, 'UTC')` | The newest of their `written_at`. |

### events.github_rate_malformed

The `github_rate` messages that break their contract (`events.github_rate`'s `malformed`), counted: for each hour a message was first written in, its program and deployment, and each field it breaks, how many messages, of the messages of no project and of a project marked public. It names no project and no subject, so `legion_reader` reads it. A message delivered twice counts once.

| Column | Type | Meaning |
| --- | --- | --- |
| `hour` | `DateTime('UTC')` | The hour the store first wrote the message in: a malformed message may hold no `read_at`. |
| `program` | `String` | The program that published it. |
| `deployment` | `String` | Its deployment. |
| `field` | `String` | A field it breaks, as `events.github_rate`'s `malformed` names it. |
| `messages` | `UInt64` | How many messages break that field. |

### events.github_use_hourly

The calls of GitHub API use, the one engine of the panel's call figures: for each hour by `read_at` and each scope (an installation, an App's own key, or a program's `none` scope), each program's and caller's calls to GitHub by rate resource and status class, of no project or of a project marked public. A call of status class `refused`, which the program refused locally under a hold, never reached GitHub: it is in no row here, and `events.github_refused_hourly` gives it. It reads `events.github_rate_hour_cells`, `events.github_rate_stream_hours`, `events.github_rate_stream_days`, `events.github_rate_hour_callers` and `events.github_rate_listed_callers`, never `events.github_rate`'s rows, so each message in the form counts once. It reads the clock once, and the newest hour of `events.github_rate_hour_callers` once, and gives the rows `events.github_use_hourly_at` gives at that instant and over that window. No view and no reader calls GitHub.

- A caller reads 0 only where the hour's messages list it with no call to GitHub, `calls: []` or calls refused alone: one row with an empty `resource` and `status_class`.
- An hour of a program on a scope reads `not collected`, with a row of null `calls` for each caller the program lists on that scope, in two cases. Either a `seq` of one (`program`, `deployment`, `process`, `process_started_at`, `scope_kind`, `scope_id`) is missing in that hour, or the program sent no message of that scope in the hour and was expected. It is expected when it sent one in the 7 days before and the last one it sent before the hour did not carry `leaving`. A missing `seq`'s hour is read from the message after it: its `previous_read_at` is the `read_at` of the last missing message. One missing message's hour is known, and two or more span the hours from the message before them to that time.
- A collected hour reads `incomplete` when a process on that program and scope last reported in it without `leaving`, and its latest report is more than ten minutes old, even if other processes reported in that hour. This timeout is not proof of a crash: a later report from the process moves its last report and the earlier hour becomes collected again. A gap hour remains `not collected`. Calls in an incomplete hour are the observed calls and can be a lower bound.
- The rows run from a program's first hour on the scope, or the first hour in the window of a run of lost messages that began before it, to the current hour, or to 7 days after its last message, whichever is first. Both hourly views cover the 35 days up to the newest hour in `events.github_rate_hour_callers` of no project or of a project marked public, or the current hour if it is sooner. The calls view reads 7 days more, for the hours before each hour it gives, and each process's last seq before those days, so a read grows with the tables only by a row of `events.github_rate_stream_days` for each process scope and day, an hour of `events.github_rate_hour_callers` for each program scope and hour, and a row of `events.github_rate_listed_callers` for each program scope: a few MB a year at one message a minute from each of 183 process scopes.

| Column | Type | Meaning |
| --- | --- | --- |
| `hour` | `DateTime('UTC')` | The hour, by the messages' `read_at`. |
| `scope_kind` | `LowCardinality(String)` | `installation`, `app` (the calls under the App's own key) or `none`. |
| `scope_id` | `String` | The installation id, the App id, or the program for `none`. |
| `program` | `LowCardinality(String)` | `dispatch`, `legion-daemon` or `broker`. |
| `caller` | `String` | A caller kind of the program's list. |
| `resource` | `String` | The rate resource; empty for a caller with no call, and in a row `not collected`. |
| `status_class` | `String` | `2xx`, `304`, `3xx`, `4xx`, `5xx` or `error` (no answer); empty where `resource` is. |
| `calls` | `Nullable(UInt64)` | The observed calls in the hour; 0 for a caller listed with no call; null where the hour is `not collected`. An `incomplete` figure can be a lower bound. |
| `state` | `String` | `collected`, `incomplete`, or `not collected`. |

### events.github_refused_hourly

The refused calls, apart from the calls to GitHub: for each row of `events.github_use_hourly`'s hours, scopes, programs and callers, the calls the caller had refused locally under a hold (status class `refused`), by rate resource, of no project or of a project marked public. It reads the clock and the window once, as `events.github_use_hourly` does, and takes the hours and their state from `events.github_use_hourly_at` at that instant and over that window, and `events.github_rate_hour_cells`' refused calls by seq from the same first hour, so a message written twice counts once, and its rows are those of one instant whichever order ClickHouse reads a query's clocks in.

- A caller with no refused call in a `collected` or `incomplete` hour reads 0, with an empty `resource`. An incomplete figure can be a lower bound.
- An hour `not collected` reads null for each caller, never a figure.

| Column | Type | Meaning |
| --- | --- | --- |
| `hour` | `DateTime('UTC')` | The hour, by the messages' `read_at`. |
| `scope_kind` | `LowCardinality(String)` | `installation`, `app` (the calls under the App's own key) or `none`. |
| `scope_id` | `String` | The installation id, the App id, or the program for `none`. |
| `program` | `LowCardinality(String)` | `dispatch`, `legion-daemon` or `broker`. |
| `caller` | `String` | A caller kind of the program's list. |
| `resource` | `String` | The rate resource of the refused calls; empty where the caller had none, and in a row `not collected`. |
| `refused` | `Nullable(UInt64)` | The calls refused in the hour; 0 where the caller had none; null where the hour is `not collected`. |
| `state` | `String` | `collected`, `incomplete`, or `not collected`, as `events.github_use_hourly` gives the hour. |

### events.github_use_hourly_at

The figures of `events.github_use_hourly` at an instant and over a window its caller gives, read as `events.github_use_hourly_at(at = …, first_hour = …)`: `at`, a `DateTime64(9, 'UTC')`, stands for the current time (the window's last hour and the ten-minute timeout of `incomplete`), and `first_hour`, a `DateTime('UTC')`, is the window's first hour. It reads no clock. ClickHouse reads the clock once for each view of a query, in an order it does not fix, so `events.github_use_hourly` and `events.github_refused_hourly` each read the clock and the newest hour of `events.github_rate_hour_callers` of no project or of a project marked public once and give both to this view; the hours of `events.github_refused_hourly` and its refused calls then come from one instant. Its columns are those of `events.github_use_hourly`; ClickHouse lists none for a parameterized view. `legion_dispatch_reader` reads it; `legion_reader` reads it through those two views alone.

### events.github_quota

The quota: each installation's and App's rate windows at each reading of each process, of no project or of a project marked public, read from `events.github_rate_readings`, whose key begins with the scope and then the reading's time: a read of one scope over a time range reads that range of that scope.

| Column | Type | Meaning |
| --- | --- | --- |
| `read_at` | `DateTime64(9, 'UTC')` | When the process read its counter. |
| `scope_kind` | `LowCardinality(String)` | `installation` or `app`. |
| `scope_id` | `String` | The installation id or the App id. |
| `app_id` | `UInt64` | The App. |
| `installation_id` | `UInt64` | The installation; 0 for an App's own key. |
| `account` | `String` | The installation's account; empty for an App. |
| `program` | `LowCardinality(String)` | The program that read it. |
| `deployment` | `String` | Its deployment. |
| `process` | `String` | Its process. |
| `resource` | `String` | The window's rate resource, such as `core` or `graphql`. |
| `limit` | `UInt64` | The window's limit. |
| `remaining` | `UInt64` | What was left of it at the reading. |
| `used` | `UInt64` | What was used of it. |
| `reset` | `DateTime64(9, 'UTC')` | When the window resets. |

### events.github_holds

The holds: one row for each program and `hold_id` of the messages' `holds_set`, of no project or of a project marked public, read from `events.github_rate_holds`. Two processes that set the same hold report one `hold_id`, so they give one row. Two holds of one scope with a free time between them have two ids, so they are two rows. A hold of under a minute is in the next message, so it is a row. A hold whose end a later write moved keeps its id, so it is one row with its latest end and the detail written with that end (`argMax(detail, until)`).

| Column | Type | Meaning |
| --- | --- | --- |
| `program` | `LowCardinality(String)` | The program that set it. |
| `hold_id` | `String` | `<scope>@<started_at, unix ms>`. |
| `scope_kind` | `String` | `installation`, `app` or `user` (a `user` hold comes in a `none` message). |
| `scope_id` | `String` | The installation, App or user. |
| `stops` | `String` | What it stopped: `all`, `resource` or `caller`. |
| `stops_name` | `String` | The resource or the caller it stopped; empty for `all`. |
| `started_at` | `DateTime64(9, 'UTC')` | When it started, the earliest any process reported. |
| `until` | `DateTime64(9, 'UTC')` | When it ended, the latest any process reported. |
| `cause` | `String` | `primary_limit`, `secondary_limit`, `budget_floor` or `own_backoff`. |
| `detail` | `String` | The detail the program recorded with the latest `until`. |
| `first_reported_at` | `DateTime64(9, 'UTC')` | The `read_at` of the first message that carried it. |
| `processes` | `UInt64` | How many processes, by process and start time, reported it. |

### events.ci_job_steps

Each step of each job of `events.ci_jobs` whose delivery was read for its steps (`steps_read` 1), one row per step, from the job's latest action. A job written before migration `20261222064550_repository_ci` has no row here: its steps read not collected.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.ci_jobs`. |
| `run_id` | `UInt64` | As `events.ci_jobs`. |
| `run_attempt` | `UInt32` | As `events.ci_jobs`. |
| `job_id` | `UInt64` | As `events.ci_jobs`. |
| `job` | `String` | The job's name. |
| `workflow_name` | `String` | As `events.ci_jobs`. |
| `head_sha` | `String` | As `events.ci_jobs`. |
| `number` | `UInt32` | The step's number in its job. |
| `step` | `String` | The step's name. |
| `status` | `String` | The step's status. |
| `conclusion` | `String` | The step's conclusion, such as `success` or `skipped`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | When it started; null where it did not run. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | When it ended; null where it did not run. |
| `seconds` | `Nullable(Float64)` | Its start to its end; null where either is missing or the end is before the start. |

### events.ci_job_steps_public

`events.ci_job_steps`' rows of a repository that no project not marked public names; no row before Dispatch's first snapshot. `legion_reader` reads job steps here.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.ci_job_steps`. |
| `run_id` | `UInt64` | As `events.ci_job_steps`. |
| `run_attempt` | `UInt32` | As `events.ci_job_steps`. |
| `job_id` | `UInt64` | As `events.ci_job_steps`. |
| `job` | `String` | As `events.ci_job_steps`. |
| `workflow_name` | `String` | As `events.ci_job_steps`. |
| `head_sha` | `String` | As `events.ci_job_steps`. |
| `number` | `UInt32` | As `events.ci_job_steps`. |
| `step` | `String` | As `events.ci_job_steps`. |
| `status` | `String` | As `events.ci_job_steps`. |
| `conclusion` | `String` | As `events.ci_job_steps`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.ci_job_steps`. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.ci_job_steps`. |
| `seconds` | `Nullable(Float64)` | As `events.ci_job_steps`. |

## Repository CI

The views of R17 (CI time in every repository) for one repository over one window, each read as `events.<view>(repository = 'owner/name', since = '…', until = '…')`: `repository` in any case, `since` and `until` `DateTime64(3, 'UTC')`, the window `[since, until)`, so a day or the 7 days before it is one read. The wait views also take `required`, an `Array(String)` of the check names the default branch requires, as the repository's ruleset lists them (`GET /repos/{owner}/{repo}/rules/branches/{branch}`, its `required_status_checks`): no source in the store holds a ruleset yet. Each median and 90th percentile is by nearest rank: the value at place ⌈p·n⌉ of the n values in order.

Each view `X` has `X_public`, which takes the same parameters and gives `X`'s rows only where Dispatch's first snapshot is stored and no project not marked public names the repository, as `events.ci_jobs_public` keeps a row; `legion_reader` reads only the `_public` views, and `legion_dispatch_reader` reads both. `events.repository_ci_heads` and `events.repository_ci_queue_moves` are the other views' inputs and have no `_public` view. ClickHouse lists no column of a view with parameters, so the columns below are in lists the reference check does not read.

A job is read from its newest action in `events.ci_jobs`, a run attempt from `events.ci_runs`, and the merge queue's moves from `events.github_deliveries`. A run's `kind` is `pull_request` for event `pull_request` or `pull_request_target`, `merge_group` for a merge-queue run, and its event otherwise. A run's `pull_request` is the first its payload lists, 0 where it lists none (a fork's run), and a merge group's is the one its branch names, `gh-readonly-queue/<base>/pr-<N>-<sha>`.

Each of R17's figures reads from the store, in the views below, but for these parts of them, each named with the record the store would need and does not hold:

- A build-cluster Job's parts on a critical path (create-to-pod, image pull, the command and the rest): ci-route's timing record of each Job, keyed by repository, run, attempt and job, which R17 puts on the CI lane and no producer publishes yet. A step that submits such a Job is one `step` part of `events.repository_ci_wait_parts`.
- The ceiling each job runs under, its `timeout-minutes`, and the merge queue's status check timeout: the workflow files and ruleset of the daily repository read. So R7's comparison of a ceiling with the one R7 allows, and with the day before's, is not given, though the ceiling R7 allows is (`events.repository_ci_ceilings`, `r7_ceiling_minutes` of `events.repository_ci_wait_summary`), and a cancelled job is judged timed out at GitHub's default of 360 minutes.
- R3's exception for new proofs: `cilists.py`'s `PROOF_LIST` and each run's changed files, of the daily repository read.
- Which repositories R5's label count applies to (`cilists.py`'s `LABEL_REPOS`) and which push jobs it leaves out (`DEPLOY_LIST`): `events.repository_ci_r5_counts` gives the count of every repository and every push job.
- Completeness against GitHub: the deliveries GitHub's delivery log lists, which the redelivery sweep does not publish. `events.repository_ci_completeness` gives what the store's records alone show.
- The dollars theorem-labs paid for its GitHub-hosted minutes: GitHub's bill. `events.repository_ci_runner_minutes` prices every minute by the price list.
- The merge queue's other time, a push to a trusted verdict: no check marks a verdict as trusted, so no record exists.

### events.repository_ci_runs

Each run attempt whose time is in the window: a first attempt's `created_at`, a later attempt's `run_started_at`, since GitHub gives every attempt of a run the first one's `created_at`.

| Column | Meaning |
| --- | --- |
| `repository`, `run_id`, `run_attempt` | The attempt. |
| `workflow`, `path` | The run's name, which a workflow's `run-name` can make differ from run to run, and its workflow file, which the views group by. |
| `event`, `kind`, `pull_request` | GitHub's event, the run's kind and its pull request, as above. |
| `head_branch`, `head_sha` | What the run ran on. |
| `status`, `conclusion` | As GitHub gave them last. |
| `created_at`, `attempt_at` | The run's creation, and the attempt's time that places it in the window. |
| `completed_at` | The attempt's `updated_at` once it completed; null before. |
| `trigger` | For a pull-request run, the action of the pull request's delivery that started it. GitHub's run names its event and not the event's action, so the store reads it from the pull request's deliveries in `events.github_deliveries` received at most 120 s before the run's creation and 0.5 s after it: the one received last, unless a delivery that moved the head to the run's commit (`opened`, `synchronize` or `reopened`) was received within 5 s before it, which then wins, since a push and an edit sent together start runs that cannot be told apart by time. Empty where no delivery is held, and for every other run. |
| `edit_triggered` | 1 where `trigger` is `edited`: an edit of the pull request's title or body, which leaves the head's code as it was. On cybermonklabs/legion's runs of 2026-12-20 and 2026-12-21 the rule typed 4,467 of the 4,692 runs of `pr-title.yaml`, which runs on `edited` alone, as edit-triggered, and 13 of the 6,264 runs of `ci.yaml`, which never runs on it. |

A run with no job is a run of this view that no row of `events.repository_ci_jobs` names; `events.repository_ci_rework` counts its jobs.

### events.repository_ci_jobs

Each job of the attempts of `events.repository_ci_runs`, with its `labels`, its run's `workflow`, `path`, `event`, `kind`, `pull_request`, creation (`run_created_at`), status (`run_status`), end (`run_completed_at`) and `edit_triggered`, and INFRA-4858's R3 time.

| Column | Meaning |
| --- | --- |
| `job_id`, `name`, `head_sha`, `status`, `conclusion` | The job. |
| `queued_at`, `started_at`, `completed_at` | Its creation, start and end. |
| `runner_name`, `runner_group_name` | The runner that took it and its group. |
| `runner_kind` | `GitHub-hosted standard` (group `GitHub Actions`), `GitHub-hosted larger` (group `proofs`), `self-hosted` (any other group), `none` (no runner took it) or `not collected` (a row of `steps_read` 0). |
| `ran` | 1 where a runner took it and it completed with an end at or after its start. GitHub gives a job no runner took a start equal to its creation. |
| `runner_wait_seconds` | Its creation to its start, or to its end where it did not run. |
| `job_seconds` | Its start to its end where it ran (R3's time). |
| `runner_minutes` | That time rounded up to a whole minute; 0 where it did not run. |
| `timed_out` | 1 where it ran, ended `cancelled` and ran 360 minutes: no source gives its own ceiling, so GitHub's default stands for it. |
| `counted` | R3's rule: 1 where it ran and did not end `cancelled`, or timed out. |
| `steps_read`, `steps` | As `events.ci_jobs`. |

### events.repository_ci_job_times

INFRA-4858's R3 job times: for each workflow file (`path`), `name` and `kind`, the counted jobs' count (`jobs`), `median_seconds`, `p90_seconds` and `max_seconds`, and `reaches_bar`, 1 where the 90th percentile is 45 minutes or more.

### events.repository_ci_heads

Each pull-request head and merge group whose first run of a required workflow was made in the window. A required workflow's run is a first attempt on the head with a job named one of `required`. A run an edit of the pull request started (`edit_triggered`) leaves the head's code as it was, so it is no part of the wait: `edit_runs` counts such runs of a required workflow on the head, and `edit_run_seconds` adds their times, each from its creation to its end. The heads are those with a first attempt made in the window, and each head's runs and jobs are read from its first run to its last, whenever they were made, so a head's start, its wait and whether it is in the window are the same in a query of a day and of a week. A head is open while one of its other runs or their jobs has not completed. `jobs` holds each completed job of those runs as (`run_id`, `job_id`, `path`, `name`, `queued_at`, `started_at`, `completed_at`, `ran`, `steps_read`, `steps`), and `run_times` each run's (`run_id`, `created_at`).

### events.repository_ci_waits

The wait of each pull-request head and merge group, as INFRA-4858's R3 holds it: from the creation of the head's first run of a required workflow to the end of the last job of those runs, first attempts only, leaving out each run an edit of the pull request started, which the head's edit-run figures give apart.

| Column | Meaning |
| --- | --- |
| `kind`, `head_sha`, `pull_request` | The head: `pull_request` or `merge_group`. |
| `first_run_at`, `last_job_at` | The wait's start and end; the end null while it is open. |
| `wait_seconds` | The wait; null while it is open. |
| `is_open` | 1 while one of its runs or jobs has not completed. |
| `runs`, `job_count` | Its required runs and their completed jobs. |
| `edit_runs`, `edit_run_seconds` | The head's runs of a required workflow that an edit of the pull request started, and their times added, each from its creation to its end; none of them counts in the wait. |

### events.repository_ci_wait_summary

For `pull_request` and for `merge_group`: `waits` (the ended waits), `open`, `median_seconds`, `p90_seconds`, `max_seconds`, and `reaches_bar`, 1 where the 90th percentile is 45 minutes or more. For merge groups, `r7_ceiling_minutes` is the highest status check timeout INFRA-4858's R7 allows the merge queue: the larger of 45 minutes and the longest ended wait, rounded up to the next 5 minutes. `state` is `measured`, or `no required check` where `required` is empty, and then every figure is null.

### events.repository_ci_wait_parts

The critical path of each ended wait, split into parts that add up to it (`wait_seconds`). The path ends with the job that ended last; the job before each job on it is the job of the same run that ended last at or before that job's queued time, since GitHub queues a job once the jobs it needs have ended and no delivery carries a job's `needs`. Each row is a part, in order (`part_index`), with the workflow file (`path`), `job` and `step` where they apply, and its `seconds`:

- `later run`: the head's first run's creation to the creation of the run on the path, where that run was made later;
- `run queue`: that run's creation to the queued time of its first job on the path;
- `runner wait`: a job's queued time to its start, or to its end where it did not run;
- `step`: a step's start to its end, for each step of the job that has both;
- `outside steps`: the rest of the job's time;
- `job`: the job's whole time, where its steps were not collected;
- `between jobs`: one job's end to the next job's queued time, named for the next job.

A part is the difference of GitHub's own times as they stand, so the parts add up to the wait. Where GitHub's times put a part's end before its start, as for a skipped job completed a second before it was queued, the part is negative and `inconsistent` is 1; the parts are not clamped at 0, and `events.repository_ci_wait_part_ranks` counts them. On a copy of cybermonklabs/legion's rows of 2026-12-21, 2,607 of 36,064 parts were negative, the lowest -10 s. A step that submits a build-cluster Job is one part: the store holds no ci-route record of that Job's parts.

### events.repository_ci_wait_part_ranks

The parts ranked (`rank`), for `pull_request` and `merge_group` apart, by `mean_minutes`: the part's minutes, by `part`, `path`, `job` and `step`, summed over the heads whose wait is at or above the 90th percentile and divided by how many such heads there are (`heads`), a head without the part counting 0; `heads_with_part` is how many of them hold it, and `inconsistent_parts` how many of its parts are negative.

### events.repository_ci_queue_moves

Each move of the repository's pull requests in the merge queue, of every time: `pull_request`, `action` (`enqueued` or `dequeued`), `at`, `reason` (GitHub's reason of a removal) and the pull request's `merged_at`, null where it did not merge. `at` is when Envoy's ingress received the delivery (`received_at`): the pull request's `updated_at`, which the delivery also carries, does not move when the queue takes or drops it (pull request 11108 of cybermonklabs/legion: queued at 06:07:11Z and dropped at 07:56:57Z in its timeline, both deliveries received within 2 s of those times, both with `updated_at` 05:56:56Z). The store keeps the last copy of a delivery GitHub sent again, so such a move reads the time of its last copy. `is_merge` is 1 for a removal of reason `MERGE`, or one the pull request's merge follows within 1 s, since GitHub records the removal 0 to 1 s before the merge.

### events.repository_ci_queue_times

For each pull request merged in the window after an entry into the merge queue: `first_entered_at`, `merged_at`, `queue_seconds` between them, and `entries` and `removals` (removals that are no merge) before the merge.

### events.repository_ci_queue_removals

Each removal from the merge queue in the window that is no merge: `pull_request`, `removed_at`, `reason`, and `merged_later`, 1 where the pull request merged since.

### events.repository_ci_rework

The work done again, one row per `item`, with its run, job, `workflow`, `path`, `name`, head and pull request, its `runner_minutes` (the runner-minutes of its jobs) and its `jobs`:

- `re-run`: a run attempt after the first at the same head;
- `cancelled run`: a run attempt that ended `cancelled`, one with no job included (`jobs` 0);
- `double run`: a job that ran in a pull request's merge group after a job of the same workflow file and name ran on that pull request; `over_ten` is 1 where that job's 90th percentile on pull requests in the window is over 10 minutes, which INFRA-4858's R5 forbids;
- `cancelled job`: a job that ran and ended `cancelled`, with `timed_out` as `events.repository_ci_jobs` gives it.

### events.repository_ci_rework_summary

By `item`: `items`, `runner_minutes`, `jobless` (the re-runs and cancelled runs with no job), `timed_out` and `over_ten`.

### events.repository_ci_runner_minutes

By `runner_kind` and `price_class`: the `jobs` that ran, their `runner_minutes`, each job's time rounded up to a whole minute, `dollars_per_minute` and `dollars`. The class is read from the job's first label as theorem-labs/agent-infra's `spend/github-actions/load.sh` (`price_jq`, at `9c136260ae77`) reads it: a label that names its cores (`ubuntu-24.04-4core`) is that larger runner, `ubuntu-slim` the 1-core runner and another `ubuntu` label the standard 2-core runner, with arm, Windows, GPU and macOS apart. A self-hosted pool's minute costs as a GitHub-hosted Linux runner with as many cores as the pool declares, or the next larger size (INFRA-4858's R3); the pool's cores are read from its label's `<N>cpu` (`linux-16cpu-ephemeral`), and a label that names none is the class `unpriced:<label>`, with null dollars: its pool's cores are in agent-infra's `cluster-grants`, which the store does not hold. The prices are `spend/github-actions/runner_prices.json` at the same commit, which GitHub's runner pricing page gave on 2026-10-28.

### events.repository_ci_r5_counts

INFRA-4858's R5 counts, by `figure`, each with its `items` and their `runner_minutes`: `double run over 10 minutes`, the double runs of `events.repository_ci_rework` with `over_ten`; `run by hand of a pull-request workflow`, each `workflow_dispatch` run in the window of a workflow file that the store holds a pull-request run of, whenever that run was made (a file that only a pull-request workflow calls counts only when it ran on a pull request itself); `run a label started`, each pull-request run whose `trigger` is `labeled` or `unlabeled`; and `job on a push to the default branch`, each job of a run on a push to the default branch of `events.repository_ci_merges`. R5 holds the label count only in the repositories of `LABEL_REPOS` and the push count only off `DEPLOY_LIST`, lists the store does not hold.

### events.repository_ci_ceilings

INFRA-4858's R7 ceilings that the store's records give: for each workflow file (`path`) and job `name` of the jobs R3 holds (runs on a pull request, a merge group or a push), the `jobs` that ran, the longest time among its runs that reached their end (ran and did not end `cancelled`, `longest_seconds`), the `run_id`, `run_attempt` and `job_id` that set it, and `r7_ceiling_minutes`, the highest `timeout-minutes` R7 allows the job: the larger of 45 minutes and that time rounded up to the next 5 minutes.

### events.repository_ci_completeness

For each `hour` that holds a run attempt, a job that no held run attempt names, or a marker: the `runs` held, the `completed_runs` GitHub's delivery says completed, those with no job held (`jobless_runs`), those whose every held job completed (`runs_all_jobs_ended`) and their `share_all_jobs_ended` of the completed runs that hold a job, the `orphan_jobs` held, by their queued hour, that no held run attempt names, and the CI lane's `markers` received in the hour, deliveries too large to store whole. An hour with no run attempt reads 0 runs and a null share. A completed run whose held job never completed lost that job's last delivery.

### events.repository_ci_merges

The pull requests merged in the window (`merged`, by their `merged_at`), those of them into the default branch (`merged_into_default`), the run attempts of the window (`runs`) and `runs_per_merged`, runs for each pull request merged into the default branch. `default_branch` is the newest the repository's `workflow_job` deliveries named; where the store read none, it is empty and the default branch's figures are null.

## Queries

Each Dispatch event of an issue, in the order Dispatch wrote them, as `legion_reader` reads them:

```sql
SELECT event_id, issued_at, type, actor_id, payload
FROM events.dispatch_events_public
WHERE project = 'ACME' AND issue_key = 'ACME-12'
ORDER BY event_id
LIMIT 1 BY event_id
```

Each phase an issue moved to, as its daemon committed it, as `legion_reader` reads them through the view: `LIMIT 1 BY` the table's key keeps one row of each event, as `FINAL` does on the table, which `legion_dispatch_reader` reads.

```sql
SELECT at, seq, JSONExtractString(change, 'new') AS phase
FROM events.legion_state_events_public
ARRAY JOIN JSONExtractArrayRaw(event, 'changes') AS change
WHERE project = 'ACME' AND issue_key = 'ACME-12' AND JSONExtractString(change, 'field') = 'phase'
ORDER BY state_id, seq
LIMIT 1 BY deployment, state_id, run, seq
```

Each worker a daemon launched for an issue, with its session:

```sql
SELECT at, role, session, JSONExtractString(event, 'start') AS start
FROM events.legion_worker_events_public
WHERE project = 'ACME' AND issue_key = 'ACME-12' AND kind = 'launch'
ORDER BY at
LIMIT 1 BY deployment, run, outbox_key, event_index
```

The GitHub deliveries of one pull request:

```sql
SELECT received_at, kind, action, delivery_id
FROM events.github_deliveries_public
WHERE repository = 'acme/widgets' AND number = 7
ORDER BY received_at
LIMIT 1 BY fact_key
```

Each job of a repository's last day, with the time it waited for a runner and the time it ran, as `legion_reader` reads them: `LIMIT 1 BY` the job, after the latest action first, keeps the row `FINAL` keeps on the table:

```sql
SELECT run_id, run_attempt, name, action, conclusion,
    dateDiff('second', created_at, started_at) AS queued_seconds,
    dateDiff('second', started_at, completed_at) AS ran_seconds
FROM (
    SELECT * FROM events.ci_jobs_public
    WHERE repository = 'acme/widgets' AND created_at > now() - INTERVAL 1 DAY
    ORDER BY action_rank DESC
    LIMIT 1 BY repository, run_id, run_attempt, job_id
)
ORDER BY created_at
```

The jobs queued or running now:

```sql
SELECT repository, run_id, job_id, name, action, created_at
FROM (
    SELECT * FROM events.ci_jobs_public
    ORDER BY action_rank DESC
    LIMIT 1 BY repository, run_id, run_attempt, job_id
)
WHERE action != 'completed'
ORDER BY created_at
```

Each message a session refused before it ended, and how long the refusals lasted:

```sql
SELECT session_id, stream_seq, outcome, classes, dateDiff('second', first_refusal_at, last_refusal_at) AS refused_seconds
FROM events.envoy_delivery_ends_public
WHERE session_id = 'ses_example'
ORDER BY stream_seq
LIMIT 1 BY session_id, stream_id, stream_seq
```

How far behind each lane is, by its newest row:

```sql
SELECT stream, lane, max(newest_written_at) AS newest, sum(row_count) AS typed_rows
FROM events.bus_freshness
WHERE minute > now() - INTERVAL 1 HOUR
GROUP BY stream, lane
```

Each caller's calls to GitHub under one installation by hour, rate resource and status class over the last day, as `legion_reader` reads them; a caller listed with no call reads 0, and an hour with missing figures reads `not collected`:

```sql
SELECT hour, program, caller, resource, status_class, calls, state
FROM events.github_use_hourly
WHERE scope_kind = 'installation' AND scope_id = '171974194' AND hour >= now() - INTERVAL 1 DAY
ORDER BY hour, program, caller, resource, status_class
```

The malformed `github_rate` messages of the last day, by field:

```sql
SELECT field, program, sum(messages) AS messages
FROM events.github_rate_malformed
WHERE hour > now() - INTERVAL 1 DAY
GROUP BY field, program
```
