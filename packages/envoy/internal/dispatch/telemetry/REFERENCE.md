# Legion's event store in ClickHouse

Dispatch's server applies the store's migrations (`schema/`) at boot when `DISPATCH_CLICKHOUSE_URL` is set.
ClickHouse reads the bus itself: each NATS table pulls from its own JetStream durable, and its materialized view writes each message into `events.bus`.
A view on `events.bus` fills each typed table as rows arrive.

Each typed table keeps one row for each event under its owner's id, also when the bus delivers the event more than once.
It is a ReplacingMergeTree on that id, so until ClickHouse merges its parts a table can hold the same event twice.
Read it with `FINAL`, or count its owner ids, to count each event once.

Every table and view is in the database `events`, which the deployment makes before the first migration, with the `Replicated` engine: the migrations' access statements run `ON CLUSTER events`, the cluster of that database.
The deployment must also keep ClickHouse's access entities (roles, settings profiles and grants) in replicated storage, a `<replicated>` entry of `<user_directories>`.
A server that keeps them in `local_directory` holds each one on the replica that made it alone, and the migrations run once, so a replica the autoscaler adds later has no reader role and refuses a reader's query.
The role `legion_reader` reads every table below but the NATS tables.
The role `legion_dispatch_reader` reads the same with Dispatch's read limits: 5 s, 2 threads, 2 GB of memory, 200 MB read and 100,000 result rows a query, and a query past one of them fails.
A query of that role may lower a limit; it can neither raise one nor take it away by setting it to 0, which ClickHouse reads as no limit.
The deployment makes the users and grants them these roles.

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

Each message the NATS tables read, as it arrived: a message the bus delivered twice is two rows, unless the two inserts that carried it were identical byte for byte, which a Replicated table keeps once.

| Column | Type | Meaning |
| --- | --- | --- |
| `stream` | `LowCardinality(String)` | The JetStream stream: `ENVOY_NOTIFICATIONS` or `ENVOY_CI_EVENTS`. |
| `subject` | `String` | The NATS subject the message was stored under. |
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |
| `body` | `String` | The message's bytes: an Envoy envelope for every lane but the listener's `refused_message_end`, which may be its bare event. |

### events.dispatch_events

Dispatch's event log rows: every event of an issue, a document or a project, from its outbox, one row for each Dispatch event id.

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
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |

### events.dispatch_records

The Legion records of a run of an issue (`step.recorded`, `plan.recorded`), rows of Dispatch's event log that no issue owns, one row for each Dispatch event id.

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
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |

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
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |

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
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |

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
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |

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
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |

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
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |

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
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |

### events.envoy_delivery_ends

The listener's `refused_message_end`: the end of a stored message its session refused, or of one that became undeliverable, one row for each session, stream and stream sequence, however many listener pods emitted it.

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
| `written_at` | `DateTime64(3, 'UTC')` | When ClickHouse wrote the row. |

### events.alert_rules

Each alert rule the event store's alert runner (`packages/envoy/cmd/alert-runner`) runs: a query, a schedule and a route.
A rule set is one owner's, every rule's `name` begins with its `owner` and a dot, and the runner runs each owner's newest `version` alone.
One row for each `name`: a later version of a rule replaces the row of its earlier one.

| Column | Type | Meaning |
| --- | --- | --- |
| `name` | `String` | The rule's name, `<owner>.<rule>`. |
| `query` | `String` | The query, which returns `item`, `issue_key` and `detail` by name, and `tree_root` as well where the route reads it. Any other column it returns is ignored. |
| `schedule` | `String` | How often the rule runs, a Go duration such as `1h`. |
| `route` | `String` | Where an item goes: `tree-architect` (the default), `shadow` (run and record, send nothing), or a role token such as `legion-infra-controller`. |
| `owner` | `LowCardinality(String)` | The rule set the rule belongs to. |
| `version` | `UInt32` | The owner's rule set version this row belongs to. |
| `sources` | `Array(String)` | The keys of what the rule's query reads. A rule that names none is refused at load. |

### events.alert_state

Each rule's item as the runner last left it: one row for each `(rule, item_key)`, replaced by the row with the latest `last_at`.
An item fires when a rule's query first returns it, and again the repeat interval later while the query still returns it; each firing is sent once and sent again with backoff while the listener does not deliver it.

| Column | Type | Meaning |
| --- | --- | --- |
| `rule` | `String` | The rule's name. |
| `item_key` | `String` | The item, as the rule's query named it. |
| `first_at` | `DateTime64(3, 'UTC')` | When the item first appeared, kept across its firings until it clears. |
| `last_at` | `DateTime64(3, 'UTC')` | When the runner last wrote this row, which is the row's own version. |
| `sent` | `UInt8` | 1 where the listener took the last try's message. |
| `answer` | `String` | The last try's answer: `published`, `no-live-holder`, `holder-unresponsive`, `not-delivered`, `no-route` (a `tree-architect` item with no tree to route to) or `shadow`. |
| `firing` | `UInt32` | The item's appearances so far: 1 at its first, one more for the repeat and one more each time it clears and appears again. |
| `again` | `UInt8` | 1 where this firing is the second message of one appearance, the one the repeat interval after the first. |
| `tries` | `UInt32` | How often this firing was sent, the tries after a send the listener did not deliver included. |
| `recipient` | `String` | The role the message went to; empty for a firing the runner sent to nobody. |
| `holder` | `String` | The session the listener stored the message for; empty where its answer named none. |
| `reason` | `String` | Why a try of this firing was not delivered, kept once a later try is published, or why the item has no route; empty for a firing whose first try was published. |
| `cleared_at` | `DateTime64(3, 'UTC')` | When a run of the rule first did not return the item again; the epoch while it is still returned. |

### events.nats_notifications

The NATS table that reads `ENVOY_NOTIFICATIONS` through the durable `clickhouse-notifications`: Dispatch's lane, each daemon's state and worker lanes, GitHub's lane and the listener's `refused_message_end`. A SELECT of it takes messages from the durable, so no role reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `body` | `String` | The message's bytes. |

### events.nats_ci

The NATS table that reads `ENVOY_CI_EVENTS` through the durable `clickhouse-ci`. No role reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `body` | `String` | The message's bytes. |

## Queries

Each Dispatch event of an issue, in the order Dispatch wrote them:

```sql
SELECT event_id, issued_at, type, actor_id, payload
FROM events.dispatch_events FINAL
WHERE project = 'ACME' AND issue_key = 'ACME-12'
ORDER BY event_id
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
SELECT stream, splitByChar('.', subject)[2] AS lane, max(written_at) AS newest, count() AS messages
FROM events.bus
WHERE written_at > now() - INTERVAL 1 HOUR
GROUP BY stream, lane
```
