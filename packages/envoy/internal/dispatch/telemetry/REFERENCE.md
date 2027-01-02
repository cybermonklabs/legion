# Legion's event store in ClickHouse

Each Dispatch server process whose roles include `worker` applies the store's migrations (`schema/`) in the background when `DISPATCH_CLICKHOUSE_URL` is set: a step-off process once its Postgres migrations have run, a step-on process once its readiness gate has opened.
`envoy-dispatch migrate` does not apply them, and no ClickHouse fact is a readiness prerequisite.
The reader, Redpanda Connect, reads the bus and inserts each message into `events.bus_in`, whose materialized view writes it into `events.bus`.
It drops, before the insert, each copy a writer stores for one session on Dispatch's form (`notifications.dispatch.agent.`) or the merge-state form (`notifications.github._._.merge_state.`), which its durable's filters take, so the store counts each event from its owners' subjects alone; `infra/eventstore` renders the same configuration for a deployed store.
A view on `events.bus` fills each typed table as rows arrive.

Each typed table keeps one row for each event under its owner's id, also when the bus delivers the event more than once.
It is a ReplacingMergeTree on that id, so until ClickHouse merges its parts a table can hold the same event twice.
Read it with `FINAL`, or count its owner ids, to count each event once.
The sort keys of `dispatch_events`, `dispatch_records`, `legion_state_events`, `legion_worker_events` and `github_deliveries` hold columns beside the owner's id (`project`, `issue_key`, `repository`), and ClickHouse keeps one row for each whole sort key.
Every copy of an event the bus carries holds one payload, so those columns hold one value for it; a later fill that writes an event again must give them the same values, or the event is two rows.

## The reader

The reader is Redpanda Connect 4.123.0 on `packages/envoy/eventstoreaccess/redpanda-connect.yaml` (`eventstoreaccess.ReaderConfig`), which the envoy image ships at `/usr/local/share/legion/telemetry/redpanda-connect.yaml`.
It binds the JetStream durables `clickhouse-notifications` (stream `ENVOY_NOTIFICATIONS`) and `clickhouse-ci` (stream `ENVOY_CI_EVENTS`) as they are; it makes and changes no stream and no durable.
It inserts one batch at a time, of at most 500 messages, 8 MiB or 5 s of them, and acknowledges a message only once the insert, with every view under it, has returned, so the bus delivers again what a failed or unanswered insert did not store.
The 5 s are longer than an insert usually takes, because they also pass while a full batch waits for the insert before it.
Once they have passed, the batcher takes by chance either a waiting message, which closes a batch by itself, or the end of the period, which starts the period again (benthos v4.86.0, `loop` in `internal/component/output/batcher/batcher.go` and `Add` in `internal/batch/policy/policy.go`): with a period shorter than an insert, about half of the inserts of a backlog hold one message.
A batch closes with the message that brings it to `byte_size`, 7 MiB, and NATS takes a message of at most 1 MiB (nats-server's default `max_payload`), so a batch holds less than 8 MiB of payloads; that bounds the reader's memory, since it holds two batches.
An insert unanswered for 60 s fails (the DSN's `read_timeout`, which bounds clickhouse-go's wait for the server's answer).
A durable that does not exist yet fails its input's connect, which Redpanda Connect tries again at a pause that doubles from 100 ms to at most 1 s, logging `Failed to connect to ...` at each try; the other input reads on, and the stream is read with no restart once the durable appears.

It reads the bus in one of two forms, each a configuration of its own:

- `eventstoreaccess.ReaderConfig`, the file itself, connects as a NATS user with a password: a hub whose secrets broker admits the reader takes the issuer-signed JWT as the password of the user `clickhouse`.
- `eventstoreaccess.ReaderNkeyConfig` is the same file with each input's `user` and `password` replaced by `nkey_file`, for a hub that admits the reader as a static nkey user: it signs the server's challenge with the nkey seed in that file (connect v4.123.0 `internal/impl/nats/auth.go`, `authConfToOptions` lines 130-135).
  A file that is missing or holds no user seed, and a seed whose user the hub does not know, fail each input's connect, which Redpanda Connect tries again as it does for a missing durable.

One file cannot hold both forms: Redpanda Connect refuses at its start an auth block whose `user` and `password` are both empty, even beside `nkey_file`, and one that sets `nkey_file` beside a user or a password (`auth.go`, `AuthFromParsedConfig` lines 208-226 and 229-251).

It reads its settings from the environment; each that its form reads is required, and only the HTTP address has a default:

| Variable | Meaning |
| --- | --- |
| `LEGION_READER_NATS_URLS` | The NATS servers, comma-separated (`nats://host:4222,...`). |
| `LEGION_READER_NATS_USER` | `ReaderConfig` alone: the NATS user it reads the durables as. |
| `LEGION_READER_NATS_PASSWORD` | `ReaderConfig` alone: that user's password. |
| `LEGION_READER_NATS_NKEY_FILE` | `ReaderNkeyConfig` alone: the path of a file holding the NATS user's nkey seed. |
| `LEGION_READER_CLICKHOUSE_ADDRESS` | ClickHouse's native interface, `host:port`. |
| `LEGION_READER_CLICKHOUSE_USER` | A ClickHouse user of the role `legion_bus_writer`, or one granted that role's grants (`eventstoreaccess.BusWriterGrants`) itself. |
| `LEGION_READER_CLICKHOUSE_PASSWORD` | That user's password, URL-safe: it goes into a DSN as it is. |
| `LEGION_READER_HTTP_ADDRESS` | Where it answers `/ping`, `/ready` and `/metrics`; `0.0.0.0:4195` by default. |

The reader inserts into `events.bus_in`, a Null table, and not into `events.bus`, because Redpanda Connect's `sql_insert` output, with the `clickhouse` driver, selects the columns of the table it inserts into, `LIMIT 0`, when it connects, and fails the connect if the select is refused (connect v4.123.0 `internal/impl/sql/output_sql_insert.go` lines 218-219, `util.go` lines 164-166).
A select of `events.bus_in` can answer no row, so `legion_bus_writer` may select from it and insert into it, and may read nothing of the bus.

## Who reads what

Every view of the store runs as its definer, the login the migrations ran as (`DEFINER = CURRENT_USER SQL SECURITY DEFINER`): each materialized view inserts, and each view reads, with that login's rights. The exceptions are the views of one snapshot (`events.<view>_of_snapshot`) and `events.delivery_reader_kinds`: each reads with the rights of the login that reads it (`SQL SECURITY INVOKER`), and the views that read it do so as their definer, because with `enable_analyzer = 0` ClickHouse 26.8.34.13 lets a login with no grant on a parameterized view of `SQL SECURITY DEFINER` read it.

- `legion_bus_writer`, the reader's role, may insert into `events.bus_in` and select from it, and nothing else.
- `legion_reader`, which every tailnet member reads as, reads `events.legion_schema_versions`, and every lane only through its view: `events.dispatch_events_public`, `events.dispatch_records_public`, `events.legion_state_events_public`, `events.legion_worker_events_public`, `events.envoy_delivery_ends_public`, `events.github_deliveries_public`, `events.ci_jobs_public`, `events.ci_runs_public`, `events.ci_markers_public`, and `events.bus_freshness`; the views of GitHub API use, `events.github_use_hourly`, `events.github_refused_hourly`, `events.github_quota` and `events.github_holds`, which leave out the messages of a project not marked public; `events.github_rate_malformed`, which counts the malformed `github_rate` messages of no project and of a project marked public, and names no project; each issue's timeline only through the `_public` view of each timeline view (see "Each issue's timeline"); the document versions, prompts, sessions' releases and blockers' waits only through the `_public` view of each (see "Document versions, prompts, releases and blockers"); each issue's review rounds only through `events.review_rounds_public` (see "Each issue's review rounds"); and the numbers Dispatch shows only through `events.issue_segment_figures_public`, `events.issue_stage_figures_public`, `events.project_ci_runs_public`, `events.project_ci_jobs_public` and `events.project_lead_times_public` (see "Dispatch's reads"). It reads neither `events.bus`, `events.bus_in`, the tables behind those views, `events.dispatch_events_history`, `events.github_rate`, the timeline's tables (`events.issue_facts`, `events.pull_request_credit_events`, `events.pull_request_credits`, `events.project_default_assignees`, `events.pull_request_facts`, `events.pull_request_deliveries`, `events.timeline_changes`, `events.issue_timeline_rows`), the timeline views themselves, the views those `_public` views read, `events.pull_request_reviews`, `events.review_rounds`, Dispatch's views themselves, `events.project_visibility`, `events.project_visibility_ranked`, `events.public_projects` nor `events.private_repositories`.
- `legion_reader` also reads the step and repository CI views of "Repository CI" below, only through their `_public` views, which keep a repository out as `events.ci_jobs_public` does. Its role sets no read limit; `legion_dispatch_reader`'s 200 MB and 5 s are less than a week of a large repository's jobs reads.
- `legion_dispatch_reader` reads every table and view below with Dispatch's read limits: 5 s, 2 threads, 2 GB of memory, 200 MB read and 100,000 result rows a query, and a query past one of them fails. A query of that role may lower a limit; it can neither raise one nor take it away by setting it to 0, which ClickHouse reads as no limit. Dispatch filters each of its reads by the viewer's projects.
- The delivery ledger's tables and views ("The delivery ledger" below) are `legion_dispatch_reader`'s alone for now; `legion_reader` reads none of them. Each reader is to read its own `events.delivery_coverage_<login>` and insert into `events.authoritative_reads`, once the part that makes the readers' logins grants them.

Both reader roles read with ClickHouse's query condition cache off (`use_query_condition_cache = 0`, migration `20261222131609_reader_query_condition_cache`). On 26.8.34.13 the cache can keep a block as matching no row of an outer `WHERE` above a subquery's `PREWHERE` and `LIMIT`, and the same query then skips a row of that block that a later `INSERT` made match (fixed by ClickHouse#121946 in 26.12.3.7, not in 26.8). A readonly user cannot set it per query, so the roles carry it beside their limits; the schema and admin logins keep ClickHouse's default.

A user of `legion_reader` with no settings of its own can read but change nothing: migration `20261230150000_reader_settings` sets `readonly = 1` on the role. Its query may change `log_comment`, `max_execution_time`, `max_memory_usage`, `max_threads` and `output_format_json_quote_64bit_integers`. ClickHouse refuses a change to another setting (`READONLY`, 164), except those that it leaves to every read-only query, such as the database and the output format; a query that repeats the value in force is answered. Leave a refused setting out of the query, or out of the settings of the client that sends it. **It refuses at the top level of a query alone: in a subquery or a `WITH` it leaves such a setting out with no error, and the answer can differ.** So write such a query without the setting: in place of `join_use_nulls = 1`, for example, ask in the query itself whether the joined row is there. ClickHouse's own web page `/play` changes other settings, so it does not work for such a user. ClickHouse merges settings from profiles, enabled roles and the user, and the result can override `readonly` or change which settings are permitted. So grant the user `legion_reader` as a default role, and set neither `readonly` nor a constraint on a setting in the user, its profile or its other roles. To let the role's queries change one more setting, add it with `MODIFY SETTINGS` in a migration: `ADD SETTINGS` would drop a value that the role holds for it. The migration keeps a value or a limit that the role already has for a listed setting. An older Dispatch release leaves the role as it is. To undo the change, run this as the schema login; it also removes such a value or limit. The migration stays recorded, so no later start of Dispatch makes the change again:

```sql
ALTER ROLE legion_reader ON CLUSTER events DROP SETTINGS readonly, log_comment, max_execution_time, max_memory_usage, max_threads, output_format_json_quote_64bit_integers
```

The private rule: a row that names a project reaches `legion_reader` only when the project is marked public, in `events.public_projects`: by the project's row of `events.project_visibility_ranked` (read with `FINAL`, which keeps the live row of a key) with the greatest (`event_id`, `is_snapshot`, `written_at`), leaving out each history row of an event that has a live stream row (see `events.public_projects`).
A project the store holds no visibility of is left out until a row marks it public, so the window before Dispatch's first boot snapshot shows nothing of a private project.
A Dispatch row of no project is left out of the Dispatch views; its `owner` and `parties` say who may read it. A daemon's or the listener's row of no project is kept.
A check result names two issues: Dispatch appends its `result.recorded` and `result.retracted` on the check's issue, and the payload's `issue` names the issue it was recorded on, whose session recorded it.
Each view that reads a result keeps it only where both issues' projects are marked public (migration `20261224025000_result_recording_project`), so a private issue's key, session and commit never reach `legion_reader` through a public issue's check.
A `result.superseded` names the check and the two results. An earlier build of Dispatch stored it with a `commit_sha` too, and `events.dispatch_events_public` leaves out each one whose `commit_sha` is not empty (migration `20270101030000_superseded_result_commit`).
An issue's `issue.updated` or `issue.closed` can carry the reason of a write that another issue was named in: the payload's `reason` holds its words, `cause.kind` is `status` and `cause.issue` is that other issue.
`events.dispatch_events_public` keeps such an event only where that issue's project is marked public too (migration `20261228060000_event_reason_source`). It decides by `cause.kind`, because an event too large to send is stored without its `reason` and with its `cause`. The whole rule is in `PREWHERE`: in `WHERE`, a reader's own condition can run first, and its error can print the reason.
GitHub's and the CI lane's rows name a repository and no project: GitHub's payload names none, and no table of these lanes reads one. Their views keep a row only when its repository, `owner/name` in lower case, is none of `events.private_repositories`: the repositories of the projects not marked public, as Dispatch's newest snapshot of each project lists them. GitHub's view reads a row's repository as `named_repository`, which takes the repository of a CI delivery's copy or marker from its payload, and keeps no row that names no repository. A project's repositories are those Dispatch counts as its own: its default repository (`projects.default_repo`) and each repository one of its issues names (`issues.repo`), the two every issue of the project resolves to. So a public project's repository and a repository of no project show, and a private project's repository does not, even where a public project names it too. Before Dispatch's first snapshot the store knows no project's repositories, so these views show no row. A repository set as a project's default, or named by one of its issues, while Dispatch runs reaches the store with the next snapshot row Dispatch stores of the project (below), and its rows show until then.
Dispatch reads every project's visibility and stores it as snapshot rows (`is_snapshot` 1). It reads them in one REPEATABLE READ, READ ONLY transaction, each project with Hp, the id of the newest of its `project.created` and `project.access_changed` events that transaction sees, 0 for none, as the row's `event_id`. Hp is the project's own, not the log's newest id: Dispatch's event ids are not in commit order, but each write of a project's visibility takes the project's lock before it takes its event's id, so the project's visibility events are in commit order, and a change the read did not see carries an id above Hp and outranks the snapshot when it lands.
From its start and beside the migrations, because a migration waits minutes for a replica that does not answer, Dispatch keeps the snapshot current: at each commit of one of its events (at most once each 5 seconds) and at least each minute, it reads each project as the store holds it, then every project's visibility, Hp and repositories again, and stores a snapshot row for each project the store holds otherwise or without a snapshot row yet (`telemetry.Snapshot.Update`).
Each process with the `worker` role does so, and ClickHouse keeps the later insert, which can be of an earlier read, so the next pass that succeeds corrects a row that is behind, provided the clocks of the ClickHouse replicas agree.
A pass that stored a row is followed by another after 5 seconds, so a change made during its write is stored too.
On a store that holds no snapshot row, a pass stores nothing until every migration has applied: the first snapshot row opens GitHub's and the CI lane's views, and a form of them that a later migration closes shows a private repository's rows.
That read takes Hp from the project's `project.created`, by index, and from `project_access_changes`, which holds the id of each `project.access_changed`, and never below the newest `event_id` the store holds of the project.
A newly named repository or a visibility change made without an event reaches the store within seconds of the next event, or within a minute when no event follows, provided that pass succeeds and those clocks agree.
After 5 minutes without a pass that succeeded, Dispatch logs one ERROR line, and one line when a pass succeeds again. A new store whose first tables a migration has yet to make is no such case.
A repository leaves a project's list once neither the project's default nor any of its issues names it: from then on `legion_reader` reads the rows stored under that name, those from before a rename included, unless another project not marked public names it.
A project held by a stream row alone still needs its first snapshot, even when its visibility and empty repository list already match.
Two snapshot rows of one project can share an `event_id`: a change of visibility or of repositories made with no visibility event (the SQL statement `internal/dispatch/access/store.go` supports, or a repository named) leaves Hp where it was.
`written_at`, the store's clock at each insert, tells them apart where it differs, so the later row decides even before ClickHouse merges the two.
It counts milliseconds, so two processes' rows can share it too.
A view can then take the repositories of either row, and a merge keeps the later insert, which can be of the earlier read.
Where such rows are a project's newest and list different repositories, the next pass that succeeds stores the project again, and that row decides, provided those clocks agree.
A failed pass guarantees no correction.
`events.bus_freshness` counts what the views keep: a Dispatch row of a project marked public, a daemon's or the listener's row that names a project marked public or names none, and a GitHub or CI row of a repository no project not marked public names (a GitHub row that names no repository is not counted). It carries no subject and no body, only counts and times for each stream, lane and minute, so a lane's rows of no project count: such a count says nothing of who may read them.

**Since migration `20261227173000_public_views_prewhere`, the public views of the raw lanes apply the private rule in `PREWHERE`**: `events.dispatch_events_public`, `events.dispatch_records_public`, `events.legion_state_events_public`, `events.legion_worker_events_public`, `events.envoy_delivery_ends_public`, `events.github_deliveries_public`, `events.ci_jobs_public`, `events.ci_runs_public` and `events.ci_markers_public`. With the rule in `WHERE`, ClickHouse 26.8, which keeps column statistics by default, moved the reader's condition into one `PREWHERE` with the view's own and ran it on every row first when it seemed the more selective. So a reader's condition that fails on a value, such as a cast, printed a hidden row's value in its error, and a `throwIf` on a hidden key threw. ClickHouse moves nothing into an explicit `PREWHERE`, so the rule now runs on every row before any condition of the reader's. The columns, the rule and the rows of each view are as before. `TestAReadersConditionsSeeNoHiddenRowOfARepositoryPublicView` (GitHub's and the CI lane's views) and `TestAReadersConditionsSeeNoHiddenRowOfAProjectPublicView` (the views that keep rows by project, on seeds of one Compact and one Wide part) probe each view as `legion_reader`, with a visible control, and check that each view leaks again with its rule back in `WHERE`.

**The public views over derived tables and other views take that form too.** `events.ci_run_requests_public`, and the views of one snapshot that `events.first_starts_public` and `events.issue_blocked_by_edges_public` read (`events.first_starts_public_of_snapshot`, `events.issue_blocked_by_edges_public_of_snapshot`), have the rule and their other conditions in the `PREWHERE` of the table they read, and a `WITH` entry that no column uses (`rowNumberInAllBlocks()`), which keeps the former planner (`enable_analyzer = 0`) from rewriting the view. `events.review_rounds_public` has the rule in the `PREWHERE` of `events.pull_request_credit_events`. `events.pull_request_heads_public`, `events.issue_ci_jobs_public`, `events.issue_ci_runs_public`, `events.issue_blocker_waits_public`, `events.issue_roots_public`, `events.project_ci_jobs_public`, `events.project_ci_runs_public` and every `events.repository_ci_*_public` read a parametrised view, and have the rule under a `LIMIT` that no result reaches. `events.github_holds` has the rule in the `PREWHERE` of the table that it reads, and the unused `WITH` entry for the same reason as above. `events.github_refused_hourly` and `events.github_use_hourly_at`, which both hourly views of GitHub use read, have the rule in the `PREWHERE` of each table that they read, except in three places. The two reads in `cells` have in their `PREWHERE` the processes of `read_once`, which the rule has already selected. The read of the newest hour, which returns one time, has the rule in `WHERE`. `events.github_quota` has the form of `events.github_holds`, and `events.issue_events_public` has the reads of `events.issue_events` with the rule in the `PREWHERE` of each table. A new public view takes one of these forms.

## What a deployment must provide

- The database `events`, made before the first migration, with the `Replicated` engine: the migrations' access statements run `ON CLUSTER events`, the cluster of that database.
- ClickHouse's access entities (roles and grants) in replicated storage, a `<replicated>` entry of `<user_directories>`. A server that keeps them in `local_directory` holds each one on the replica that made it alone, and the migrations run once, so a replica the autoscaler adds later has no role and refuses its users' queries.
- The schema login (`DISPATCH_CLICKHOUSE_SCHEMA_USER`) with `eventstoreaccess.SchemaGrants`: on `events.*`, SELECT and INSERT with the grant option and every CREATE, ALTER and DROP of tables and views; CREATE ROLE; ALTER ROLE on `legion_reader` and on `legion_dispatch_reader`, one grant each (`GRANT ALTER ROLE ON legion_reader TO <schema login>`, and the same `ON legion_dispatch_reader`), which the timeline migration needs to give those roles the join setting, and which lets it change no other role; and `GRANT CLUSTER ON *.*`, which an `ON CLUSTER` statement needs. It holds no CREATE SETTINGS PROFILE: the readers' limits are their roles' own settings, and that grant alone would let a leaked schema password make every login read-only. It is the definer of every view, so it keeps those grants for as long as the store runs.
- A ClickHouse user for the reader, of `legion_bus_writer` or holding its grants (`eventstoreaccess.BusWriterGrants`) itself, with a URL-safe password, and the reader's network reach: the hub's NATS port and ClickHouse's native port.
- The reader's NATS login, with the info, pull and acknowledgement of its two durables and every reply inbox (`natsgrant.ClickHouse`): a user and password for `eventstoreaccess.ReaderConfig`, or a static nkey user, its seed in a file, for `eventstoreaccess.ReaderNkeyConfig`.
- The users of `legion_reader` and `legion_dispatch_reader`.

## The worker's check of the store's copies

A Dispatch process whose roles include `worker` checks each copy of the store (`StoreCheck`, `storecheck.go`; its runner is `cmd/dispatch/event_store_check.go`) and publishes counts alone on its `/metrics`. It reads each URL of `DISPATCH_CLICKHOUSE_REPLICA_URLS`, copy 0 first, or `DISPATCH_CLICKHOUSE_URL` alone as copy 0 where that setting is unset, as the schema login, through a client that takes no proxy from the environment and follows no redirect (`eventstoreaccess.NewPinnedClient`). It sends the fixed statements of `CheckStatements` and no other; none takes a value from a row or from a caller. Where it reads more than one copy, it reads each copy's `serverUUID()` at `boot` and `done`, so that two URLs of one server do not pass as two copies. It writes no log line with data: its one line says that the check did not start, with the error of the files built into the binary. The client reads no answer larger than 16 MiB (`eventstoreaccess.PinnedAnswerLimit`); a larger answer is `unknown`. Nothing waits for it: it takes no migration key, and neither the migrations nor a pass of the projects reads what it does.

Its phases:

- `boot`: each copy once at the process's start, beside the migrations. A version this release holds that a copy does not record yet counts as `pending`, which is no drift, and a copy's definitions are `partial` rather than `fail` while it has pending versions.
- `done`: each copy, after the migrations have all applied and the first pass of the projects' visibility after them has succeeded. One read of Dispatch's visibility of each project goes to every copy. While an item of any copy is `fail`, the phase reads every copy again, with a new read of Dispatch's visibility, every 15 seconds for at most 3 minutes, since copy 1 gets the last rows by replication a moment later. It publishes its last reading.
- `rewrite`: while migration `20261227035900`'s change of `events.github_deliveries` is open on a copy, the rewrite and the open changes, at most once a minute, for at most an hour. Each copy ends on its own: a reading that finds the change done, absent or failed, or that has a read of the copy refused or not answered (the rewrite, the open changes or the DDL queue), ends that copy, and the phase does not read it again; a refused or unanswered reading keeps the copy's last counts as `stale`. The phase ends when no copy is still open. A change still open at the hour's end, on a copy that the phase still reads, is `unknown`; a copy that ended before keeps its outcome, so a refused copy stays `stale`.

Each phase reads each copy for at most 60 seconds and all copies for at most 3 minutes. The items, and the kinds of difference each one counts:

| Item | Kinds | What it reads |
| --- | --- | --- |
| `versions` | `pending` (boot), `absent` (done), `unknown`, `mismatched`, `duplicate` | `events.legion_schema_versions`, judged by the migrator's own judge (`pgmigrate.CheckRecorded`) |
| `definitions` | `absent`, `different`, `extra` | each object of `events` in `system.tables` but the inner tables of materialized views, its `create_table_query` without its `DEFINER` clause hashed (`DefinitionHash`) and compared with `storecheck_definitions.tsv` |
| `rights` | `missing`, `extra`, `role`, `definer` | the schema login's own `SHOW GRANTS` against `eventstoreaccess.SchemaGrants` (each privilege a `REVOKE` line takes back counts `missing`), a grant of a role (`role`, no drift, and the item then `partial`), a line that is neither a grant nor a revoke (the item then `partial`, not `pass`), and each object whose `DEFINER` is not `currentUser()` |
| `keeper` | `no_session` | `system.zookeeper_connection` |
| `replicas` | `readonly`, `session_expired`, `lost_parts`, `inactive` | `system.replicas` of `events`; measures `queue_age_seconds` and `delay_seconds`. A read that lists no replicated table is `unknown`, not a pass |
| `changes` | `open`, `failed`, `unfinished_ddl` | `system.mutations` of `events`, and `system.distributed_ddl_queue` of the cluster `events` |
| `rewrite` | `absent`, `open`, `failed`, `old_parts` | migration `20261227035900`'s row of `system.mutations` and the active parts of `github_deliveries` it has still to rewrite; measure `parts_to_do`. A change the store no longer lists is `absent` and `unknown`. `failed` counts `is_killed`, which ClickHouse 26.8 fills in ClickHouse Cloud alone and reads 0 elsewhere; a killed change leaves `system.mutations` there, so after a kill the rewrite reads `absent`. ClickHouse retries a part that failed, so a fail reason leaves the change `open` (`changes` counts it) |
| `visibility` | `missing`, `extra`, `stale`, `different` | each project's visibility and repositories as the copy holds them, against Dispatch's read (`stale`: the copy's newest event id is below Dispatch's) |
| `versions_between`, `definitions_between`, `visibility_between` | `different`, `same_server` | each copy after the first against copy 0. `same_server` is 1, and the item `fail`, where the copy answers the `serverUUID()` of an earlier copy. Where a copy's `serverUUID()` is not read, no between item of it is `pass` |

A read that ClickHouse refuses (for a right the login lacks, code 497, or any other) or that does not end in time is `unknown`, and is not sent again in that phase; a copy that does not answer is `unavailable`. Where the server sets `access_control_improvements.select_from_system_db_requires_grant` (ClickHouse 26.8 sets it where the server config leaves it out, so the test harness mirrors production), the schema login reads `system.tables` alone among the system tables the check reads, so `keeper`, `replicas`, `changes` and `rewrite` are `unknown` with code 497 until the login is granted `SELECT` on `system.replicas`, `system.mutations`, `system.parts`, `system.zookeeper_connection` and `system.distributed_ddl_queue`.

Its metrics, each labelled `phase` (`boot`, `done`, `rewrite`) and `copy` (the copy's ordinal), and the first five `item`:

- `envoy_dispatch_event_store_check_outcome`: 1 for the item's outcome, 0 for each other, over `state`: `missing` (not run in this process), `partial` (some reads unknown, or the rewrite still open), `unavailable`, `unknown`, `stale`, `fail` (a difference counted) and `pass` (every read read, no difference). Every item starts `missing`.
- `envoy_dispatch_event_store_check_differences`: the count of each `kind` above.
- `envoy_dispatch_event_store_check_coverage`: the share of the item's reads, 0 to 1, that were read.
- `envoy_dispatch_event_store_check_measure`: each `measure` above.
- `envoy_dispatch_event_store_check_error_code`: the ClickHouse exception code of the item's first refused read, 0 for none.
- `envoy_dispatch_event_store_check_duration_seconds`: how long the phase's last run read the copy.
- `envoy_dispatch_event_store_check_completed_timestamp_seconds`: when the phase's last run ended on the copy, in Unix seconds, 0 before its first.
- `envoy_dispatch_event_store_check_control`, labelled `phase` alone: 1 where the `done` phase's visibility control held: Dispatch's read and each copy read hold projects, and at least one project matched on each. A `visibility` pass with the control at 0 compared nothing.

A reader sees the check work where `done`'s `outcome{state="pass"}` is 1, with `coverage` 1, for `versions`, `definitions`, `rights`, `visibility` and the between items of each copy, and `control` is 1. While the schema login holds no grant on those system tables, `keeper`, `replicas`, `changes` and `rewrite` are `unknown` with `error_code` 497, as above; that is no drift. Drift shows as `state="fail"` with the `differences` of the kind that differs.

Five migrations set the readers' grants or role settings: `20261230150000`, `20261230200058`, `20270101010323`, `20270101115533` and `20270102000552`. The check reads no reader's grants or settings, so only their version row shows them, in `versions`, and that row is replicated: it is the same on each copy, whatever each copy applied.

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

### events.code_repositories

The repository list for code-survival measurements.
A deployment loads the whole list with one version; the job reads only the highest version through the deployment's `events.code_repository_list` view.
The table can name private projects and repositories, so `legion_dispatch_reader` alone reads it: `legion_reader` cannot, and no `_public` view of it exists.

| Column | Type | Meaning |
| --- | --- | --- |
| `version` | `UInt32` | The version of the complete list. |
| `project` | `LowCardinality(String)` | The project that lists the repository. |
| `repository` | `String` | The repository's current `owner/name` on GitHub. |
| `former_names` | `Array(String)` | Earlier `owner/name` values to match in stored GitHub messages. |
| `start_at` | `DateTime64(3, 'UTC')` | Measure pull requests merged after this time. |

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
The rows hold what the outbox publishes: an unsubscribe request stored as `subscription.remove_requested` without `pending: true` is a `subscription.removed` here; one with `pending: true` has no row.
A `subscription.removed` with `reported: true`, a session's report that it ended the subscription, never reaches the bus, so no row holds one.
`legion_reader` reads them through `events.dispatch_events_public`.
The table has no version column. Until a merge folds them, it can hold two rows of one event, and the merge keeps the later insert: INFRA-979 row 63's repair of 2026-12-26 wrote a later row for 271 hand-offs (see `events.issue_facts`' `waits_for`). So a statement that copies a row's columns out of this table reads it with `FINAL`; without `FINAL` it can copy the earlier row last.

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

The workflow records of an issue (`step.recorded`, `plan.recorded`, `milestone.recorded`), one row for each Dispatch event id.
`legion_reader` reads them through `events.dispatch_records_public`.

| Column | Type | Meaning |
| --- | --- | --- |
| `event_id` | `UInt64` | Dispatch's event id. |
| `type` | `LowCardinality(String)` | `step.recorded`, `plan.recorded` or `milestone.recorded`. |
| `project` | `LowCardinality(String)` | The project key. |
| `issue_key` | `String` | The issue the record describes. |
| `actor_kind` | `LowCardinality(String)` | Who wrote it. |
| `actor_id` | `String` | The session id or the person's login. |
| `issued_at` | `DateTime64(3, 'UTC')` | The event's time in Dispatch's log. |
| `payload` | `String` | The step, plan or milestone change in JSON. |
| `subject` | `String` | The subject it arrived on. |
| `project_key` | `String` | The record's project, which the private rule reads. |
| `owner` | `String` | As `events.dispatch_events`' `owner`. |
| `parties` | `Array(String)` | As `events.dispatch_events`' `parties`. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.legion_state_events

Each event of a Legion daemon's state messages, one row for each deployment, project, store, run and sequence, read from the subject and the payload: the listener gives each publish of a daemon's message a new envelope, and stores a republish of the same bytes within the stream's 72-hour duplicate window once, under the first publish's envelope; a republish after the window, or of other bytes, is stored under a new one.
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

Each event of a Legion daemon's worker lane: worker launches, prompts and their outcomes, releases, ends, role notices, send-backs and the daemon's five-minute ticks, one row for each deployment, project, run, outbox key and place in the message.
`legion_reader` reads them through `events.legion_worker_events_public`.

| Column | Type | Meaning |
| --- | --- | --- |
| `deployment` | `LowCardinality(String)` | The deployment's token, the third part of `notifications.legion.<token>.worker`. |
| `project` | `LowCardinality(String)` | The project key. |
| `run` | `String` | The id of the daemon run that queued the event. |
| `outbox_key` | `String` | The key the daemon publishes the outbox row under, `legion-outbox:<row>:<created_at in µs>` (`legion-outbox:<row>` from a daemon before INFRA-7852), which every publish of the row repeats. |
| `event_index` | `UInt32` | The event's place in its message, from 0. |
| `kind` | `LowCardinality(String)` | `launch`, `prompt`, `prompt_result`, `prompt_confirmed`, `prompt_refused`, `release`, `end`, `notice`, `send_back` or `tick`. A `tick` carries `state_seq` in `event`: the highest state-lane sequence the daemon had published for the project. |
| `issue_key` | `String` | The issue the event is about; empty for a `tick`. |
| `role` | `LowCardinality(String)` | The worker's role, the recipient role for a notice, or the sending role for a send-back; empty for a `tick`. |
| `session` | `String` | The session id, which the transcript store keys its sessions by. Empty for a send-back, a `tick`, or a notice whose listener response named no session. |
| `at` | `DateTime64(3, 'UTC')` | When the daemon queued the event; for a `tick`, when its sequence was read, at its queue or at the last tick that came due before any try of it, the moment `state_seq` is true of. |
| `event` | `String` | The event as the daemon sent it, JSON. A `notice` or `send_back` carries `text_sha256`, the SHA-256 of what its recipient was given (packages/contracts README, "Legion worker events"), never the text. |
| `project_key` | `String` | The project the message names, as `project`. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |

### events.github_deliveries

GitHub's lane: one row for each webhook delivery, whatever subjects the listener published it under (a default-branch run's copy, a comment's mention copies), and one for each other message of the lane, such as a checks settlement Envoy makes.
The listener's body copy of a delivery, on the repository's body subject `notifications.github.<owner>.<repo>.body`, is no row here: it is the delivery's own envelope under another subject, with the whole `github_body`, or the `github_body_omitted` marker where the whole is past the hub's limit, and `events.bus` keeps it (migration `20261228093907_github_deliveries_no_body_copy`; a push to a tag or branch named `body` has a longer subject and is a row). An attempt whose copy the hub refuses even as the marker adds no copy; a copy an earlier attempt stored stays in `events.bus`. A body copy's row written before that migration stays, and a merge may keep it in place of its delivery's own row, which it repeats but for `subject` and `written_at`.
The repository cache notification on `notifications.github.repository_cache` also stays in `events.bus` alone.
`legion_reader` reads them through `events.github_deliveries_public`, which keeps a row by the repository it names (`named_repository`).
The columns from `state` to `submitted_at` are the fields a reader of a pull request or a review parses from its payload, parsed once at each insert: `MATERIALIZED` columns (migration `20261223092457_github_deliveries_parsed_fields`), which `SELECT *` leaves out, so a read names them, and which `events.github_deliveries_public` does not carry ("GitHub's parsed pull request and review fields").

| Column | Type | Meaning |
| --- | --- | --- |
| `fact_key` | `String` | `github.<delivery GUID>` for a webhook delivery; `event.<event_id>` for any other message of the lane. |
| `delivery_id` | `String` | GitHub's delivery GUID; empty for a message that is no delivery. |
| `event_id` | `String` | The envelope's event id, new for each request GitHub sends. |
| `repository` | `String` | `owner/name`, in lower case, as the delivery named it: a renamed repository's later rows carry its new name, and a repository made later under an old name carries that name too, so tell repositories apart by `repository_id`. |
| `kind` | `LowCardinality(String)` | The lane's kind: `pr`, `push`, `review`, `comment`, `checks`, `workflow`, `job` and the others the listener names. |
| `action` | `LowCardinality(String)` | GitHub's action, such as `opened` or `completed`. |
| `number` | `UInt64` | The pull request's or issue's number; 0 where the message names none. |
| `received_at` | `DateTime64(3, 'UTC')` | When Envoy's ingress took the delivery; GitHub's own times are in `payload`. |
| `payload` | `String` | The listener's payload, JSON. |
| `subject` | `String` | One subject it arrived on. |
| `named_repository` | `String` | The repository the row names, which `events.github_deliveries_public` keeps or leaves out a row by: `repository` where it is set, else the payload's own, lower case: the `repository` string of a marker that stands for a CI delivery too large to store whole, or the `repository.full_name` of a CI delivery's copy, GitHub's body whole, neither of which has a `repo`. Empty where the payload names no repository, as an installation's or an App authorization's event does. Read at each insert by the column's `DEFAULT`; a part written before the column was added computes it from `payload` at each read until a merge writes it, or until the mutation of migration `20261227035900_github_deliveries_repository_columns_stored` does ("GitHub's parsed pull request and review fields"). |
| `project_key` | `String` | Always empty: the listener's payload names the repository (`repo`) and no project. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row's bus row. |
| `repository_id` | `UInt64` | GitHub's numeric id of the repository, which stays the same across a rename and differs for a new repository under an old name, read at each insert by the column's `DEFAULT` (migration `20261222101353_github_repository_ids`): the payload's `repository_id` (the listener's payload, the marker of a CI delivery too large to store whole, and a checks settlement Envoy makes, which names the ids of the deliveries that changed its record), else its `repository.id` (a CI delivery's copy, GitHub's body whole). 0 where the payload carries none: a message that is no delivery and names no id, such as a checks settlement whose record no delivery naming the ids changed, and a payload, marker or settlement from a listener older than the field. |
| `repository_node_id` | `String` | GitHub's GraphQL node id of the repository, the payload's `repository_node_id`, else its `repository.node_id`, as `repository_id`; empty where the payload carries none. |
| `state` | `LowCardinality(String)` | `MATERIALIZED`: the payload's `state`, in lower case: a pull request's `open` or `closed`, a review's `approved`, `changes_requested`, `commented` or `dismissed`; in another row the payload's own top-level `state` where it names one, as a commit status's copy does; empty where it names none or is not JSON. |
| `merged` | `Bool` | `MATERIALIZED`: true where the payload's `merged` is `true`, a merged pull request's; false otherwise. |
| `head_sha` | `String` | `MATERIALIZED`: the payload's `head_sha`: the head of a pull request, or of a review's or review comment's pull request, when GitHub delivered it, a merge group's head, a check run's or workflow run's commit; empty where it names none. |
| `head_ref` | `String` | `MATERIALIZED`: the payload's `head_ref`, a pull request's or merge group's head branch; empty where it names none. |
| `base_ref` | `LowCardinality(String)` | `MATERIALIZED`: the payload's `base_ref`, a pull request's or merge group's base branch; empty where it names none. |
| `merge_commit_sha` | `String` | `MATERIALIZED`: the payload's `merge_commit_sha`, GitHub's merge commit of the pull request; empty where it names none. |
| `review_id` | `UInt64` | `MATERIALIZED`: in a `review` row, GitHub's id of the review, the payload's `review_id`; 0 where it does not parse and in every other row. |
| `review_state` | `LowCardinality(String)` | `MATERIALIZED`: in a `review` row, `state`; empty in every other row. |
| `commit_id` | `String` | `MATERIALIZED`: the payload's `commit_id`, the commit GitHub took a review at; empty where it names none. |
| `author` | `LowCardinality(String)` | `MATERIALIZED`: the payload's `author`, the login of the pull request's, review's, comment's or issue's author; empty where it names none. |
| `submitted_at` | `Nullable(DateTime64(3, 'UTC'))` | `MATERIALIZED`: the payload's `submitted_at`, when a review was submitted; NULL where the payload names none or it does not parse. |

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
| `steps_read` | `UInt8` | 1 where the row's delivery was read for its steps, runner group and default branch (migration `20261222110830_repository_ci` on); 0 for a row written before, whose steps and runner group read not collected. |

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

### events.ci_run_requests

GitHub's time of each run attempt's request, kept through every merge. `events.ci_runs` keeps one row for each run attempt, its newest action's, so once a merge folds the `requested` row into a later one, the request's own fields are gone from it. This table's view reads each row inserted into `events.ci_runs` whose action is `requested`, before any merge, and its engine, an AggregatingMergeTree, keeps the earliest time of each attempt when it merges rows. An attempt requested before migration `20261222110830_repository_ci` has no row. `legion_reader` reads it through `events.ci_run_requests_public`.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.ci_runs`. |
| `run_id` | `UInt64` | As `events.ci_runs`. |
| `run_attempt` | `UInt32` | As `events.ci_runs`. |
| `requested_at` | `SimpleAggregateFunction(min, DateTime64(3, 'UTC'))` | The `updated_at` of the attempt's `requested` delivery, which GitHub sets when the attempt is requested (its receipt where GitHub gave none); the earliest where the store held several. |

### events.ci_run_requests_public

`events.ci_run_requests`' rows of a repository that no project not marked public names, one row for each run attempt with its earliest request time; no row before Dispatch's first snapshot. `legion_reader` reads run requests here.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.ci_run_requests`. |
| `run_id` | `UInt64` | As `events.ci_run_requests`. |
| `run_attempt` | `UInt32` | As `events.ci_run_requests`. |
| `requested_at` | `SimpleAggregateFunction(min, DateTime64(3, 'UTC'))` | The attempt's earliest request time, as `events.ci_run_requests` gives it. |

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
A message takes at most 65,536 bytes in the stream's file store, its subject, headers and checksum included. Dispatch and the daemon send a minute whose one message would take more as parts, each a message of its own under the next `seq`: the first part carries the windows, each caller's calls are in one part unless they fill no part alone, then each hold is in one part, and every part carries the minute's `read_at` and `leaving`, its place among the parts as `part` (from 1) and their count as `parts`, which a whole minute's message does not carry. A string of a call or a hold longer than 1,024 bytes is cut to 1,024 bytes. Every view sums the parts as it sums the messages of other minutes, and only a minute's last part says its process left (`events.github_rate_stream_days`), so a leaving minute whose last part was lost reads `incomplete`.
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
| `previous_read_at` | `Nullable(DateTime64(9, 'UTC'))` | The `read_at` of the process's message before it for the scope; null on seq 1. A part after the first of a minute sent in parts names its own minute's `read_at`. |
| `leaving` | `UInt8` | 1 on the last minute's messages of a scope that leaves the process's set, each part of that minute, after which the scope's `seq` is no longer expected. |
| `windows` | `Array(Tuple(resource String, limit UInt64, remaining UInt64, used UInt64, reset Nullable(DateTime64(9, 'UTC'))))` | Each live rate window of the scope at the reading, as GitHub's answers gave it: its resource, limit, remaining, used and reset, one for each resource and reset, with the largest used count the answers gave for that exact reset alone. GitHub can name one counter's reset a second apart across answers; each such reset is its own window, so a reader groups resets that close as one counter. |
| `callers` | `Array(Tuple(caller String, calls Array(Tuple(resource String, status_class String, count UInt64))))` | Every caller kind of the program's caller list, with its calls since the previous message by rate resource (`none` where no answer named one) and status class (`2xx`, `304`, `3xx`, `4xx`, `5xx`, or `error` for no answer); a caller that made none is listed with no call. Status class `refused` counts the calls the program refused locally under a hold: they never reached GitHub, so they are no call to it. |
| `holds_set` | `Array(Tuple(hold_id String, scope_kind String, scope_id String, stops String, stops_name String, started_at Nullable(DateTime64(9, 'UTC')), until Nullable(DateTime64(9, 'UTC')), cause String, detail String))` | Each hold the process set or moved since its previous message: its id (`<scope>@<started_at, unix ms>` for a hold that stops every call of its scope or one caller's calls, and `<scope>/<resource>@<started_at, unix ms>` for a hold that stops one REST resource, so Dispatch reports an installation's REST-only limit as three holds, of `core`, `search` and `code_search`, and an App's or a user's as one, of `core`; one for two processes that set the same hold, and one for a hold whose end a later write moved, so a later message can carry it again with a later `until` and a new detail), its scope (`installation`, `app` or `user`) and scope id, what it stopped (`all`, `resource` or `caller`, with `stops_name`), its start and end, its cause (`primary_limit`, `secondary_limit`, `budget_floor` or `own_backoff`) and the detail the program recorded. |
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

For each process's scope and hour by `read_at`, which seqs its messages in the form hold, each once, and the `previous_read_at` of its first message: `events.github_use_hourly` finds in them each seq missing, and its hour, and the number of messages `events.github_rate_hour_cells` should have counted. The seqs are kept as their first and last and a mask of the seqs modulo 256, so a count of them is exact while an hour spans fewer than 256 seqs (60 at one message a minute, and a minute sent in parts takes a seq for each part); an hour that spans more reads `not collected`, and its calls are read from `calls_by_seq`.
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
| `last_report` | `AggregateFunction(argMax, Tuple(DateTime64(9, 'UTC'), UInt8), UInt64)` | The `read_at` of the process's highest seq that day, and its `leaving` where it ends its minute: a whole minute's message, or the last part of a minute sent in parts (its `part` equal to its `parts`). An earlier part reads 0, so a process whose leaving minute lost its last part reads as stopped without leaving, and its last hour reads `incomplete`. |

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
| `hold_id` | `String` | `<scope>@<started_at, unix ms>` for a hold that stops every call of its scope or one caller's calls; `<scope>/<resource>@<started_at, unix ms>` for a hold that stops one REST resource, so an installation's REST-only limit is three holds (`core`, `search`, `code_search`) and an App's or a user's one (`core`). |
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

Each project's visibility: a stream row (`is_snapshot` 0) for each of Dispatch's events that state it, `project.created`'s row and every `project.access_changed`, which carry the visibility after the write, from the live table (`events.project_visibility_mv`) and from the history load's `events.dispatch_events_history` (`events.project_visibility_history_mv`, the timeline migration's), so a change only the history holds counts as a live one; and a snapshot row (`is_snapshot` 1) for each project at each Dispatch boot, and for each project whose visibility, Hp or repositories changed while Dispatch runs, at the project's Hp (see "Who reads what"), with the project's repositories.
A project's repositories are those of its newest snapshot row, by (`event_id`, `written_at`): a later visibility event, which names no repository, leaves them as the last snapshot row read them.
A project's visibility is what `events.public_projects` says: read it there. Over `events.project_visibility` alone, `argMax(visibility, (event_id, is_snapshot, written_at))` is not the rule once the history load writes rows: a history row there can outrank the live row of its event, which `events.public_projects` leaves out (it reads `events.project_visibility_ranked`).
It is a ReplacingMergeTree ordered by (`project_key`, `event_id`, `is_snapshot`) with no version, so a snapshot row and a stream row of one id are two rows no merge folds; of two rows of one key, a merge keeps the later insert, and `written_at` tells the later before a merge.
`legion_reader` does not read it; the views below do.

| Column | Type | Meaning |
| --- | --- | --- |
| `project_key` | `String` | The project's key. |
| `visibility` | `LowCardinality(String)` | `public` or `private`. |
| `event_id` | `UInt64` | For a stream row, Dispatch's id of the event that stated it; for a snapshot row, the project's Hp. |
| `is_snapshot` | `UInt8` | 1 for a snapshot row, of a boot or of a change while Dispatch runs; 0 for a row of an event; at one `event_id` the snapshot row decides. |
| `repositories` | `Array(String)` | For a snapshot row, the project's GitHub repositories as Dispatch counts them: its default repository and each repository one of its issues names, `owner/name` in lower case; empty for a stream row. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the event's bus row, or the snapshot row: the store's clock at the insert, so of two snapshot rows at one `event_id` the later decides. |
| `source_rank` | `UInt8` | 1 for a row from the live table or a boot snapshot, 0 for one from `events.dispatch_events_history` (the timeline migration adds it). The table has no version, so a merge keeps the later insert of a key; `events.project_visibility_ranked` keeps this column as its version. |

### events.project_visibility_ranked

Each row inserted into `events.project_visibility`, live, history or snapshot, copied by `events.project_visibility_ranked_mv` with its `source_rank` as the version, so a merge keeps the live row of a key whatever was inserted later; two rows of one rank (two boots' snapshots at one `event_id`) keep the later insert, as `events.project_visibility` does. The copy reads no other table, so no race can skip a row. The timeline migration makes it and copies the rows stored before it, as `events.project_visibility FINAL` gives them, so each project keeps its stored visibility until Dispatch's next snapshot, also when a later statement of the migration fails. `events.public_projects` reads it. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project_key` | `String` | As `events.project_visibility`. |
| `visibility` | `LowCardinality(String)` | As `events.project_visibility`. |
| `event_id` | `UInt64` | As `events.project_visibility`. |
| `is_snapshot` | `UInt8` | As `events.project_visibility`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.project_visibility`. |
| `source_rank` | `UInt8` | As `events.project_visibility`; the version. |

## Views

### events.public_projects

The projects marked public: each project whose row of `events.project_visibility_ranked` (read with `FINAL`, which keeps the live row of a key) with the greatest (`event_id`, `is_snapshot`, `written_at`) says `public`, leaving out each history row (`source_rank` 0) of an event that has a live stream row: where the live table and the history load both hold a visibility event (of one project or of two), the live row stands and the history row is dropped, whichever was written later and whether or not a merge ran. Every live and snapshot row counts, whatever event ids they share. The timeline migration makes it so. Each view `legion_reader` reads keeps a row that names a project only where the project is here. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project_key` | `String` | A project marked public. |

### events.private_repositories

The repositories of the projects not marked public, each project's as its newest snapshot row lists them. GitHub's and the CI lane's views keep a row only when its repository is not here. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | A repository, `owner/name` in lower case, that a project not marked public names. |

### events.dispatch_events_public

`events.dispatch_events`' rows under the private rule: a row of a project marked public; no row of no project; no `result.recorded` or `result.retracted` whose payload's `issue` is of a project not marked public; no `issue.updated` or `issue.closed` whose cause of the kind `status` names an issue of a project not marked public; and no `result.superseded` whose `commit_sha` is not empty. `legion_reader` reads Dispatch's events here.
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

`events.github_deliveries`' rows whose `named_repository` is set and is no repository of a project not marked public, a repository of no project among them; no row that names no repository, and no row before Dispatch's first snapshot. `legion_reader` reads GitHub's lane here.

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
| `named_repository` | `String` | As `events.github_deliveries`. |
| `project_key` | `String` | As `events.github_deliveries`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.github_deliveries`. |
| `repository_id` | `UInt64` | As `events.github_deliveries`. |
| `repository_node_id` | `String` | As `events.github_deliveries`. |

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

Its columns are those of `events.github_use_hourly`, at the instant `at` and over the window from `first_hour`:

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
| `state` | `String` | `collected`, `incomplete`, or `not collected`, at `at`. |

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
| `hold_id` | `String` | `<scope>@<started_at, unix ms>` for a hold that stops every call of its scope or one caller's calls; `<scope>/<resource>@<started_at, unix ms>` for a hold that stops one REST resource, so an installation's REST-only limit is three holds (`core`, `search`, `code_search`) and an App's or a user's one (`core`). |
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

Each step of each job of `events.ci_jobs` whose delivery was read for its steps (`steps_read` 1), one row per step, from the job's latest action. A job written before migration `20261222110830_repository_ci` has no row here: its steps read not collected.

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

Each view `X` has `X_public`, which takes the same parameters and gives `X`'s rows only where Dispatch's first snapshot is stored and no project not marked public names the repository, as `events.ci_jobs_public` keeps a row; `legion_reader` reads only the `_public` views, and `legion_dispatch_reader` reads both. `events.repository_ci_heads`, `events.repository_ci_double_runs` and `events.repository_ci_queue_moves` are the other views' inputs and have no `_public` view. Each view's columns are those `DESCRIBE TABLE` gives with the reference check's sample arguments.

A job is read from its newest action in `events.ci_jobs`, a run attempt from `events.ci_runs`, and the merge queue's moves from `events.github_deliveries`. A run's `kind` is `pull_request` for event `pull_request` or `pull_request_target`, `merge_group` for a merge-queue run, and its event otherwise. A run's `pull_request` is the first its payload lists, 0 where it lists none (a fork's run), and a merge group's is the one its branch names, `gh-readonly-queue/<base>/pr-<N>-<sha>`.

Each of R17's figures reads from the store, in the views below, but for these parts of them, each named with the record the store would need and does not hold:

- A build-cluster Job's parts on a critical path (create-to-pod, image pull, the command and the rest): ci-route's timing record of each Job, keyed by repository, run, attempt and job, which R17 puts on the CI lane and no producer publishes yet. A step that submits such a Job is one `step` part of `events.repository_ci_wait_parts`.
- The ceiling each job runs under, its `timeout-minutes`, and the merge queue's status check timeout: the workflow files and ruleset of the daily repository read. So R7's comparison of a ceiling with the one R7 allows, and with the day before's, is not given, though the ceiling R7 allows is (`events.repository_ci_ceilings`, `r7_ceiling_minutes` of `events.repository_ci_wait_summary`), and a cancelled job is judged timed out at GitHub's default of 360 minutes.
- R3's exception for new proofs: `cilists.py`'s `PROOF_LIST` and each run's changed files, of the daily repository read.
- Which repositories R5's label count applies to (`cilists.py`'s `LABEL_REPOS`) and which push jobs it leaves out (`DEPLOY_LIST`): `events.repository_ci_r5_counts` gives the count of every repository and every push job.
- Completeness against GitHub: the deliveries GitHub's delivery log lists, which the redelivery sweep does not publish. `events.repository_ci_completeness` gives what the store's records alone show.
- The dollars the deployment's organization paid for its GitHub-hosted minutes: GitHub's bill. `events.repository_ci_runner_minutes` prices every minute by the price list.
- The merge queue's other time, a push to a trusted verdict: no check marks a verdict as trusted, so no record exists.

### events.repository_ci_runs

Each run attempt whose time is in the window: a first attempt's `created_at`, a later attempt's `run_started_at`, since GitHub gives every attempt of a run the first one's `created_at`.

A run with no job is a run of this view that no row of `events.repository_ci_jobs` names; `events.repository_ci_rework` counts its jobs.

A pull-request run's `trigger` is the action of the pull request's delivery that started it. GitHub's run names its event and not the event's action, so the store reads it from the pull request's deliveries in `events.github_deliveries` received at most 120 s before the run's creation and 0.5 s after it: the one received last, unless a delivery that moved the head to the run's commit (`opened`, `synchronize` or `reopened`) was received within 5 s before it, which then wins, since a push and an edit sent together start runs that cannot be told apart by time. `trigger` is empty where no delivery is held, and for every other run. `edit_triggered` marks an edit of the pull request's title or body, which leaves the head's code as it was. On cybermonklabs/legion's runs of 2026-12-20 and 2026-12-21 the rule typed 4,467 of the 4,692 runs of `pr-title.yaml`, which runs on `edited` alone, as edit-triggered, and 13 of the 6,264 runs of `ci.yaml`, which never runs on it.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `run_id` | `UInt64` | The workflow run's id. |
| `run_attempt` | `UInt32` | The run's attempt. |
| `workflow` | `String` | The run's name, which a workflow's `run-name` can make differ from run to run. |
| `path` | `String` | The workflow file, which the views group by. |
| `event` | `LowCardinality(String)` | GitHub's event of the run. |
| `kind` | `String` | `pull_request` (event `pull_request` or `pull_request_target`), `merge_group`, or the event. |
| `pull_request` | `UInt64` | The pull request: the first the run lists, 0 where it lists none (a fork's run), or the one a merge group's branch names. |
| `head_branch` | `String` | The branch the run ran on. |
| `head_sha` | `String` | The commit the run ran on. |
| `status` | `LowCardinality(String)` | As GitHub gave it last. |
| `conclusion` | `LowCardinality(String)` | As GitHub gave it last; empty until it completes. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | The run's creation; every attempt carries the first's. |
| `attempt_at` | `Nullable(DateTime64(3, 'UTC'))` | The attempt's time that places it in the window: a first attempt's `created_at`, a later attempt's `run_started_at`. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | Its end once it completed; null before. |
| `trigger` | `String` | For a pull-request run, the action of the pull request's delivery that started it, as above; empty otherwise. |
| `edit_triggered` | `UInt8` | 1 where `trigger` is `edited`. |

### events.repository_ci_runs_public

`events.repository_ci_runs`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_runs`. |
| `run_id` | `UInt64` | As `events.repository_ci_runs`. |
| `run_attempt` | `UInt32` | As `events.repository_ci_runs`. |
| `workflow` | `String` | As `events.repository_ci_runs`. |
| `path` | `String` | As `events.repository_ci_runs`. |
| `event` | `LowCardinality(String)` | As `events.repository_ci_runs`. |
| `kind` | `String` | As `events.repository_ci_runs`. |
| `pull_request` | `UInt64` | As `events.repository_ci_runs`. |
| `head_branch` | `String` | As `events.repository_ci_runs`. |
| `head_sha` | `String` | As `events.repository_ci_runs`. |
| `status` | `LowCardinality(String)` | As `events.repository_ci_runs`. |
| `conclusion` | `LowCardinality(String)` | As `events.repository_ci_runs`. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.repository_ci_runs`. |
| `attempt_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.repository_ci_runs`. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.repository_ci_runs`. |
| `trigger` | `String` | As `events.repository_ci_runs`. |
| `edit_triggered` | `UInt8` | As `events.repository_ci_runs`. |

### events.repository_ci_jobs

Each job of the attempts of `events.repository_ci_runs`, with its `labels`, its run's `workflow`, `path`, `event`, `kind`, `pull_request`, creation (`run_created_at`), status (`run_status`), end (`run_completed_at`) and `edit_triggered`, and INFRA-4858's R3 time.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `run_id` | `UInt64` | The workflow run's id. |
| `run_attempt` | `UInt32` | The run's attempt. |
| `job_id` | `UInt64` | The job's id. |
| `workflow` | `String` | Its run's name. |
| `path` | `String` | Its run's workflow file. |
| `name` | `String` | The job's name. |
| `event` | `LowCardinality(String)` | Its run's event. |
| `kind` | `String` | Its run's kind. |
| `pull_request` | `UInt64` | Its run's pull request. |
| `head_sha` | `String` | The commit it ran on. |
| `run_created_at` | `Nullable(DateTime64(3, 'UTC'))` | Its run's creation. |
| `run_status` | `LowCardinality(String)` | Its run's status. |
| `run_completed_at` | `Nullable(DateTime64(3, 'UTC'))` | Its run's end; null before. |
| `edit_triggered` | `UInt8` | Its run's `edit_triggered`. |
| `status` | `LowCardinality(String)` | The job's status as GitHub gave it last. |
| `conclusion` | `LowCardinality(String)` | The job's conclusion; empty until it completes. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | Its creation, when GitHub queued it. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | Its start. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | The job's end; null until it ends. |
| `labels` | `Array(String)` | The runner labels it asked for. |
| `runner_name` | `String` | The runner that took it; empty where none did. |
| `runner_group_name` | `String` | That runner's group. |
| `runner_kind` | `String` | `GitHub-hosted standard` (group `GitHub Actions`), `GitHub-hosted larger` (group `proofs`), `self-hosted` (any other group), `none` (no runner took it) or `not collected` (a row of `steps_read` 0). |
| `ran` | `UInt8` | 1 where a runner took it and it completed with an end at or after its start. |
| `runner_wait_seconds` | `Nullable(Float64)` | Its creation to its start, or to its end where it did not run. |
| `job_seconds` | `Nullable(Float64)` | Its start to its end where it ran (R3's time). |
| `runner_minutes` | `Nullable(UInt64)` | The runner-minutes, each job's time rounded up to a whole minute; 0 for a job that did not run. |
| `timed_out` | `Nullable(UInt8)` | 1 where a job ran, ended `cancelled` and ran 360 minutes, GitHub's default ceiling. |
| `counted` | `Nullable(UInt8)` | R3's rule: 1 where it ran and did not end `cancelled`, or timed out. |
| `steps_read` | `UInt8` | As `events.ci_jobs`. |
| `steps` | `Array(Tuple(UInt32, String, String, String, Nullable(DateTime64(3, 'UTC')), Nullable(DateTime64(3, 'UTC'))))` | Its steps as `events.ci_jobs` holds them, each as (number, name, status, conclusion, start, end). |

### events.repository_ci_jobs_public

`events.repository_ci_jobs`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_jobs`. |
| `run_id` | `UInt64` | As `events.repository_ci_jobs`. |
| `run_attempt` | `UInt32` | As `events.repository_ci_jobs`. |
| `job_id` | `UInt64` | As `events.repository_ci_jobs`. |
| `workflow` | `String` | As `events.repository_ci_jobs`. |
| `path` | `String` | As `events.repository_ci_jobs`. |
| `name` | `String` | As `events.repository_ci_jobs`. |
| `event` | `LowCardinality(String)` | As `events.repository_ci_jobs`. |
| `kind` | `String` | As `events.repository_ci_jobs`. |
| `pull_request` | `UInt64` | As `events.repository_ci_jobs`. |
| `head_sha` | `String` | As `events.repository_ci_jobs`. |
| `run_created_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.repository_ci_jobs`. |
| `run_status` | `LowCardinality(String)` | As `events.repository_ci_jobs`. |
| `run_completed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.repository_ci_jobs`. |
| `edit_triggered` | `UInt8` | As `events.repository_ci_jobs`. |
| `status` | `LowCardinality(String)` | As `events.repository_ci_jobs`. |
| `conclusion` | `LowCardinality(String)` | As `events.repository_ci_jobs`. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.repository_ci_jobs`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.repository_ci_jobs`. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.repository_ci_jobs`. |
| `labels` | `Array(String)` | As `events.repository_ci_jobs`. |
| `runner_name` | `String` | As `events.repository_ci_jobs`. |
| `runner_group_name` | `String` | As `events.repository_ci_jobs`. |
| `runner_kind` | `String` | As `events.repository_ci_jobs`. |
| `ran` | `UInt8` | As `events.repository_ci_jobs`. |
| `runner_wait_seconds` | `Nullable(Float64)` | As `events.repository_ci_jobs`. |
| `job_seconds` | `Nullable(Float64)` | As `events.repository_ci_jobs`. |
| `runner_minutes` | `Nullable(UInt64)` | As `events.repository_ci_jobs`. |
| `timed_out` | `Nullable(UInt8)` | As `events.repository_ci_jobs`. |
| `counted` | `Nullable(UInt8)` | As `events.repository_ci_jobs`. |
| `steps_read` | `UInt8` | As `events.repository_ci_jobs`. |
| `steps` | `Array(Tuple(UInt32, String, String, String, Nullable(DateTime64(3, 'UTC')), Nullable(DateTime64(3, 'UTC'))))` | As `events.repository_ci_jobs`. |

### events.repository_ci_job_times

INFRA-4858's R3 job times: for each workflow file (`path`), `name` and `kind`, the counted jobs' count (`jobs`), `median_seconds`, `p90_seconds` and `max_seconds`, and `reaches_bar`, 1 where the 90th percentile is 45 minutes or more.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `path` | `String` | The workflow file, which the views group by. |
| `name` | `String` | The job's name. |
| `kind` | `String` | The runs' kind. |
| `jobs` | `UInt64` | The counted jobs. |
| `median_seconds` | `Float64` | The median by nearest rank. |
| `p90_seconds` | `Float64` | The 90th percentile by nearest rank. |
| `max_seconds` | `Float64` | The longest. |
| `reaches_bar` | `UInt8` | 1 where the 90th percentile is 45 minutes or more. |

### events.repository_ci_job_times_public

`events.repository_ci_job_times`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_job_times`. |
| `path` | `String` | As `events.repository_ci_job_times`. |
| `name` | `String` | As `events.repository_ci_job_times`. |
| `kind` | `String` | As `events.repository_ci_job_times`. |
| `jobs` | `UInt64` | As `events.repository_ci_job_times`. |
| `median_seconds` | `Float64` | As `events.repository_ci_job_times`. |
| `p90_seconds` | `Float64` | As `events.repository_ci_job_times`. |
| `max_seconds` | `Float64` | As `events.repository_ci_job_times`. |
| `reaches_bar` | `UInt8` | As `events.repository_ci_job_times`. |

### events.repository_ci_heads

Each pull-request head and merge group whose first run of a required workflow was made in the window. A required workflow's run is a first attempt on the head with a job named one of `required`. A run an edit of the pull request started (`edit_triggered`) leaves the head's code as it was, so it is no part of the wait: `edit_runs` counts such runs of a required workflow on the head, and `edit_run_seconds` adds their times, each from its creation to its end. The heads are those with a first attempt made in the window, and each head's runs and jobs are read from its first run to its last, whenever they were made, so a head's start, its wait and whether it is in the window are the same in a query of a day and of a week. A head is open while one of its other runs or their jobs has not completed. `jobs` holds each completed job of those runs as (`run_id`, `job_id`, `path`, `name`, `queued_at`, `started_at`, `completed_at`, `ran`, `steps_read`, `steps`), and `run_times` each run's (`run_id`, `created_at`).

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `kind` | `String` | `pull_request` or `merge_group`. |
| `head_sha` | `String` | The head's commit. |
| `pull_request` | `UInt64` | Its pull request. |
| `first_run_at` | `DateTime64(3, 'UTC')` | The creation of the head's first required run: the wait's start. |
| `runs` | `UInt64` | Its required runs that no edit started. |
| `job_count` | `UInt64` | Their completed jobs. |
| `is_open` | `UInt8` | 1 while one of those runs or their jobs has not completed. |
| `last_job_at` | `Nullable(DateTime64(3, 'UTC'))` | The end of the last job of those runs; null while open. |
| `wait_seconds` | `Nullable(Float64)` | The wait; null while open. |
| `edit_runs` | `UInt64` | Its runs of a required workflow that an edit of the pull request started. |
| `edit_run_seconds` | `Float64` | Their times added, each from its creation to its end. |
| `run_times` | `Array(Tuple(UInt64, DateTime64(3, 'UTC')))` | Each required run's (`run_id`, `created_at`). |
| `jobs` | `Array(Tuple(UInt64, UInt64, String, String, DateTime64(3, 'UTC'), DateTime64(3, 'UTC'), DateTime64(3, 'UTC'), UInt8, UInt8, Array(Tuple(UInt32, String, String, String, Nullable(DateTime64(3, 'UTC')), Nullable(DateTime64(3, 'UTC'))))))` | Each completed job of those runs: (`run_id`, `job_id`, `path`, `name`, `queued_at`, `started_at`, `completed_at`, `ran`, `steps_read`, `steps`). |

### events.repository_ci_waits

The wait of each pull-request head and merge group, as INFRA-4858's R3 holds it: from the creation of the head's first run of a required workflow to the end of the last job of those runs, first attempts only, leaving out each run an edit of the pull request started, which the head's edit-run figures give apart.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `kind` | `String` | `pull_request` or `merge_group`. |
| `head_sha` | `String` | The head's commit. |
| `pull_request` | `UInt64` | Its pull request. |
| `first_run_at` | `DateTime64(3, 'UTC')` | The creation of the head's first required run: the wait's start. |
| `last_job_at` | `Nullable(DateTime64(3, 'UTC'))` | The end of the last job of those runs; null while open. |
| `wait_seconds` | `Nullable(Float64)` | The wait; null while open. |
| `is_open` | `UInt8` | 1 while one of those runs or their jobs has not completed. |
| `runs` | `UInt64` | Its required runs that no edit started. |
| `job_count` | `UInt64` | Their completed jobs. |
| `edit_runs` | `UInt64` | Its runs of a required workflow that an edit of the pull request started. |
| `edit_run_seconds` | `Float64` | Their times added, each from its creation to its end. |

### events.repository_ci_waits_public

`events.repository_ci_waits`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_waits`. |
| `kind` | `String` | As `events.repository_ci_waits`. |
| `head_sha` | `String` | As `events.repository_ci_waits`. |
| `pull_request` | `UInt64` | As `events.repository_ci_waits`. |
| `first_run_at` | `DateTime64(3, 'UTC')` | As `events.repository_ci_waits`. |
| `last_job_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.repository_ci_waits`. |
| `wait_seconds` | `Nullable(Float64)` | As `events.repository_ci_waits`. |
| `is_open` | `UInt8` | As `events.repository_ci_waits`. |
| `runs` | `UInt64` | As `events.repository_ci_waits`. |
| `job_count` | `UInt64` | As `events.repository_ci_waits`. |
| `edit_runs` | `UInt64` | As `events.repository_ci_waits`. |
| `edit_run_seconds` | `Float64` | As `events.repository_ci_waits`. |

### events.repository_ci_wait_summary

For `pull_request` and for `merge_group`: `waits` (the ended waits), `open`, `median_seconds`, `p90_seconds`, `max_seconds`, and `reaches_bar`, 1 where the 90th percentile is 45 minutes or more. For merge groups, `r7_ceiling_minutes` is the highest status check timeout INFRA-4858's R7 allows the merge queue: the larger of 45 minutes and the longest ended wait, rounded up to the next 5 minutes. `state` is `measured`, or `no required check` where `required` is empty, and then every figure is null.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `kind` | `String` | `pull_request` or `merge_group`. |
| `state` | `String` | `measured`, or `no required check` where `required` is empty. |
| `waits` | `Nullable(UInt64)` | The ended waits; null with no required check. |
| `open` | `Nullable(UInt64)` | The open waits; null with no required check. |
| `median_seconds` | `Nullable(Float64)` | The ended waits' median by nearest rank. |
| `p90_seconds` | `Nullable(Float64)` | Their 90th percentile by nearest rank. |
| `max_seconds` | `Nullable(Float64)` | The longest of them. |
| `reaches_bar` | `Nullable(UInt8)` | 1 where the 90th percentile is 45 minutes or more. |
| `r7_ceiling_minutes` | `Nullable(UInt32)` | For merge groups, the highest status check timeout R7 allows the merge queue: the larger of 45 minutes and the longest wait, rounded up to the next 5 minutes; null for pull requests. |

### events.repository_ci_wait_summary_public

`events.repository_ci_wait_summary`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_wait_summary`. |
| `kind` | `String` | As `events.repository_ci_wait_summary`. |
| `state` | `String` | As `events.repository_ci_wait_summary`. |
| `waits` | `Nullable(UInt64)` | As `events.repository_ci_wait_summary`. |
| `open` | `Nullable(UInt64)` | As `events.repository_ci_wait_summary`. |
| `median_seconds` | `Nullable(Float64)` | As `events.repository_ci_wait_summary`. |
| `p90_seconds` | `Nullable(Float64)` | As `events.repository_ci_wait_summary`. |
| `max_seconds` | `Nullable(Float64)` | As `events.repository_ci_wait_summary`. |
| `reaches_bar` | `Nullable(UInt8)` | As `events.repository_ci_wait_summary`. |
| `r7_ceiling_minutes` | `Nullable(UInt32)` | As `events.repository_ci_wait_summary`. |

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

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `kind` | `String` | `pull_request` or `merge_group`. |
| `head_sha` | `String` | The head's commit. |
| `pull_request` | `UInt64` | Its pull request. |
| `wait_seconds` | `Nullable(Float64)` | The head's wait. |
| `part_index` | `UInt32` | The part's place on the path. |
| `part` | `String` | `later run`, `run queue`, `runner wait`, `step`, `outside steps`, `job` or `between jobs`. |
| `path` | `String` | The workflow file of the run on the path; empty for `later run`. |
| `job` | `String` | The job the part is of; empty for `later run` and `run queue`. |
| `step` | `String` | The step, for a `step` part. |
| `seconds` | `Float64` | The part's time, from GitHub's own times as they stand. |
| `inconsistent` | `UInt8` | 1 where GitHub's times put the part's end before its start. |

### events.repository_ci_wait_parts_public

`events.repository_ci_wait_parts`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_wait_parts`. |
| `kind` | `String` | As `events.repository_ci_wait_parts`. |
| `head_sha` | `String` | As `events.repository_ci_wait_parts`. |
| `pull_request` | `UInt64` | As `events.repository_ci_wait_parts`. |
| `wait_seconds` | `Nullable(Float64)` | As `events.repository_ci_wait_parts`. |
| `part_index` | `UInt32` | As `events.repository_ci_wait_parts`. |
| `part` | `String` | As `events.repository_ci_wait_parts`. |
| `path` | `String` | As `events.repository_ci_wait_parts`. |
| `job` | `String` | As `events.repository_ci_wait_parts`. |
| `step` | `String` | As `events.repository_ci_wait_parts`. |
| `seconds` | `Float64` | As `events.repository_ci_wait_parts`. |
| `inconsistent` | `UInt8` | As `events.repository_ci_wait_parts`. |

### events.repository_ci_wait_part_ranks

The parts ranked (`rank`), for `pull_request` and `merge_group` apart, by `mean_minutes`: the part's minutes, by `part`, `path`, `job` and `step`, summed over the heads whose wait is at or above the 90th percentile and divided by how many such heads there are (`heads`), a head without the part counting 0; `heads_with_part` is how many of them hold it, and `inconsistent_parts` how many of its parts are negative.

The view reads `events.repository_ci_wait_parts` once (migration `20270101103711_repository_ci_wait_part_ranks_one_read`). Every closed head has at least two parts, and its first part (`part_index` 1) carries its wait, so the 90th percentile and `heads` come from the same read as the parts. Before, the view read `events.repository_ci_waits` too, and the store analysed the heads' views twice for each read. On an empty store, with reads of the two forms interleaved at the same load, a read of the view took 0.6 to 0.7 s of CPU and 153 subqueries, against 1.2 s and 295 before, and a read of its public view took 0.8 s and 186, against 1.4 to 1.5 s and 353. The rows are the same.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `kind` | `String` | `pull_request` or `merge_group`. |
| `rank` | `UInt64` | The part's rank by `mean_minutes` within its kind. |
| `part` | `String` | As `events.repository_ci_wait_parts`. |
| `path` | `String` | As `events.repository_ci_wait_parts`. |
| `job` | `String` | As `events.repository_ci_wait_parts`. |
| `step` | `String` | As `events.repository_ci_wait_parts`. |
| `mean_minutes` | `Float64` | Its minutes over the heads at or above the 90th percentile, divided by their number. |
| `heads` | `UInt32` | The heads at or above the 90th percentile. |
| `heads_with_part` | `UInt64` | How many of them hold the part. |
| `inconsistent_parts` | `UInt64` | How many of its parts are negative. |

### events.repository_ci_wait_part_ranks_public

`events.repository_ci_wait_part_ranks`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_wait_part_ranks`. |
| `kind` | `String` | As `events.repository_ci_wait_part_ranks`. |
| `rank` | `UInt64` | As `events.repository_ci_wait_part_ranks`. |
| `part` | `String` | As `events.repository_ci_wait_part_ranks`. |
| `path` | `String` | As `events.repository_ci_wait_part_ranks`. |
| `job` | `String` | As `events.repository_ci_wait_part_ranks`. |
| `step` | `String` | As `events.repository_ci_wait_part_ranks`. |
| `mean_minutes` | `Float64` | As `events.repository_ci_wait_part_ranks`. |
| `heads` | `UInt32` | As `events.repository_ci_wait_part_ranks`. |
| `heads_with_part` | `UInt64` | As `events.repository_ci_wait_part_ranks`. |
| `inconsistent_parts` | `UInt64` | As `events.repository_ci_wait_part_ranks`. |

### events.repository_ci_queue_moves

Each move of the repository's pull requests in the merge queue, of every time: `pull_request`, `action` (`enqueued` or `dequeued`), `at`, `reason` (GitHub's reason of a removal) and the pull request's `merged_at`, null where it did not merge. `at` is when Envoy's ingress received the delivery (`received_at`): the pull request's `updated_at`, which the delivery also carries, does not move when the queue takes or drops it (pull request 11108 of cybermonklabs/legion: queued at 06:07:11Z and dropped at 07:56:57Z in its timeline, both deliveries received within 2 s of those times, both with `updated_at` 05:56:56Z). The store keeps the last copy of a delivery GitHub sent again, so such a move reads the time of its last copy. `is_merge` is 1 for a removal of reason `MERGE`, or one the pull request's merge follows within 1 s, since GitHub records the removal 0 to 1 s before the merge.

| Column | Type | Meaning |
| --- | --- | --- |
| `pull_request` | `UInt64` | The pull request. |
| `action` | `LowCardinality(String)` | `enqueued` or `dequeued`. |
| `at` | `DateTime64(3, 'UTC')` | When Envoy's ingress received the delivery. |
| `reason` | `String` | GitHub's reason of a removal. |
| `merged_at` | `Nullable(DateTime64(3, 'UTC'))` | The pull request's merge; null where it did not merge. |
| `is_merge` | `UInt8` | 1 for a removal that is the merge. |

### events.repository_ci_queue_times

For each pull request merged in the window after an entry into the merge queue: `first_entered_at`, `merged_at`, `queue_seconds` the time it spent in the queue before the merge, and `entries` and `removals` (removals that are no merge) before the merge. A pull request the queue dropped and took again counts only the time it was in the queue, and one merged after its last removal counts nothing after that removal (migration `20261223233000_repository_ci_queue_time`; before it, `queue_seconds` ran from the first entry to the merge).

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `pull_request` | `UInt64` | The pull request. |
| `first_entered_at` | `DateTime64(3, 'UTC')` | Its first entry into the merge queue. |
| `merged_at` | `DateTime64(3, 'UTC')` | Its merge. |
| `queue_seconds` | `Float64` | The sum of its intervals in the merge queue: from each entry to the next move of the queue (a removal, the merge's removal or another entry), or to its merge where no move follows. |
| `entries` | `UInt64` | Its entries before the merge. |
| `removals` | `UInt64` | Its removals before the merge that are no merge. |

### events.repository_ci_queue_times_public

`events.repository_ci_queue_times`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_queue_times`. |
| `pull_request` | `UInt64` | As `events.repository_ci_queue_times`. |
| `first_entered_at` | `DateTime64(3, 'UTC')` | As `events.repository_ci_queue_times`. |
| `merged_at` | `DateTime64(3, 'UTC')` | As `events.repository_ci_queue_times`. |
| `queue_seconds` | `Float64` | As `events.repository_ci_queue_times`. |
| `entries` | `UInt64` | As `events.repository_ci_queue_times`. |
| `removals` | `UInt64` | As `events.repository_ci_queue_times`. |

### events.repository_ci_queue_removals

Each removal from the merge queue in the window that is no merge: `pull_request`, `removed_at`, `reason`, and `merged_later`, 1 where the pull request merged since.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `pull_request` | `UInt64` | The pull request. |
| `removed_at` | `DateTime64(3, 'UTC')` | When Envoy's ingress received the removal. |
| `reason` | `String` | GitHub's reason of a removal. |
| `merged_later` | `UInt8` | 1 where the pull request merged since. |

### events.repository_ci_queue_removals_public

`events.repository_ci_queue_removals`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_queue_removals`. |
| `pull_request` | `UInt64` | As `events.repository_ci_queue_removals`. |
| `removed_at` | `DateTime64(3, 'UTC')` | As `events.repository_ci_queue_removals`. |
| `reason` | `String` | As `events.repository_ci_queue_removals`. |
| `merged_later` | `UInt8` | As `events.repository_ci_queue_removals`. |

### events.repository_ci_double_runs

Each job that ran in a pull request's merge group after a job of the same workflow file and name ran on that pull request: the double runs of `events.repository_ci_rework`, which it and `events.repository_ci_r5_counts` read. It has no `_public` view.

| Column | Type | Meaning |
| --- | --- | --- |
| `run_id` | `UInt64` | The merge group's run. |
| `run_attempt` | `UInt32` | Its attempt. |
| `job_id` | `UInt64` | The job in the merge group. |
| `workflow` | `String` | The run's name. |
| `path` | `String` | The workflow file. |
| `name` | `String` | The job's name. |
| `head_sha` | `String` | The merge group's commit. |
| `pull_request` | `UInt64` | The pull request the merge group is of. |
| `runner_minutes` | `Nullable(UInt64)` | The job's runner-minutes in the merge group. |
| `over_ten` | `UInt8` | 1 where the job's 90th percentile on pull requests in the window is over 10 minutes. |

### events.repository_ci_rework

The work done again, one row per `item`, with its run, job, `workflow`, `path`, `name`, head and pull request, its `runner_minutes` (the runner-minutes of its jobs) and its `jobs`:

- `re-run`: a run attempt after the first at the same head;
- `cancelled run`: a run attempt that ended `cancelled`, one with no job included (`jobs` 0);
- `double run`: a job that ran in a pull request's merge group after a job of the same workflow file and name ran on that pull request; `over_ten` is 1 where that job's 90th percentile on pull requests in the window is over 10 minutes, which INFRA-4858's R5 forbids;
- `cancelled job`: a job that ran and ended `cancelled`, with `timed_out` as `events.repository_ci_jobs` gives it.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `item` | `String` | `re-run`, `cancelled run`, `double run` or `cancelled job`. |
| `run_id` | `UInt64` | The workflow run's id. |
| `run_attempt` | `UInt32` | The run's attempt. |
| `job_id` | `UInt64` | The job, 0 for a run's item. |
| `workflow` | `String` | The run's name. |
| `path` | `String` | The workflow file, which the views group by. |
| `name` | `String` | The job's name, empty for a run's item. |
| `head_sha` | `String` | The commit the run ran on. |
| `pull_request` | `UInt64` | The pull request: the first the run lists, 0 where it lists none (a fork's run), or the one a merge group's branch names. |
| `jobs` | `UInt64` | The jobs of the item: an attempt's jobs held, or 1 for a job. |
| `runner_minutes` | `Nullable(UInt64)` | The runner-minutes of the item's jobs. |
| `timed_out` | `Nullable(UInt8)` | For a cancelled job, as `events.repository_ci_jobs`; 0 otherwise. |
| `over_ten` | `UInt8` | 1 for a double run of a job whose 90th percentile on pull requests is over 10 minutes. |

### events.repository_ci_rework_public

`events.repository_ci_rework`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_rework`. |
| `item` | `String` | As `events.repository_ci_rework`. |
| `run_id` | `UInt64` | As `events.repository_ci_rework`. |
| `run_attempt` | `UInt32` | As `events.repository_ci_rework`. |
| `job_id` | `UInt64` | As `events.repository_ci_rework`. |
| `workflow` | `String` | As `events.repository_ci_rework`. |
| `path` | `String` | As `events.repository_ci_rework`. |
| `name` | `String` | As `events.repository_ci_rework`. |
| `head_sha` | `String` | As `events.repository_ci_rework`. |
| `pull_request` | `UInt64` | As `events.repository_ci_rework`. |
| `jobs` | `UInt64` | As `events.repository_ci_rework`. |
| `runner_minutes` | `Nullable(UInt64)` | As `events.repository_ci_rework`. |
| `timed_out` | `Nullable(UInt8)` | As `events.repository_ci_rework`. |
| `over_ten` | `UInt8` | As `events.repository_ci_rework`. |

### events.repository_ci_rework_summary

By `item`: `items`, `runner_minutes`, `jobless` (the re-runs and cancelled runs with no job), `timed_out` and `over_ten`.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `item` | `String` | `re-run`, `cancelled run`, `double run` or `cancelled job`. |
| `items` | `UInt64` | How many items. |
| `runner_minutes` | `Nullable(UInt64)` | Their runner-minutes. |
| `jobless` | `UInt64` | The re-runs and cancelled runs with no job. |
| `timed_out` | `Nullable(UInt64)` | The cancelled jobs that timed out. |
| `over_ten` | `UInt64` | The double runs R5 forbids. |

### events.repository_ci_rework_summary_public

`events.repository_ci_rework_summary`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_rework_summary`. |
| `item` | `String` | As `events.repository_ci_rework_summary`. |
| `items` | `UInt64` | As `events.repository_ci_rework_summary`. |
| `runner_minutes` | `Nullable(UInt64)` | As `events.repository_ci_rework_summary`. |
| `jobless` | `UInt64` | As `events.repository_ci_rework_summary`. |
| `timed_out` | `Nullable(UInt64)` | As `events.repository_ci_rework_summary`. |
| `over_ten` | `UInt64` | As `events.repository_ci_rework_summary`. |

### events.repository_ci_runner_minutes

The view groups jobs that ran by `runner_kind` and `price_class`. It rounds each job's runtime up to a whole minute.
The first job label determines the price class. For example, `ubuntu-24.04-4core` selects a larger runner, `ubuntu-slim` selects the 1-core runner and a standard Ubuntu label selects the 2-core runner. ARM, Windows, GPU and macOS have separate classes.
If none of those label rules matches, a self-hosted label containing `<N>cpu`, such as `linux-16cpu-ephemeral`, uses the smallest GitHub-hosted Linux tier that fits the parsed core count.
The available tiers are 2, 4, 8, 16, 32, 64 and 96 cores.
A parsed count above 96 has no matching tier and becomes `linux-0core`, which has no rate.
An unrecognized label becomes `unpriced:<label>`. Both dollar columns are null for any class without a rate.
The rate table in migration `20261222110830_repository_ci` uses GitHub's runner prices from 2026-10-28. The view estimates costs and does not read GitHub's bill.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `runner_kind` | `String` | As `events.repository_ci_jobs`. |
| `price_class` | `String` | The price class read from the job's first label, or `unpriced:<label>`. |
| `jobs` | `UInt64` | The jobs that ran. |
| `runner_minutes` | `Nullable(UInt64)` | The runner-minutes, each job's time rounded up to a whole minute; 0 for a job that did not run. |
| `dollars_per_minute` | `Nullable(Float64)` | The class's price a minute; null where unpriced. |
| `dollars` | `Nullable(Float64)` | The minutes at that price; null where unpriced. |

### events.repository_ci_runner_minutes_public

`events.repository_ci_runner_minutes`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_runner_minutes`. |
| `runner_kind` | `String` | As `events.repository_ci_runner_minutes`. |
| `price_class` | `String` | As `events.repository_ci_runner_minutes`. |
| `jobs` | `UInt64` | As `events.repository_ci_runner_minutes`. |
| `runner_minutes` | `Nullable(UInt64)` | As `events.repository_ci_runner_minutes`. |
| `dollars_per_minute` | `Nullable(Float64)` | As `events.repository_ci_runner_minutes`. |
| `dollars` | `Nullable(Float64)` | As `events.repository_ci_runner_minutes`. |

### events.repository_ci_r5_counts

INFRA-4858's R5 counts, by `figure`, each with its `items` and their `runner_minutes`: `double run over 10 minutes`, the double runs of `events.repository_ci_rework` with `over_ten`; `run by hand of a pull-request workflow`, each `workflow_dispatch` run in the window of a workflow file that the store holds a pull-request run of, whenever that run was made (a file that only a pull-request workflow calls counts only when it ran on a pull request itself); `run a label started`, each pull-request run whose `trigger` is `labeled` or `unlabeled`; and `job on a push to the default branch`, each job of a run on a push to the default branch of `events.repository_ci_merges`. R5 holds the label count only in the repositories of `LABEL_REPOS` and the push count only off `DEPLOY_LIST`, lists the store does not hold.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `figure` | `String` | The R5 count. |
| `items` | `UInt64` | How many items. |
| `runner_minutes` | `UInt64` | Their runner-minutes. |

### events.repository_ci_r5_counts_public

`events.repository_ci_r5_counts`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_r5_counts`. |
| `figure` | `String` | As `events.repository_ci_r5_counts`. |
| `items` | `UInt64` | As `events.repository_ci_r5_counts`. |
| `runner_minutes` | `UInt64` | As `events.repository_ci_r5_counts`. |

### events.repository_ci_ceilings

INFRA-4858's R7 ceilings that the store's records give: for each workflow file (`path`) and job `name` of the jobs R3 holds (runs on a pull request, a merge group or a push), the `jobs` that ran, the longest time among its runs that reached their end (ran and did not end `cancelled`, `longest_seconds`), the `run_id`, `run_attempt` and `job_id` that set it, and `r7_ceiling_minutes`, the highest `timeout-minutes` R7 allows the job: the larger of 45 minutes and that time rounded up to the next 5 minutes.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `path` | `String` | The workflow file, which the views group by. |
| `name` | `String` | The job's name. |
| `jobs` | `UInt64` | The jobs that ran. |
| `longest_seconds` | `Float64` | The longest time among its runs that reached their end. |
| `run_id` | `UInt64` | The run that set the longest time. |
| `run_attempt` | `UInt32` | Its attempt. |
| `job_id` | `UInt64` | The job that set it. |
| `r7_ceiling_minutes` | `UInt32` | The highest `timeout-minutes` R7 allows the job: the larger of 45 minutes and the longest time, rounded up to the next 5 minutes. |

### events.repository_ci_ceilings_public

`events.repository_ci_ceilings`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_ceilings`. |
| `path` | `String` | As `events.repository_ci_ceilings`. |
| `name` | `String` | As `events.repository_ci_ceilings`. |
| `jobs` | `UInt64` | As `events.repository_ci_ceilings`. |
| `longest_seconds` | `Float64` | As `events.repository_ci_ceilings`. |
| `run_id` | `UInt64` | As `events.repository_ci_ceilings`. |
| `run_attempt` | `UInt32` | As `events.repository_ci_ceilings`. |
| `job_id` | `UInt64` | As `events.repository_ci_ceilings`. |
| `r7_ceiling_minutes` | `UInt32` | As `events.repository_ci_ceilings`. |

### events.repository_ci_completeness

For each `hour` that holds a run attempt, a job that no held run attempt names, or a marker: the `runs` held, the `completed_runs` GitHub's delivery says completed, those with no job held (`jobless_runs`), those whose every held job completed (`runs_all_jobs_ended`) and their `share_all_jobs_ended` of the completed runs that hold a job, the `orphan_jobs` held, by their queued hour, that no held run attempt names, and the CI lane's `markers` received in the hour, deliveries too large to store whole. An hour with no run attempt reads 0 runs and a null share. A completed run whose held job never completed lost that job's last delivery.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `hour` | `Nullable(DateTime('UTC'))` | The hour. |
| `runs` | `UInt64` | The run attempts held. |
| `completed_runs` | `UInt64` | The run attempts GitHub's delivery says completed. |
| `jobless_runs` | `UInt64` | Those with no job held. |
| `runs_all_jobs_ended` | `UInt64` | Those whose every held job completed. |
| `share_all_jobs_ended` | `Nullable(Float64)` | That share of the completed runs that hold a job; null where none does. |
| `orphan_jobs` | `UInt64` | The jobs held, by their queued hour, that no held run attempt names. |
| `markers` | `UInt64` | The CI lane's markers received in the hour. |

### events.repository_ci_completeness_public

`events.repository_ci_completeness`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_completeness`. |
| `hour` | `Nullable(DateTime('UTC'))` | As `events.repository_ci_completeness`. |
| `runs` | `UInt64` | As `events.repository_ci_completeness`. |
| `completed_runs` | `UInt64` | As `events.repository_ci_completeness`. |
| `jobless_runs` | `UInt64` | As `events.repository_ci_completeness`. |
| `runs_all_jobs_ended` | `UInt64` | As `events.repository_ci_completeness`. |
| `share_all_jobs_ended` | `Nullable(Float64)` | As `events.repository_ci_completeness`. |
| `orphan_jobs` | `UInt64` | As `events.repository_ci_completeness`. |
| `markers` | `UInt64` | As `events.repository_ci_completeness`. |

### events.repository_ci_merges

The pull requests merged in the window (`merged`, by their `merged_at`), those of them into the default branch (`merged_into_default`), the run attempts of the window (`runs`) and `runs_per_merged`, runs for each pull request merged into the default branch. `default_branch` is the newest the repository's `workflow_job` deliveries named; where the store read none, it is empty and the default branch's figures are null.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `default_branch` | `Nullable(String)` | The default branch the repository's newest `workflow_job` delivery named; empty where none was read. |
| `merged` | `UInt64` | The pull requests merged in the window. |
| `merged_into_default` | `Nullable(UInt64)` | Those into the default branch; null where it is unknown. |
| `runs` | `Nullable(UInt64)` | The run attempts of the window. |
| `runs_per_merged` | `Nullable(Float64)` | `runs` for each pull request merged into the default branch. |

### events.repository_ci_merges_public

`events.repository_ci_merges`'s rows where Dispatch's first snapshot is stored and no project not marked public names the repository; `legion_reader` reads them here, with the same parameters.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | As `events.repository_ci_merges`. |
| `default_branch` | `Nullable(String)` | As `events.repository_ci_merges`. |
| `merged` | `UInt64` | As `events.repository_ci_merges`. |
| `merged_into_default` | `Nullable(UInt64)` | As `events.repository_ci_merges`. |
| `runs` | `Nullable(UInt64)` | As `events.repository_ci_merges`. |
| `runs_per_merged` | `Nullable(Float64)` | As `events.repository_ci_merges`. |

## Each issue's timeline

Migration `20261222030000_issue_timeline` makes the views below: each issue's life, its stage visits, the waits between them, its open time cut into the segments of its work, its events in order, and the figures of one project's issue types over a window.

The per-issue views (`issue_lives`, `issue_state_spans`, `issue_pull_requests`, `person_waits`, `stage_visits`, `issue_intervals`, `issue_events`) are plain views, live at each read. The `_public` views of four of them, `issue_state_spans_public`, `issue_pull_requests_public`, `stage_visits_public` and `issue_intervals_public`, read the stored rows instead (see "`legion_reader`'s per-issue views read the stored rows" below).
Name the issues in the query's `WHERE`, by `project` and `issue_key` (`WHERE project = 'ACME' AND issue_key = 'ACME-12'`, or `issue_key LIKE 'ACME-%'`): ClickHouse moves that filter into each table the view reads, which it then reads by its sort key.
A read with no such filter reads every issue of the store.
They read narrow tables that ClickHouse fills from each insert, each a column per fact and keyed by what a read names, because ClickHouse reads whole granules and whole columns: `events.issue_facts` (Dispatch's issue events, by issue), `events.check_results` (the results recorded against checks, by the issue each was recorded on), `events.pull_request_credit_events` (the credits, by pull request) and `events.pull_request_deliveries` (GitHub's deliveries, one row per pull request).
Each fact is computed once, by a column's `DEFAULT`, from the payload the table is given and does not keep (an `EPHEMERAL` column, which a read gives as `''`).
A parameterized view analyses its own text again at each read, about 0.8 s for one issue's visits, so the rules live in plain views.
The views read now as `now64(3, 'UTC')` at the query, so an open visit, wait or issue ages while nothing happens.
`stage_visits` takes that time from `stage_visit_lists.as_of` so the checks, age and claim times of an open visit use one timestamp.
A live read of one issue's segments (`issue_intervals`) takes about a second of 2 CPUs, about half of it to analyse and plan the query, so one issue's timeline is read from its stored row: `events.issue_timeline` gives the same segments in milliseconds.
**A live read of `issue_pull_requests`, `issue_events` or `issue_intervals`, or of `issue_events_public`, runs with `query_plan_join_swap_table = 0`**, so that ClickHouse keeps each join's right side as the view writes it: the issue's credited pull requests. Otherwise its planner may build the join from every pull request's deliveries: one issue's read then read 131 MiB and used 306 MiB of memory at a million deliveries, past `legion_dispatch_reader`'s 200 MB at about 1.5 million, where it reads 0.5 MiB with the setting. The refresh sets it, and the timeline migration puts it on the roles `legion_reader` and `legion_dispatch_reader`, so each of their users, Dispatch's reads among them, reads with it and need not set it; a readonly user could not. A view's own `SETTINGS` does not reach its join. Another login sets it on the query (`SETTINGS query_plan_join_swap_table = 0`).

The window views (`issues_finished`, `stage_stats`, `issue_type_summaries`) are parameterized views: `issues` is a `LIKE` pattern over issue keys whose project is its prefix before the first `-` (`'ACME-%'`; a pattern with no `-` is refused), and `since` and `until` bound the window, `since` included.
They read the stored rows of each issue's visits and segments (`events.issue_timeline_rows`, both in one row, so a figure reads them as of one moment), never the live views, because a live read recomputes every issue of the project: 797 MiB and 3.9 s for INFRA's 30 days, past `legion_dispatch_reader`'s limits of 200 MB and 5 s.

**`stage_stats` and `issue_type_summaries` read, of each stored visit and segment, only the fields they count** (migration `20261225071000_stage_stats_window`): each joins those fields' subcolumns (`ARRAY JOIN visits.stage AS stage, visits.ended_at AS ended_at`), which ClickHouse reads alone, where `ARRAY JOIN visits AS v` reads every field of every element whatever fields the view names. With the whole arrays, Dispatch's board read of `stage_stats` over INFRA's 7 days grew to 192 MiB after the history loads of 2026-12-25 and failed at `legion_dispatch_reader`'s 200 MB, and `issue_type_summaries`, read next, reads the visits twice more.
A read still grows with every visit and segment of the project's issues, at the width of the fields it names: on a local store of one project's 3,000 issues with 107,000 visits and 221,000 segments, most before the window, `stage_stats` reads 20 MB (175 MB with the whole arrays) and `issue_type_summaries` 27 MB (past 200 MB). A time bound stored in each row would not narrow it: the table is sorted by project and issue key, ClickHouse reads whole granules of 256 rows, and almost every granule holds an issue not done, whose open segment every window that ends now holds. A view that reads a few fields of a project's every visit or segment joins their subcolumns too.

Every 30 seconds the refresh (`events.issue_timeline_rows_refresh`) computes again the issues whose stored row is stale, at most 250 a refresh, and replaces their rows.
It reads `events.timeline_changes`, a log of each insert of a new event of an issue in the order of time, only from its mark (the refresh's cursor) on: the mark is a place in the log's order, `through` in the stored rows, and the refresh does not read a row before it again.
An issue is stale when a row of the log from the mark on is later than 10 seconds before its stored row was computed (the margin covers an insert that landed while the refresh read), or it has no stored row; only those issues' stored rows are read, by key.
The refresh takes the stale issues in the order of their first stale row, the first 250, and moves the mark to the next stale issue's first stale row, or, where none is left, to 10 seconds before now; a refresh that finds no stale issue stores nothing.
Each stale issue that a refresh takes gets a row, empty where a live view gives it nothing. A mark is not proof that its issue was computed again: under the present cursor, concurrent work and the batch of 250 issues can leave stored rows stale.
A migration that changes the type of a stored column that a refreshable view fills, such as `visits`, and only then replaces the view leaves a moment between the two statements: a refresh that runs there fails with `TYPE_MISMATCH` and stores nothing, and the next ones after the view is replaced catch up, because the mark has not moved.
The migration runner does not guard that moment, so the test of such a migration has to run the refresh between the two statements and show four things: the refresh fails with `TYPE_MISMATCH`, the mark does not advance, the migration's next statement succeeds, and the refreshes after it succeed and catch up.

In the Replicated events database one replica runs each refresh and reads its own copy of each input, so a change whose rows reached that replica more than 10 seconds late (a replica restarted, a fetch stalled, two replicas' clocks apart) is read by no refresh.
Every 10 minutes the reconcile (`events.timeline_changes_reconcile`) writes a row of the log again, at its own time and `reconciled` 1, for each issue with a change 10 to 25 minutes old, so that a later refresh can compute that issue again from what the replica holds by then; a refresh can pass a reconciled row as it can any other, so the row is no proof. A reconciled row is never reconciled again, so each change is reconciled once or twice, the last time 15 to 25 minutes after it.
**So a stored row, and the timeline and window figures read from it, are up to 30 seconds and a refresh behind a change whose rows reached the refreshing replica within 10 seconds, and up to about 35 minutes behind one whose rows reached it within 15 minutes**; longer during a burst such as an agent's fill (a refresh per 250 issues). These bounds do not hold for an issue whose change the refresh passed: under the present cursor such an issue can stay stale with no bound. Rows later than 15 minutes are caught only when a second run of the reconcile falls in their window, at most 25 minutes after the change. What runs to now (an open segment, an open visit's age) runs to the read.
The batch is 250 since migration `20261225073000_timeline_refresh_batch`, and was 2,000 before it. After the load of Dispatch's history, a refresh of 2,000 issues needed more memory than `legion_schema`, its definer, may use for one query in production (4,000,000,000 bytes, 3.73 GiB), so from 2026-12-25 06:33Z every refresh failed and the stored rows stopped. Measured that night, the refresh's SELECT used 1.70 GiB for 100 issues, 1.65 to 3.72 GiB for 500 depending on the issues, 5.17 GiB for 1,000 and over 7.46 GiB for 2,000; no single issue used over 733 MiB. A batch of 500 reached the limit, so the batch is 250. Production's refresh was given the batch of 250 by hand at 07:20:57Z, on the query it had then; once production has applied migration `20261224013000_issue_lives_starting_state` and the batch migration, its refresh has the query the migrations give. A deploy that applies `20261224013000_issue_lives_starting_state` without the batch migration sets the batch back to 2,000.
On the volume test's store (ClickHouse 26.8 capped at 1.6 GiB, on a shared 8-CPU host), the fill's 2,001 changed issues took 9 refreshes in 45 s, which read 2.59 million rows; a refresh used at most 83 MiB of memory, and one with no new event read 11 rows. With 60 events, 20 claim changes and 10 worker events on each changed issue, a batch of 250 used 140 to 144 MiB.

**Since migration `20261224105000_timeline_claims_linear`, `events.issue_intervals` and `events.stage_visits` no longer multiply an issue's claim states by its claims or its moments, nor its ordinary visits by its claim states.** For a fixed number of claims and visits, `issue_intervals` grows linearly with the moments its claim states make; it still reads each claim and each visit at each bound (a claim's or a visit's start or end), so it keeps a claims × bounds and a visits × bounds term, both small at production's sizes, at most 72 asks and 114 visits an issue (one issue of 1,600 asks took 177 MB, one of 3,200 took 671 MB). `stage_visits` still sums over each state for a state that ends before it starts (an open state whose start is after now) and for a visit that does not start before it ends. Before it, `issue_intervals` read every claim at each moment of the issue (about two moments per claim state), and `stage_visits` read every claim state at each visit; ClickHouse copies the array a lambda reads once for each element it runs on. One issue of 10,000 claim changes and 150 asks took 485 MB of `issue_intervals`, and one of 5,000 claim changes and 93 visits took 340 MB of `stage_visits`. In production on 2026-12-24, nearly every refresh computed again several issues of 5,000 to 10,600 claim spans, and runs of about 100 issues took 0.96 to 1.24 GiB of the 1.86 GiB limit. Now `issue_intervals` works out the label of each claim's and each visit's start and end, and of the start of the issue's open time, once, and each moment takes the label of the last of those at or before it. `stage_visits` takes each visit's claimed minutes from one sort of its role's claim states with the visits' starts and ends. The rows are the same. On a store of six such issues (10,000 claim changes, 300 asks and 2 visits each), the refresh's SELECT took 244 to 274 MB at its peak and the refresh 226 to 275 MB; with the former views the SELECT fails at 512 MiB. Most of that was ClickHouse planning the query, about 168 MB before it read a row, so two such issues (the test's) took about the same: the refresh took 209 MB with its definer held to 256 MiB, where with the former `issue_intervals` its SELECT fails at 256 MiB.

**Since migration `20261227012600_timeline_views_layered`, ClickHouse has less text to plan for both views.** ClickHouse writes an alias's expression again at each place its own `SELECT` reads it, so along a chain of aliases that each read the one before several times, that text multiplies. The chain of `issue_intervals` that labels each moment, and the one of `stage_visits` that sums each visit's claimed minutes, now compute each alias that several later ones read a subquery level below them. The columns, types and rows are the same; the figures above are from before it. Measured on one build worker with the views of either side in turn, the median of nine reads of one issue (the test fixture's `TL-1`) fell from 2,353 to 661 ms and from 201 to 39 MB in `issue_intervals`, and from 1,182 to 1,052 ms and from 51 to 30 MB in `stage_visits`. Making `issue_intervals` again fell from about 0.82 s to 0.09 s, and the peak of the refresh of the test's two issues from 209 MB to 128 MB.

**Since migration `20261227063100_stage_visits_check_steps_bounded`, `events.stage_visits` and `events.stage_visits_public` hold no array of an issue's check results for each of its visits.** `stage_visits` sorts the results once to give each visit the results that joined it, once to make the check runs, and once, with the visits' ends, for each of `next_check` and `public_next_check`; `stage_visits_public` sorts them once for its `next_check`. One product is left: to find the visit a result joins, `stage_visits` reads four fields of every visit (start, end, stage, session) at each result. `TestACheckHeavyIssuesVisitsReadInMemoryThatFollowsTheirSum` reads an issue of 300 visits and 3,000 results as the refresh does under 384 MiB: the refresh's `SELECT` peaked at 215 MiB, and at 4.6 GiB before that migration.

**Since migration `20261227063300_stage_visits_phase_session_end`, a launch whose `Stage started` comment the farm runner posted late starts its visit at the launch** (`events.stage_visits`, "A late post of a launch"). In production, 874 VLX launches from 2026-12-18 05:45Z to 2026-12-21 09:40Z were posted that way between 09:46:53Z and 09:48:39Z on 2026-12-21, up to 76 hours late, on 221 issues; 850 of those visits stayed open, because the hand-offs that should have ended them came before the late post. The stored rows of those issues hold the old visits until the refresh computes them again, and the migration alone computes none of them again.

**Both marks of this migration are held: do not run either statement below on a deployment's event store.** Under the present cursor, concurrent work and the batch of 250 issues can leave stored rows stale, so neither insert followed by a refresh is known to compute those issues again, however few they are. A reviewed repair of the refresh's cursor decides how they are computed again. Each statement stays on this page as the record of which issues its rule can change, and as the text its test runs: its `SELECT` identifies those issues and is no instruction to write. This statement finds the issues of the late posts:

```sql
INSERT INTO events.timeline_changes (project, issue_key)
SELECT DISTINCT project, issue_key FROM events.issue_facts FINAL
WHERE type = 'comment.created' AND startsWith(body, 'Stage started: ')
    AND position(body, '\nPosted by tools/vm/farm-runner.py: the launcher started this stage and its own post of this comment failed.') > 0;
```

Its test reads it on its own store. It is done when none of those issues has a stored row older than the insert: `SELECT count() FROM events.issue_timeline_rows FINAL WHERE computed_at < '<the insert's time>' AND (project, issue_key) IN (<the same SELECT>)` reads 0.

**Since the same migration, `20261227063300_stage_visits_phase_session_end`, a phase visit is the earlier visit of each session whose hand-off joined it** (`events.stage_visits`, "A session's earlier visit"). Before it, a session's hand-off after such a phase visit started a visit at the session's first record, inside the phase visit (VLX-5145 and VLX-5153, row 63's class G2). **Held: do not run it on a deployment's event store,** for the reason above. This statement finds the issues whose stored visits hold a visit with no session of its own that holds a session, which takes in every issue the rule changes:

```sql
INSERT INTO events.timeline_changes (project, issue_key)
SELECT DISTINCT project, issue_key FROM events.issue_timeline_rows FINAL
ARRAY JOIN visits AS v
WHERE v.session = '' AND notEmpty(v.sessions);
```

Its test reads it on its own store. It is done when none of those issues has a stored row older than the insert, read as above. `TestAStoredVisitAfterAPhaseVisitStartsInsideItUntilItsMarkAndRefresh` runs this statement and that read as this page writes them, on the test's own store, and `TestAStoredRecoveredLaunchStartsAtItsPostUntilItsMarkAndRefresh` the statement above.

**Since migration `20261230200058_stage_visit_lists`, ClickHouse plans less for both views (INFRA-9347).** `legion_dispatch_reader`'s limit of 5 s counts from a query's start, so ClickHouse's analysis and planning count against it: on a loaded test runner, a read of `stage_visits` for one issue was refused at 5 s while ClickHouse built its plan, before it read a row. Each issue's visits, in their order, and each visit's number are now the view `events.stage_visit_lists`, which `stage_visits` reads. `issue_intervals` reads its visits there too: it read them from `stage_visits`, whose other steps (claimed minutes, returns, next checks) ClickHouse planned at each read though `issue_intervals` used none of them. And the three views turn off `optimize_and_compare_chain` in their `SETTINGS`: the rewrite adds to a chain of comparisons joined by AND (`a < b AND b < c`) the comparisons that follow from it (`a < c`), so it cannot change a row, and over the many such chains in the lambdas of `stage_visits` it took more than half of a read's time. A view's `SETTINGS` hold for that view's own query alone: a query that reads the view plans its other parts with the rewrite. The columns, types and rows are the same (`TestTheVisitListsGiveTheFormerViewsRows`). This migration computes no stored row again: it changes no row.

`legion_dispatch_reader` reads each view and table; `legion_reader` reads each view through its `_public` view, which keeps the rows of projects marked public, and reads no `events.stage_visit_lists`, whose visits it reads through `events.stage_visits_public`.

**`legion_reader`'s per-issue views read the stored rows** (migration `20261223050000_stored_timeline_readers`). `events.issue_intervals_public`, `events.issue_state_spans_public`, `events.stage_visits_public` and `events.issue_pull_requests_public` are plain filtered reads of `events.issue_timeline_rows` with `FINAL` (one row per issue, read by its key), as `events.issue_timeline_public` is. Each keeps its columns, types and order, and its privacy rules, which it applies at the read. The refresh stores each issue's `events.issue_state_spans` and `events.issue_pull_requests` rows in the columns `spans` and `pull_requests`, beside its visits and segments, so all four are as of one refresh. The live views stay as they are: the refresh reads them, and `legion_dispatch_reader` may read them.
The reason is the speed bar of 2026-12-23 04:07Z: one issue reads in under 100 ms, and one project, or any panel over all projects, in under 1 s, as `ts_team` reads them. Measured on production as `ts_team` at 04:43-04:46Z, the live forms missed it: `issue_intervals_public` took 909 to 1,085 ms for one issue (LINUX-3996, 102,585 rows read) and 1,742 to 1,804 ms for project INFRA (5.49 million rows read); `stage_visits_public` 685 to 949 ms for one issue and 1,329 to 1,517 ms for INFRA; `issue_pull_requests_public` 239 to 255 ms for one issue. `issue_timeline_public`, which reads the stored rows, took 29 to 39 ms for one issue and 50 to 121 ms for one project. Most of a live read's time is ClickHouse's analysis and planning of the rules, which no filter reduces.
**So each of the four is as far behind the issue's newest change as `events.issue_timeline` is** (see above: up to 30 seconds and a refresh, longer during a burst, and with no bound for an issue whose change the refresh passed). An open segment and an open visit's `age_minutes` run to the read. An open visit's `working_minutes`, `idle_minutes` and `starting_minutes` stop at the refresh's `computed_at` until the issue's next change. An issue that no refresh has stored has no rows.
The two new parts of the refresh read the batch's issues alone. On a local store sized from production's counts (2,922 issues; INFRA's live reads read about 0.8 times the rows they read in production), a refresh of 2,000 issues took about 10% longer and used about 22% more memory than before (46 to 48 s and 1.39 to 1.44 GB, against 40 to 44 s and 1.10 to 1.20 GB, on a shared 8-CPU box at `max_threads = 2`).

**This mark is historical, not an operator step: do not run it on a deployment's event store.** It was written for after Dispatch applied the migration, so that the refresh would compute every stored issue again and fill `spans` and `pull_requests`. Under the present cursor, concurrent work and the batch of 250 issues can leave stored rows stale, so no fixed number of refreshes proves that every issue was computed again, and the migration itself computes none of them again. A reviewed repair of the refresh's cursor decides how they are computed again. Until its issue is computed again, a row stored before the migration has both columns empty: `events.issue_state_spans_public` and `events.issue_pull_requests_public` give that issue no rows, while `events.stage_visits_public` and `events.issue_intervals_public`, which read the visits and segments the earlier refresh stored, give it as before.

```sql
INSERT INTO events.timeline_changes (project, issue_key)
SELECT DISTINCT project, issue_key FROM events.issue_timeline_rows;
```

Its completion read, kept with it as history, was that no stored row is older than the insert: `SELECT count() FROM events.issue_timeline_rows FINAL WHERE computed_at < '<the insert's time>'` reads 0.

Migration `20261222030200_tree_facts` adds the `parent` column of `events.issue_facts` and makes `events.issue_roots` and `events.first_starts` and their `_public` views. `events.issue_roots(issues = 'ACME-%', at = '2026-12-19 00:00:00')` reads the tree as of a UTC timestamp, including issues already closed. `issues` is a `LIKE` pattern with a project prefix before its first hyphen. The pattern selects the issues to return, not the parents the view follows; a parent can be in another project.

Migration `20261223065720_tree_facts_stored` stores both answers, and the views read the stored rows (INFRA-979 row 21).
Every minute, the refresh `events.tree_fact_rows_refresh` reads `events.issue_facts FINAL` once and appends a snapshot to `events.tree_fact_rows`: for each issue, its tree as time intervals (the parent, root, depth and walk that the live view gives for any `at` in the interval) and its first start.
`events.issue_root_paths` reads, for each matched issue, the row whose interval holds `at`, by the table's key, so every `at` reads stored rows; its public scope cuts the stored walk at the first issue of a project not marked public, as the live public walk stops there.
`events.first_starts` reads the stored first starts.
**A stored answer is the live view's answer over the facts as they were at the newest whole snapshot**: a fact written after it reaches the views with the next refresh, within a minute plus the time the refresh runs (about 2 s for 3 million facts over 25,000 issues on 2 CPUs).
The views do not add the facts written after the snapshot, because every read would then need the live walk, which ClickHouse takes 90 to 200 ms to analyse.
On that store, as `legion_dispatch_reader`, one issue's tree takes about 60 ms (4.7 s live) and one project's about 61 ms; as `legion_reader`, the public tree of one project takes about 67 ms (830 ms live), and the first starts of all projects about 50 ms (131 ms live). `TestTheTimelineReadsOneIssueInUnderASecondSeeds` holds each reader login's tree and first starts on its store to the rows that they read: 578 for one issue and about 3,080 for one project.
A reader reads the newest snapshot that its replica holds whole (as many rows as the snapshot's header row gives, from the projection `snapshot_counts`), so a snapshot whose parts are still being written or replicated is never read.
Each view names that snapshot in one read and reads its rows through its view of one snapshot (`events.issue_root_paths_of_snapshot`, `events.first_starts_of_snapshot`, `events.first_starts_public_of_snapshot`), whose parameter `snapshot` is the snapshot's `(snapshot_at, snapshot_id)`.
The read that names it takes the largest `(snapshot_at, snapshot_id)` of the whole snapshots and of a row of the epoch and an empty `snapshot_id`, so it gives a tuple, and the view the error below, also for a reader whose settings make an aggregate of no row NULL or no row (`aggregate_functions_null_for_empty`, `empty_result_for_aggregation_by_empty_set`).
Read these views with the analyzer, ClickHouse's default: in the replicated database `events`, the former planner of ClickHouse 26.8.34.13 (`enable_analyzer = 0`) reads no view that reads a parameterized view (`UNKNOWN_FUNCTION`, 46), as it reads no `events.issue_roots`, which reads `events.issue_root_paths`.
ClickHouse takes the table's parts for that read only after it has named the snapshot, so the read answers from the one snapshot it named, the newest whole one at that moment, whatever a refresh stores while it runs.
A snapshot is dropped about an hour after it is stored, so when the refresh fails the views read the last whole snapshot for an hour or more while `system.view_refreshes` shows the refresh's error; once no whole snapshot is left, each read fails, whatever it filters, with an error that names `events.tree_fact_rows`. The migration stores the first snapshot itself.
A read gives no row, rather than that error, only when the newest whole snapshot is more than an hour old and a merge drops it between the read that names it and the read of its rows.
Each read of `events.tree_fact_rows` also requires a snapshot stored within the last day (`snapshot_at > now64(3) - INTERVAL 1 DAY`; a snapshot is dropped well before that), which makes its condition non-deterministic, so ClickHouse 26.8 neither keeps it in the query condition cache nor skips a granule by it: a reader with the cache on, of no reader role and readonly, reads the views right (the migration's header gives the ClickHouse sources). The public projects are named by a scalar subquery of a `String`, and the snapshot by the view's parameter, each of which ClickHouse puts in the condition by value.

After Dispatch applies migration `20261222030200_tree_facts`, an agent fills the `parent` column for events already stored. Run only the `INSERT INTO events.issue_facts` statement from the live fill below, then only the statements for `events.issue_facts` from the history repair's (a) and (b). Run the repair's check afterward. Until the fill, older facts have an empty parent because `issue_facts` did not keep their payload. Each re-insert supplies the payload again and writes a later row of the same sort key and source rank, so `FINAL` keeps the new row. A live row still outranks a history row, and the deleted rows in (b) still hide copies under superseded keys.

`TestTheTimelineReadsOneIssueInUnderASecondReadsIssueViews` and `TestTheTimelineReadsOneIssueInUnderASecondReadsWindowsAndPulls` hold one issue's timeline (`events.issue_timeline`) to INFRA-979 R6's bound, 1 s for one issue, each live per-issue view to `legion_dispatch_reader`'s limits, and each window view over a whole project to those limits and R6's 10 s, on the store the case's earlier parts fill and name.
**R6's one issue's timeline is `events.issue_timeline`**: a reader of R6 reads no live per-issue view, and R6 does not bound them.
`legion_dispatch_reader`'s 5 s are elapsed time, so other work on the machine stretches a read towards them.
Where Bazel runs the tests on its own machine, such as a CI leg or a developer's machine, it therefore runs the targets of `_RUNS_ALONE` (this package's `BUILD.bazel`) with no other test beside them.
In each of them but `telemetry_containers_10_test`, a live read as that login takes about 1 s or more on a calm machine; the cases of `telemetry_containers_10_test` run two or three live reads at once.
On a remote executor the tags of that list hold nothing back (`bazel/remote/README.md`).

The migration fills none of the timeline's tables from rows already stored: one-time data work is an agent's task. (It copies `events.project_visibility`'s stored rows into `events.project_visibility_ranked`, so that which projects are public does not change at the migration.)
After Dispatch applies the migration to a store that already holds events, an agent runs these once; each insert also marks every issue it reaches as changed. A mark is not proof that the issue was computed again, nor a reason to repeat the fill: no fixed number of refreshes proves that every issue was stored again.

```sql
INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at
FROM events.dispatch_events FINAL WHERE issue_key != '';

INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, payload, written_at)
SELECT project, event_id, issued_at, payload, written_at
FROM events.dispatch_events FINAL WHERE type = 'issue.pull_request_attribution_changed';

INSERT INTO events.project_default_assignees (project, event_id, issued_at, payload, written_at)
SELECT project, event_id, issued_at, payload, written_at
FROM events.dispatch_events FINAL WHERE issue_key = '' AND type = 'settings.project_default_assignee.updated';

INSERT INTO events.pull_request_facts (fact_key, repository, number, kind, action, received_at, payload)
SELECT fact_key, repository, number, kind, action, received_at, payload
FROM events.github_deliveries WHERE number != 0;
```

Migration `20261222150341_check_attempts` fills `events.check_results` from each insert into `events.issue_facts`, through the result columns migration `20261222070702_acceptance_edges` adds, and fills nothing from the result events stored before it. An agent runs these once after it: the first gives the stored live result events their columns again, the second the history load's (an event it already holds live skips, as the history twin does), and each insert reaches `events.check_results` and marks the issues it names changed. `TestEveryCheckRunHasItsStageRecord` runs them:

```sql
-- The result events stored before 20261222150341_check_attempts.
INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at
FROM events.dispatch_events FINAL WHERE issue_key != '' AND type IN ('result.recorded', 'result.retracted');

INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, source_rank)
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, 0
FROM events.dispatch_events_history FINAL
WHERE issue_key != '' AND type IN ('result.recorded', 'result.retracted') AND event_id NOT IN (SELECT event_id FROM events.dispatch_events);
```

Migration `20261227063000_check_attempt_request_fields` gives `events.check_results` a result's `request_id`, `attempt_id` and `ran` from each insert into `events.issue_facts` after it; `events.issue_facts` computes its three new columns from the payload of each row inserted after it. Its `payload` is `EPHEMERAL`, so a row stored before the migration reads them empty. A result event stored before the migration that carries any of the three reads them empty in `events.issue_facts` and `events.check_results` until an agent runs this once after it (an event inserted again keeps its key, so `FINAL` keeps it once):

```sql
-- The result events stored before 20261227063000_check_attempt_request_fields that carry a request or a ran.
INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at
FROM events.dispatch_events FINAL
WHERE issue_key != '' AND type = 'result.recorded' AND (JSONHas(payload, 'request_id') OR JSONHas(payload, 'ran'));
```

The migration makes `events.dispatch_events_history`, so no store holds a history row its twins did not see.

**The history twins and the superseding views decide at insert time, by reading the other copy's table.** A history insert and a live insert of one event that overlap can each miss the other, and so can two inserts on two replicas before each other's rows replicate. Where the two copies name different keys, both rows then stay until the repair below: the event counts twice, and an issue event's history row can show under its history project's issue, in the public views too. Copies of one key in the narrow tables are safe, because the version decides. So a history load keeps this contract:

1. **It starts only after the copier's replay is caught up, and it races no live write.** It loads only events below the boundary it records in its evidence (for the Dispatch history load, AT-2, a cut by publication time before the copier's first stored Dispatch event), and skips every event id already in `events.dispatch_events` at its start, under any project or issue. What is left is a copier write, during the load, of an event the live table did not hold at the start.
2. **Every public view decides a project's visibility by event id, with the live row first, at read time** (`events.public_projects`, over the versioned `events.project_visibility_ranked`). A visibility event's history copy never outranks its live copy, also when the two raced, so no project shows as public on a history row while a live row of its event says private. This covers project visibility only: an issue event's raced pair (its live copy under a private project, its history copy under a public one) shows its history row under the public project's issue until the repair. Issue events rest on step 1, which confines that race to the one load, and step 3, which removes and counts it.
3. **Once the load's inserts have finished, an agent runs the repair below, and then the check below**, which counts the history rows that still stand although their event has a live copy. It must read 0, and its result goes in the load's evidence. Neither needs more than the schema login's reads and inserts. The test `TestTheHistoryCheckFindsACrossKeyPairUntilTheRepair` plants such rows, a live copy of no issue among them, and holds the check above 0 before the repair and to 0 after it.

The repair applies the twins' rule over the whole history table; on a large table, add `AND h.event_id BETWEEN <a> AND <b>` (or `AND event_id BETWEEN <a> AND <b>`) and run it range by range. It can run again:

- (a) the history rows of each narrow table whose event has no live copy in `events.dispatch_events`, under any project or issue;
- (b) the deleted rows over each history row whose live copy gives another key;
- (c) the history visibility rows whose event has no live stream row;
- (d) each live visibility row again for the events the history also holds, so the live copy is the later insert of its key.

```sql
-- (a)
INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, source_rank)
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, 0
FROM events.dispatch_events_history AS h
WHERE issue_key != '' AND event_id NOT IN (SELECT event_id FROM events.dispatch_events);

INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, payload, written_at, source_rank)
SELECT project, event_id, issued_at, payload, written_at, 0
FROM events.dispatch_events_history AS h
WHERE type = 'issue.pull_request_attribution_changed' AND event_id NOT IN (SELECT event_id FROM events.dispatch_events);

INSERT INTO events.project_default_assignees (project, event_id, issued_at, payload, written_at, source_rank)
SELECT project, event_id, issued_at, payload, written_at, 0
FROM events.dispatch_events_history AS h
WHERE issue_key = '' AND type = 'settings.project_default_assignee.updated'
    AND event_id NOT IN (SELECT event_id FROM events.dispatch_events);

-- (b)
INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, source_rank, is_deleted)
SELECT h.event_id, h.type, h.project, h.issue_key, h.actor_kind, h.actor_id, h.issued_at, h.payload, h.written_at, 1, 1
FROM events.dispatch_events AS l INNER JOIN events.dispatch_events_history AS h ON h.event_id = l.event_id
WHERE h.issue_key != '' AND NOT (l.issue_key != '' AND l.project = h.project AND l.issue_key = h.issue_key);

INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, payload, written_at, source_rank, is_deleted)
SELECT h.project, h.event_id, h.issued_at, h.payload, h.written_at, 1, 1
FROM events.dispatch_events AS l INNER JOIN events.dispatch_events_history AS h ON h.event_id = l.event_id
WHERE h.type = 'issue.pull_request_attribution_changed'
    AND NOT (l.type = 'issue.pull_request_attribution_changed' AND l.project = h.project
        AND lower(JSONExtractString(l.payload, 'repo')) = lower(JSONExtractString(h.payload, 'repo'))
        AND JSONExtractUInt(l.payload, 'number') = JSONExtractUInt(h.payload, 'number'));

INSERT INTO events.project_default_assignees (project, event_id, issued_at, payload, written_at, source_rank, is_deleted)
SELECT h.project, h.event_id, h.issued_at, h.payload, h.written_at, 1, 1
FROM events.dispatch_events AS l INNER JOIN events.dispatch_events_history AS h ON h.event_id = l.event_id
WHERE h.issue_key = '' AND h.type = 'settings.project_default_assignee.updated'
    AND NOT (l.issue_key = '' AND l.type = 'settings.project_default_assignee.updated' AND l.project = h.project);

-- (c)
INSERT INTO events.project_visibility (project_key, visibility, event_id, written_at, source_rank)
SELECT project_key, JSONExtractString(payload, 'visibility') AS visibility, event_id, written_at, 0
FROM events.dispatch_events_history AS h
WHERE type IN ('project.created', 'project.access_changed') AND project_key != '' AND visibility IN ('public', 'private')
    AND event_id NOT IN (SELECT event_id FROM events.project_visibility WHERE source_rank = 1 AND is_snapshot = 0);

-- (d)
INSERT INTO events.project_visibility (project_key, visibility, event_id, written_at, source_rank)
SELECT project_key, JSONExtractString(payload, 'visibility') AS visibility, event_id, now64(3, 'UTC'), 1
FROM events.dispatch_events FINAL
WHERE type IN ('project.created', 'project.access_changed') AND project_key != '' AND visibility IN ('public', 'private')
    AND event_id IN (SELECT event_id FROM events.dispatch_events_history);
```

The check, after the repair: in each narrow table, the history rows that survive `FINAL` and whose event has a live copy in `events.dispatch_events`, under any project or issue, no issue included. `FINAL` folds two rows of one key into the live one and leaves out a history row that a deleted row hides, so each such survivor breaks the rule. Each count must read 0; on a large table, add `AND event_id BETWEEN <a> AND <b>` as the repair does:

```sql
SELECT 'issue_facts' AS target, count() AS pairs FROM events.issue_facts FINAL
WHERE source_rank = 0 AND event_id IN (SELECT event_id FROM events.dispatch_events)
UNION ALL
SELECT 'pull_request_credit_events', count() FROM events.pull_request_credit_events FINAL
WHERE source_rank = 0 AND event_id IN (SELECT event_id FROM events.dispatch_events)
UNION ALL
SELECT 'project_default_assignees', count() FROM events.project_default_assignees FINAL
WHERE source_rank = 0 AND event_id IN (SELECT event_id FROM events.dispatch_events);
```

### CI on an issue's pull requests

`events.pull_request_heads` gives the recorded head changes of every currently credited pull request: `project`, `issue_key`, `repo`, `number`, `head_sha`, `from_at` and `to_at`. Pull-request, review and review-comment deliveries can carry its head. The times are delivery times, not commit times; the last `to_at` is NULL. A head that was not captured has no row.

`events.issue_ci_jobs` and `events.issue_ci_runs` join those heads to the CI lane by repository and full head SHA. A job or rerun on an earlier head is included even when it finishes after the next push. A commit shared by two credited pull requests appears under both. The job view keeps one job per pull request, including its run, attempt, status, conclusion and queued, started and completed times; a run view gives the corresponding workflow runs and their elapsed time. Unknown times and an unknown attempt remain NULL; a job's attempt number is that of its latest captured delivery. Merge-group commits that were never a PR head are not included.

GitHub can omit a delivery's workflow attempt number; the CI lane stores it as 0 and the views give NULL. A missing number is unknown: it is never evidence that two attempts are the same or different. `events.issue_ci_run_attempts` gives `events.issue_ci_runs` and the job view's parent match one row for each run attempt. A run delivery without a number joins its run's one numbered attempt with the same start. If its start is missing, matches no numbered attempt, or matches two, it stays an attempt of unknown number, one for each start. A start is evidence, not proof: an attempt delivered once with a number and once without, with different starts or without a start, appears twice, and two unnumbered attempts of one run with the same start, or both without a start, appear as one.

`events.issue_ci_waits` gives each pull request's observed job queue and execution seconds, unsplit workflow seconds, and counts of observations whose intervals cannot be determined. A credited pull request with no captured job or run has no row; no observation is not zero time. `events.issue_ci_totals` unions those intervals across the issue's pull requests. Only jobs with a completion time and completed workflows contribute durations: an open job or jobless workflow contributes no duration, even when its start is known.

A completed job that was skipped, cancelled or failed before a runner took it, or cancelled with no start or an end before its start, is `did_not_run` and contributes zero run time, even without a completion time. GitHub gives a job cancelled in the queue, or failed before a runner took it, a start equal to its creation time and no runner. For a non-skipped job that did not run, the time from creation to completion is queue time when those timestamps form a valid interval; otherwise the queue interval is missing. For another completed job, an end before its start is `invalid_run`, not a missing run interval. A completed workflow attempt without a captured job contributes unsplit elapsed time because its timestamps do not establish the queue/execution split. A job of the same run can belong to the attempt when it has the attempt's number or no number, and any job of the run can belong to an attempt without a number. Such a possible match counts the attempt as having jobs: their queue and execution time stand, and the attempt adds no unsplit time and no missing interval. If the attempt in fact had no captured job, its elapsed time is in no total and no count.

Each second is counted once: known job execution takes precedence over unsplit time, which takes precedence over a simultaneous job queue. `unsplit_share` is the unsplit share of the observed union, or NULL if a closed unsplit interval is missing or the union is empty. When no closed job ran and no jobless attempt closed, an absent queue or run interval gives zero. A closed jobless attempt keeps an absent queue or run interval unknown, even if another job was skipped. The queue total is also NULL when no queue interval is known and a non-skipped job that did not run has a missing queue interval. An issue with only an open jobless run has zero queue and execution seconds.

The CI lane supplies job and run timestamps. A first-attempt workflow's creation time is not an attempt-specific queue end, and a rerun keeps the first attempt's creation time. For a workflow with captured jobs, the time from the run's creation to its first job's creation is not counted. A jobless run's queue and execution split is unknown.

An open job is `still_running` when its matching parent run's latest captured state is active and no later omitted delivery supersedes it. It is `end_missing` when that parent is complete, an omitted completion marker is known, its own status is complete without a completion time, or its open start is at least six hours old. Otherwise its state is `unknown`. The parent match uses repository, head SHA, run id and attempt number, as `events.issue_ci_run_attempts` assigns them; a job or run attempt without a number matches no parent. The six-hour flag is not proof of completion: self-hosted jobs and queues can legitimately last longer.

An open jobless attempt is `end_missing` when its captured status is complete without an end or its start, falling back to its queue time, is at least 35 days old. GitHub [limits a workflow run to 35 days](https://docs.github.com/en/actions/reference/limits). Otherwise, a superseded attempt is `unknown`, an active captured status is `still_running`, and any other status is `unknown`. Open jobs and jobless attempts, jobs that did not run, and invalid run intervals have separate counts. An oversize-delivery marker for a later action can supersede the captured state even if an older action arrives afterward. A marker has no run attempt, so a delayed marker may conservatively mark an earlier attempt unknown.

The one-issue CI views and the `_public` views of the heads, jobs and runs take `project` and `issue_key` as parameters. For example:

```sql
SELECT * FROM events.issue_ci_waits(project = 'VLX', issue_key = 'VLX-4526');
```

Since migration `20261223060000_stored_ci_segments`, `events.pull_request_heads`, `events.issue_ci_run_attempts`, `events.issue_ci_jobs`, `events.issue_ci_runs` and `events.issue_ci_summary` are each their set form of the one issue (`events.pull_request_heads_of` and the others below), so the rules are written once. A set form takes `issues`, an array of (`project`, `issue_key`), and gives the rows of each of those issues; the CI refresh reads it for its batch.

The parameters let the store read the issue's PR heads and CI facts by their keys. A public view also excludes private repositories; a public issue total is withheld when it includes jobs or runs from a private repository. The totals are raw CI observations, not the R16 wait inside a step: they are not clipped to an issue's life or to times when no agent works. `issue_intervals` and the stored `issue_timeline` do not include CI segments; `events.stage_visit_segments` gives the CI inside each stage visit. A marker without any captured job or run remains in `events.ci_markers`; these views cannot derive its time interval.

**`legion_reader`'s CI time and visit segments read stored rows** (migration `20261223060000_stored_ci_segments`). `events.issue_ci_waits_public`, `events.issue_ci_totals_public` and `events.stage_visit_segments_public` are plain filtered reads of each issue's stored rows, with their columns, types and order and their privacy rules, which they apply at the read; they take no parameters, so a reader names the issue in the `WHERE`, as for the other per-issue views (`SELECT * FROM events.issue_ci_waits_public WHERE project = 'VLX' AND issue_key = 'VLX-4526'`). No reader but the tests named their parameters. The reason is the speed bar of 2026-12-23 04:07Z (see "Each issue's timeline"): as parameterized views over the live CI views, with a window function and three joins at each read, they took ClickHouse 1.0 to 1.8 s to analyse and plan for one issue on empty tables, and they could not read a project at all.
Each issue's CI is a row of `events.issue_ci_rows`, written by the CI refresh (`events.issue_ci_rows_refresh`): every 30 seconds it computes again the issues whose CI row is stale, at most 250 and, since migration `20261231190000_issue_ci_rows_in_parts`, at most a budget of CI rows (below), with the timeline refresh's rule and log (`events.timeline_changes`) from a mark of its own, and replaces their rows. The CI is a refresh of its own because it is the heaviest part. On a local store at the volume test's scale (2,922 issues; 1.84 million job and 0.79 million run deliveries; a shared 8-CPU box, `max_threads = 2`), a timeline refresh of 2,000 issues that also computed the CI took 100 to 105 s and 2.9 to 3.3 GB, past its definer's 2,000,000,000 bytes, against 44 to 46 s and 1.4 GB without it. A CI refresh of 250 issues took 8.8 to 10.1 s and 0.27 to 0.30 GB, and one of 500 took 15 to 17.5 s and 0.43 to 0.58 GB. So about 3,400 issues take 14 CI refreshes, about 7 minutes.
**So each of the three is as far behind the issue's newest change as the refresh that stores it**: the CI, up to 30 seconds and a CI refresh, longer during a burst (250 issues a refresh); a visit and its other claims, as `events.issue_timeline` is; and a visit's segments, cut from the two rows by the segment refresh, up to 10 seconds and a segment refresh behind the later of them (see "Each stage visit's segments"). An open visit's segments run to now at the read. An open CI job counts as `end_missing` 6 hours after its open start, and an open jobless attempt 35 days after, with no new event: each CI row stores when that next happens (`ci_due`), and every minute `events.timeline_changes_ci_due` marks changed each issue whose time has passed, so its stored CI follows within about a minute and a half. An issue the CI refresh has not stored has no row in `events.issue_ci_waits_public` or `events.issue_ci_totals_public`, and its visit segments have no `ci` time.
An insert into `events.ci_jobs_by_head`, `events.ci_runs_by_head` or `events.ci_markers` marks changed each issue that a pull request whose head the inserted rows name is credited to, as a pull request delivery already does. The insert reads `events.pull_request_head_events` by head through the projection `by_head` (every column, ordered by `repository`, `head_sha`), and the credits of those pull requests alone. A marker that names no head, which the views apply by its repository and object id, marks the issues of the heads of the job a `workflow_job` marker names, or of the run a `workflow_run` marker names and of that run's jobs, read by key through the projections `by_job` and `by_run` of `events.ci_jobs_by_head` and `by_run` of `events.ci_runs_by_head` (each the key and the head alone); one of a job or run the lane has not captured marks none, and that job's or run's own insert marks its issues later.

After Dispatch applies the migration, an agent runs these once: they build the projections in the parts written before it (a mutation each replica runs; until it ends, an insert's mark reads such a part in the table's own order, by repository). Until an issue's CI row is stored, the three views give it as the paragraph above says:

```sql
ALTER TABLE events.pull_request_head_events CLEAR PROJECTION by_head SETTINGS mutations_sync = 2;
ALTER TABLE events.pull_request_head_events MATERIALIZE PROJECTION by_head SETTINGS mutations_sync = 2;
ALTER TABLE events.ci_jobs_by_head CLEAR PROJECTION by_job SETTINGS mutations_sync = 2;
ALTER TABLE events.ci_jobs_by_head MATERIALIZE PROJECTION by_job SETTINGS mutations_sync = 2;
ALTER TABLE events.ci_jobs_by_head CLEAR PROJECTION by_run SETTINGS mutations_sync = 2;
ALTER TABLE events.ci_jobs_by_head MATERIALIZE PROJECTION by_run SETTINGS mutations_sync = 2;
ALTER TABLE events.ci_runs_by_head CLEAR PROJECTION by_run SETTINGS mutations_sync = 2;
ALTER TABLE events.ci_runs_by_head MATERIALIZE PROJECTION by_run SETTINGS mutations_sync = 2;
```

**This mark is historical, not an operator step: do not run it on a deployment's event store.** It was written to follow the projections, marking every stored issue changed so that both refreshes would compute it again (the timeline refresh fills `segment_claims`, the CI refresh every CI row). Under the present cursor, concurrent work and the batch of 250 issues can leave stored rows stale, so no fixed number of refreshes proves that every issue was computed again, and the migration itself computes none of them again. A reviewed repair of the refresh's cursor decides how they are computed again.

```sql
INSERT INTO events.timeline_changes (project, issue_key)
SELECT DISTINCT project, issue_key FROM events.issue_timeline_rows;
```

The migration fills none of `events.pull_request_head_events`, `events.ci_jobs_by_head` and `events.ci_runs_by_head` from rows already stored. Until an agent's one-time fill runs after the apply, heads, jobs and runs delivered before the apply are absent, and no count shows them as missing. `events.ci_runs` keys an attempt by repository, run id and attempt number. So its merges can replace one unnumbered attempt of a run with another, and a read with `FINAL` always does: a fill from it cannot restore such an attempt. `events.bus` keeps each delivery the reader inserted, so a fill that reads the run deliveries from it, as `events.ci_runs_mv` does, restores such an attempt while its delivery is there. From the apply on, `events.ci_runs_by_head` also keys an unnumbered attempt by its start, so distinct starts stay apart.

**An issue whose CI passes the CI refresh's budget is computed in parts** (migration `20261231190000_issue_ci_rows_in_parts`). A run of the oldest stale issues (at most 250) failed whole where their CI passed the 4,000,000,000 bytes its definer (`legion_schema`) may use, with Code 241, stored nothing and kept its mark, so every run after it failed the same way. A run now weighs each stale issue of its batch (at most 250) by its CI rows as a merge leaves them (of a job or a run attempt, its newest row) in `events.ci_jobs_by_head` and `events.ci_runs_by_head` on the heads of its credited pull requests (`events.issue_ci_part_inputs_of`), and takes them in queue order while their weights sum to at most its budget, 1,500,000 rows; an issue heavier than the budget adds nothing and passes to the parts refresh. The parts refresh (`events.issue_ci_parts_refresh`, every 30 seconds) takes the first stale issue heavier than the budget, splits its heads into parts by `cityHash64(repo, head_sha) % part_count` (a head is never split), and computes one part with CI rows a run, each with the fingerprint of its inputs, into `events.issue_ci_parts`. The fingerprint reads the inputs as a merge leaves them, so a background merge does not change it. A part is stale where its inputs now are not those it was computed from, or its earliest due time has passed. The parts refresh computes first the parts not computed since the issue's change, and stays on the issue only while more than one of those is left, so an issue whose CI keeps changing does not hold it; every minute `events.timeline_changes_ci_due` marks changed each issue whose parts are stale while it still weighs more than the run budget, and the parts refresh takes it again. An issue that has lost credits and now weighs at most that budget is left: no parts run takes it, and the CI refresh stores it in a batch on its next change. The parts refresh is created `EMPTY`: its first run comes at its next 30-second boundary, not at the `CREATE`. A part stores each distinct count as its aggregate state, so a job, run or runner seen on heads of two parts counts once when the publish merges them. The CI refresh publishes the issue alone in a run, from its parts (`events.issue_ci_published_of`), once every part is done for the inputs it has now, no part's earliest due time has passed, and its weight is at most the publish ceiling, 5,000,000 rows. Until then the issue keeps its older CI row, or has none, so it reads as not covered, and `events.issue_ci_parts_state` names why: 'parts missing', 'parts stale', 'above publish ceiling', 'ready to publish' or 'published'. The published row carries its parts' `parts_at`, and the issue is 'published' only while its newest CI row is that row: a row the CI refresh computed in a batch while the issue was lighter (a pull request's credit taken back, say) leaves it to be published again. A part of one head heavier than the budget is never computed: its issue stays 'parts missing', or 'parts stale' where the head grew after its part was computed, and is never ready to publish. A published issue that changes outside its CI (a comment, a stage) is stale but has no part to compute again: a CI run that passes it, while every part's inputs are still those it was computed from and the row's `ci_due` is ahead, stores its row again, the same CI computed at the run, beside its batch, so it reads as covered. Where a part's inputs changed, the parts refresh computes that part again and the issue is published again. On a local store at ClickHouse 26.8.34.13, with the definer's limit and `max_threads = 2` (401 synthetic issues, 6.26 million jobs and 0.30 million run attempts, skewed by repository, pull request, head, attempt and matrix size), the refresh before the migration failed with Code 241 at 3.73 GiB on every attempt, and its mark never moved. Budgeted runs took 0.82 and 1.34 GB and emptied the queue, part runs 1.03 to 1.08 GB, and the publish of an issue at the ceiling, 5,000,000 rows, 1.51 GB in 23.0 s, under two fifths of the limit (with the earlier form of the plan, below, the publish of an issue of 4.03 million CI rows took 1.32 GB). Each peak is the `memory_usage` of the refresh's own insert in `system.query_log`. Those runs read the plan through aliases; the views that now take it as their argument (below) change no peak: run in turns on the same store, three pairs each, a part run's `SELECT` over three of the heavy issue's eight parts peaked at 2.19 GB before and 2.16 GB after, and a publish of the heavy issue with a batch of 20 issues at 1.51 to 1.66 GB before and 1.49 to 1.63 GB after.

**Both CI refreshes run with `parallel_distributed_insert_select = 0`.** At 1, or at its ClickHouse 26.8 default (2), each refresh fails before it reads a row: on that path the server first looks up the table that the `SELECT` reads, and evaluates the `plan` argument of the view in its `FROM` without the query's `WITH` clause. The refresh then fails with Code 46 (`Unknown table function ... or incorrect parameterized view`, in a Code 730, refresh failed), and the same `INSERT ... SELECT` run by hand with Code 47 (an unknown identifier `plan`). At 0 each runs on an empty test store in about 50 MB. The store has no Distributed table and reads no parallel replicas, so 0 gives nothing up. The seven other refreshes, and the one-time rewrite below, peak the same at 2 and at 0, so they keep the default.

**Each CI refresh computes its plan in one scalar subquery** (which issues to take, which parts to compute, which issue to publish or touch, and its mark), from one read of `events.issue_ci_part_inputs_of` at 2^20 fine parts, and passes the plan whole, as the one argument `plan`, to the view that holds the rest of its query: `events.issue_ci_part_rows_of` for the parts refresh and `events.issue_ci_rows_of` for the CI refresh. ClickHouse 26.8 analyses an alias again at each read of it, and keeps no cache of its identifiers while it analyses a `FROM` clause (the arguments of a parameterized view, a joined subquery) or a read from a subquery into an outer query, so a chain of scalar subqueries that read each other is analysed once for each path through it, and a plan that a query reads through several aliases once for each alias. A view's parameter reads as a literal, so the server analyses the plan once. As a chain of scalar subqueries, on an empty test store at a load average of 41 to 52, the parts refresh's query took 19 to 26 s and 11.4 s of CPU (2,160 scalar subquery resolutions), and its `ALTER ... MODIFY QUERY` 43 s; the CI refresh's query took 8.3 to 9.8 s and 3.8 s of CPU (501), and its `ALTER` 4.8 s. With one plan read through aliases, and with the plan as a view's argument and `events.issue_ci_part_inputs_of` reading its heads itself, run in turns on an empty test store, three pairs of each statement, at a load average of 52 to 72 (subqueries: `SelectQueriesWithSubqueries` in `system.query_log`):

| Statement | Plan read through aliases | Plan as a view's argument |
| --- | --- | --- |
| The parts refresh's query | 3.4 to 4.1 s, 2.6 to 2.7 s of CPU, 1,092 subqueries | 1.7 to 1.9 s, 1.4 s of CPU, 443 |
| Its `ALTER ... MODIFY QUERY` | 2.2 to 3.6 s, 1.5 to 1.6 s of CPU, 432 | 1.2 to 1.9 s, 0.7 to 0.8 s of CPU, 125 |
| The CI refresh's query | 3.5 to 4.4 s, 2.5 s of CPU, 1,173 | 2.1 to 2.5 s, 1.6 s of CPU, 494 |
| Its `ALTER ... MODIFY QUERY` | 1.8 to 1.9 s, 1.2 s of CPU, 493 | 0.7 to 0.9 s, 0.5 to 0.6 s of CPU, 174 |

Each alias that a view reads reads the plan once: an expression that reads it n times holds n copies of its analysed tree, which ClickHouse counts against `max_expanded_ast_elements` (500,000). The largest expression of the parts refresh holds about 38,000 nodes (72,000 with the plan read through aliases), of the CI refresh about 8,800 (14,000).

**`ci_claims` holds the union of the issue's claims since the same migration.** Before it, a CI row held each closed job's queue and execution, and each completed jobless attempt, apart: 7.38 million claims on the local store's heaviest issue. Their one reader, the segment refresh (`events.visit_segment_rows_refresh`), asks only whether some claim is open at each moment, so the union cuts each visit as the raw claims did; but that refresh has its own limit of 1,000,000,000 bytes, and it failed with Code 241 on that issue's raw claims. On slices of them it took 0.54 GB at 0.8 million claims in 12 visits, past half its limit, 0.81 GB at 1.2 million, and failed with Code 241 at 1.6 million in 12 visits and at 2.4 million in one; on the union of all 7.38 million it took 0.25 GB. On the local store (401 issues; 11.96 million raw claims, 43,381 in their unions), the segment refresh's own cut of every issue from the unions equals its cut from the raw claims, and the segment refresh of all 401 issues at once from the new rows took 0.31 GB.

A row stored before the migration keeps its raw claims until its issue is computed again. After Dispatch applies the migration, an agent runs this once. It stores in each such row the union of its claims, the union the CI refresh now stores, and keeps every other column, `computed_at` too, so no row reads as newer than it is; a row whose claims are in time order with a gap between each two is its own union and is not written. On the local store it rewrote 374 rows, among them the one of 7.38 million claims, in 19 s and 1.0 GB:

```sql
INSERT INTO events.issue_ci_rows (project, issue_key, ci_waits, ci_total, ci_due, ci_claims, through, computed_at, parts_at)
SELECT project, issue_key, ci_waits, ci_total, ci_due,
    arrayZip(
        arrayFilter((t, d, p) -> d > 0 AND p = 0, arrayMap(e -> e.1, ends), depth, arrayPopBack(arrayPushFront(depth, 0))),
        arrayFilter((t, d) -> d = 0, arrayMap(e -> e.1, ends), depth)) AS claims,
    through, computed_at, parts_at
FROM (
    SELECT *,
        arraySort(e -> (e.1, -e.2), arrayConcat(arrayMap(c -> (c.from_at, toInt64(1)), ci_claims), arrayMap(c -> (c.to_at, toInt64(-1)), ci_claims))) AS ends,
        arrayCumSum(arrayMap(e -> e.2, ends)) AS depth
    FROM events.issue_ci_rows FINAL
    WHERE NOT arrayAll(i -> ci_claims[i].from_at > ci_claims[i - 1].to_at, range(2, length(ci_claims) + 1))
)
SETTINGS max_threads = 1, max_block_size = 16;
```

It is done when this reads 0:

```sql
SELECT count() AS raw_rows FROM events.issue_ci_rows FINAL
WHERE NOT arrayAll(i -> ci_claims[i].from_at > ci_claims[i - 1].to_at, range(2, length(ci_claims) + 1));
```

`TestARowStoredBeforeTheUnionGetsTheUnionOfItsClaims` runs both as this page writes them.

### events.pull_request_head_events

Recorded head changes, keyed by repository, pull request, delivery and SHA. Copies use the earliest delivery time.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `LowCardinality(String)` | The repository. |
| `number` | `UInt64` | The pull request number. |
| `fact_key` | `String` | The delivery's key. |
| `head_sha` | `String` | The recorded head commit. |
| `received_at` | `SimpleAggregateFunction(min, DateTime64(3, 'UTC'))` | The earliest delivery time. |

### events.ci_jobs_by_head

Jobs from the CI lane, keyed by repository, head and job.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `LowCardinality(String)` | The repository. |
| `head_sha` | `String` | The job's head commit. |
| `job_id` | `UInt64` | The job id. |
| `run_id` | `UInt64` | The workflow run id. |
| `run_attempt` | `UInt32` | The attempt, or 0 if GitHub omitted it. |
| `action_rank` | `UInt8` | The job action's order. |
| `status` | `LowCardinality(String)` | The job status. |
| `conclusion` | `LowCardinality(String)` | The job conclusion. |
| `name` | `String` | The job name. |
| `runner_name` | `String` | The runner that took the job; empty if none did. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | The job's creation time, if known. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | When it started. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | When it completed. |
| `received_at` | `DateTime64(3, 'UTC')` | When the delivery arrived. |

### events.ci_runs_by_head

Workflow run attempts from the CI lane, indexed by repository and head. Keyed by repository, head, run id, attempt number and, for an attempt without a number, its start: two such attempts of one run with different starts are two rows.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `LowCardinality(String)` | The repository. |
| `head_sha` | `String` | The head commit. |
| `run_id` | `UInt64` | The workflow run id. |
| `run_attempt` | `UInt32` | The attempt, or 0 if unknown. |
| `action_rank` | `UInt8` | The action's rank. |
| `status` | `LowCardinality(String)` | The run status. |
| `conclusion` | `LowCardinality(String)` | The conclusion. |
| `name` | `String` | The workflow name. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | When GitHub created the run, if known. |
| `run_started_at` | `Nullable(DateTime64(3, 'UTC'))` | When the attempt started. |
| `updated_at` | `Nullable(DateTime64(3, 'UTC'))` | Its last update. |
| `received_at` | `DateTime64(3, 'UTC')` | When the delivery arrived. |

### events.pull_request_heads

The head spans of currently credited pull requests.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `repo` | `LowCardinality(String)` | The repository. |
| `number` | `UInt64` | The pull request number. |
| `head_sha` | `String` | The head commit. |
| `from_at` | `DateTime64(3, 'UTC')` | The delivery that first reported this head. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | The next head's delivery, or NULL. |

### events.pull_request_heads_public

The public rows of `events.pull_request_heads`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `repo` | `LowCardinality(String)` | The repository. |
| `number` | `UInt64` | The pull request number. |
| `head_sha` | `String` | The head commit. |
| `from_at` | `DateTime64(3, 'UTC')` | The first delivery time. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | The next head's delivery, or NULL. |

### events.issue_ci_jobs

Each job on a recorded head of a credited pull request.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `repo` | `LowCardinality(String)` | The repository. |
| `number` | `UInt64` | The pull request number. |
| `head_sha` | `String` | The head commit. |
| `job_id` | `UInt64` | The job id. |
| `run_id` | `UInt64` | The workflow run id. |
| `run_attempt` | `Nullable(UInt32)` | The attempt, or NULL when not recorded. |
| `name` | `String` | The job name. |
| `status` | `String` | The latest job status. |
| `conclusion` | `String` | The job conclusion. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | The job's creation time, or NULL. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | The start, or NULL. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | The completion, or NULL. |
| `superseded` | `UInt8` | Whether an oversize-delivery marker supersedes the captured state. |
| `is_open` | `UInt8` | Whether the job, unless it did not run, lacks a completed observation with a completion time. |
| `did_not_run` | `UInt8` | Whether the completed job was skipped, cancelled or failed before a runner took it, or cancelled before its recorded start. |
| `invalid_run` | `UInt8` | Whether another closed job's end precedes its recorded start. |
| `observed_queue_seconds` | `Nullable(Float64)` | The closed job's recorded queue interval, or NULL when it cannot be measured. |
| `observed_run_seconds` | `Nullable(Float64)` | The closed job's run interval; zero if it did not run, or NULL when unknown or invalid. |
| `open_start` | `Nullable(DateTime64(3, 'UTC'))` | The queued time for a queued job, otherwise its start or queued time; NULL for a closed job. |
| `open_state` | `String` | `still_running`, `end_missing` or `unknown` for an open job; empty for a closed job. |

### events.issue_ci_jobs_public

The public rows of `events.issue_ci_jobs`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `repo` | `LowCardinality(String)` | The repository. |
| `number` | `UInt64` | The pull request number. |
| `head_sha` | `String` | The head commit. |
| `job_id` | `UInt64` | The job id. |
| `run_id` | `UInt64` | The workflow run id. |
| `run_attempt` | `Nullable(UInt32)` | The attempt, if known. |
| `name` | `String` | The job name. |
| `status` | `String` | The job status. |
| `conclusion` | `String` | The job conclusion. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | The creation time. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | The start. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | The completion. |
| `superseded` | `UInt8` | Whether an oversize-delivery marker supersedes the captured state. |
| `is_open` | `UInt8` | Whether the job, unless it did not run, lacks a completed observation with a completion time. |
| `did_not_run` | `UInt8` | Whether the completed job was skipped, cancelled or failed before a runner took it, or cancelled before its recorded start. |
| `invalid_run` | `UInt8` | Whether another closed job's end precedes its recorded start. |
| `observed_queue_seconds` | `Nullable(Float64)` | The closed job's recorded queue interval, or NULL when it cannot be measured. |
| `observed_run_seconds` | `Nullable(Float64)` | The closed job's run interval; zero if it did not run, or NULL when unknown or invalid. |
| `open_start` | `Nullable(DateTime64(3, 'UTC'))` | The queued time for a queued job, otherwise its start or queued time; NULL for a closed job. |
| `open_state` | `String` | `still_running`, `end_missing` or `unknown` for an open job; empty for a closed job. |

### events.issue_ci_run_attempts

Each workflow run attempt on the issue's recorded heads, from `events.ci_runs_by_head`: its latest captured delivery, by action and then delivery time. A delivery without an attempt number joins its run's one numbered attempt with the same start; otherwise it stays an attempt of unknown number, one for each start (see "CI on an issue's pull requests"). `events.issue_ci_runs` and the parent match of `events.issue_ci_jobs` read it; only `legion_dispatch_reader` reads it directly.

| Column | Type | Meaning |
| --- | --- | --- |
| `repo` | `LowCardinality(String)` | The repository. |
| `head_sha` | `String` | The head commit. |
| `run_id` | `UInt64` | The workflow run id. |
| `run_attempt` | `UInt32` | The attempt number, given or assigned by its start; 0 if unknown. |
| `name` | `String` | The workflow name. |
| `status` | `String` | The run status. |
| `conclusion` | `String` | The run conclusion. |
| `run_started_at` | `Nullable(DateTime64(3, 'UTC'))` | When the attempt started. |
| `updated_at` | `Nullable(DateTime64(3, 'UTC'))` | Its last update. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | When GitHub created the run, if known. |
| `received_at` | `DateTime64(3, 'UTC')` | When the latest delivery arrived. |
| `action_rank` | `UInt8` | The latest delivery's action rank. |

### events.issue_ci_runs

Each workflow run attempt on a recorded head of a credited pull request, as `events.issue_ci_run_attempts` gives them.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `repo` | `LowCardinality(String)` | The repository. |
| `number` | `UInt64` | The pull request number. |
| `head_sha` | `String` | The head commit. |
| `run_id` | `UInt64` | The run id. |
| `run_attempt` | `Nullable(UInt32)` | The attempt, if known. |
| `name` | `String` | The workflow name. |
| `status` | `String` | The run status. |
| `conclusion` | `String` | The run conclusion. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | The run creation time for attempt 1 if recorded; NULL otherwise. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | The attempt's start. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | The completed run's last update. |
| `superseded` | `UInt8` | Whether an oversize-delivery marker supersedes the captured state. |
| `observed_elapsed_seconds` | `Nullable(Float64)` | The completed workflow's elapsed time, or NULL when its bounds are unknown. |

### events.issue_ci_runs_public

The public rows of `events.issue_ci_runs`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `repo` | `LowCardinality(String)` | The repository. |
| `number` | `UInt64` | The pull request number. |
| `head_sha` | `String` | The head commit. |
| `run_id` | `UInt64` | The run id. |
| `run_attempt` | `Nullable(UInt32)` | The attempt, if known. |
| `name` | `String` | The workflow name. |
| `status` | `String` | The run status. |
| `conclusion` | `String` | The run conclusion. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | The run creation time for attempt 1 if recorded; NULL otherwise. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | The attempt's start. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | The completed run's last update. |
| `superseded` | `UInt8` | Whether an oversize-delivery marker supersedes the captured state. |
| `observed_elapsed_seconds` | `Nullable(Float64)` | The completed workflow's elapsed time, or NULL when its bounds are unknown. |

### events.issue_ci_summary

Per-pull-request and per-issue CI figures; a row with empty `repo` is the issue total.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `repo` | `LowCardinality(String)` | The repository, or empty for the issue total. |
| `number` | `UInt64` | The pull request number, or 0 for the issue total. |
| `job_count` | `UInt64` | Distinct jobs. |
| `run_only_count` | `UInt64` | Workflow attempts that no captured job of their run can belong to. |
| `private_repo_count` | `UInt64` | Private repositories represented in this row's observations. |
| `open_count` | `UInt64` | Distinct open jobs and jobless workflow attempts. |
| `still_running_count` | `UInt64` | Open jobs or jobless attempts classified as still running. |
| `end_missing_count` | `UInt64` | Open jobs or jobless attempts flagged as missing an end. |
| `unknown_open_count` | `UInt64` | Open jobs or jobless attempts with unknown state. |
| `open_since` | `Nullable(DateTime64(3, 'UTC'))` | Earliest known open job or jobless attempt's start or queue time. |
| `did_not_run_count` | `UInt64` | Completed jobs skipped, cancelled or failed before a runner took them, or cancelled before their recorded start. |
| `invalid_run_count` | `UInt64` | Other closed jobs whose end precedes their start. |
| `observed_queue_seconds` | `Nullable(Float64)` | Observed closed queue time not overlapping execution. |
| `observed_run_seconds` | `Nullable(Float64)` | Observed closed execution time. |
| `observed_unsplit_seconds` | `Nullable(Float64)` | Observed closed workflow elapsed time not overlapping a running job. |
| `unsplit_share` | `Nullable(Float64)` | Its share of the observed union, or NULL when unknown. |
| `queue_missing_count` | `UInt64` | Closed jobs with no known queue interval, excluding skipped jobs, plus closed jobless workflow attempts. |
| `run_missing_count` | `UInt64` | Closed jobs with no known run interval, excluding jobs that did not run or have an invalid interval, plus closed jobless workflow attempts. |
| `unsplit_missing_count` | `UInt64` | Closed jobless attempts whose elapsed interval is unknown. |

### events.issue_ci_waits

The pull-request rows of `events.issue_ci_summary`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `repo` | `LowCardinality(String)` | The repository. |
| `number` | `UInt64` | The pull request number. |
| `job_count` | `UInt64` | Distinct jobs. |
| `run_only_count` | `UInt64` | Workflow attempts that no captured job of their run can belong to. |
| `open_count` | `UInt64` | Distinct open jobs and jobless workflow attempts. |
| `still_running_count` | `UInt64` | Open jobs or jobless attempts classified as still running. |
| `end_missing_count` | `UInt64` | Open jobs or jobless attempts flagged as missing an end. |
| `unknown_open_count` | `UInt64` | Open jobs or jobless attempts with unknown state. |
| `open_since` | `Nullable(DateTime64(3, 'UTC'))` | Earliest known open job or jobless attempt's start or queue time. |
| `did_not_run_count` | `UInt64` | Completed jobs skipped, cancelled or failed before a runner took them, or cancelled before their recorded start. |
| `invalid_run_count` | `UInt64` | Other closed jobs whose end precedes their start. |
| `observed_queue_seconds` | `Nullable(Float64)` | Observed closed queue time not overlapping execution. |
| `observed_run_seconds` | `Nullable(Float64)` | Observed closed execution time. |
| `observed_unsplit_seconds` | `Nullable(Float64)` | Observed closed workflow elapsed time not overlapping a running job. |
| `unsplit_share` | `Nullable(Float64)` | Its share of the observed union, or NULL when unknown. |
| `queue_missing_count` | `UInt64` | Closed jobs with no known queue interval, excluding skipped jobs, plus closed jobless workflow attempts. |
| `run_missing_count` | `UInt64` | Closed jobs with no known run interval, excluding jobs that did not run or have an invalid interval, plus closed jobless workflow attempts. |
| `unsplit_missing_count` | `UInt64` | Closed jobless attempts whose elapsed interval is unknown. |

### events.issue_ci_waits_public

The public rows of `events.issue_ci_waits`, read from each issue's stored CI row (`events.issue_ci_rows`' `ci_waits`), so as far behind the issue's newest change as the CI refresh is (see "CI on an issue's pull requests"). It takes no parameters: name the issue in the `WHERE`. A pull request of a repository in `events.private_repositories`, and every row until Dispatch's first visibility snapshot, is left out at the read.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `repo` | `LowCardinality(String)` | The repository. |
| `number` | `UInt64` | The pull request number. |
| `job_count` | `UInt64` | Distinct jobs. |
| `run_only_count` | `UInt64` | Workflow attempts that no captured job of their run can belong to. |
| `open_count` | `UInt64` | Distinct open jobs and jobless workflow attempts. |
| `still_running_count` | `UInt64` | Open jobs or jobless attempts classified as still running. |
| `end_missing_count` | `UInt64` | Open jobs or jobless attempts flagged as missing an end. |
| `unknown_open_count` | `UInt64` | Open jobs or jobless attempts with unknown state. |
| `open_since` | `Nullable(DateTime64(3, 'UTC'))` | Earliest known open job or jobless attempt's start or queue time. |
| `did_not_run_count` | `UInt64` | Completed jobs skipped, cancelled or failed before a runner took them, or cancelled before their recorded start. |
| `invalid_run_count` | `UInt64` | Other closed jobs whose end precedes their start. |
| `observed_queue_seconds` | `Nullable(Float64)` | Observed closed queue time not overlapping execution. |
| `observed_run_seconds` | `Nullable(Float64)` | Observed closed execution time. |
| `observed_unsplit_seconds` | `Nullable(Float64)` | Observed closed workflow elapsed time not overlapping a running job. |
| `unsplit_share` | `Nullable(Float64)` | Its share of the observed union, or NULL when unknown. |
| `queue_missing_count` | `UInt64` | Closed jobs with no known queue interval, excluding skipped jobs, plus closed jobless workflow attempts. |
| `run_missing_count` | `UInt64` | Closed jobs with no known run interval, excluding jobs that did not run or have an invalid interval, plus closed jobless workflow attempts. |
| `unsplit_missing_count` | `UInt64` | Closed jobless attempts whose elapsed interval is unknown. |

### events.issue_ci_totals

The issue-total rows of `events.issue_ci_summary`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `job_count` | `UInt64` | Distinct jobs. |
| `run_only_count` | `UInt64` | Workflow attempts that no captured job of their run can belong to. |
| `open_count` | `UInt64` | Distinct open jobs and jobless workflow attempts. |
| `still_running_count` | `UInt64` | Open jobs or jobless attempts classified as still running. |
| `end_missing_count` | `UInt64` | Open jobs or jobless attempts flagged as missing an end. |
| `unknown_open_count` | `UInt64` | Open jobs or jobless attempts with unknown state. |
| `open_since` | `Nullable(DateTime64(3, 'UTC'))` | Earliest known open job or jobless attempt's start or queue time. |
| `did_not_run_count` | `UInt64` | Completed jobs skipped, cancelled or failed before a runner took them, or cancelled before their recorded start. |
| `invalid_run_count` | `UInt64` | Other closed jobs whose end precedes their start. |
| `observed_queue_seconds` | `Nullable(Float64)` | Observed closed queue time not overlapping execution. |
| `observed_run_seconds` | `Nullable(Float64)` | Observed closed execution time. |
| `observed_unsplit_seconds` | `Nullable(Float64)` | Observed closed workflow elapsed time not overlapping a running job. |
| `unsplit_share` | `Nullable(Float64)` | Its share of the observed union, or NULL when unknown. |
| `queue_missing_count` | `UInt64` | Closed jobs with no known queue interval, excluding skipped jobs, plus closed jobless workflow attempts. |
| `run_missing_count` | `UInt64` | Closed jobs with no known run interval, excluding jobs that did not run or have an invalid interval, plus closed jobless workflow attempts. |
| `unsplit_missing_count` | `UInt64` | Closed jobless attempts whose elapsed interval is unknown. |

### events.issue_ci_totals_public

The public rows of `events.issue_ci_totals`, read from each issue's stored CI row (`events.issue_ci_rows`' `ci_total`), so as far behind the issue's newest change as the CI refresh is (see "CI on an issue's pull requests"). It takes no parameters: name the issue in the `WHERE`. The total of an issue with a pull request of a repository in `events.private_repositories` (the repositories of its stored `ci_waits`), and every total until Dispatch's first visibility snapshot, is left out at the read.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The credited issue. |
| `job_count` | `UInt64` | Distinct jobs. |
| `run_only_count` | `UInt64` | Workflow attempts that no captured job of their run can belong to. |
| `open_count` | `UInt64` | Distinct open jobs and jobless workflow attempts. |
| `still_running_count` | `UInt64` | Open jobs or jobless attempts classified as still running. |
| `end_missing_count` | `UInt64` | Open jobs or jobless attempts flagged as missing an end. |
| `unknown_open_count` | `UInt64` | Open jobs or jobless attempts with unknown state. |
| `open_since` | `Nullable(DateTime64(3, 'UTC'))` | Earliest known open job or jobless attempt's start or queue time. |
| `did_not_run_count` | `UInt64` | Completed jobs skipped, cancelled or failed before a runner took them, or cancelled before their recorded start. |
| `invalid_run_count` | `UInt64` | Other closed jobs whose end precedes their start. |
| `observed_queue_seconds` | `Nullable(Float64)` | Observed closed queue time not overlapping execution. |
| `observed_run_seconds` | `Nullable(Float64)` | Observed closed execution time. |
| `observed_unsplit_seconds` | `Nullable(Float64)` | Observed closed workflow elapsed time not overlapping a running job. |
| `unsplit_share` | `Nullable(Float64)` | Its share of the observed union, or NULL when unknown. |
| `queue_missing_count` | `UInt64` | Closed jobs with no known queue interval, excluding skipped jobs, plus closed jobless workflow attempts. |
| `run_missing_count` | `UInt64` | Closed jobs with no known run interval, excluding jobs that did not run or have an invalid interval, plus closed jobless workflow attempts. |
| `unsplit_missing_count` | `UInt64` | Closed jobless attempts whose elapsed interval is unknown. |

### events.issue_ci_rows

Each issue's CI, stored one row per issue by the CI refresh (`events.issue_ci_rows_refresh`; see "CI on an issue's pull requests"), for `events.issue_ci_waits_public`, `events.issue_ci_totals_public` and the segment refresh (`events.visit_segment_rows_refresh`). Read it with `FINAL`, which keeps the newest row. Each tuple holds its view's columns but `project` and `issue_key`, in the view's order. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `ci_waits` | `Array(Tuple(repo String, number UInt64, job_count UInt64, run_only_count UInt64, open_count UInt64, still_running_count UInt64, end_missing_count UInt64, unknown_open_count UInt64, open_since Nullable(DateTime64(3, 'UTC')), did_not_run_count UInt64, invalid_run_count UInt64, observed_queue_seconds Nullable(Float64), observed_run_seconds Nullable(Float64), observed_unsplit_seconds Nullable(Float64), unsplit_share Nullable(Float64), queue_missing_count UInt64, run_missing_count UInt64, unsplit_missing_count UInt64))` | Each credited pull request's CI, as `events.issue_ci_waits` gives it; empty where the issue has no CI. |
| `ci_total` | `Array(Tuple(job_count UInt64, run_only_count UInt64, open_count UInt64, still_running_count UInt64, end_missing_count UInt64, unknown_open_count UInt64, open_since Nullable(DateTime64(3, 'UTC')), did_not_run_count UInt64, invalid_run_count UInt64, observed_queue_seconds Nullable(Float64), observed_run_seconds Nullable(Float64), observed_unsplit_seconds Nullable(Float64), unsplit_share Nullable(Float64), queue_missing_count UInt64, run_missing_count UInt64, unsplit_missing_count UInt64))` | The issue's CI total, as `events.issue_ci_totals` gives it: one element, or none where the issue has no CI. |
| `ci_due` | `Nullable(DateTime64(3, 'UTC'))` | `events.issue_ci_summary_of`' `ci_due` of the issue's total: when its stored CI next moves by the clock alone. `events.timeline_changes_ci_due` marks the issue changed once it has passed. |
| `ci_claims` | `Array(Tuple(from_at DateTime64(3, 'UTC'), to_at DateTime64(3, 'UTC')))` | `events.issue_ci_summary_of`' `ci_claims` of the issue's total: the union of the CI's claims, rank 1, on its stage visits' time, in time order. A row stored before migration `20261231190000_issue_ci_rows_in_parts` holds the raw claims, which cut a visit the same way, until the issue's next CI row or the one-time rewrite under "CI on an issue's pull requests" stores their union. |
| `through` | `Tuple(changed_at DateTime64(3, 'UTC'), project String, issue_key String)` | The CI refresh's mark after it computed them, as `events.issue_timeline_rows`' `through` is the timeline refresh's. |
| `computed_at` | `DateTime64(3, 'UTC')` | When the CI refresh computed them. |
| `parts_at` | `Nullable(DateTime64(3, 'UTC'))` | The `parts_at` (`events.issue_ci_parts_state`) of the parts a publish stored the row from, and of the row a touch stores again; NULL for a row the CI refresh computed in a batch. |

### events.issue_ci_parts

The parts refresh's progress record and partial sums (see "CI on an issue's pull requests"): one row per group of each part it computes, each (`repo`, `number`) of the part and the part's total (`repo` empty), and one row of no group for a part with no CI rows. Every run also writes a row of no issue (`part_count` 0) that carries its mark, `through`. A part is done once all its rows are stored (`events.issue_ci_parts_done`). Rows expire after 7 days. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project`, `issue_key` | `LowCardinality(String)`, `String` | The issue; empty in the mark's row. |
| `part_count`, `part` | `UInt64`, `UInt64` | The issue's part count and this part: a head is in the part `cityHash64(repo, head_sha) % part_count`. |
| `computed_at` | `DateTime64(3, 'UTC')` | When the refresh computed the part; the rows of one computation share it. |
| `through` | `Tuple(changed_at DateTime64(3, 'UTC'), project String, issue_key String)` | The parts refresh's mark after the run. |
| `fingerprint` | `Tuple(heads UInt64, head_rows UInt64, jobs UInt64, jobs_hash UInt64, runs UInt64, runs_hash UInt64, markers UInt64, markers_hash UInt64)` | The part's inputs when it was computed: its heads, and the count and hash of their jobs, runs and markers, each read as a merge leaves it (of a job or a run attempt, its newest row; of a marker, the delivery once), so a background merge does not change it. A marker counts on the heads of the job or run it names, a run's also on the heads of its jobs. The CI refresh publishes only parts whose fingerprint is the one their inputs give now. |
| `groups` | `UInt64` | The rows of the computation; the part is done once that many are stored. |
| `weight` | `UInt64` | The part's CI rows, its jobs and run attempts, one row each. |
| `due` | `Nullable(DateTime64(3, 'UTC'))` | The part's earliest `ci_due`; past it the part is computed again. |
| `repo`, `number` | `String`, `UInt64` | The group: a pull request, or the part's total where `repo` is empty. |
| `job_count` ... `unsplit_missing_count` | `AggregateFunction(uniqExactIf, ...)` | Each distinct count of `events.issue_ci_summary_of`, as its `uniqExactIfState`. |
| `no_run_queue_missing`, `open_since`, `ci_due` | `UInt64`, `Nullable(DateTime64(3, 'UTC'))`, `Nullable(DateTime64(3, 'UTC'))` | The summary's other aggregates: a sum, and two minimums. |
| `queue_union`, `run_union`, `unsplit_union` | `Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC')))` | The union of the group's queue, execution and jobless-attempt intervals. |

### events.issue_ci_parts_done

Each part of `events.issue_ci_parts` with a whole computation, all the rows its `groups` names, per issue, part count and part: the newest such computation's `computed_at`, and its `fingerprint`, `due` and `weight`. The parts refresh, `events.issue_ci_parts_state` and the CI refresh read it. `legion_reader` does not read it.

### events.issue_ci_parts_state

Each issue with parts, at its newest part count: `part_count`, `parts_done`, `weight` (the sum of its done parts' weights), `publish_ceiling` (5,000,000), `weight_now` (its weight in the inputs now, 0 where they are not read), `parts_at` (its newest part's `computed_at`), `ci_computed_at` (its newest CI row's) and `state`: 'parts missing' while a part is not done; 'published' while its newest CI row is the one published from these parts (that row's `parts_at` is theirs); 'parts stale' where a done part's inputs now are not those it was computed from (`events.issue_ci_part_inputs_of`, read only for the issues whose parts are all done and not published), or its earliest due time has passed; 'above publish ceiling' where its weight passes the ceiling (the CI refresh never stores it, so it reads as not covered); else 'ready to publish'. The CI refresh publishes only an issue in 'ready to publish', and `events.timeline_changes_ci_due` marks changed each minute each issue in 'parts stale' whose `weight_now` is above the run budget, 1,500,000 rows. An issue that has lost credits and now weighs at most that budget keeps its stale parts until their TTL, and the due refresh leaves it: no parts run takes an issue that light, and the CI refresh stores it in a batch on its next change, so a mark each minute would give it a batch each minute and no part back. An issue with a part of one head heavier than the budget stays 'parts missing' or 'parts stale'. `legion_reader` does not read it.

### events.issue_ci_parts_refresh

Every 30 seconds, `APPEND TO events.issue_ci_parts`, as its definer with `max_threads = 2` and `parallel_distributed_insert_select = 0` (see "CI on an issue's pull requests"), from a mark of its own (the greatest `through` of `events.issue_ci_parts`) and the CI refresh's rule of a stale issue: the first stale issue of the CI refresh's batch (at most 250) that is heavier than the budget. Its part count is the part count of its done parts while their heaviest part weighs at most the budget, else the fewest parts, a power of two from 2 to 1,024, whose heaviest part weighs at most half the budget, else the part count whose heaviest part is the lightest. A part is stale where no whole computation of it has the fingerprint its inputs give now, or its earliest due time has passed. A run computes one stale part with CI rows of at most the budget, first a part not computed since the issue's first change after the mark, and every stale part with none, and writes the row that carries its mark. The mark stays at the issue's first change while more than one part not computed since then is left, and else passes to the next issue's, so an issue whose CI keeps changing holds the refresh for one computation of each of its parts; a part that changed again is stale, and `events.timeline_changes_ci_due` marks the issue changed within a minute, so the refresh takes it again. On the local store of the CI refresh's measure (above), a run that computed a part took 1.03 to 1.08 GB, and a run with no part to compute 0.06 GB.

### events.pull_request_heads_of

`events.pull_request_heads`' rows for each issue of `issues`, an `Array(Tuple(String, String))` of (`project`, `issue_key`): `events.pull_request_heads(project = 'ACME', issue_key = 'ACME-12')` is this view of `[('ACME', 'ACME-12')]`. A pull request credited to two of the issues gives its heads under each. The CI refresh reads it for its batch.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.pull_request_heads`. |
| `issue_key` | `String` | As `events.pull_request_heads`. |
| `repo` | `LowCardinality(String)` | As `events.pull_request_heads`. |
| `number` | `UInt64` | As `events.pull_request_heads`. |
| `head_sha` | `String` | As `events.pull_request_heads`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.pull_request_heads`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.pull_request_heads`. |

### events.issue_ci_run_attempts_of

`events.issue_ci_run_attempts`' rows for the heads of every issue of `issues` (as `events.pull_request_heads_of` takes it).

| Column | Type | Meaning |
| --- | --- | --- |
| `repo` | `LowCardinality(String)` | As `events.issue_ci_run_attempts`. |
| `head_sha` | `String` | As `events.issue_ci_run_attempts`. |
| `run_id` | `UInt64` | As `events.issue_ci_run_attempts`. |
| `run_attempt` | `UInt32` | As `events.issue_ci_run_attempts`. |
| `name` | `String` | As `events.issue_ci_run_attempts`. |
| `status` | `String` | As `events.issue_ci_run_attempts`. |
| `conclusion` | `String` | As `events.issue_ci_run_attempts`. |
| `run_started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_run_attempts`. |
| `updated_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_run_attempts`. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_run_attempts`. |
| `received_at` | `DateTime64(3, 'UTC')` | As `events.issue_ci_run_attempts`. |
| `action_rank` | `UInt8` | As `events.issue_ci_run_attempts`. |

### events.issue_ci_jobs_of

`events.issue_ci_jobs`' rows for every issue of `issues` (as `events.pull_request_heads_of` takes it).

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_ci_jobs`. |
| `issue_key` | `String` | As `events.issue_ci_jobs`. |
| `repo` | `LowCardinality(String)` | As `events.issue_ci_jobs`. |
| `number` | `UInt64` | As `events.issue_ci_jobs`. |
| `head_sha` | `String` | As `events.issue_ci_jobs`. |
| `job_id` | `UInt64` | As `events.issue_ci_jobs`. |
| `run_id` | `UInt64` | As `events.issue_ci_jobs`. |
| `run_attempt` | `Nullable(UInt32)` | As `events.issue_ci_jobs`. |
| `name` | `String` | As `events.issue_ci_jobs`. |
| `status` | `String` | As `events.issue_ci_jobs`. |
| `conclusion` | `String` | As `events.issue_ci_jobs`. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_jobs`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_jobs`. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_jobs`. |
| `superseded` | `UInt8` | As `events.issue_ci_jobs`. |
| `is_open` | `UInt8` | As `events.issue_ci_jobs`. |
| `did_not_run` | `UInt8` | As `events.issue_ci_jobs`. |
| `invalid_run` | `UInt8` | As `events.issue_ci_jobs`. |
| `observed_queue_seconds` | `Nullable(Float64)` | As `events.issue_ci_jobs`. |
| `observed_run_seconds` | `Nullable(Float64)` | As `events.issue_ci_jobs`. |
| `open_start` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_jobs`. |
| `open_state` | `String` | As `events.issue_ci_jobs`. |

### events.issue_ci_runs_of

`events.issue_ci_runs`' rows for every issue of `issues` (as `events.pull_request_heads_of` takes it).

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_ci_runs`. |
| `issue_key` | `String` | As `events.issue_ci_runs`. |
| `repo` | `LowCardinality(String)` | As `events.issue_ci_runs`. |
| `number` | `UInt64` | As `events.issue_ci_runs`. |
| `head_sha` | `String` | As `events.issue_ci_runs`. |
| `run_id` | `UInt64` | As `events.issue_ci_runs`. |
| `run_attempt` | `Nullable(UInt32)` | As `events.issue_ci_runs`. |
| `name` | `String` | As `events.issue_ci_runs`. |
| `status` | `String` | As `events.issue_ci_runs`. |
| `conclusion` | `String` | As `events.issue_ci_runs`. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_runs`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_runs`. |
| `completed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_runs`. |
| `superseded` | `UInt8` | As `events.issue_ci_runs`. |
| `observed_elapsed_seconds` | `Nullable(Float64)` | As `events.issue_ci_runs`. |

### events.issue_ci_summary_of

`events.issue_ci_summary`' rows for every issue of `issues` (as `events.pull_request_heads_of` takes it), each pull request's row and the issue's total row (`repo` `''`), with two more columns that the CI refresh stores.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_ci_summary`. |
| `issue_key` | `String` | As `events.issue_ci_summary`. |
| `repo` | `LowCardinality(String)` | As `events.issue_ci_summary`. |
| `number` | `UInt64` | As `events.issue_ci_summary`. |
| `job_count` | `UInt64` | As `events.issue_ci_summary`. |
| `run_only_count` | `UInt64` | As `events.issue_ci_summary`. |
| `private_repo_count` | `UInt64` | As `events.issue_ci_summary`. |
| `open_count` | `UInt64` | As `events.issue_ci_summary`. |
| `still_running_count` | `UInt64` | As `events.issue_ci_summary`. |
| `end_missing_count` | `UInt64` | As `events.issue_ci_summary`. |
| `unknown_open_count` | `UInt64` | As `events.issue_ci_summary`. |
| `open_since` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_ci_summary`. |
| `did_not_run_count` | `UInt64` | As `events.issue_ci_summary`. |
| `invalid_run_count` | `UInt64` | As `events.issue_ci_summary`. |
| `observed_queue_seconds` | `Nullable(Float64)` | As `events.issue_ci_summary`. |
| `observed_run_seconds` | `Nullable(Float64)` | As `events.issue_ci_summary`. |
| `observed_unsplit_seconds` | `Nullable(Float64)` | As `events.issue_ci_summary`. |
| `unsplit_share` | `Nullable(Float64)` | As `events.issue_ci_summary`. |
| `queue_missing_count` | `UInt64` | As `events.issue_ci_summary`. |
| `run_missing_count` | `UInt64` | As `events.issue_ci_summary`. |
| `unsplit_missing_count` | `UInt64` | As `events.issue_ci_summary`. |
| `ci_due` | `Nullable(DateTime64(3, 'UTC'))` | The earliest moment an open job or run of the row moves to `end_missing` by the clock alone: a job 6 hours after its open start, a run 35 days after. NULL where none does. |
| `ci_claims` | `Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC')))` | The union of the intervals the row's CI time unions, each (from, to), in time order: of a closed job's queue and its execution, and of a completed workflow attempt that no captured job can belong to. Touching intervals join, as a start sorts before an end at the same instant, and an interval of no length stays. The segment refresh cuts a stage visit's time by them (`events.visit_segment_rows`): it asks only whether some claim is open, so the union cuts a visit as the raw intervals did, and an issue's row stays small. Raw intervals passed the segment refresh's own limit of 1,000,000,000 bytes (Code 241) above about 0.8 million intervals on a local store, and 7.38 million on its oversized issue. |

### events.pull_request_heads_part_of

`events.pull_request_heads_of`' rows of the heads in `parts`, an `Array(UInt64)`, of `part_count` parts (`UInt64`): a head is in the part `cityHash64(repo, head_sha) % part_count`. It takes `issues` as `events.pull_request_heads_of` does and gives the same columns; `events.pull_request_heads_of` is this view with `parts = [0]` and `part_count = 1`.

### events.issue_ci_run_attempts_part_of

`events.issue_ci_run_attempts_of`' rows of the heads in `parts`, an `Array(UInt64)`, of `part_count` parts (`UInt64`): a head is in the part `cityHash64(repo, head_sha) % part_count`. It takes `issues` as `events.pull_request_heads_of` does and gives the same columns; `events.issue_ci_run_attempts_of` is this view with `parts = [0]` and `part_count = 1`. It reads its heads from `events.pull_request_head_events` and `events.pull_request_credits` itself, the heads `events.pull_request_heads_part_of` gives as a set, rather than analyse that view's query again at each read.

### events.issue_ci_jobs_part_of

`events.issue_ci_jobs_of`' rows of the heads in `parts`, an `Array(UInt64)`, of `part_count` parts (`UInt64`): a head is in the part `cityHash64(repo, head_sha) % part_count`. It takes `issues` as `events.pull_request_heads_of` does and gives the same columns; `events.issue_ci_jobs_of` is this view with `parts = [0]` and `part_count = 1`. It reads its heads from `events.pull_request_head_events` and `events.pull_request_credits` itself, the heads `events.pull_request_heads_part_of` gives as a set, rather than analyse that view's query again at each read.

### events.issue_ci_runs_part_of

`events.issue_ci_runs_of`' rows of the heads in `parts`, an `Array(UInt64)`, of `part_count` parts (`UInt64`): a head is in the part `cityHash64(repo, head_sha) % part_count`. It takes `issues` as `events.pull_request_heads_of` does and gives the same columns; `events.issue_ci_runs_of` is this view with `parts = [0]` and `part_count = 1`. It reads its heads from `events.pull_request_head_events` and `events.pull_request_credits` itself, the heads `events.pull_request_heads_part_of` gives as a set, rather than analyse that view's query again at each read.

### events.issue_ci_observations_part_of

Each job and run that `events.issue_ci_summary_of` counts, for the heads in `parts` of `part_count` (as `events.pull_request_heads_part_of` takes them), one row each with its head (`head_sha`). `events.issue_ci_part_sums_of` reads it.

### events.issue_ci_part_sums_of

The rows the parts refresh stores in `events.issue_ci_parts`, for the heads in `parts` of `part_count` of each issue of `issues`: `events.issue_ci_summary_of`' groups with the part as a key, each (`repo`, `number`) of a part and the part's total (`repo` `''`), each distinct count as its `uniqExactIfState`, and each group's queue, execution and jobless-attempt intervals as their union.

### events.issue_ci_part_inputs_of

Each part of each issue of `issues` (as `events.pull_request_heads_of` takes it), at the part count `part_counts` gives it, an `Array(UInt64)` in the order of `issues`: the part's `weight`, the rows of `events.ci_jobs_by_head` and `events.ci_runs_by_head` on its heads as a merge leaves them (`FINAL`), and its `fingerprint` (see `events.issue_ci_parts`). Each CI refresh reads it once a run, at part count 1,048,576 (2^20) for each issue it weighs or checks, and adds up each part count's parts from those fine parts: as each power of two up to 2^20 divides 2^20, a part of n parts is the fine parts with `part % n`, its weight their sum and its fingerprint the XOR of their head hashes and the sums of their other counts. The CI refresh weighs its candidates and checks the parts of the issues it may publish or touch with them, and the parts refresh picks a part count and finds stale parts with them. It reads the heads of `issues` from `events.pull_request_head_events` and `events.pull_request_credits` itself, the heads `events.pull_request_heads_of` gives, at each of the five places it reads them, rather than analyse that view's query five times.

### events.issue_ci_published_of

`events.issue_ci_summary_of`' rows of each issue of `stored`, an `Array(Tuple(String, String, UInt64))` of (`project`, `issue_key`, `part_count`), from its whole parts in `events.issue_ci_parts` at that part count: each distinct count merged from the parts' states (`uniqExactIfMerge`), the sums and minimums of the others, and the CI time and `ci_claims` swept from the parts' unions. The CI refresh publishes an issue from it.

### events.issue_ci_part_rows_of

The rows a run of the parts refresh writes into `events.issue_ci_parts` for its plan, `plan`: a tuple of the issue it computes (an `Array(Tuple(String, String))` of at most one), its part count, its parts' inputs now (their numbers, weights and fingerprints, as `events.issue_ci_part_inputs_of` gives them), the parts it computes (`Array(UInt64)`) and its mark. It gives `events.issue_ci_part_sums_of`' rows of those parts, each with its part's group count, weight and earliest due; a part with no CI rows is one row of no group, and one row of no issue (`part_count` 0) carries the mark. The parts refresh computes its plan and reads this view with it (see "Each CI refresh computes its plan in one scalar subquery").

### events.issue_ci_rows_of

The rows a run of the CI refresh stores in `events.issue_ci_rows` for its plan, `plan`: a tuple of the issue it publishes with its part count (an `Array(Tuple(String, String, UInt64))` of at most one), its batch and the issues it touches (each an `Array(Tuple(String, String))`), and its mark. It gives one row per issue: an issue of the batch from `events.issue_ci_summary_of`, the published issue from `events.issue_ci_published_of`, either with no waits and no claims where it has no CI, and a touched issue's stored row again while its `ci_due` is ahead. The CI refresh computes its plan and reads this view with it.

### Each stage visit's segments

Migration `20261222163556_stage_visit_segments` cuts each stage visit's time (`events.stage_visits`, from its start to its end, or to now while it is open) into segments by what held the issue's work at each moment. A moment takes the first of these that covers it, so the segments never overlap and add up to the visit:

1. `ci`: CI on the issue's pull requests, the intervals `events.issue_ci_summary` unions: a closed job's runner queue and execution, and a completed workflow attempt that no captured job can belong to. A visit's `ci` seconds are the observed queue, run and unsplit seconds of `events.issue_ci_totals` that fall inside the visit, so an issue whose CI all falls inside its visits has `ci` seconds that sum to that total.
2. `merge_queue`: a credited pull request's stay in the merge queue (`events.issue_pull_requests`' `queue_stays`), to no end while it stays.
3. `spec_lock`: the daemon holding the issue's work on its spec. The view reads the gate changes from `events.legion_state_events` itself, in the lane's order (commit time, store, sequence, place in the event), since `issue_state_spans` keeps no span of a change to null. Three spans count:
   - a design gate of one step closed (the state lane's `designGate` change, value `closed`, as older daemons write it), to that step's next change or to the issue's next `designGate` change that names no step, to any value (null among them), whichever comes first, so a stepless change later in the lane's order at the same instant ends it there;
   - the issue's stepless `designGate` change to `closed`, which a daemon that keeps one gate per issue writes once, when the owner's work starts before the person's approval, to the issue's next stepless change to another value (the approval's `open`); an approval that comes first writes only `open`, and nothing counts;
   - the root waiting on a person's review of a spec version (`waitingOn` of kind `gate`, as older daemons write it).
4. `other`: the rest of the visit, where the issue's records name none of the above.

Each visit with a start has four rows, one per segment, a segment no moment takes with 0 seconds. A visit whose start is missing has no length to split and no row. `spans` holds the segment's pieces of the visit in order, so a deployment can cut `other` again by sources of its own, such as the time its transcripts show lost to a restart or a compaction.
The visits, and the claims that cut them, are the issue's stored rows': its timeline row's visits and `segment_claims` (the queue's stays, the design gates and the spec reviews, which the timeline refresh computes) and its CI row's `ci_claims` (`events.issue_ci_rows`). The segment refresh (`events.visit_segment_rows_refresh`) cuts each issue's visits from those two rows and stores the cut, one row per issue, in `events.visit_segment_rows`, which `events.stored_visit_segments` reads by key, so a read cuts nothing. Every 10 seconds it cuts again, at most 1,000 a refresh and oldest first, each issue whose timeline row or CI row is newer than the two rows its stored cut was made from, or that has no stored cut; it finds them from the two tables' keys and `computed_at` alone. **So a visit's segments are as far behind the issue's newest change as the later of its two rows, and up to 10 seconds and a segment refresh more** (`computed_at` is the timeline row's), and an issue no refresh has cut yet has no row. An open visit is cut to its `cut_end`, 1 ms past the latest of its start and of each start and end of the claims it holds, after which no claim is open; the read cuts its spans at now and runs the span that ends at `cut_end` to now, so its segments run to now at the read, whatever now is. Each visit is cut by one sweep over its claims' ends, sorted once, so a cut grows with the issue's CI intervals, not with their square: `TestStageVisitSegmentsReadManyJobsUnderTheReaderLimits` cuts 8,000 jobs in one visit and reads them under `legion_dispatch_reader`'s limits.
On a local store of 6,000 issues (2 threads, three loads), a segment refresh of 1,000 issues took 0.26 to 0.53 s and 32 to 88 MiB, one that found no stale issue 63 to 164 ms and 4 to 5 MiB, and one of all 6,000 issues 2.1 s and 208 MiB; a `legion_reader` login's read of one issue from `events.stage_visit_segments_public` took 38 to 55 ms, with or without rows, and of one project 117 to 150 ms.
`events.stage_visit_segments` takes `project` and `issue_key` as parameters:

```sql
SELECT stage, visit, segment, seconds FROM events.stage_visit_segments(project = 'ACME', issue_key = 'ACME-12') ORDER BY started_at, segment;
```

The CI claims are `events.issue_ci_summary_of`' `ci_claims`, the intervals the summary unions, so the visits' `ci` seconds and the CI total agree; `TestStageVisitSegmentsAddUpToTheVisit` holds the two to the same seconds over its fixture. `legion_reader` reads `events.stage_visit_segments_public`, a plain view with no parameters (name the issue in the `WHERE`), which keeps the visits of a project marked public, once Dispatch's first visibility snapshot says which repositories are private, and leaves out an issue with a credited pull request in a private repository, whose CI and queue seconds would show that repository's work; the rule applies at the read.

### events.stage_visit_segments

One row per stage visit with a start and per segment: the visit's seconds in that segment, from the issue's stored rows (`events.stored_visit_segments`).

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `stage` | `String` | The visit's stage, as `events.stage_visits`. |
| `visit` | `UInt16` | The visit's number among the issue's visits of its stage, as `events.stage_visits`. |
| `vid` | `String` | The record that starts the visit, as `events.stage_visits`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | The visit's start. Never NULL here: a visit with no start has no row. |
| `ended_at` | `Nullable(DateTime64(3, 'UTC'))` | The visit's end, NULL while it is open. |
| `open` | `UInt8` | 1 while the visit is open: its segments run to the read. |
| `sessions` | `Array(String)` | The worker sessions the visit's records name, as `events.stage_visits`. |
| `computed_at` | `DateTime64(3, 'UTC')` | When the timeline refresh computed the issue's timeline row, which these visits were cut from. |
| `segment` | `String` | `ci`, `merge_queue`, `spec_lock` or `other`. |
| `seconds` | `Float64` | The visit's seconds in the segment. A visit's four rows sum to its `visit_seconds`. |
| `visit_seconds` | `Float64` | The visit's length: from its start to its end, or to the read while it is open. |
| `spans` | `Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC')))` | The segment's pieces of the visit, each from and to, in order; empty for 0 seconds. |
| `private_repo_count` | `UInt64` | The private repositories of the issue's credited pull requests now (`events.pull_request_credits`, read at the read) and of those its stored rows hold (the timeline row's pull requests and the CI row's), so neither refresh running ahead of the other shows a private repository's time; the public view leaves out an issue with any. |

### events.stage_visit_segments_public

The rows of `events.stage_visit_segments` of a project marked public, after Dispatch's first visibility snapshot, of an issue with no credited pull request in a private repository, read from the issue's stored rows (`events.stored_visit_segments`). It takes no parameters: name the issue in the `WHERE`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.stage_visit_segments`. |
| `issue_key` | `String` | As `events.stage_visit_segments`. |
| `stage` | `String` | As `events.stage_visit_segments`. |
| `visit` | `UInt16` | As `events.stage_visit_segments`. |
| `vid` | `String` | As `events.stage_visit_segments`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visit_segments`. |
| `ended_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visit_segments`. |
| `open` | `UInt8` | As `events.stage_visit_segments`. |
| `sessions` | `Array(String)` | As `events.stage_visit_segments`. |
| `computed_at` | `DateTime64(3, 'UTC')` | As `events.stage_visit_segments`. |
| `segment` | `String` | As `events.stage_visit_segments`. |
| `seconds` | `Float64` | As `events.stage_visit_segments`. |
| `visit_seconds` | `Float64` | As `events.stage_visit_segments`. |
| `spans` | `Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC')))` | As `events.stage_visit_segments`. |

### events.issue_design_gate_holds_of

Each issue of `issues` (as `events.pull_request_heads_of` takes it) with a designGate change, and the holds of its closed design gates on its time, as `events.stage_visit_segments` cuts by them: a step's gate closed until the next designGate change of the same step or of no step, and a stepless gate closed until the next stepless change to another value, each to 2200-01-01 while it stays. The timeline refresh reads it for its batch.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `holds` | `Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC')))` | Each hold, (from, to). |

### events.stored_visit_segments

Each stage visit's segments, as `events.stage_visit_segments` gives them, for every issue: the issue's stored cut (`events.visit_segment_rows`), read by key, as the segment refresh last cut it from the issue's timeline row (its visits and `segment_claims`) and its CI row (`ci_claims`). An open visit's spans are cut at now at the read and its last span runs to now, so it runs to now; `private_repo_count` is read at the read. `events.stage_visit_segments` and `events.stage_visit_segments_public` read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.stage_visit_segments`. |
| `issue_key` | `String` | As `events.stage_visit_segments`. |
| `stage` | `String` | As `events.stage_visit_segments`. |
| `visit` | `UInt16` | As `events.stage_visit_segments`. |
| `vid` | `String` | As `events.stage_visit_segments`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visit_segments`. |
| `ended_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visit_segments`. |
| `open` | `UInt8` | As `events.stage_visit_segments`. |
| `sessions` | `Array(String)` | As `events.stage_visit_segments`. |
| `computed_at` | `DateTime64(3, 'UTC')` | As `events.stage_visit_segments`. |
| `segment` | `String` | As `events.stage_visit_segments`. |
| `seconds` | `Float64` | As `events.stage_visit_segments`. |
| `visit_seconds` | `Float64` | As `events.stage_visit_segments`. |
| `spans` | `Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC')))` | As `events.stage_visit_segments`. |
| `private_repo_count` | `UInt64` | As `events.stage_visit_segments`. |

### events.visit_segment_rows

Each issue's stage visit segments, cut and stored one row per issue by the segment refresh (`events.visit_segment_rows_refresh`; see "Each stage visit's segments"), for `events.stored_visit_segments`. Read it with `FINAL`, which keeps the newest row. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `segments` | `Array(Tuple(stage String, visit UInt16, vid String, started_at Nullable(DateTime64(3, 'UTC')), ended_at Nullable(DateTime64(3, 'UTC')), open UInt8, sessions Array(String), segment String, spans Array(Tuple(DateTime64(3, 'UTC'), DateTime64(3, 'UTC'))), cut_end DateTime64(3, 'UTC')))` | For each visit with a start and each segment, the visit's columns of `events.stage_visit_segments`, the segment, its spans, and `cut_end`, where the cut ended: the visit's end, or for an open visit 1 ms past the latest of its start and of each start and end of the claims it holds. The read cuts an open visit's spans at now and runs the one that ends at `cut_end` to now. |
| `repos` | `Array(String)` | The repositories of the timeline row's pull requests and of the CI row's, which `private_repo_count` reads at the read. |
| `computed_at` | `DateTime64(3, 'UTC')` | The `computed_at` of the timeline row the cut was made from. |
| `ci_computed_at` | `DateTime64(3, 'UTC')` | The `computed_at` of the CI row the cut was made from; the epoch where the issue had none. |
| `stored_at` | `DateTime64(3, 'UTC')` | When the segment refresh cut it; of two rows of one issue, `FINAL` keeps the later. |

### What the timeline does not hold

These numbers need an input that no event or view gives today, so no view gives them and no column stands for them:

- **Working time of a farm-run visit.** A Legion-run visit splits its time by the role's claim states on the state lane where one overlaps the visit (`working_minutes`, `idle_minutes`, `starting_minutes`); any other visit reads `working_source` `none` and the three NULL. It needs each session's working and waiting spans, which LINUX-2194 R6 reads from the session's transcript, outside these tables; a deployment that keeps transcripts joins its spans on `stage_visits.sessions` between `started_at` and `ended_at`.
- **The time of a return to an earlier stage**, which R32 names as a wait. `stage_visits` marks each return (`return_row`, `returned_to_stage`), but no view gives a figure for how long a return lasts. It needs a rule for when a return ends.
- **Steps, worker launches and prompts, and design gates of a Legion-run issue** come from `step.recorded`, the worker lane and the state lane's `designGate` change. The views read them as those producers write them (cybermonklabs/legion#9599, #9314 and #10057); until a producer publishes, its part of the timeline is empty, and an issue's phases stand for its steps.
- **What asked for a check attempt** (INFRA-979 plan row 73, gap 7 of INFRA-9398's telemetry gaps). `stage_visits.checks` gives each recorded result's receipt, check, revision, verdict, request (`request_id`), attempt (`attempt_id`) and whether it ran (`ran`, false for an attempt that did not run, recorded with verdict fail), from `result.recorded` since migration `20261227063000_check_attempt_request_fields`. A result carries a request only where its recording names one (`dispatch result --request-id`), and no worker names one until the daemon tells it the request of its work, so until then `request_id` and `attempt_id` read empty and the visit a result was recorded in (a Legion step's `step_id` and `attempt`, else the visit's `vid`) stands for its request. The daemon's attestations (step, attempt, the head read, the verdict and the hand-off that reported it) append no event, so they are not in the store.
- **Which of two repositories of one name a pull request is.** `events.pull_request_deliveries` keys a pull request by `repository` (`owner/name`) and `number`, and Dispatch's credit events name a pull request's repository by its name alone, so the deliveries of two repositories that held one name in turn (a rename, or a delete, then a new repository under the old name) fold into one pull request of that number. `events.github_deliveries` holds each delivery's `repository_id`; it needs the credit events to name the repository's id, and the table keyed by it.

### events.dispatch_events_history

Dispatch's events from Dispatch's own store, the history load's copy (AT-2): the history load writes here and never to `events.dispatch_events`, which the bus fills. The columns of `events.dispatch_events`, keyed by `event_id` alone. A history twin of each live materialized view of the timeline (`events.issue_facts_history_mv`, `events.pull_request_credit_events_history_mv`, `events.project_default_assignees_history_mv`) and of `events.project_visibility_mv` (`events.project_visibility_history_mv`) takes each insert here into the same table as the live view, so a history-only event counts, and a project made private only in the history is kept out of what `legion_reader` reads. An event is one event by its id, whatever project or issue its two copies name (an issue can move between its publish and the load), and its live copy wins: each twin skips an event the live table already gave its target (the issue facts' and credits' twins also skip one whose live copy names no issue, which the issue facts do not take), and where the live copy arrives later and names another project or issue, a superseding view (`events.issue_facts_superseded_mv`, `events.pull_request_credit_events_superseded_mv`, `events.project_default_assignees_superseded_mv`) writes a deleted row (`is_deleted` 1, ranked live) over the history row's key. `source_rank` decides between the two copies; the time a row was written never does. `legion_dispatch_reader` reads it; `legion_reader` does not.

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
| `project_key` | `String` | As `events.dispatch_events`. |
| `owner` | `String` | As `events.dispatch_events`. |
| `parties` | `Array(String)` | As `events.dispatch_events`. |
| `written_at` | `DateTime64(3, 'UTC')` | When the history load wrote the row. |

### events.issue_facts

The facts of each Dispatch event of an issue that the timeline's views read, one row for each Dispatch event id, filled by the materialized view `events.issue_facts_mv` from each insert into `events.dispatch_events`, and by `events.issue_facts_history_mv` from each insert into `events.dispatch_events_history`. Each fact is a column, computed by its `DEFAULT` from the payload, and empty (or NULL, for a time) where the event's type does not carry it. Its version is (`source_rank`, `is_deleted`): where both tables hold an event under one key, the live row replaces the history row under `FINAL`, whichever arrived first, and a deleted row from `events.issue_facts_superseded_mv` hides the history row of an event whose live copy names another issue. Its projection `by_event_id` finds an event's rows by id, for the history twin's check. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `event_id` | `UInt64` | As `events.dispatch_events`. |
| `type` | `LowCardinality(String)` | As `events.dispatch_events`. |
| `project` | `LowCardinality(String)` | As `events.dispatch_events`. |
| `issue_key` | `String` | As `events.dispatch_events`; never empty here. |
| `actor_kind` | `LowCardinality(String)` | As `events.dispatch_events`. |
| `actor_id` | `String` | As `events.dispatch_events`. |
| `issued_at` | `DateTime64(3, 'UTC')` | As `events.dispatch_events`. |
| `payload` | `String` | `EPHEMERAL`: the event's payload as an insert gives it, from which the columns below are computed; kept nowhere, and a read gives `''`. |
| `whole` | `Bool` | True for an `issue.created`, `issue.updated` or `issue.closed` that carries the whole issue. |
| `parent` | `String` | The immediate parent's issue key in a whole event, or empty for a root or an event with no whole issue. |
| `title` | `String` | The issue's title, in a whole event. |
| `status` | `LowCardinality(String)` | The issue's status, in an `issue.*` event. |
| `labels` | `Array(String)` | The issue's labels, in a whole event. |
| `blocked_by` | `Array(String)` | The issues it is blocked by, in a whole event. |
| `assignee` | `String` | Its assignee, in a whole event. |
| `created_at` | `Nullable(DateTime64(3, 'UTC'))` | Its filing, in a whole event. |
| `closed_at` | `Nullable(DateTime64(3, 'UTC'))` | Its close, in a whole event. |
| `record_id` | `String` | The comment's id (`comment.created`, `comment.deleted`), the hand-off's (`handoff.recorded`) or the ask's (`ask.*`). |
| `body` | `String` | A `comment.created`'s body: whole for a `Stage started:`, `Stage ended:`, `Return <n>:` or `Affected at merge <commit>:` comment, else its first line, at most 200 characters. A row stored before `20261222055928_issue_facts_repair_bodies` keeps an `Affected at merge` comment's first line alone until an agent fills the table again with the timeline migration's statements on this page. |
| `phase` | `LowCardinality(String)` | A hand-off's phase. |
| `ask_kind` | `LowCardinality(String)` | An ask's kind. |
| `ask_state` | `LowCardinality(String)` | An ask's state; empty where the event carries none. |
| `asked_of` | `String` | An ask's named recipient; empty for none. |
| `waits_for` | `Array(String)` | What a hand-off waits for: its event's `waits_for` (the hand-off body's, which Dispatch carries where it is a non-empty list of texts), sorted; empty for a hand-off that names no wait and for every other event. An event stored before this column reads empty. Dispatch's events carried no `waits_for` before 2026-12-24 09:10Z, so the live table's hand-offs from 2026-12-17 23:41:15Z until then had none; for the 271 of them whose hand-off names a wait, INFRA-979 row 63 wrote a later live row on 2026-12-26 that carries it, with `"waits_for_repaired_by": "INFRA-979 row 63"` in its payload and the repair's time as its `written_at`. |
| `artifact_id` | `String` | The document an `issue.created` (its spec, `primary_artifact_id`), `artifact.created` or `artifact.version` names; empty otherwise. Added by migration `20261222063651_versions_prompts_blockers`. |
| `artifact_name` | `String` | The document's name at an `artifact.created` or `artifact.version` (`spec.md`, `plan.md`). |
| `artifact_role` | `LowCardinality(String)` | The part the document plays: `spec` for `issue.created` and a primary document's `artifact.created`, else the role an `artifact.created` carries or its slug names (`plan`, `verification`); empty for `artifact.version`, which carries none. |
| `version_number` | `UInt32` | The version the event writes: 1 for `issue.created` (the spec's first version), the first version's number for `artifact.created`, `version.number` for `artifact.version`; 0 otherwise. |
| `version_authors` | `Array(String)` | That version's authors as `kind:id` (`user:ann@example.com`, `session:<id>`); the writer for `issue.created`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.dispatch_events`. |
| `source_rank` | `UInt8` | The row's version: 1 for a row from `events.dispatch_events`, 0 for one from `events.dispatch_events_history`. |
| `is_deleted` | `UInt8` | 1 for a superseding view's deleted row, which `FINAL` leaves out with the history row it hides; 0 otherwise. |
| `result_id` | `String` | A `result.recorded`'s or `result.retracted`'s result id. Added, with the columns below, by migration `20261222070702_acceptance_edges`. |
| `result_issue` | `String` | The issue the result was recorded on: the check's issue, or one under it. |
| `result_check` | `String` | The check's block id in the Verification document. |
| `result_check_version` | `UInt32` | A `result.recorded`'s check version, the document version the check's words last changed in; 0 otherwise. |
| `result_when` | `LowCardinality(String)` | A `result.recorded`'s check `when` (`before_merge`, `after_merge`, ...). |
| `result_verdict` | `LowCardinality(String)` | A `result.recorded`'s verdict (`pass`, `fail`). |
| `result_role` | `LowCardinality(String)` | The role Dispatch recorded for the result's session on the recording issue; empty where it holds none. |
| `result_commit` | `String` | The commit the check ran at. |
| `result_retract_reason` | `String` | A `result.retracted`'s reason. |
| `result_request` | `String` | A `result.recorded`'s `request_id`, the request the attempt answered (`step/<Legion step record id>` or `delivery/<delivery id>`); empty where the result names none. Added, with the two columns below, by migration `20261227063000_check_attempt_request_fields`. |
| `result_attempt` | `String` | A `result.recorded`'s `attempt_id`, `<request id>/<check issue>/<check block id>/<n>`, which Dispatch numbers when it records the result; empty where the result names no request. |
| `result_ran` | `Nullable(Bool)` | A `result.recorded`'s `ran`: false for an attempt that did not run, whose verdict is fail; NULL where the result does not say. |
| `deploy_repo` | `LowCardinality(String)` | A `deploy.recorded`'s or `issue.deployed`'s repository, `owner/name`. |
| `deploy_program` | `LowCardinality(String)` | A `deploy.recorded`'s program. |
| `deploy_commit` | `String` | A `deploy.recorded`'s deployed commit. |
| `deploy_at` | `Nullable(DateTime64(3, 'UTC'))` | A `deploy.recorded`'s deployment time, or an `issue.deployed`'s production job completion; NULL otherwise. |
| `deploy_source` | `LowCardinality(String)` | A `deploy.recorded`'s source: `route` (`dispatch deploy`) or `delivery_run` (a production run that an earlier Dispatch release recorded). |
| `deploy_pull_request` | `UInt64` | An `issue.deployed`'s pull request number; 0 otherwise. |
| `deploy_run_id` | `UInt64` | An `issue.deployed`'s production run id; 0 otherwise. |

### events.issue_root_paths

The shared tree query behind `events.issue_roots` and `events.issue_roots_public`. Only `legion_dispatch_reader` can read it directly. The public wrapper selects the public scope so a parent in a project not marked public neither appears nor contributes a link. It reads the newest whole snapshot of `events.tree_fact_rows` through `events.issue_root_paths_of_snapshot`, as of which it answers (see "Each issue's timeline").

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The matched issue's project. |
| `issue_key` | `String` | The matched issue that has a whole fact at or before `at`. |
| `parent` | `String` | The immediate parent in that fact, or empty. |
| `root` | `String` | The last issue visited: the issue itself when it has no link to follow. |
| `depth` | `UInt8` | Links followed before a missing parent, a repeated issue or 32 links. |

### events.issue_root_paths_of_snapshot

`events.issue_root_paths`' rows (`scope`, `issues`, `at`), in no order, from the snapshot of `events.tree_fact_rows` that `snapshot`, a `Tuple(DateTime64(3, 'UTC'), String)` of (`snapshot_at`, `snapshot_id`), names: `events.issue_root_paths` is this view of the newest whole snapshot. A `snapshot` with an empty `snapshot_id` fails the read with the error that names the missing snapshot. Only `legion_dispatch_reader` reads it, and the view reads `events.tree_fact_rows` with the rights of the login that reads it (`SQL SECURITY INVOKER`); `events.issue_root_paths` reads it as its definer. Each view of one snapshot takes its rights this way.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_root_paths`. |
| `issue_key` | `String` | As `events.issue_root_paths`. |
| `parent` | `String` | As `events.issue_root_paths`. |
| `root` | `String` | As `events.issue_root_paths`. |
| `depth` | `UInt8` | As `events.issue_root_paths`. |

### events.issue_roots

The full tree at `at`: `events.issue_root_paths` with `scope = 'all'`, read from the newest whole snapshot of `events.tree_fact_rows`, whose rows follow the newest whole fact of each issue at or before `at`, by `(issued_at, event_id)`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_root_paths`. |
| `issue_key` | `String` | As `events.issue_root_paths`. |
| `parent` | `String` | As `events.issue_root_paths`. |
| `root` | `String` | As `events.issue_root_paths`. |
| `depth` | `UInt8` | As `events.issue_root_paths`. |

### events.issue_roots_public

The tree of projects marked public. A public issue whose immediate parent is in another project not marked public has an empty `parent`. The walk stops at that edge even if another public ancestor is beyond it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_roots`. |
| `issue_key` | `String` | As `events.issue_roots`. |
| `parent` | `String` | As `events.issue_roots`, except that the view hides links to projects not marked public. |
| `root` | `String` | The last public issue visited. |
| `depth` | `UInt8` | The number of public links followed. |

### events.first_starts

The first fact with status `in_progress` for each issue, ordered by `(issued_at, event_id)`. An issue with no such fact has no row. An issue whose starting state is `in_progress` (its first status, from an event that is not its `issue.created`; see `events.issue_lives`) has no row either: it was started before the store holds it, so a later move into `in_progress` is not its first start (migration `20261224013000_issue_lives_starting_state`). It reads the newest whole snapshot of `events.tree_fact_rows` through `events.first_starts_of_snapshot`, as of which it answers.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue's key. |
| `at` | `DateTime64(3, 'UTC')` | When the first start was recorded in Dispatch. |
| `actor_kind` | `LowCardinality(String)` | The kind of actor on that fact. |
| `actor_id` | `String` | The actor on that fact. |

### events.first_starts_of_snapshot

`events.first_starts`' rows from the snapshot of `events.tree_fact_rows` that `snapshot` names (as `events.issue_root_paths_of_snapshot` takes it): `events.first_starts` is this view of the newest whole snapshot. Only `legion_dispatch_reader` reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.first_starts`. |
| `issue_key` | `String` | As `events.first_starts`. |
| `at` | `DateTime64(3, 'UTC')` | As `events.first_starts`. |
| `actor_kind` | `LowCardinality(String)` | As `events.first_starts`. |
| `actor_id` | `String` | As `events.first_starts`. |

### events.first_starts_public

The first starts of projects marked public, read through `events.first_starts_public_of_snapshot` from the newest whole snapshot, which it names as `events.first_starts` does.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.first_starts`. |
| `issue_key` | `String` | As `events.first_starts`. |
| `at` | `DateTime64(3, 'UTC')` | As `events.first_starts`. |
| `actor_kind` | `LowCardinality(String)` | As `events.first_starts`. |
| `actor_id` | `String` | As `events.first_starts`. |

### events.first_starts_public_of_snapshot

`events.first_starts_public`' rows from the snapshot of `events.tree_fact_rows` that `snapshot` names (as `events.issue_root_paths_of_snapshot` takes it), with the rule in the `PREWHERE` of the table: `events.first_starts_public` is this view of the newest whole snapshot. Only `legion_dispatch_reader` reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.first_starts_public`. |
| `issue_key` | `String` | As `events.first_starts_public`. |
| `at` | `DateTime64(3, 'UTC')` | As `events.first_starts_public`. |
| `actor_kind` | `LowCardinality(String)` | As `events.first_starts_public`. |
| `actor_id` | `String` | As `events.first_starts_public`. |

### events.check_results

Each result recorded against a check (`result.recorded`, from `dispatch result`) and each retraction of one (`result.retracted`), one row for each Dispatch event id, keyed by the project and the issue the result was recorded on: Dispatch appends a result's events on the check's issue, and a child's run of its parent's check is recorded on the child, where its session holds its role, so `events.stage_visits` reads it among the child's records. The project is the recording issue's own (its key's prefix before the `-`), never the check's, so a result recorded on a private project's issue against a public project's check stays the private issue's, and `events.stage_visits_public` leaves it out. Filled by `events.check_results_mv` from each insert into `events.issue_facts` (its `result_*` columns), the live view's, the history twin's and the superseding view's alike, so its version (`source_rank`, `is_deleted`) is `events.issue_facts`' and `FINAL` keeps each event once as there (INFRA-979 plan row 73, migration `20261222150341_check_attempts`). An event that names no result id is not stored. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project of the issue the result was recorded on: that issue key's prefix before the `-`; the event's project where the payload names no issue. |
| `issue_key` | `String` | The issue the result was recorded on; the event's issue where the payload names none. |
| `event_id` | `UInt64` | The Dispatch event's id. |
| `type` | `LowCardinality(String)` | `result.recorded` or `result.retracted`. |
| `actor_kind` | `LowCardinality(String)` | Who recorded it, as `events.dispatch_events`. |
| `actor_id` | `String` | As `events.dispatch_events`: the recording session's id where `actor_kind` is `session`. |
| `issued_at` | `DateTime64(3, 'UTC')` | When Dispatch recorded it. |
| `result_id` | `String` | The result's id, its receipt; a retraction names the result it withdraws. |
| `check_project` | `LowCardinality(String)` | The project of the check's issue: the event's project, as `events.issue_facts` keys it. |
| `check_issue` | `String` | The issue whose Verification document holds the check: the event's issue. With `check_project`, the end of the sort key, so that a history copy and a live copy of one result that name two check issues are two rows, as in `events.issue_facts`, and `FINAL` keeps the one it keeps there. |
| `check_id` | `String` | The check's block id. |
| `commit_sha` | `String` | The revision it checked. |
| `verdict` | `LowCardinality(String)` | `pass` or `fail`; empty for a retraction. |
| `role` | `LowCardinality(String)` | The role Dispatch stored for the recording session on the issue it was recorded on; empty for a person, for a session that holds none, and for a retraction. |
| `request_id` | `String` | The request the attempt answered (`events.issue_facts`' `result_request`); empty where the result names none, and for a retraction. |
| `attempt_id` | `String` | The attempt's id (`events.issue_facts`' `result_attempt`); empty where the result names no request, and for a retraction. |
| `ran` | `Nullable(Bool)` | False for an attempt that did not run (`events.issue_facts`' `result_ran`); NULL where the result does not say, and for a retraction. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.dispatch_events`. |
| `source_rank` | `UInt8` | As `events.issue_facts`: 1 live, 0 history. |
| `is_deleted` | `UInt8` | As `events.issue_facts`. |

### events.tree_fact_rows

The snapshots of the tree facts, which `events.tree_fact_rows_refresh` appends every minute, one snapshot a refresh, and which `events.issue_root_paths`, `events.first_starts` and `events.first_starts_public` read through their views of one snapshot. Sorted by the snapshot, then by project, issue and time. An issue that has a whole fact and whose project is the prefix of its key has one row for each interval of its tree; an issue that has a fact of status `in_progress`, and whose starting state is not `in_progress` from an event other than its `issue.created`, has one row more, with `started` true, its first start and an empty interval (`from_at` = `to_at` = 1970), which no `at` falls in. Each snapshot has one header row more, with the empty project and issue key. A snapshot is dropped about an hour after it is stored (TTL with `ttl_only_drop_parts`, one partition an hour). Only `legion_dispatch_reader` reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `snapshot_at` | `DateTime64(3, 'UTC')` | When the refresh that stored the snapshot started. |
| `snapshot_id` | `LowCardinality(String)` | That refresh's query ID, the same in each row of the snapshot. |
| `snapshot_rows` | `UInt64` | In the header row, the number of rows the snapshot holds, the header among them; 0 in every other row. A reader reads a snapshot only once it holds that many rows. |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `from_at` | `DateTime64(3, 'UTC')` | The start of the interval, included. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | The end of the interval, excluded; NULL for the issue's last interval, which has no end. |
| `parent` | `String` | The issue's parent in the interval, as `events.issue_roots` gives it, or empty. |
| `root` | `String` | The last issue of the walk in the interval, as `events.issue_roots` gives it. |
| `depth` | `UInt8` | The links of that walk, as `events.issue_roots` gives them. |
| `ancestors` | `Array(String)` | The issues the walk visits after the issue, in order, the last one the root; `events.issue_roots_public` cuts the walk at its first issue of a project not marked public. |
| `started` | `Bool` | True in the row of the issue's first start, false in its tree's rows and in the header. |
| `start_at` | `DateTime64(3, 'UTC')` | In the first start's row, as `events.first_starts.at`; 1970 otherwise. |
| `start_actor_kind` | `LowCardinality(String)` | In the first start's row, as `events.first_starts.actor_kind`; empty otherwise. |
| `start_actor_id` | `String` | In the first start's row, as `events.first_starts.actor_id`; empty otherwise. |

### events.pull_request_credit_events

Each credit of a pull request to an issue, one row for each `issue.pull_request_attribution_changed` event id (Dispatch writes one on each issue of a move), filled by `events.pull_request_credit_events_mv` from each insert into `events.dispatch_events`, and by `events.pull_request_credit_events_history_mv` from each insert into `events.dispatch_events_history`. Keyed by project, repository and number, so a read of a project's credits reads its credit events alone; its projection `by_pull_request` keeps them by repository and number too, so the insert of a GitHub delivery reads the credit events of the pull requests it names alone (`events.timeline_changes_github_mv`), however many the store holds. Its version is (`source_rank`, `is_deleted`), as in `events.issue_facts`; `events.pull_request_credit_events_superseded_mv` hides the history row of an event whose live copy credits another pull request or names another project, and `events.pull_request_credits` ranks each event's rows by the version. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project of the event. |
| `event_id` | `UInt64` | The Dispatch event's id. |
| `issued_at` | `DateTime64(3, 'UTC')` | When Dispatch wrote it. |
| `payload` | `String` | `EPHEMERAL`: the event's payload as an insert gives it; kept nowhere, and a read gives `''`. |
| `repo` | `LowCardinality(String)` | The pull request's repository, `owner/name` in lower case. |
| `number` | `UInt64` | The pull request's number. |
| `to_issue` | `String` | The issue it reaches; empty where it reaches none. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row. |
| `source_rank` | `UInt8` | As `events.issue_facts`: 1 live, 0 history. |
| `is_deleted` | `UInt8` | As `events.issue_facts`, from `events.pull_request_credit_events_superseded_mv`. |

### events.pull_request_credits

The issue each pull request is credited to: the issue its project's newest credit event names, each event read once, its live row before its history row and a deleted row before both (`source_rank`, `is_deleted`), and an event whose row is deleted counting for nothing. A pull request the newest event leaves with no issue of the project has no row. `issue_pull_requests` and `issue_events` read it. `legion_reader` does not read it. `events.issue_events_public` holds a copy of this definition for public projects: change both together.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `repo` | `LowCardinality(String)` | The pull request's repository, in lower case. |
| `number` | `UInt64` | Its number. |
| `issue_key` | `String` | The issue it is credited to. |

### events.project_default_assignees

Each change of a project's default assignee, one row for each `settings.project_default_assignee.updated` event id (a project event, which `events.issue_facts` does not hold), filled by `events.project_default_assignees_mv` from each insert into `events.dispatch_events`, and by `events.project_default_assignees_history_mv` from each insert into `events.dispatch_events_history`. A row per change, so `person_waits` reads every project's defaults from a few rows, each event once: its live row before its history row, and none where its row is deleted (`source_rank`, `is_deleted`; `events.project_default_assignees_superseded_mv` hides the history row of an event whose live copy names another project). `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `event_id` | `UInt64` | The Dispatch event's id. |
| `issued_at` | `DateTime64(3, 'UTC')` | When Dispatch wrote it. |
| `payload` | `String` | `EPHEMERAL`: the event's payload as an insert gives it; kept nowhere, and a read gives `''`. |
| `assignee` | `String` | The new default; empty where the project has none. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row. |
| `source_rank` | `UInt8` | As `events.issue_facts`: 1 live, 0 history. |
| `is_deleted` | `UInt8` | As `events.issue_facts`, from `events.project_default_assignees_superseded_mv`. |

### events.pull_request_facts

GitHub's deliveries that name a pull request, as the views read them, computed and kept nowhere (`ENGINE = Null`): `events.pull_request_facts_mv` passes each such insert into `events.github_deliveries`, and `events.pull_request_deliveries_mv` keeps the result. A read gives no row. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `fact_key` | `String` | As `events.github_deliveries`. |
| `repository` | `String` | As `events.github_deliveries`. |
| `number` | `UInt64` | As `events.github_deliveries`. |
| `kind` | `LowCardinality(String)` | As `events.github_deliveries`. |
| `action` | `LowCardinality(String)` | As `events.github_deliveries`. |
| `received_at` | `DateTime64(3, 'UTC')` | As `events.github_deliveries`: when the listener received it. |
| `payload` | `String` | `EPHEMERAL`: the delivery's payload as an insert gives it. |
| `event` | `LowCardinality(String)` | `opened`, `reviewed`, `queued`, `dequeued`, `merged` or `closed`; empty for any other delivery. |
| `detail` | `String` | A review's state, or GitHub's reason for a queue move. |
| `at` | `DateTime64(3, 'UTC')` | A review's `submitted_at`, a merge's `merged_at`, else `received_at`: GitHub does not move a pull request's `updated_at` when it enters or leaves the merge queue. |
| `state` | `String` | The payload's state. |
| `head_sha` | `String` | The normalized head SHA on a pull-request or PR-owned delivery; empty otherwise. |

### events.pull_request_deliveries

GitHub's deliveries of each pull request, one row per pull request once merged, filled by `events.pull_request_deliveries_mv` from each insert into `events.pull_request_facts`. Its rows grow with pull requests, not deliveries, so a join of an issue's pull requests to it reads a few bytes a pull request. Read it with `groupUniqArrayMerge(deliveries)` grouped by `repository` and `number`. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `LowCardinality(String)` | The pull request's repository. |
| `number` | `UInt64` | Its number. |
| `deliveries` | `AggregateFunction(groupUniqArray, Tuple(fact_key String, kind String, action String, received_at DateTime64(3, 'UTC'), event String, detail String, at DateTime64(3, 'UTC'), state String))` | The set of its deliveries, each with `events.pull_request_facts`' facts; a copy of a delivery adds nothing. |

### events.timeline_changes

The changes to the issues' timelines, a log in the order of time: one row for each issue an insert gave a new event, at the time of that insert, filled from each insert into `events.issue_facts` (a credit among them, which Dispatch writes on both issues of a move), `events.check_results` (the issue a result was recorded on, where Dispatch appended it on its check's issue), `events.dispatch_records`, `events.legion_state_events`, `events.legion_worker_events`, `events.pull_request_facts` (a delivery of a pull request credited to the issue, a late one too) `events.project_default_assignees` (every issue of the project with an ask, whose open ask can move to the new default) and the history load's rows of an unknown interval in `events.legion_state_events` (`events.timeline_changes_unknown_mv`: every issue of the interval's project that has a Dispatch event), and from the reconcile (see "Each issue's timeline"). Its sort key starts with the time, so the refresh reads only its rows from the refresh's mark on. A row is dropped after 30 days. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `changed_at` | `DateTime64(3, 'UTC')` | The store's time at the insert. |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `reconciled` | `UInt8` | 1 for a row the reconcile wrote again, which no later reconcile reads; 0 for a change. |

### events.issue_timeline_rows

Each issue's stage visits, segments, life, state spans and pull requests as `events.stage_visits`, `events.issue_intervals`, `events.issue_lives`, `events.issue_state_spans` and `events.issue_pull_requests` give them, stored one row per issue, for one issue's timeline (`events.issue_timeline`), the window views and `legion_reader`'s per-issue views. The refresh writes a stale issue's row again (see "Each issue's timeline"); read it with `FINAL`, which keeps the newest. `minutes`, `age_minutes` and the working minutes of an open visit are as at `computed_at`: a view that reads visits from here computes an open visit's age at the read, and `events.stage_visits_public` gives its working, idle and starting minutes as stored; the open segment runs to `computed_at`, and `events.issue_timeline` and a window view run it to the read. Each tuple holds its view's columns in the view's order, so a change of a view's columns changes this type in the same migration. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `visits` | `Array(Tuple(issue_type String, issue_done Bool, stage String, visit UInt16, vid String, started_at Nullable(DateTime64(3, 'UTC')), start_record String, ended_at Nullable(DateTime64(3, 'UTC')), end_record String, open UInt8, minutes Nullable(Float64), age_minutes Nullable(Float64), session String, sessions Array(String), model String, attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), step_id String, result String, returned_to Nullable(Int64), handoff_id String, handoff_phase String, handoff_at Nullable(DateTime64(3, 'UTC')), return_row String, return_number Nullable(UInt16), return_reason String, return_at Nullable(DateTime64(3, 'UTC')), returned_to_stage String, working_source String, working_minutes Nullable(Float64), idle_minutes Nullable(Float64), starting_minutes Nullable(Float64), wait_at Array(DateTime64(3, 'UTC')), waits_for Array(Array(String)), handoff_ids Array(String), checks Array(Tuple(at DateTime64(3, 'UTC'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool, request_id String, attempt_id String, ran Nullable(Bool))), next_check Tuple(state String, id String, at Nullable(DateTime64(3, 'UTC'))), public_next_check Tuple(state String, id String, at Nullable(DateTime64(3, 'UTC')))))` | Its visits, each with `events.stage_visits`' columns; a row an earlier release's refresh stored reads `wait_at`, `waits_for`, `handoff_ids`, `checks`, `next_check` and `public_next_check` empty, and a row stored before migration `20261227063000_check_attempt_request_fields` reads each check's `request_id`, `attempt_id` and `ran` as `''`, `''` and NULL, until the refresh computes its issue again. |
| `segments` | `Array(Tuple(issue_type String, position UInt32, from_at DateTime64(3, 'UTC'), to_at DateTime64(3, 'UTC'), minutes Float64, kind String, segment String, state String, person String, detail String, ref String, open UInt8))` | Its segments, each with `events.issue_intervals`' columns, in position order. |
| `life` | `Tuple(issue_type String, filed_at DateTime64(3, 'UTC'), done_at Nullable(DateTime64(3, 'UTC')))` | Its type, filing and last move to done while it is done, as `events.issue_lives` gives them: its `done_at` where a move set it (`done_count` above 0), NULL for a done starting state, which is no finish. The window views count finished issues by it, so an issue filed and done in one instant, which has no segment, is finished all the same. An issue the store holds no issue event of has `('', 1970-01-01 00:00:00.000, NULL)`. |
| `spans` | `Array(Tuple(field String, role String, step String, value String, started_at DateTime64(3, 'UTC'), ended_at Nullable(DateTime64(3, 'UTC'))))` | Its state spans, each with `events.issue_state_spans`' columns. Empty in a row stored before migration `20261223050000_stored_timeline_readers` until the refresh computes the issue again. |
| `pull_requests` | `Array(Tuple(repo String, number UInt64, opened_at Nullable(DateTime64(3, 'UTC')), reviewed_at Nullable(DateTime64(3, 'UTC')), approved_at Nullable(DateTime64(3, 'UTC')), queued_at Nullable(DateTime64(3, 'UTC')), merged_at Nullable(DateTime64(3, 'UTC')), closed_at Nullable(DateTime64(3, 'UTC')), code_owner_wait_s Nullable(Float64), queue_wait_s Nullable(Float64), awaiting_approval_since Nullable(DateTime64(3, 'UTC')), in_queue_since Nullable(DateTime64(3, 'UTC')), queue_removals UInt32, queue_stays Array(Tuple(DateTime64(3, 'UTC'), Nullable(DateTime64(3, 'UTC'))))))` | Its credited pull requests, each with `events.issue_pull_requests`' columns. Empty in a row stored before migration `20261223050000_stored_timeline_readers` until the refresh computes the issue again. |
| `segment_claims` | `Array(Tuple(from_at DateTime64(3, 'UTC'), to_at DateTime64(3, 'UTC'), rank UInt8))` | Its claims on its stage visits' time that the refresh reads with its other parts, each (from, to, rank): a stay in the merge queue (rank 2) and a closed design gate or the root's wait on a person's review of a spec version (rank 3), each to 2200-01-01 while open. CI's claims are its CI row's (`events.issue_ci_rows`' `ci_claims`). Empty in a row stored before migration `20261223060000_stored_ci_segments` until the refresh computes the issue again. |
| `through` | `Tuple(changed_at DateTime64(3, 'UTC'), project String, issue_key String)` | The refresh's mark after it computed them: a place in `events.timeline_changes`' order before which the refresh does not read a change again. The same in each row of one refresh; the next refresh reads the greatest, from the projection `through_max`. |
| `computed_at` | `DateTime64(3, 'UTC')` | When the refresh computed them. |

### events.issue_lives

The life of each issue whose events the store holds, one row each (LINUX-2194 R31): its type, its filing, each move of its status, its blocks and its assignee, and its last move to done. Every `issue.created`, `issue.updated` and `issue.closed` event carries the whole issue after its write, and `issue.claimed` and `issue.released` carry its status, so each history is a value's changes across those events in the order Dispatch wrote them (`issued_at`, then `event_id`). An issue done, opened again and done again keeps each move and counts as finished once, at its last move to done.

The first status the store holds of an issue is its starting state (migration `20261224013000_issue_lives_starting_state`, INFRA-979 row 9). It is a move into that status only where the event that carries it is the issue's `issue.created`. Where it is a later write, the store holds nothing of the issue before it, so it is no move: an issue filed and done before the store's window, whose first stored event is a later write of the whole issue (on 2026-12-19 two bulk writes of priority alone did this for 72 LINUX issues), has as `done_at` the earliest `closed_at` its whole events carry, and is no finish. `status_at` and `status_to` keep the starting state first, at the event that carries it, so a span of it starts there.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `title` | `String` | Its title at its newest whole event. |
| `issue_type` | `String` | The rest of its one `type:` label at its newest whole event; `unknown` with no such label or several. |
| `type_reason` | `String` | Why `issue_type` is `unknown` (`no type: label`, or `several type: labels: ...`); empty otherwise. |
| `labels` | `Array(String)` | Its labels at its newest whole event. |
| `filed_at` | `DateTime64(3, 'UTC')` | Its `created_at`, else its first event's time. |
| `status` | `String` | Its status now. |
| `status_at` | `Array(DateTime64(3, 'UTC'))` | The time of each change of its status, the first its starting state's first event. |
| `status_to` | `Array(String)` | The status after each change, in the order of `status_at`: the first its starting state, a move only where its event is the issue's `issue.created`. |
| `blocked_at` | `Array(DateTime64(3, 'UTC'))` | The time of each change of its `blocked_by` set. |
| `blocked_by` | `Array(Array(String))` | The set after each change, in the order of `blocked_at`; empty where nothing blocks it. |
| `assignee_at` | `Array(DateTime64(3, 'UTC'))` | The time of each change of its assignee. |
| `assignee_to` | `Array(String)` | The assignee after each change; empty for none. |
| `done_at` | `Nullable(DateTime64(3, 'UTC'))` | Its last move to done while it is done; while its status is a done starting state, the earliest `closed_at` its whole events carry, NULL where none does; NULL while it is not done. |
| `done_count` | `UInt16` | How many times it moved to done: a done starting state counts no move. |
| `closed_at` | `Nullable(DateTime64(3, 'UTC'))` | Its `closed_at` at its newest whole event. |
| `last_event_at` | `DateTime64(3, 'UTC')` | Its newest Dispatch event of any type. |

### events.issue_state_spans

Each span of a Legion daemon's state of an issue, from its state lane's `change` events: one row for each value of a field from the change that set it to the next change of the same field (of the same role, for a claim, and step, for a design gate), with no end while it stands. A design gate's span, of any step, also ends at the next `designGate` change that names no step, and at the next move of the phase to `done`, whichever comes first (migration `20261222150106_design_gate_stepless`): a daemon from cybermonklabs/legion#11628 on writes the gate with no step (a `closed` when the owner starts the work before the person's approval, then an `open` at the approval; or one `open` at the work start where the approval came first), so a step's `closed` that an older daemon wrote ends there and does not run on past the issue's done. Changes are ordered by their transaction's commit time, then store, sequence and place in the event. A value of none (a NULL slot, a claim of no state) is no span. A span runs through an unknown interval of the issue's project (`events.state_unknown_intervals`) as the state lane and the history load give it: an interval changes only the time it covers, and `events.issue_intervals`, where time is counted, reads that time as `unknown`.

The view works out each issue's spans in memory that grows with the issue's changes, not with their square (`20261222201500_issue_state_spans_linear`): it sorts the issue's starts by field, the role a claim's end is matched by, step and order, so the start that ends a span is its neighbour; it finds a design gate's other end, the next designGate change that names no step or the next move to done, by filling those starts' times backwards; and it carries the last phase and step role forward over the phase changes. Before that migration it searched every later start for each start, and LINUX-3996's 7,825 claim changes took the refresh of `events.issue_timeline_rows` past its definer's 2,000,000,000 bytes on 2026-12-22.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `field` | `String` | `phase`, `slot`, `claim`, `designGate` or `waitingOn`. |
| `role` | `String` | For a phase, the role that works it: `admitted` and `accepting` the architect, `planning` the planner, `implementing` and `retro` the implementer, `testing` the tester, `reviewing` the reviewer, `merging` the merger, `step` its `stepRole`; empty for a phase no role works. For a claim, the claim's role. |
| `step` | `String` | A design gate's step (`spec`, `criteria`), empty for a `designGate` change that names no step; empty for every other field. |
| `value` | `String` | The phase; `held` for a slot; the claim's state; the gate's answer (`open`, `closed`); the kind of a person's wait (`ask`, `gate`). |
| `started_at` | `DateTime64(3, 'UTC')` | The commit time of the change that set it. |
| `ended_at` | `Nullable(DateTime64(3, 'UTC'))` | The commit time of the next change of the field, or for a design gate the first of the ends above; NULL while it stands. |

### events.state_unknown_intervals

The intervals of a project whose daemon state no source holds, one row each, filled by `events.state_unknown_intervals_mv` from the history load's rows of kind `unknown` in `events.legion_state_events` (deployment `fill`, no issue; INFRA-979 plan row 17, LINUX-2194 plan `e4-fill-observations`), and read with `FINAL`, which folds a row the load wrote again. A read of one issue's segments joins this table of a few rows, not the state lane's. The migration copies the rows stored before it, and marks every issue of their projects changed in `events.timeline_changes`; a mark is not proof that the stored timeline computed them again. A hole runs from the project's last state message before a whole read of its daemon to that read; the boundary (`cut`) runs from the project's newest row loaded from `legion_observations` to the commit time of the oldest state message the store holds for the project. `events.issue_intervals` reads each interval as `unknown` for every issue of the project, for the time it covers alone; `events.issue_state_spans` and `events.stage_visits` run through it. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `state_id` | `String` | `observations`, the load's store. |
| `run` | `String` | `hole` for a hole found from `legion_reads`, `known` for a hole a record names that the load is given, `cut` for the boundary. |
| `seq` | `UInt64` | A found hole's whole read (`legion_reads.id`), a known hole's line in the load's input, 1 for the boundary. |
| `from_at` | `DateTime64(3, 'UTC')` | The interval's start. |
| `until_at` | `DateTime64(3, 'UTC')` | Its end. |
| `cause` | `String` | `hole` (found or known) or `cut`. |

### events.issue_pull_requests

Each pull request credited to an issue (`events.pull_request_credits`), with the waits no agent controls (LINUX-2194 R32: a code owner's approval and the merge queue). Every credit is a row, whether or not the store holds a delivery of the pull request (INFRA-979 R62; migration `20261222061837_issue_pull_requests_every_credit`): one with no delivery the rules read, such as a pull request GitHub last sent before the store took deliveries, has every time and wait NULL, `queue_removals` 0 and `queue_stays` empty. Its events are GitHub's deliveries of it (`events.pull_request_deliveries`), each kept once by its fact key: its opening, each submitted review, each entry into the merge queue (`enqueued`) and exit (`dequeued`), and its close. A review is dated by its `submitted_at`, a merge by its `merged_at`, and every other delivery by its earliest delivery time: GitHub leaves `updated_at` as it is when a pull request enters or leaves the queue. A `dequeued` with GitHub's reason `MERGE`, or delivered within a second before the merge, is the merge leaving the queue.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue the pull request is credited to. |
| `repo` | `LowCardinality(String)` | Its repository, `owner/name` in lower case. |
| `number` | `UInt64` | Its number. |
| `opened_at` | `Nullable(DateTime64(3, 'UTC'))` | Its first opening; NULL where the store holds none. |
| `reviewed_at` | `Nullable(DateTime64(3, 'UTC'))` | The start of the code owner's wait: the last review before the approval that let it into the queue that neither approves nor is dismissed or pending (a reviewer agent posts its review as commented). |
| `approved_at` | `Nullable(DateTime64(3, 'UTC'))` | The last approval before its last entry into the queue and its merge. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | Its last entry into the queue before its merge. |
| `merged_at` | `Nullable(DateTime64(3, 'UTC'))` | Its merge. |
| `closed_at` | `Nullable(DateTime64(3, 'UTC'))` | Its close with no merge. |
| `code_owner_wait_s` | `Nullable(Float64)` | Seconds from `reviewed_at` to `approved_at`. |
| `queue_wait_s` | `Nullable(Float64)` | Seconds from `queued_at` to `merged_at`. |
| `awaiting_approval_since` | `Nullable(DateTime64(3, 'UTC'))` | `reviewed_at` while it waits for an approval, open and unmerged. |
| `in_queue_since` | `Nullable(DateTime64(3, 'UTC'))` | Its entry into the queue while it stays there, open and unmerged. |
| `queue_removals` | `UInt32` | Its exits from the queue other than the merge's. |
| `queue_stays` | `Array(Tuple(DateTime64(3, 'UTC'), Nullable(DateTime64(3, 'UTC'))))` | Each stay in the queue, from an entry to the next exit, merge or close; NULL end while it stays. |

### events.person_waits

Each stretch an open ask of an issue waited on one person, a question or an approval request alike (LINUX-2194 R16 and R26, waits on a person). An ask is open from the event that leaves its state `open` to its next event whose state is not, with no end while it stays open. Every `ask.*` event carries the ask after its write. The person is its explicit recipient (`asked_of`) while one is named, else the issue's assignee then, else the project's default assignee then (`settings.project_default_assignee.updated`), else `unknown`, Dispatch's own three steps; each stretch is cut where the person changes.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `ask_id` | `String` | The ask. |
| `ask_kind` | `String` | Its kind at its newest event. |
| `person` | `String` | Whom it waited on in this stretch, or `unknown`. |
| `from_at` | `DateTime64(3, 'UTC')` | The stretch's start. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | Its end; NULL while the ask stays open on this person. |
| `minutes` | `Float64` | Its length, to now while it is open. |
| `open` | `UInt8` | 1 while the stretch runs. |

### events.stage_visits

Each stage visit of each issue, whoever launched it (LINUX-2194 R16, check `c-stage-visits`; R32's open visits): one visit of one stage, from the issue's records, never a transcript. A visit starts at a `Stage started: <stage> <launch>` comment (ended by the first `Stage ended: <launch>, exit <code>` of that launch, where the code may be empty, as the launcher writes it for an empty exit file), a Legion step run (`step.recorded`, newest write of each record; a merge run is the merger's, a retro run no visit), or a Legion phase a role works (from the moment it first holds a slot in it) where no step record of the issue defines its steps; an issue with step records takes only its `admitted` phase from the phases. A step run and a `Stage started` launch of the same stage and session whose times overlap are one visit: each step run, in start order, takes the first such launch that no earlier step run took, and the visit has the step run's start, the later of the two ends, the launch's name, exit code and model (the step run's model where the launch names none), the launch's `-r<n>` as its attempt where it has one, else the step run's, and the step run's result and return. A launch's later `Stage ended` comments, before its next start, are records of its visit, which a return's `Record:` line can name. A hand-off joins the newest visit of its stage that has started and has not ended by a record of its own, of the hand-off's session where both name one, and the visit ends at the last of its own end and its hand-offs that name no wait. A hand-off that names what it waits for (`events.issue_facts`' `waits_for`, from the hand-off body's `waits_for`) is a wait inside the visit it joins, never its end: the visit stays open with its waits (`wait_at`, `waits_for`) until its own end or a hand-off that names no wait. A hand-off that joins no visit and names no wait is a visit of its own, which it ends; one that names a wait makes a visit of its session and stage that stays open, which the session's next hand-offs of that stage that join no visit join, each one that names a wait as another wait, until the first that names none ends it. Such a visit starts at the session's launch on the worker lane, else the session's first record on the issue, for the session's first visit, and at the session's first prompt that was not refused after its previous visit for a later one; with none, its start is missing (`start_record` `missing`) and its length NULL, never 0, and it takes its place among the issue's visits at its end, else at its first wait. A hand-off whose event Dispatch wrote before it carried `waits_for` names no wait, so it ends its visit. A `Return <n>: <row>` comment ends no visit: it marks the visit whose record its `Record:` line names, else the newest visit ended before it. A visit spans an unknown interval of the issue's project (`events.state_unknown_intervals`) as its records give it, and its `minutes` and working minutes count the interval's time too: `events.issue_intervals` is where an issue's time is counted, and a stage visit's hours inside an unknown interval read `unknown` there.

**A late post of a launch** (migration `20261227063300_stage_visits_phase_session_end`). When the launcher's own post of a `Stage started` comment fails, `tools/vm/farm-runner.py` posts it later with the launch's time on a `Launched at:` line and the last line `Posted by tools/vm/farm-runner.py: the launcher started this stage and its own post of this comment failed.` Such a recovery post starts its launch at the earlier of its `Launched at:` time and its post, where that line is one RFC 3339 UTC time (`2026-12-20T22:47:33Z`, with optional fractional seconds); any other comment, and a recovery post whose line is absent or holds anything else, starts at its post. The comment stays as Dispatch wrote it. Two `Stage started` comments of one launch and one session are one launch posted twice: the first of them, by that start, makes the launch, and the other is neither a launch nor any launch's next start, so it cuts no other session's records of the launch. `TestARecoveredLaunchStartsAtItsLaunch` holds each case, and `TestADuplicateLaunchPostCannotBeAnotherSessionsNextStart` the other session's records.

**A session's earlier visit** (migration `20261227063300_stage_visits_phase_session_end`). The visit before a session's hand-off that joined no visit is the latest visit that holds the session and ended before that hand-off: one whose own session it is, or whose `sessions` hold it because a hand-off of the session joined it, as a phase visit's do. A visit that names a session is joined only by that session's hand-offs, so this differs from the visit's own session only for a visit with none, a phase visit. `TestAPhaseVisitIsTheEarlierVisitOfTheSessionsInIt` holds it.

Every check run has its stage record (INFRA-979 plan row 73, migration `20261222150341_check_attempts`). A result a session records against a check (`dispatch result`: Dispatch's `result.recorded`, read from `events.check_results` on the issue it was recorded on) is a record of the visit it was recorded in, and ends none: it joins the newest visit that has started and has not ended when it is recorded, of its role and of its session or of none, where it names a role (Dispatch stores the role the recording session holds on the issue), and of its own session where it names none (a person's, or a session's that holds no role or whose credential does not prove it). The results that join no visit are check runs: those of one session, role, revision (`commit_sha`) and check project (the check's issue key's prefix before the `-`) are a visit of their own, `vid` `check/<the first result's id>`, `stage` the role (`check` where they name none), start missing (a result says when a check ended, not when it started), ended at the last of them (`end_record` `check`), and numbered among the check runs of its stage and check project. A check run holds no time: it has no length in `stage_stats`, and `issue_intervals` does not read it, so no segment, its gaps' labels included, depends on one. No return marks it, and it is no visit's next visit, so it moves no return. So a merger's checks after its step, a farm or devbox session's, and a person's appear as visits, where before this migration no record of them did. Each visit lists its results in `checks` and every hand-off that joined it in `handoff_ids`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `issue_type` | `String` | As `events.issue_lives`; empty where the store holds no issue event of the issue. |
| `issue_done` | `Bool` | True while the issue is done (`events.issue_lives`' `status`); an open visit of a done issue is no stuck work. |
| `stage` | `String` | The stage: the role that works it. |
| `visit` | `UInt16` | Its number among the issue's visits of the stage, from 1, in start order; a check run's among the issue's check runs of the stage and of its check's project. |
| `vid` | `String` | The record that starts it: `comment/<id>`, `step/<id>`, `phase/<phase>/<entry time>`, `handoff/<id>` or `check/<result id>`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | Its start; NULL where it is missing. |
| `start_record` | `String` | `stage_started`, `step`, `phase`, `launch`, `first_record`, `prompt` or `missing` (a check run's start is always missing). |
| `ended_at` | `Nullable(DateTime64(3, 'UTC'))` | Its end; NULL while it is open. |
| `end_record` | `String` | `stage_ended`, `step`, `phase`, `handoff` or `check` (a check run's last result); empty while it is open. |
| `open` | `UInt8` | 1 while no record has ended it. |
| `minutes` | `Nullable(Float64)` | Its length; NULL while it is open or its start is missing. |
| `age_minutes` | `Nullable(Float64)` | Its age now while it is open; NULL once it ends. |
| `session` | `String` | The session its starting record names. |
| `sessions` | `Array(String)` | Every session its records name, its hand-offs' among them. |
| `model` | `String` | The model its starting record or its session's launch names. |
| `attempt` | `Nullable(UInt8)` | A step run's attempt, or the n of a farm launch's `-r<n>`; NULL where no record gives one (a phase, a hand-off, a launch with no `-r`). |
| `slug` | `String` | A farm stage's launch name, a step run's too where a launch overlaps it. |
| `exit_code` | `Nullable(Int32)` | A farm stage's exit code; NULL where its `Stage ended` gives no number. |
| `step_id` | `String` | A step run's record id. |
| `result` | `String` | A step run's result. |
| `returned_to` | `Nullable(Int64)` | A step run's `returned_to`. |
| `handoff_id` | `String` | The newest hand-off that joined it and named no wait: the one that ended it, where a hand-off did. |
| `handoff_phase` | `String` | That hand-off's phase. |
| `handoff_at` | `Nullable(DateTime64(3, 'UTC'))` | That hand-off's time. |
| `return_row` | `String` | The row of the return that sent it back: a `Return` comment's row, `step` for a step run that failed or stopped with a `returned_to`, `phase` for a phase followed by an earlier one; empty for none. |
| `return_number` | `Nullable(UInt16)` | The `Return` comment's number. |
| `return_reason` | `String` | The `Return` comment's text after its first two paragraphs. |
| `return_at` | `Nullable(DateTime64(3, 'UTC'))` | The `Return` comment's time. |
| `returned_to_stage` | `String` | The stage of the issue's next visit, where it was sent back. |
| `working_source` | `String` | `claim` where one of the role's claim states on the state lane overlaps the visit; `none` otherwise. |
| `working_minutes` | `Nullable(Float64)` | The minutes of it the role's claim stood `working` (a turn or a compaction in flight); NULL where `working_source` is `none`. |
| `idle_minutes` | `Nullable(Float64)` | The minutes the claim stood `registered`, `ready` or `idle`; NULL where `working_source` is `none`. |
| `starting_minutes` | `Nullable(Float64)` | The minutes the claim stood `queued`, `launch_uncertain`, `launching` or `shim_connected`; NULL where `working_source` is `none`. |
| `wait_at` | `Array(DateTime64(3, 'UTC'))` | The time of each hand-off of the visit that names what it waits for, oldest first; empty for none. An open visit with a wait is waiting on what it names, not stuck. |
| `waits_for` | `Array(Array(String))` | What each of those hand-offs waits for (its sorted list), in the order of `wait_at`. |
| `handoff_ids` | `Array(String)` | Every hand-off that joined it, oldest first: so each hand-off of the issue is in one visit's list. |
| `checks` | `Array(Tuple(at DateTime64(3, 'UTC'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool, request_id String, attempt_id String, ran Nullable(Bool)))` | Each result recorded in it, oldest first: when it was recorded (`at`), the result's id (`id`, its receipt), the role and session it was recorded by (`stage`, empty for none; `session`, empty for a person or a daemon), the check it answers (`check_issue`, the issue whose Verification document holds it, and `check`, its block id), the revision it checked (`commit`), its `verdict` (`pass` or `fail`), whether a later `result.retracted` withdrew it, the request the attempt answered (`request_id`, `step/<Legion step record id>` or `delivery/<delivery id>`), the attempt's id (`attempt_id`, `<request id>/<check issue>/<check block id>/<n>`, which Dispatch numbers when it records the result) and whether the check ran (`ran`: false for an attempt that did not run, whose verdict is fail). `request_id` and `attempt_id` are empty and `ran` NULL where the result names none of them, as every result recorded before Dispatch took them. The visit's own `step_id` and `attempt` (a Legion step), else its `vid`, are the visit the results were recorded in. |
| `next_check` | `Tuple(state String, id String, at Nullable(DateTime64(3, 'UTC')))` | The next comparable check attempt after the visit: of the issue's results, the first recorded after the visit ended that answers a check the visit holds a result of (same `check_issue` and `check`) at that result's revision (same `commit`: a result names its revision, which is the head it was recorded at, and not its pull request, so the same revision is the same pull request's same head). `state` is `linked`, with `id` (the attempt's `attempt_id` where its result carries one, else its result id) and `at`; `none` (no comparable attempt yet); `ambiguous` (two or more at the first such time); `no_head` (the visit holds no result naming a revision, so no head is known); or `open` (the visit has not ended). A return is a mark on a finished visit, so a returned visit links as any other. CI runs are not candidates here. |
| `public_next_check` | `Tuple(state String, id String, at Nullable(DateTime64(3, 'UTC')))` | `next_check` as if no result of a check of a project not marked public existed: from the visit's and the issue's other results of public projects' checks alone. `events.stage_visits_public` gives it as its `next_check`. |

### events.stage_visit_lists

Each issue's visits, in their order, and each visit's number among them: the steps of `events.stage_visits` below its claimed minutes, returns and next checks, as a view of their own since migration `20261230200058_stage_visit_lists`. `events.stage_visits` reads its visits from it, and `events.issue_intervals` its visits' stages, numbers, starts and ends. `legion_dispatch_reader` reads it; `legion_reader` does not, and reads the visits through `events.stage_visits_public`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `issue_type` | `String` | As `events.stage_visits`. |
| `issue_done` | `Bool` | As `events.stage_visits`. |
| `claims` | `Array(Tuple(role String, state String, started_at DateTime64(3, 'UTC'), ended_at Nullable(DateTime64(3, 'UTC'))))` | The issue's claim states, which `events.stage_visits` splits each visit's minutes by. |
| `comment_list` | `Array(Tuple(at DateTime64(3, 'UTC'), id String, kind String, stage String, launch String, session String, model String, exit String, ret_number UInt16, ret_row String, record_comment String, record_handoff String, ret_reason String))` | The issue's stage comments and returns, which `events.stage_visits` marks returns from. |
| `visits` | `Array(Tuple(vid String, stage String, start_record String, started_at Nullable(DateTime64(3, 'UTC')), ended_at Nullable(DateTime64(3, 'UTC')), end_record String, session String, sessions Array(String), model String, attempt Nullable(UInt8), slug String, exit_code Nullable(Int32), comment_ids Array(String), step_id String, result String, returned_to Nullable(Int64), handoff_id String, handoff_phase String, handoff_at Nullable(DateTime64(3, 'UTC')), handoff_ids Array(String), wait_at Array(DateTime64(3, 'UTC')), waits_for Array(Array(String)), checks Array(Tuple(at DateTime64(3, 'UTC'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool, request_id String, attempt_id String, ran Nullable(Bool)))))` | The issue's visits in start order (a visit with no start at its end, else at its first wait), each with its records, hand-offs, waits and the check results that joined it, and its check runs: one element for each row of `events.stage_visits`. |
| `numbers` | `Array(UInt32)` | Each visit's number, as `events.stage_visits`' `visit`. |
| `as_of` | `DateTime64(3, 'UTC')` | The query's timestamp for checks on open visits and for the open visits' age and claim times in `events.stage_visits`. |

### events.issue_intervals

Each issue's open time, from its filing to its last move to done or to now, cut into consecutive segments of its work with no overlap: the timeline that fills the issue's open hours (LINUX-2194 R16, R26). A moment takes the first of these that covers it: (1) a stage visit with a start (`stage`); (2) an open ask (`on a person`, with the person); (3) a Legion phase no role works (`on a person` for `awaiting_person` with no ask, such as a spec version a person has not reviewed; `awaiting_children`, `held`, `verifying`); (4) a closed design gate (`design gate`); (5) the status `triage`, `icebox` or `backlog` (`not ready`), or done before a reopen (`done`); (6) a non-empty `blocked_by` (`blocked by another issue`); (7) a worked phase holding a slot before its visit starts (`new session`); (8) a worked phase with no slot (`slot`; `waiting to start` where the state lane gives no slot); (9) a credited pull request in the merge queue (`merge queue`); (10) its wait for the code owner's approval (`code owner approval`). Ahead of all of them, a moment of an unknown interval of the issue's project (`events.state_unknown_intervals`) takes kind and segment `unknown`, detail its cause, whatever else covers it, a stage visit included: an interval changes only the time it covers, so a stage visit's or a wait's time inside it reads `unknown` and every moment outside it reads as without the interval. A moment none covers is a gap: `before first stage`, `handover`, `merge` (a gap in which a credited pull request merged), `to done`, `after last stage` (an open issue after its last visit) or `no stage` (an issue with no visit). Neighbouring moments of one label are one row. The view reads no check run (a visit of `events.stage_visits` whose `vid` is `check/...`; migration `20261222150341_check_attempts`): a check run holds no time, and one made of a private project's results, which `stage_visits_public` leaves out, would otherwise turn a public issue's `no stage` into `before first stage` here, in `issue_intervals_public`, and in the stored segments the public window views read.

The view takes each moment's claim state from one sort of the issue's claim states and moments together, and pairs each cut and label with its neighbour, so its memory grows with the issue's claim states, not with their square (`20261222201500_issue_state_spans_linear`). It still reads all the issue's claims at each moment to find the claims that cover it, and all its stage visits at each moment between visits, so its memory grows with the moments times the claims and visits: small for an issue of few visits, such as LINUX-3996's 10 phases beside its 7,825 claim changes.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `issue_type` | `String` | As `events.issue_lives`. |
| `position` | `UInt32` | The segment's place in the issue's timeline, from 1. |
| `from_at` | `DateTime64(3, 'UTC')` | Its start. |
| `to_at` | `DateTime64(3, 'UTC')` | Its end: the next segment's start, the issue's `done_at` (`events.issue_lives`; the first event of a done starting state that has none), or now. |
| `minutes` | `Float64` | Its length. |
| `kind` | `String` | `stage`, `wait`, or `unknown` for an unknown interval. |
| `segment` | `String` | The stage, or the wait or gap named above. |
| `state` | `String` | In a stage, the role's claim state then where the state lane gives one; empty otherwise. |
| `person` | `String` | In an ask's wait, the person it waits on. |
| `detail` | `String` | The visit number of a stage, the status, the blocking issues, a gate's step (empty for a gate of no step), an ask's kind, a worked phase's role, or an unknown interval's cause (`hole`, `cut`). |
| `ref` | `String` | The record: a visit's `vid`, `ask/<id>`, `phase/<phase>`, `gate/<step>` (`gate` for a gate of no step), `status`, `blocked_by`, `pr/<repo>#<number>` or `unknown/<cause>`; empty for a gap. |
| `open` | `UInt8` | 1 for the segment that runs to now while the issue is open. |

### events.issue_timeline

One issue's timeline of work from its stored row (`events.issue_timeline_rows`): its segments as `events.issue_intervals` gave them when the refresh computed them, read by key in milliseconds. This is INFRA-979 R6's one issue's timeline, in under 1 s. The open segment runs to now at the read, its minutes with it. Filter by `project` and `issue_key`. Its segments are as far behind the issue's newest change as "Each issue's timeline" says; an issue no refresh has stored yet has no row.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_intervals`. |
| `issue_key` | `String` | As `events.issue_intervals`. |
| `issue_type` | `String` | As `events.issue_intervals`. |
| `position` | `UInt32` | As `events.issue_intervals`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_intervals`. |
| `to_at` | `DateTime64(3, 'UTC')` | As `events.issue_intervals`; for the open segment, now at the read. |
| `minutes` | `Float64` | As `events.issue_intervals`; for the open segment, to now at the read. |
| `kind` | `String` | As `events.issue_intervals`. |
| `segment` | `String` | As `events.issue_intervals`. |
| `state` | `String` | As `events.issue_intervals`. |
| `person` | `String` | As `events.issue_intervals`. |
| `detail` | `String` | As `events.issue_intervals`. |
| `ref` | `String` | As `events.issue_intervals`. |
| `open` | `UInt8` | As `events.issue_intervals`. |
| `computed_at` | `DateTime64(3, 'UTC')` | When the refresh computed the issue's segments. |

### events.issue_events

Every stored event of each issue, one row each (the event rows of INFRA-979 R5's timeline): Dispatch's events of the issue (`events.issue_facts`) and its Legion records, the daemon's state and worker events of the issue, and GitHub's deliveries of the pull requests credited to it (`events.pull_request_credits`, `events.pull_request_deliveries`), each at its earliest delivery. Order them by `at`, then `source` and `ref`. `events.issue_events_public` holds a copy of this definition for public projects: change both together. `TestThePublicViewOfIssueEventsReturnsItsPublicRowsAlone` compares the rows of the two.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `at` | `DateTime64(3, 'UTC')` | Dispatch's `issued_at`, the daemon's commit time, or GitHub's delivery time. |
| `source` | `String` | `dispatch`, `record`, `state`, `worker` or `github`. |
| `kind` | `String` | The Dispatch event type, the daemon's event kind, or GitHub's `<kind>.<action>`. |
| `actor_kind` | `String` | Dispatch's actor kind; `daemon` for the daemon's events; `github` for GitHub's. |
| `actor_id` | `String` | Dispatch's actor id, or the daemon's deployment. |
| `session` | `String` | The session that wrote it or that it concerns, where it names one. |
| `role` | `String` | The role a record or a worker event names. |
| `repository` | `String` | A GitHub delivery's repository; empty otherwise. |
| `ref` | `String` | The event's owner id: Dispatch's event id, the daemon's `<store>:<run>:<seq>` or `<run>:<outbox key>:<place>`, GitHub's fact key. |
| `detail` | `String` | A short reading: a comment's first line, an issue event's status, a hand-off's phase, an ask's state, a record's kind, role and result, a state change's fields and new values, a launch's start and model, a prompt's reason, a send's outcome, a pull request's number and its state. |

### events.issues_finished

A parameterized view (`issues`, `since`, `until`) over the stored rows (`events.issue_timeline_rows`), so as far behind as "Each issue's timeline" says: one project's issues finished in the window, by issue type, for each UTC day and each week (Monday to Sunday) of their last move to done (LINUX-2194 R32, how fast; R31, counted once). An issue's filing and last move to done are its stored row's `life` (`events.issue_lives`' `filed_at` and `done_at`, where a move set it), so an issue filed and done in one instant counts, with 0 hours, and an issue whose status is a done starting state counts in no window. The percentiles are linear between the two nearest values (`quantileExactInclusive`, a spreadsheet's `PERCENTILE.INC`).

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `issue_type` | `String` | As `events.issue_lives`. |
| `period` | `String` | `day` or `week`. |
| `period_start` | `Date` | The day, or the week's Monday. |
| `finished` | `UInt64` | The issues whose last move to done fell in it. |
| `p50_hours` | `Float64` | Their median hours from filing to that move. |
| `p90_hours` | `Float64` | Their 90th percentile hours. |

### events.stage_stats

A parameterized view (`issues`, `since`, `until`) over the stored rows (`events.issue_timeline_rows`), so as far behind as "Each issue's timeline" says: where one project's issue time went in the window, by issue type, for each stage and each wait of `events.issue_intervals` (LINUX-2194 R32, where the time goes and what to change).

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `issue_type` | `String` | As `events.issue_lives`. |
| `kind` | `String` | `stage`, `wait`, or `unknown` for an unknown interval. |
| `segment` | `String` | As `events.issue_intervals`. |
| `ended` | `UInt64` | For a stage, its visits that ended in the window (`events.stage_visits`); for a wait, its segments that ended in the window. |
| `p50_minutes` | `Nullable(Float64)` | The median whole length of those, linear between the two nearest; NULL where none ended. |
| `p90_minutes` | `Nullable(Float64)` | Their 90th percentile length; NULL where none ended. |
| `hours` | `Nullable(Float64)` | The time of the type's issues in the segment inside the window, each moment once, a segment open now to now. |
| `share` | `Nullable(Float64)` | `hours` over the type's hours of every segment, so a type's shares add to 1. |

### events.issue_type_summaries

A parameterized view (`issues`, `since`, `until`) over the stored rows, so as far behind as "Each issue's timeline" says: one row for each issue type of one project (LINUX-2194 R32's summary row).

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `issue_type` | `String` | As `events.issue_lives`. |
| `finished` | `UInt64` | Its issues whose last move to done fell in the window. |
| `finished_last_7_days` | `UInt64` | Of those, the ones in the 7 days before `until`. |
| `p50_hours_to_finish` | `Nullable(Float64)` | The median hours from filing to done of those finished in the window; NULL where none finished. |
| `p90_hours_to_finish` | `Nullable(Float64)` | Their 90th percentile; NULL where none finished. |
| `open_visits` | `UInt64` | Its open stage visits now that have a start and no wait (`events.stage_visits`' `wait_at` empty), of issues not done: an open visit of a done issue is no stuck work, nor is a visit that waits. |
| `oldest_open_visit_minutes` | `Nullable(Float64)` | The oldest one's age at the read; NULL where none is open. |
| `open_visit_minutes` | `Array(Float64)` | Every such open visit's age at the read, oldest first. |
| `largest_segment` | `Nullable(String)` | The stage or wait (`<kind> <segment>`) with the largest `share` in `events.stage_stats`. |
| `largest_share` | `Nullable(Float64)` | That share; NULL where the window holds no time. |
| `waiting_visits` | `UInt64` | Its open stage visits now that wait (a hand-off of the visit named a wait), of issues not done, with a start or not. |

### events.issue_lives_public

`events.issue_lives`' rows of projects marked public. `legion_reader` reads the issues' lives here.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_lives`. |
| `issue_key` | `String` | As `events.issue_lives`. |
| `title` | `String` | As `events.issue_lives`. |
| `issue_type` | `String` | As `events.issue_lives`. |
| `type_reason` | `String` | As `events.issue_lives`. |
| `labels` | `Array(String)` | As `events.issue_lives`. |
| `filed_at` | `DateTime64(3, 'UTC')` | As `events.issue_lives`. |
| `status` | `String` | As `events.issue_lives`. |
| `status_at` | `Array(DateTime64(3, 'UTC'))` | As `events.issue_lives`. |
| `status_to` | `Array(String)` | As `events.issue_lives`. |
| `blocked_at` | `Array(DateTime64(3, 'UTC'))` | As `events.issue_lives`. |
| `blocked_by` | `Array(Array(String))` | As `events.issue_lives`. |
| `assignee_at` | `Array(DateTime64(3, 'UTC'))` | As `events.issue_lives`. |
| `assignee_to` | `Array(String)` | As `events.issue_lives`. |
| `done_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_lives`. |
| `done_count` | `UInt16` | As `events.issue_lives`. |
| `closed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_lives`. |
| `last_event_at` | `DateTime64(3, 'UTC')` | As `events.issue_lives`. |

### events.issue_state_spans_public

`events.issue_state_spans`' rows of projects marked public, read from each issue's stored row (`events.issue_timeline_rows`' `spans`), so they are as far behind the issue's newest change as `events.issue_timeline` is ("Each issue's timeline" says why).

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_state_spans`. |
| `issue_key` | `String` | As `events.issue_state_spans`. |
| `field` | `String` | As `events.issue_state_spans`. |
| `role` | `String` | As `events.issue_state_spans`. |
| `step` | `String` | As `events.issue_state_spans`. |
| `value` | `String` | As `events.issue_state_spans`. |
| `started_at` | `DateTime64(3, 'UTC')` | As `events.issue_state_spans`. |
| `ended_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_state_spans`. |

### events.issue_pull_requests_public

`events.issue_pull_requests`' rows of projects marked public, less a pull request of a repository in `events.private_repositories`, and none at all until Dispatch's first visibility snapshot, whose repositories alone say which are private. The rows are read from each issue's stored row (`events.issue_timeline_rows`' `pull_requests`), so they are as far behind the issue's newest change as `events.issue_timeline` is ("Each issue's timeline" says why); the rule on repositories applies at the read.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_pull_requests`. |
| `issue_key` | `String` | As `events.issue_pull_requests`. |
| `repo` | `LowCardinality(String)` | As `events.issue_pull_requests`. |
| `number` | `UInt64` | As `events.issue_pull_requests`. |
| `opened_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_pull_requests`. |
| `reviewed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_pull_requests`. |
| `approved_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_pull_requests`. |
| `queued_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_pull_requests`. |
| `merged_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_pull_requests`. |
| `closed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_pull_requests`. |
| `code_owner_wait_s` | `Nullable(Float64)` | As `events.issue_pull_requests`. |
| `queue_wait_s` | `Nullable(Float64)` | As `events.issue_pull_requests`. |
| `awaiting_approval_since` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_pull_requests`. |
| `in_queue_since` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_pull_requests`. |
| `queue_removals` | `UInt32` | As `events.issue_pull_requests`. |
| `queue_stays` | `Array(Tuple(DateTime64(3, 'UTC'), Nullable(DateTime64(3, 'UTC'))))` | As `events.issue_pull_requests`. |

### events.person_waits_public

`events.person_waits`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.person_waits`. |
| `issue_key` | `String` | As `events.person_waits`. |
| `ask_id` | `String` | As `events.person_waits`. |
| `ask_kind` | `String` | As `events.person_waits`. |
| `person` | `String` | As `events.person_waits`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.person_waits`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.person_waits`. |
| `minutes` | `Float64` | As `events.person_waits`. |
| `open` | `UInt8` | As `events.person_waits`. |

### events.stage_visits_public

`events.stage_visits`' rows of projects marked public, read from each issue's stored row (`events.issue_timeline_rows`' `visits`), so they are as far behind the issue's newest change as `events.issue_timeline` is ("Each issue's timeline" says why). An open visit's `age_minutes` runs to the read; its `working_minutes`, `idle_minutes` and `starting_minutes` are as at the refresh's `computed_at`. A result recorded on a public project's issue against the check of a private project's issue (a child's run of its parent's check, across projects) is an event Dispatch appended on the private issue, so nothing of it is here: `checks` leaves out each result whose check's project (its issue key's prefix before the `-`) is not marked public, and a check run of such results is left out whole; the rule applies at the read, so a project made private keeps its results out at once. Check runs are numbered by check project, so leaving one out moves no other visit's `visit`. `next_check` is the successor `events.stage_visits` computes as its `public_next_check`, computed at the read from the stored visits' results of the projects public then (the stored `public_next_check` is as at the refresh), so a check project made private names no successor from that moment, and the next still-public one takes its place; the view has no `public_next_check`. The read finds each visit's next check from one sort of the issue's public results and its visits' ends by check, revision and time (migration `20261227063100_stage_visits_check_steps_bounded`), and keeps for a visit only the first later result of each check and revision it holds, so its memory grows with an issue's visits plus its results, not with their product, whichever columns the query selects: `TestACheckHeavyIssuesVisitsReadInMemoryThatFollowsTheirSum` reads an issue of 300 visits and 3,000 results under 64 MiB, a read that peaked at 2.3 GiB before that migration.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.stage_visits`. |
| `issue_key` | `String` | As `events.stage_visits`. |
| `issue_type` | `String` | As `events.stage_visits`. |
| `issue_done` | `Bool` | As `events.stage_visits`. |
| `stage` | `String` | As `events.stage_visits`. |
| `visit` | `UInt16` | As `events.stage_visits`. |
| `vid` | `String` | As `events.stage_visits`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visits`. |
| `start_record` | `String` | As `events.stage_visits`. |
| `ended_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visits`. |
| `end_record` | `String` | As `events.stage_visits`. |
| `open` | `UInt8` | As `events.stage_visits`. |
| `minutes` | `Nullable(Float64)` | As `events.stage_visits`. |
| `age_minutes` | `Nullable(Float64)` | As `events.stage_visits`. |
| `session` | `String` | As `events.stage_visits`. |
| `sessions` | `Array(String)` | As `events.stage_visits`. |
| `model` | `String` | As `events.stage_visits`. |
| `attempt` | `Nullable(UInt8)` | As `events.stage_visits`. |
| `slug` | `String` | As `events.stage_visits`. |
| `exit_code` | `Nullable(Int32)` | As `events.stage_visits`. |
| `step_id` | `String` | As `events.stage_visits`. |
| `result` | `String` | As `events.stage_visits`. |
| `returned_to` | `Nullable(Int64)` | As `events.stage_visits`. |
| `handoff_id` | `String` | As `events.stage_visits`. |
| `handoff_phase` | `String` | As `events.stage_visits`. |
| `handoff_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visits`. |
| `return_row` | `String` | As `events.stage_visits`. |
| `return_number` | `Nullable(UInt16)` | As `events.stage_visits`. |
| `return_reason` | `String` | As `events.stage_visits`. |
| `return_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visits`. |
| `returned_to_stage` | `String` | As `events.stage_visits`. |
| `working_source` | `String` | As `events.stage_visits`. |
| `working_minutes` | `Nullable(Float64)` | As `events.stage_visits`. |
| `idle_minutes` | `Nullable(Float64)` | As `events.stage_visits`. |
| `starting_minutes` | `Nullable(Float64)` | As `events.stage_visits`. |
| `wait_at` | `Array(DateTime64(3, 'UTC'))` | As `events.stage_visits`. |
| `waits_for` | `Array(Array(String))` | As `events.stage_visits`. |
| `handoff_ids` | `Array(String)` | As `events.stage_visits`. |
| `checks` | `Array(Tuple(at DateTime64(3, 'UTC'), id String, stage String, session String, check_issue String, check String, commit String, verdict String, retracted Bool, request_id String, attempt_id String, ran Nullable(Bool)))` | As `events.stage_visits`, without the results of a check of a project not marked public. |
| `next_check` | `Tuple(state String, id String, at Nullable(DateTime64(3, 'UTC')))` | `events.stage_visits`' `public_next_check`, computed at the read from the projects public then. |

### events.issue_intervals_public

`events.issue_intervals`' rows of projects marked public, read from each issue's stored row as `events.issue_timeline_public` gives them (less its `computed_at`), so they are as far behind the issue's newest change as `events.issue_timeline` is ("Each issue's timeline" says why), and the open segment runs to the read; a wait on a pull request of a repository in `events.private_repositories`, or on any pull request until Dispatch's first visibility snapshot, keeps its time and has no `ref`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_intervals`. |
| `issue_key` | `String` | As `events.issue_intervals`. |
| `issue_type` | `String` | As `events.issue_intervals`. |
| `position` | `UInt32` | As `events.issue_intervals`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_intervals`. |
| `to_at` | `DateTime64(3, 'UTC')` | As `events.issue_intervals`. |
| `minutes` | `Float64` | As `events.issue_intervals`. |
| `kind` | `String` | As `events.issue_intervals`. |
| `segment` | `String` | As `events.issue_intervals`. |
| `state` | `String` | As `events.issue_intervals`. |
| `person` | `String` | As `events.issue_intervals`. |
| `detail` | `String` | As `events.issue_intervals`. |
| `ref` | `String` | As `events.issue_intervals`; empty for a private repository's pull request. |
| `open` | `UInt8` | As `events.issue_intervals`. |

### events.issue_timeline_public

`events.issue_timeline`'s rows of projects marked public; a wait on a pull request of a repository in `events.private_repositories`, or on any pull request until Dispatch's first visibility snapshot, keeps its time and has no `ref`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_timeline`. |
| `issue_key` | `String` | As `events.issue_timeline`. |
| `issue_type` | `String` | As `events.issue_timeline`. |
| `position` | `UInt32` | As `events.issue_timeline`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_timeline`. |
| `to_at` | `DateTime64(3, 'UTC')` | As `events.issue_timeline`. |
| `minutes` | `Float64` | As `events.issue_timeline`. |
| `kind` | `String` | As `events.issue_timeline`. |
| `segment` | `String` | As `events.issue_timeline`. |
| `state` | `String` | As `events.issue_timeline`. |
| `person` | `String` | As `events.issue_timeline`. |
| `detail` | `String` | As `events.issue_timeline`. |
| `ref` | `String` | As `events.issue_timeline`; empty for a private repository's pull request. |
| `open` | `UInt8` | As `events.issue_timeline`. |
| `computed_at` | `DateTime64(3, 'UTC')` | As `events.issue_timeline`. |

### events.issue_events_public

`events.issue_events`' rows of projects marked public, less GitHub's deliveries of a repository in `events.private_repositories`, less every GitHub delivery until Dispatch's first visibility snapshot, and less each `result.recorded` and `result.retracted` whose recording issue (its row of `events.issue_facts`, `result_issue`) is of a project not marked public or is not known. It holds its own copy of the reads of `events.issue_events`, so a migration that changes one changes the other.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_events`. |
| `issue_key` | `String` | As `events.issue_events`. |
| `at` | `DateTime64(3, 'UTC')` | As `events.issue_events`. |
| `source` | `String` | As `events.issue_events`. |
| `kind` | `String` | As `events.issue_events`. |
| `actor_kind` | `String` | As `events.issue_events`. |
| `actor_id` | `String` | As `events.issue_events`. |
| `session` | `String` | As `events.issue_events`. |
| `role` | `String` | As `events.issue_events`. |
| `repository` | `String` | As `events.issue_events`. |
| `ref` | `String` | As `events.issue_events`. |
| `detail` | `String` | As `events.issue_events`. |

### events.issues_finished_public

`events.issues_finished` (`issues`, `since`, `until`) for a project marked public; no row for any other.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issues_finished`. |
| `issue_type` | `String` | As `events.issues_finished`. |
| `period` | `String` | As `events.issues_finished`. |
| `period_start` | `Date` | As `events.issues_finished`. |
| `finished` | `UInt64` | As `events.issues_finished`. |
| `p50_hours` | `Float64` | As `events.issues_finished`. |
| `p90_hours` | `Float64` | As `events.issues_finished`. |

### events.stage_stats_public

`events.stage_stats` (`issues`, `since`, `until`) for a project marked public; no row for any other.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.stage_stats`. |
| `issue_type` | `String` | As `events.stage_stats`. |
| `kind` | `String` | As `events.stage_stats`. |
| `segment` | `String` | As `events.stage_stats`. |
| `ended` | `UInt64` | As `events.stage_stats`. |
| `p50_minutes` | `Nullable(Float64)` | As `events.stage_stats`. |
| `p90_minutes` | `Nullable(Float64)` | As `events.stage_stats`. |
| `hours` | `Nullable(Float64)` | As `events.stage_stats`. |
| `share` | `Nullable(Float64)` | As `events.stage_stats`. |

### events.issue_type_summaries_public

`events.issue_type_summaries` (`issues`, `since`, `until`) for a project marked public; no row for any other.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_type_summaries`. |
| `issue_type` | `String` | As `events.issue_type_summaries`. |
| `finished` | `UInt64` | As `events.issue_type_summaries`. |
| `finished_last_7_days` | `UInt64` | As `events.issue_type_summaries`. |
| `p50_hours_to_finish` | `Nullable(Float64)` | As `events.issue_type_summaries`. |
| `p90_hours_to_finish` | `Nullable(Float64)` | As `events.issue_type_summaries`. |
| `open_visits` | `UInt64` | As `events.issue_type_summaries`. |
| `oldest_open_visit_minutes` | `Nullable(Float64)` | As `events.issue_type_summaries`. |
| `open_visit_minutes` | `Array(Float64)` | As `events.issue_type_summaries`. |
| `largest_segment` | `Nullable(String)` | As `events.issue_type_summaries`. |
| `largest_share` | `Nullable(Float64)` | As `events.issue_type_summaries`. |
| `waiting_visits` | `UInt64` | As `events.issue_type_summaries`. |

## Each stage visit's workflow version

Migration `20261222063453_stage_visit_versions`. LINUX-2194 R16's "The workflow version": the commit of the role files that governed each stage visit, read from the visit's own records, never guessed. R18's figures and flags, R22's filter and R29's map are each per stage and workflow version, and read it from here.

### events.stage_visit_versions

Each stage visit of each issue (`events.stage_visits`, read from its stored row in `events.issue_timeline_rows`, so as far behind as "Each issue's timeline" says) with its workflow version. A farm stage's `Stage started: <stage> <launch>` comment names the commit its launcher rendered the stage's role file from on a line `Role files: <commit>`, and the worker's resolved base for the issue-type files on a line `Base: <commit>`. The version is both commits: a visit that such a comment starts reads `role_files` where the comment gives both, and `missing` otherwise, with a reason that names each line that is absent or empty; it still gives whichever commit the comment names. The comment's body is the one it was created with: an edit of the comment changes nothing here, as `events.issue_facts` keeps `comment.created`'s body alone. A Legion daemon records no role-file commit for its steps, and Legion's store holds no list of the commits that changed the role files, so a visit that a step record, a phase or a hand-off starts reads `missing` too. A reader filters by `project` and `issue_key`, which reach both reads by their tables' sort keys.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.stage_visits`. |
| `issue_key` | `String` | As `events.stage_visits`. |
| `stage` | `String` | As `events.stage_visits`. |
| `visit` | `UInt16` | As `events.stage_visits`. |
| `vid` | `String` | As `events.stage_visits`: `comment/<id>` for a visit a `Stage started` comment starts. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visits`. |
| `start_record` | `String` | As `events.stage_visits`. |
| `workflow_version` | `String` | The `Role files:` commit of the visit's `Stage started` comment; empty where the comment has no such line, an empty one, or no such comment starts the visit. |
| `base` | `String` | The `Base:` commit of that comment; empty where the comment has no such line, an empty one, or no such comment starts the visit. |
| `version_source` | `LowCardinality(String)` | `role_files` where the comment gives both a `Role files:` and a `Base:` commit; `missing` otherwise. |
| `missing_reason` | `String` | Why the version is missing: `its Stage started comment has ` followed by each gap, joined by ` and ` (`no Role files line`, `an empty Role files line`, `no Base line`, `an empty Base line`), or `no record of the visit names the role files` (a Legion step, phase or hand-off); empty where the version is complete. |

### events.stage_visit_versions_public

`events.stage_visit_versions`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.stage_visit_versions`. |
| `issue_key` | `String` | As `events.stage_visit_versions`. |
| `stage` | `String` | As `events.stage_visit_versions`. |
| `visit` | `UInt16` | As `events.stage_visit_versions`. |
| `vid` | `String` | As `events.stage_visit_versions`. |
| `started_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.stage_visit_versions`. |
| `start_record` | `String` | As `events.stage_visit_versions`. |
| `workflow_version` | `String` | As `events.stage_visit_versions`. |
| `base` | `String` | As `events.stage_visit_versions`. |
| `version_source` | `LowCardinality(String)` | As `events.stage_visit_versions`. |
| `missing_reason` | `String` | As `events.stage_visit_versions`. |

## Document versions, prompts, releases and blockers

Migration `20261222063651_versions_prompts_blockers` makes the views below: each version of an issue's spec and plan, each prompt the daemon delivered to a worker, each worker session's idle releases and the release whose instructions it loaded, each daemon release's window of launches, and the hours issues waited on each blocker (INFRA-979 R7's plan and spec versions, prompts, idle releases and loaded release; LINUX-2194 R26's waits on another issue).

The per-issue views of versions, prompts and sessions (`document_versions`, `document_versions_by_issue`, `prompts`, `prompts_by_session`, `session_releases`) are plain views, live at each read, as the timeline's are: name the issues in the query's `WHERE` by `project` and `issue_key`, and ClickHouse moves that filter into the table each reads (`events.issue_facts`, `events.legion_worker_events`) by its sort key. The blockers' waits (`issue_blocker_waits`, which read a second issue's life for each blocker) and the window views (`release_windows`, `issue_blocker_waits_summary`) are parameterized views: `issues` is a `LIKE` pattern over issue keys whose project is its prefix before the first `-` (`'ACME-%'`, or one issue's key; a pattern with no `-` is refused), and every read of theirs is bounded by the sort key of the table it reads, so the events of other projects add nothing to what they read.

**The blockers' waits and the blocked-by edges are stored.** Their rules are in `events.issue_blocker_waits_rules` and `events.issue_blocked_by_edges_rules`, which give every issue's rows, so that one issue reads in under 100 ms, and every minute the refreshes `events.issue_blocker_wait_rows_refresh` and `events.issue_blocked_by_edge_rows_refresh` append a snapshot of each to `events.issue_blocker_wait_rows` and `events.issue_blocked_by_edge_rows`, sorted by the snapshot, then by project, issue, blocker and time. `events.issue_blocker_waits` and `events.issue_blocked_by_edges` read the newest whole snapshot by that key, with the same names, columns, types and parameters, so their `_public` views and the summaries read the stored rows too; privacy applies at the read. **A row is as of the newest whole snapshot: a fact reaches these views within a minute and the time a refresh runs** (about a second on a store of production's size), and an open wait's hours still run to the read. The refresh computes every issue each time, since a blocker's move to done changes the rows of each issue that waits on it. Snapshots are kept and read as `events.tree_fact_rows`' are ("Each issue's timeline"): a reader reads only a snapshot its replica holds whole, each view names the snapshot in one read and reads its rows through its view of one snapshot (`events.issue_blocker_waits_of_snapshot`, `events.issue_blocked_by_edges_of_snapshot`, `events.issue_blocked_by_edges_public_of_snapshot`), so a read answers from the one snapshot it named, whatever a refresh stores while it runs, a snapshot is dropped about an hour after it is stored, no read needs `FINAL`, each read requires a snapshot of the last day (which keeps it out of the query condition cache), with no whole snapshot left a read fails with an error that names the table, and a reader reads the views with the analyzer. The migration stores the first snapshot of each itself. Measured as a reader of the public views on a local store of 4,018 issues (16,046 facts, 4,677 waits, 6,075 edges), one issue's waits took 27 ms instead of 206 ms, its summary 35 ms instead of 273 ms and its edges 21 ms instead of 166 ms; one project's 27, 33 and 21 ms instead of 196, 424 and 207 ms.

The document versions read five columns this migration adds to `events.issue_facts` (`artifact_id`, `artifact_name`, `artifact_role`, `version_number`, `version_authors`), each computed by its `DEFAULT` from the event's payload. A row stored before the migration holds them empty, so on a store whose `events.issue_facts` held rows before it, an agent runs these once; each writes the events again under their key and version, which ClickHouse keeps in place of the stored rows, and marks each issue it reaches as changed. A mark is not proof that the issue was computed again, nor a reason to repeat the fill:

```sql
INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at
FROM events.dispatch_events FINAL WHERE issue_key != '' AND type IN ('issue.created', 'artifact.created', 'artifact.version');

INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, source_rank)
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, 0
FROM events.dispatch_events_history
WHERE issue_key != '' AND type IN ('issue.created', 'artifact.created', 'artifact.version')
    AND event_id NOT IN (SELECT event_id FROM events.dispatch_events);
```

The prompts and releases read the worker lane (`events.legion_worker_events`), whose kinds and fields the worker lane's contract gives (packages/contracts README, "Legion worker events"). **They count deliveries, not sends**: one delivery can be sent more than once, and the shim answers a send it holds behind an earlier send of the same delivery, or a re-send of one it already ran, with the earlier send's acknowledgement, so a `sent` result does not say the send's own frame reached the worker.

`legion_dispatch_reader` reads each view; `legion_reader` reads each through its `_public` view, which keeps the rows of projects marked public, and for a blocker's wait only where the blocker's project is public too.

### events.document_versions

Each version of each issue's spec and plan, once (INFRA-979 R7, plan and spec versions per issue). Dispatch writes an issue's spec (`spec.md`, its primary document) with the issue, so the spec's first version is the issue's `issue.created`, which names the spec as `primary_artifact_id` and has no artifact event of its own; each later version of a document is an `artifact.version`, and a document uploaded later, the plan (`plan.md`) among them, starts with an `artifact.created` that carries its first version. A document is the spec where the issue's `issue.created` or a primary document's `artifact.created` names it, and the plan where an `artifact.created` of role `plan` does (the role, or the slug `plan-md` where a release before roles left none); an `artifact.version` of a document whose creation the store does not hold is the spec or the plan by its name, `spec.md` or `plan.md`. A version two events name counts once, at the first of them in the order Dispatch wrote them (`issued_at`, then `event_id`). Since migration `20261223150000_document_versions_linear` the view groups each issue's events by document id to tell which document each is, and each version's events to take its first, so a read costs an issue's events once: an issue whose sessions upload thousands of documents of no role (INFRA-7443 holds 9,805) no longer costs the product of its events and its documents, which took one read of project INFRA to 7.47 s and 18.0 GB. Its rows, columns and filters are as before.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `document` | `String` | `spec` or `plan`. |
| `artifact_id` | `String` | The document's id; empty for a spec's first version where `issue.created` names no `primary_artifact_id`. |
| `version` | `UInt32` | The version's number, Dispatch's own. |
| `at` | `DateTime64(3, 'UTC')` | When Dispatch wrote it (the event's `issued_at`). |
| `name` | `String` | The document's name at the event; empty for the spec's first version. |
| `author` | `String` | The event's writer as `kind:id` (`user:ann@example.com`, `session:<id>`). |
| `authors` | `Array(String)` | The version's authors as `kind:id`. |
| `event_id` | `UInt64` | The Dispatch event that wrote it. |

### events.document_versions_by_issue

Each issue's count of spec and plan versions (INFRA-979 R7), from `events.document_versions`: an issue with no event of either has no row.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `spec_versions` | `UInt64` | The spec's versions the store holds. |
| `plan_versions` | `UInt64` | The plan's versions the store holds. |
| `spec_latest` | `UInt32` | The newest spec version's number, Dispatch's own: above `spec_versions` only where the store lacks a version's event; 0 for none. |
| `plan_latest` | `UInt32` | The same for the plan. |
| `spec_changed_at` | `Nullable(DateTime64(3, 'UTC'))` | The newest spec version's time; NULL for none. |
| `plan_changed_at` | `Nullable(DateTime64(3, 'UTC'))` | The newest plan version's time; NULL for none. |

### events.prompts

Each prompt the daemon delivered to a worker of an issue, one row for each delivery that reached it (INFRA-979 R7, the daemon's prompts per issue and session). A send's facts are paired by its `send` id, in any order: a send that any refusal names (`prompt_refused`, or a `prompt_result` of outcome `refused`) or whose result is an error other than `timeout` or `closed` was not delivered; otherwise one with a `sent` result or a `prompt_confirmed` was; otherwise it reads unknown. A delivery was delivered when one of its sends was, to that send's session (the earliest such send's). A delivery that was not delivered, or reads unknown, has no row.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `role` | `String` | The worker's role. |
| `session` | `String` | The session the delivered send went to. |
| `delivery` | `String` | The delivery's id. |
| `reason` | `String` | Why the daemon sent it: the reason of the delivery's first `prompt` (`<role> start`, `operator task`, a wake's reason, `wait due: <id>`, ...); empty where the store holds no `prompt` of it. |
| `prompted_at` | `Nullable(DateTime64(3, 'UTC'))` | The daemon's first decision to send it (its first `prompt`); NULL where the store holds none. |
| `delivered_at` | `DateTime64(3, 'UTC')` | When the daemon first learned a send of it reached the worker: a `sent` result or a `prompt_confirmed` of a delivered send. |
| `outcome` | `String` | How it learned that: `sent` (a delivered send's result), else `confirmed` (only a worker's result named the send). |
| `sends` | `UInt64` | The delivery's sends, delivered or not: more than 1 where the daemon sent it again. |
| `delivered_sends` | `UInt64` | Of those, the sends that read delivered. |

### events.prompts_by_session

Each worker session's delivered prompts (INFRA-979 R7), from `events.prompts`: one row for each session with at least one.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `role` | `String` | The worker's role. |
| `session` | `String` | The session. |
| `prompts` | `UInt64` | Its delivered deliveries. |
| `first_delivered_at` | `DateTime64(3, 'UTC')` | The first one's `delivered_at`. |
| `last_delivered_at` | `DateTime64(3, 'UTC')` | The last one's. |
| `reasons` | `Map(String, UInt64)` | The count of each `reason`. |

### events.session_releases

Each worker session of an issue that the worker lane names in a `launch`, a `release` or an `end`, with its idle releases and the release whose instructions it loaded (INFRA-979 R7, the daemon's idle releases per issue and session and the release each worker session loaded; R5, a session's loaded instructions are those of its fresh start). A `release` is the daemon freeing the session's pod while the issue is idle. A session launched fresh loaded its own launch's daemon release. A session launched as a resume names the session it resumes (`resumes`), and loaded the release of the fresh launch reached through those links within the issue; a chain that reaches no fresh launch (a session the lane never saw launched, or a loop) reads an empty `loaded_release`. A session resumed under its own id has its fresh launch and its resume launch on one row, and its first launch gives `start`, `resumes` and `launch_release`.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `role` | `String` | The worker's role, at its first event. |
| `session` | `String` | The session. |
| `launched_at` | `Nullable(DateTime64(3, 'UTC'))` | Its first launch; NULL where the lane holds none. |
| `start` | `String` | That launch's start, `fresh` or `resume`; empty with no launch. |
| `resumes` | `String` | The session that launch resumes; empty for a fresh one. |
| `launch_release` | `String` | The daemon release of that launch. |
| `loaded_release` | `String` | The release of the fresh launch its resumes links reach, its own for a fresh session; empty where they reach none. |
| `loaded_from` | `String` | The session of that fresh launch; empty where none. |
| `loaded_at` | `Nullable(DateTime64(3, 'UTC'))` | That fresh launch's time; NULL where none. |
| `idle_releases` | `UInt64` | Its `release` events. |
| `released_at` | `Array(DateTime64(3, 'UTC'))` | The time of each, in order. |
| `pods` | `Array(String)` | The pod uid each names, in the same order; empty where the runtime could not read it. |
| `ended_at` | `Nullable(DateTime64(3, 'UTC'))` | Its last `end`; NULL for none. |

### events.release_windows

A parameterized view (`issues`, `since`, `until`): each daemon release of one project's workers in the window (INFRA-979 t-rollout-measures), from `events.session_releases` of the issues `issues` matches. A session counts when its first launch falls in the window, `since` included; of those, the first and last fresh launch under the release, the fresh launches, and the sessions that loaded it, fresh and resumed. A release with no fresh launch in the window has no row: a session resumed under a release loaded its fresh launch's release, and a release whose fresh launches fall before the window was not launched in it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `release` | `String` | The daemon release. |
| `first_launch_at` | `DateTime64(3, 'UTC')` | Its first fresh launch in the window. |
| `last_launch_at` | `DateTime64(3, 'UTC')` | Its last fresh launch in the window. |
| `fresh_launches` | `UInt64` | The sessions launched fresh under it in the window. |
| `sessions` | `UInt64` | The sessions launched in the window that loaded it, fresh and resumed. |
| `sessions_by_role` | `Map(String, UInt64)` | Those sessions by role. |

### events.issue_blocker_waits

A parameterized view (`issues`): each stretch an issue `issues` matches waited on another issue, of any project, from `events.issue_lives`: the issue (the waiter) waits on a blocker while the blocker is in its `blocked_by` set, the waiter is not done and the blocker is not done. A blocker the store holds no issue event of is never done (`blocker_known` 0). A moment counts once for each blocker in the set, so a waiter's hours on two blockers at once count under each. A stretch that runs now runs to the read. It reads the newest whole snapshot of `events.issue_blocker_wait_rows` by its key, through `events.issue_blocker_waits_of_snapshot`, as of which it answers, an open stretch's hours computed at the read (see "The blockers' waits and the blocked-by edges are stored" above).

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The waiter's project. |
| `issue_key` | `String` | The waiter. |
| `blocker_project` | `String` | The blocker's project: its key's prefix before the first `-`. |
| `blocker_key` | `String` | The blocker. |
| `blocker_known` | `UInt8` | 1 where the store holds an issue event of the blocker; 0 where it holds none, and the blocker counts as never done. |
| `from_at` | `DateTime64(3, 'UTC')` | The stretch's start. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | Its end; NULL while it runs. |
| `hours` | `Float64` | Its length, to now while it runs. |
| `open` | `UInt8` | 1 while it runs. |

### events.issue_blocker_waits_of_snapshot

`events.issue_blocker_waits`' rows (`issues`) from the snapshot of `events.issue_blocker_wait_rows` that `snapshot`, a `Tuple(DateTime64(3, 'UTC'), String)` of (`snapshot_at`, `snapshot_id`), names: `events.issue_blocker_waits` is this view of the newest whole snapshot. A `snapshot` with an empty `snapshot_id` fails the read with the error that names the missing snapshot. Only `legion_dispatch_reader` reads it, with its own rights on the table, as `events.issue_root_paths_of_snapshot` says.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_blocker_waits`. |
| `issue_key` | `String` | As `events.issue_blocker_waits`. |
| `blocker_project` | `String` | As `events.issue_blocker_waits`. |
| `blocker_key` | `String` | As `events.issue_blocker_waits`. |
| `blocker_known` | `UInt8` | As `events.issue_blocker_waits`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_blocker_waits`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_blocker_waits`. |
| `hours` | `Float64` | As `events.issue_blocker_waits`. |
| `open` | `UInt8` | As `events.issue_blocker_waits`. |

### events.issue_blocker_waits_summary

A parameterized view (`issues`, `since`, `until`): the hours one project's issues waited on each blocker, of any project, in the window (LINUX-2194 R26, the blockers' waiter-hour totals), from `events.issue_blocker_waits` of the issues `issues` matches, each stretch clipped to the window and an open one run to the read; `since` and `until` bound the window, `since` included. A blocker's hours from the issues of another project are in that project's read. One blocker's total is its row: `WHERE blocker_key = 'ACME-7'`.

| Column | Type | Meaning |
| --- | --- | --- |
| `blocker_project` | `String` | The blocker's project. |
| `blocker_key` | `String` | The blocker. |
| `waiters` | `UInt64` | The issues `issues` matches that waited on it inside the window. |
| `waiter_hours` | `Float64` | Their hours waiting on it inside the window. |
| `waiting_now` | `UInt64` | Of those, the ones still waiting on it at the read. |

### events.issue_blocker_waits_rules

The rules of `events.issue_blocker_waits` for every waiter, which `events.issue_blocker_wait_rows_refresh` stores: the waiters are every issue's life, and a blocker's life is read where its project is its key's prefix, as the pattern's read reads it. A stretch that runs now runs to now. Only `legion_dispatch_reader` reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_blocker_waits`. |
| `issue_key` | `String` | As `events.issue_blocker_waits`. |
| `blocker_project` | `String` | As `events.issue_blocker_waits`. |
| `blocker_key` | `String` | As `events.issue_blocker_waits`. |
| `blocker_known` | `UInt8` | As `events.issue_blocker_waits`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_blocker_waits`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_blocker_waits`. |
| `hours` | `Float64` | As `events.issue_blocker_waits`, to the read while it runs. |
| `open` | `UInt8` | As `events.issue_blocker_waits`. |

### events.issue_blocker_wait_rows

The snapshots of every issue's blocker waits, which `events.issue_blocker_wait_rows_refresh` appends every minute from `events.issue_blocker_waits_rules`, one snapshot a refresh, and which `events.issue_blocker_waits` reads through `events.issue_blocker_waits_of_snapshot`. Sorted by the snapshot, then by project, issue, blocker and start. Each snapshot has one header row more, with the empty project and issue key. A snapshot is dropped about an hour after it is stored (TTL with `ttl_only_drop_parts`, one partition an hour). Only `legion_dispatch_reader` reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `snapshot_at` | `DateTime64(3, 'UTC')` | When the refresh that stored the snapshot started. |
| `snapshot_id` | `LowCardinality(String)` | That refresh's query ID, the same in each row of the snapshot. |
| `snapshot_rows` | `UInt64` | In the header row, the number of rows the snapshot holds, the header among them; 0 in every other row. A reader reads a snapshot only once it holds that many rows. |
| `project` | `LowCardinality(String)` | The waiter's project. |
| `issue_key` | `String` | The waiter. |
| `blocker_key` | `String` | The blocker. |
| `blocker_known` | `UInt8` | As `events.issue_blocker_waits`. |
| `from_at` | `DateTime64(3, 'UTC')` | The stretch's start. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | Its end; NULL where it ran at the refresh (`open` 1). |
| `open` | `UInt8` | 1 where the stretch ran at the refresh; `events.issue_blocker_waits` runs its hours to the read. |

### events.document_versions_public

`events.document_versions`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.document_versions`. |
| `issue_key` | `String` | As `events.document_versions`. |
| `document` | `String` | As `events.document_versions`. |
| `artifact_id` | `String` | As `events.document_versions`. |
| `version` | `UInt32` | As `events.document_versions`. |
| `at` | `DateTime64(3, 'UTC')` | As `events.document_versions`. |
| `name` | `String` | As `events.document_versions`. |
| `author` | `String` | As `events.document_versions`. |
| `authors` | `Array(String)` | As `events.document_versions`. |
| `event_id` | `UInt64` | As `events.document_versions`. |

### events.document_versions_by_issue_public

`events.document_versions_by_issue`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.document_versions_by_issue`. |
| `issue_key` | `String` | As `events.document_versions_by_issue`. |
| `spec_versions` | `UInt64` | As `events.document_versions_by_issue`. |
| `plan_versions` | `UInt64` | As `events.document_versions_by_issue`. |
| `spec_latest` | `UInt32` | As `events.document_versions_by_issue`. |
| `plan_latest` | `UInt32` | As `events.document_versions_by_issue`. |
| `spec_changed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.document_versions_by_issue`. |
| `plan_changed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.document_versions_by_issue`. |

### events.prompts_public

`events.prompts`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.prompts`. |
| `issue_key` | `String` | As `events.prompts`. |
| `role` | `String` | As `events.prompts`. |
| `session` | `String` | As `events.prompts`. |
| `delivery` | `String` | As `events.prompts`. |
| `reason` | `String` | As `events.prompts`. |
| `prompted_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.prompts`. |
| `delivered_at` | `DateTime64(3, 'UTC')` | As `events.prompts`. |
| `outcome` | `String` | As `events.prompts`. |
| `sends` | `UInt64` | As `events.prompts`. |
| `delivered_sends` | `UInt64` | As `events.prompts`. |

### events.prompts_by_session_public

`events.prompts_by_session`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.prompts_by_session`. |
| `issue_key` | `String` | As `events.prompts_by_session`. |
| `role` | `String` | As `events.prompts_by_session`. |
| `session` | `String` | As `events.prompts_by_session`. |
| `prompts` | `UInt64` | As `events.prompts_by_session`. |
| `first_delivered_at` | `DateTime64(3, 'UTC')` | As `events.prompts_by_session`. |
| `last_delivered_at` | `DateTime64(3, 'UTC')` | As `events.prompts_by_session`. |
| `reasons` | `Map(String, UInt64)` | As `events.prompts_by_session`. |

### events.session_releases_public

`events.session_releases`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.session_releases`. |
| `issue_key` | `String` | As `events.session_releases`. |
| `role` | `String` | As `events.session_releases`. |
| `session` | `String` | As `events.session_releases`. |
| `launched_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.session_releases`. |
| `start` | `String` | As `events.session_releases`. |
| `resumes` | `String` | As `events.session_releases`. |
| `launch_release` | `String` | As `events.session_releases`. |
| `loaded_release` | `String` | As `events.session_releases`. |
| `loaded_from` | `String` | As `events.session_releases`. |
| `loaded_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.session_releases`. |
| `idle_releases` | `UInt64` | As `events.session_releases`. |
| `released_at` | `Array(DateTime64(3, 'UTC'))` | As `events.session_releases`. |
| `pods` | `Array(String)` | As `events.session_releases`. |
| `ended_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.session_releases`. |

### events.release_windows_public

`events.release_windows` (`issues`, `since`, `until`) for a project marked public; no row for any other.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.release_windows`. |
| `release` | `String` | As `events.release_windows`. |
| `first_launch_at` | `DateTime64(3, 'UTC')` | As `events.release_windows`. |
| `last_launch_at` | `DateTime64(3, 'UTC')` | As `events.release_windows`. |
| `fresh_launches` | `UInt64` | As `events.release_windows`. |
| `sessions` | `UInt64` | As `events.release_windows`. |
| `sessions_by_role` | `Map(String, UInt64)` | As `events.release_windows`. |

### events.issue_blocker_waits_public

`events.issue_blocker_waits` (`issues`): the rows whose waiter's project and blocker's project are both marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_blocker_waits`. |
| `issue_key` | `String` | As `events.issue_blocker_waits`. |
| `blocker_project` | `String` | As `events.issue_blocker_waits`. |
| `blocker_key` | `String` | As `events.issue_blocker_waits`. |
| `blocker_known` | `UInt8` | As `events.issue_blocker_waits`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_blocker_waits`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_blocker_waits`. |
| `hours` | `Float64` | As `events.issue_blocker_waits`. |
| `open` | `UInt8` | As `events.issue_blocker_waits`. |

### events.issue_blocker_waits_summary_public

`events.issue_blocker_waits_summary` (`issues`, `since`, `until`) over `events.issue_blocker_waits_public` alone, so only the waits of a public project's issues on a public project's blocker count; no row for any other blocker.

| Column | Type | Meaning |
| --- | --- | --- |
| `blocker_project` | `String` | As `events.issue_blocker_waits_summary`. |
| `blocker_key` | `String` | As `events.issue_blocker_waits_summary`. |
| `waiters` | `UInt64` | As `events.issue_blocker_waits_summary`. |
| `waiter_hours` | `Float64` | As `events.issue_blocker_waits_summary`. |
| `waiting_now` | `UInt64` | As `events.issue_blocker_waits_summary`. |

## Acceptance results, deploys and blocked-by edges

Migration `20261222070702_acceptance_edges` makes the views below: what an issue's work was accepted and delivered by, apart from its merges and its move to done (each result recorded against its checks, each deploy announced on it), and what blocked it when (each edge of its `blocked_by` set). They are plain per-issue views, as the timeline's are: name the issues in the query's `WHERE` by `project` and `issue_key`, and ClickHouse moves that filter into `events.issue_facts`, which each reads by its sort key. `legion_dispatch_reader` reads each view; `legion_reader` reads each through its `_public` view, which keeps the rows of projects marked public, and for an edge only where its blocker's project is public too.

They read sixteen columns this migration adds to `events.issue_facts` (`result_*` and `deploy_*`), each computed by its `DEFAULT` from the event's payload. A row stored before the migration holds them empty, so on a store whose `events.issue_facts` held rows before it, an agent runs these once; each writes the events again under their key and version, which ClickHouse keeps in place of the stored rows, and marks each issue it reaches as changed. A mark is not proof that the issue was computed again, nor a reason to repeat the fill:

```sql
INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at
FROM events.dispatch_events FINAL WHERE issue_key != '' AND type IN ('result.recorded', 'result.retracted', 'deploy.recorded', 'issue.deployed');

INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, source_rank)
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, 0
FROM events.dispatch_events_history
WHERE issue_key != '' AND type IN ('result.recorded', 'result.retracted', 'deploy.recorded', 'issue.deployed')
    AND event_id NOT IN (SELECT event_id FROM events.dispatch_events);
```

What Dispatch's events do not carry, and so these views do not hold:

- **A result's reading.** `result.recorded` carries the result's id, check, check version and `when`, verdict, role and commit; its observed text, surface, run, negative control, counts and screenshots stay in Dispatch (`dispatch results` prints them).
- **Deploys of the programs an issue does not check live.** Dispatch appends `deploy.recorded` after it records a deploy, and only on each open issue that holds a live production or graph result of the deploy's program (`delivery/deploy_fan_out.go`, `fanOutBatch` and `liveCheckIssues`), with the repository, program, commit, time and source, and no URL, run or generation. So an issue holds the deploys of the programs it checks live alone. Every deploy, with its URL, run and generation, is in `events.project_deploys` (below), from the `deploy.written` Dispatch appends with each write of a deploy row.

### events.issue_check_results

Each result recorded against a check of the issue's Verification document, from any issue, with its retraction where one was recorded (`dispatch results --issue`). Dispatch appends `result.recorded` and `result.retracted` on the check's issue, so `issue_key` is the check's issue and `recorded_on` the issue the result was recorded on. A retracted result proves nothing; Dispatch records at most one retraction of a result. A retraction whose result the store does not hold gives no row.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The check's issue's project. |
| `issue_key` | `String` | The check's issue. |
| `check_id` | `String` | The check's block id. |
| `check_version` | `UInt32` | The document version the check's words last changed in, when the result was recorded. |
| `check_when` | `String` | The check's `when` (`before_merge`, `after_merge`, ...). |
| `result_id` | `String` | The result's id. |
| `recorded_on` | `String` | The issue the result was recorded on. |
| `verdict` | `String` | `pass` or `fail`. |
| `role` | `String` | The role Dispatch recorded for the recording session; empty where it holds none. |
| `commit_sha` | `String` | The commit the check ran at. |
| `recorded_at` | `DateTime64(3, 'UTC')` | When Dispatch recorded it. |
| `recorded_by` | `String` | Its writer as `kind:id` (`session:<id>`, `user:<login>`). |
| `event_id` | `UInt64` | The `result.recorded` event. |
| `retracted` | `UInt8` | 1 where a retraction of it was recorded. |
| `retracted_at` | `Nullable(DateTime64(3, 'UTC'))` | When; NULL where none was. |
| `retracted_by` | `String` | The retraction's writer as `kind:id`; empty where none was. |
| `retract_reason` | `String` | Why the result is wrong; empty where none was retracted. |

### events.issue_deploys

Each deploy Dispatch announced on the issue (`deploy.recorded`: a deploy of a program the open issue holds a live production or graph result of), and each production run that shipped one of its pull requests (`issue.deployed`, which earlier Dispatch releases wrote from their delivery timeline; this one writes none). A deploy of a program the issue holds no live result of, or recorded while the issue was closed, is announced nowhere on it (see above).

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `type` | `String` | The Dispatch event: `deploy.recorded` or `issue.deployed`. |
| `repo` | `String` | The deployed repository, `owner/name`. |
| `program` | `String` | The deployed program; empty for `issue.deployed`. |
| `commit_sha` | `String` | The deployed commit; empty for `issue.deployed`. |
| `deployed_at` | `Nullable(DateTime64(3, 'UTC'))` | The deployment time, or the shipping run's production job completion. |
| `source` | `String` | `route` or `delivery_run`; empty for `issue.deployed`. |
| `pull_request` | `UInt64` | The shipped pull request's number; 0 for `deploy.recorded`. |
| `run_id` | `UInt64` | The shipping production run; 0 for `deploy.recorded`. |
| `announced_at` | `DateTime64(3, 'UTC')` | When Dispatch appended the event on the issue. |
| `recorded_by` | `String` | The deploy's writer as `kind:id`, or `system:delivery-timeline`. |
| `event_id` | `UInt64` | The Dispatch event. |
| `current` | `UInt8` | 1 for the newest `deploy.recorded` of its repository and program on the issue (the greatest `deployed_at`, then the newest event): the program's build as the issue last heard of it, the line `dispatch deploys --repo` prints for that program while the issue still checks it live. |

### events.issue_blocked_by_edges

Each edge from an issue to an issue that blocks it, from when it started to when it ended, or to no end while it stays, from two kinds of Dispatch record (see "Pull requests that wait for others" below). The view reads the newest whole snapshot of `events.issue_blocked_by_edge_rows` through `events.issue_blocked_by_edges_of_snapshot`, so an edge reaches it within a minute and the time a refresh runs (see "The blockers' waits and the blocked-by edges are stored" under "Document versions, prompts, releases and blockers").

- **The issue's `blocked_by` set** (`source` `blocked_by`). Every `issue.created`, `issue.updated` and `issue.closed` carries the whole issue after its write, so an edge's history is the sets those events carry in the order Dispatch wrote them (`issued_at`, then `event_id`). Dispatch keeps such an edge as a link between two issues (its `issue_links` table, kind `blocked_by`, whose target is an issue). A stacked prerequisite recorded as a blocker keeps its edge after it is removed, with when it was added and removed and by whom.
- **A pull request that waits for another** (`source` `waits_for_layer` or `stack_lending`), which Dispatch records apart from any `blocked_by` link: a merge bot group leaves a pull request out because it waits for the layer below it (`merge_bot_groups.left_out`, reason `waits_for_layer`, the lower layer in `behind`), and the merge window lends a ready upper layer's rank to the open lower layer it waits for (`merge_window_stack_lending`). The edge runs from the waiting pull request's issue to the issue of the pull request it waits for, each the issue its project's newest credit names (`events.pull_request_credits`), from the record that started the wait to the record that ended it (`events.pull_request_prerequisites`). A wait between two pull requests of one issue, or of a pull request credited to no issue, makes no edge.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The blocked issue's project. |
| `issue_key` | `String` | The blocked issue. |
| `blocker_key` | `String` | The issue that blocks it. |
| `blocker_project` | `String` | The blocker's project: its key's prefix before the first `-`. |
| `from_at` | `DateTime64(3, 'UTC')` | When the event that put it in the set was written; for a pull request's wait, the pass of the record that started it. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | When the event that took it out was written, or the pass of the record that ended the wait; NULL while it stays. |
| `open` | `UInt8` | 1 while it stays. |
| `added_event_id` | `UInt64` | The event that put it in the set, or the record that started the wait. |
| `added_by` | `String` | That event's writer as `kind:id`; `system:merge-bot` or `system:merge-window` for a wait. |
| `removed_event_id` | `UInt64` | The event that took it out, or the record that ended the wait; 0 while it stays. |
| `removed_by` | `String` | That event's writer; empty while it stays. |
| `source` | `String` | `blocked_by` (the issue's set), `waits_for_layer` (a merge bot group) or `stack_lending` (the merge window's stack lending). |
| `repo` | `String` | For a pull request's wait, the repository, `owner/name` in lower case; empty for `blocked_by`. |
| `pull_request` | `UInt64` | For a pull request's wait, the waiting pull request; 0 for `blocked_by`. |
| `blocker_pull_request` | `UInt64` | For a pull request's wait, the pull request it waits for; 0 for `blocked_by`. |

### events.issue_blocked_by_edges_of_snapshot

`events.issue_blocked_by_edges`' rows from the snapshot of `events.issue_blocked_by_edge_rows` that `snapshot` names (as `events.issue_blocker_waits_of_snapshot` takes it): `events.issue_blocked_by_edges` is this view of the newest whole snapshot. Only `legion_dispatch_reader` reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_blocked_by_edges`. |
| `issue_key` | `String` | As `events.issue_blocked_by_edges`. |
| `blocker_key` | `String` | As `events.issue_blocked_by_edges`. |
| `blocker_project` | `String` | As `events.issue_blocked_by_edges`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_blocked_by_edges`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_blocked_by_edges`. |
| `open` | `UInt8` | As `events.issue_blocked_by_edges`. |
| `added_event_id` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `added_by` | `String` | As `events.issue_blocked_by_edges`. |
| `removed_event_id` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `removed_by` | `String` | As `events.issue_blocked_by_edges`. |
| `source` | `String` | As `events.issue_blocked_by_edges`. |
| `repo` | `String` | As `events.issue_blocked_by_edges`. |
| `pull_request` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `blocker_pull_request` | `UInt64` | As `events.issue_blocked_by_edges`. |

### events.issue_blocked_by_edges_rules

The rules of `events.issue_blocked_by_edges` for every issue, as `20261222075634_prerequisite_edges` wrote them, which `events.issue_blocked_by_edge_rows_refresh` stores. Only `legion_dispatch_reader` reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_blocked_by_edges`. |
| `issue_key` | `String` | As `events.issue_blocked_by_edges`. |
| `blocker_key` | `String` | As `events.issue_blocked_by_edges`. |
| `blocker_project` | `String` | As `events.issue_blocked_by_edges`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_blocked_by_edges`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_blocked_by_edges`. |
| `open` | `UInt8` | As `events.issue_blocked_by_edges`. |
| `added_event_id` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `added_by` | `String` | As `events.issue_blocked_by_edges`. |
| `removed_event_id` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `removed_by` | `String` | As `events.issue_blocked_by_edges`. |
| `source` | `String` | As `events.issue_blocked_by_edges`. |
| `repo` | `String` | As `events.issue_blocked_by_edges`. |
| `pull_request` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `blocker_pull_request` | `UInt64` | As `events.issue_blocked_by_edges`. |

### events.issue_blocked_by_edge_rows

The snapshots of every issue's blocked-by edges, which `events.issue_blocked_by_edge_rows_refresh` appends every minute from `events.issue_blocked_by_edges_rules`, one snapshot a refresh, and which `events.issue_blocked_by_edges` and `events.issue_blocked_by_edges_public` read through their views of one snapshot. Sorted by the snapshot, then by project, issue, blocker and start. Each snapshot has one header row more, with the empty project and issue key. A snapshot is dropped about an hour after it is stored (TTL with `ttl_only_drop_parts`, one partition an hour). Only `legion_dispatch_reader` reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `snapshot_at` | `DateTime64(3, 'UTC')` | When the refresh that stored the snapshot started. |
| `snapshot_id` | `LowCardinality(String)` | That refresh's query ID, the same in each row of the snapshot. |
| `snapshot_rows` | `UInt64` | In the header row, the number of rows the snapshot holds, the header among them; 0 in every other row. A reader reads a snapshot only once it holds that many rows. |
| `project` | `LowCardinality(String)` | As `events.issue_blocked_by_edges`. |
| `issue_key` | `String` | As `events.issue_blocked_by_edges`. |
| `blocker_key` | `String` | As `events.issue_blocked_by_edges`. |
| `blocker_project` | `String` | As `events.issue_blocked_by_edges`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_blocked_by_edges`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_blocked_by_edges`. |
| `open` | `UInt8` | As `events.issue_blocked_by_edges`. |
| `added_event_id` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `added_by` | `String` | As `events.issue_blocked_by_edges`. |
| `removed_event_id` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `removed_by` | `String` | As `events.issue_blocked_by_edges`. |
| `source` | `String` | As `events.issue_blocked_by_edges`. |
| `repo` | `String` | As `events.issue_blocked_by_edges`. |
| `pull_request` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `blocker_pull_request` | `UInt64` | As `events.issue_blocked_by_edges`. |

### events.issue_check_results_public

`events.issue_check_results`' rows of projects marked public whose `recorded_on` is an issue of a project marked public too.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_check_results`. |
| `issue_key` | `String` | As `events.issue_check_results`. |
| `check_id` | `String` | As `events.issue_check_results`. |
| `check_version` | `UInt32` | As `events.issue_check_results`. |
| `check_when` | `String` | As `events.issue_check_results`. |
| `result_id` | `String` | As `events.issue_check_results`. |
| `recorded_on` | `String` | As `events.issue_check_results`. |
| `verdict` | `String` | As `events.issue_check_results`. |
| `role` | `String` | As `events.issue_check_results`. |
| `commit_sha` | `String` | As `events.issue_check_results`. |
| `recorded_at` | `DateTime64(3, 'UTC')` | As `events.issue_check_results`. |
| `recorded_by` | `String` | As `events.issue_check_results`. |
| `event_id` | `UInt64` | As `events.issue_check_results`. |
| `retracted` | `UInt8` | As `events.issue_check_results`. |
| `retracted_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_check_results`. |
| `retracted_by` | `String` | As `events.issue_check_results`. |
| `retract_reason` | `String` | As `events.issue_check_results`. |

### events.issue_deploys_public

`events.issue_deploys`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_deploys`. |
| `issue_key` | `String` | As `events.issue_deploys`. |
| `type` | `String` | As `events.issue_deploys`. |
| `repo` | `String` | As `events.issue_deploys`. |
| `program` | `String` | As `events.issue_deploys`. |
| `commit_sha` | `String` | As `events.issue_deploys`. |
| `deployed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_deploys`. |
| `source` | `String` | As `events.issue_deploys`. |
| `pull_request` | `UInt64` | As `events.issue_deploys`. |
| `run_id` | `UInt64` | As `events.issue_deploys`. |
| `announced_at` | `DateTime64(3, 'UTC')` | As `events.issue_deploys`. |
| `recorded_by` | `String` | As `events.issue_deploys`. |
| `event_id` | `UInt64` | As `events.issue_deploys`. |
| `current` | `UInt8` | As `events.issue_deploys`. |

### events.issue_blocked_by_edges_public

`events.issue_blocked_by_edges`' rows whose blocked issue's project and blocker's project are both marked public, read through `events.issue_blocked_by_edges_public_of_snapshot` from the newest whole snapshot, which it names as `events.issue_blocked_by_edges` does.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_blocked_by_edges`. |
| `issue_key` | `String` | As `events.issue_blocked_by_edges`. |
| `blocker_key` | `String` | As `events.issue_blocked_by_edges`. |
| `blocker_project` | `String` | As `events.issue_blocked_by_edges`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_blocked_by_edges`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_blocked_by_edges`. |
| `open` | `UInt8` | As `events.issue_blocked_by_edges`. |
| `added_event_id` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `added_by` | `String` | As `events.issue_blocked_by_edges`. |
| `removed_event_id` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `removed_by` | `String` | As `events.issue_blocked_by_edges`. |
| `source` | `String` | As `events.issue_blocked_by_edges`. |
| `repo` | `String` | As `events.issue_blocked_by_edges`. |
| `pull_request` | `UInt64` | As `events.issue_blocked_by_edges`. |
| `blocker_pull_request` | `UInt64` | As `events.issue_blocked_by_edges`. |

### events.issue_blocked_by_edges_public_of_snapshot

`events.issue_blocked_by_edges_public`' rows from the snapshot of `events.issue_blocked_by_edge_rows` that `snapshot` names (as `events.issue_blocker_waits_of_snapshot` takes it), with the rule in the `PREWHERE` of the table: `events.issue_blocked_by_edges_public` is this view of the newest whole snapshot. Only `legion_dispatch_reader` reads it.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_blocked_by_edges_public`. |
| `issue_key` | `String` | As `events.issue_blocked_by_edges_public`. |
| `blocker_key` | `String` | As `events.issue_blocked_by_edges_public`. |
| `blocker_project` | `String` | As `events.issue_blocked_by_edges_public`. |
| `from_at` | `DateTime64(3, 'UTC')` | As `events.issue_blocked_by_edges_public`. |
| `to_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_blocked_by_edges_public`. |
| `open` | `UInt8` | As `events.issue_blocked_by_edges_public`. |
| `added_event_id` | `UInt64` | As `events.issue_blocked_by_edges_public`. |
| `added_by` | `String` | As `events.issue_blocked_by_edges_public`. |
| `removed_event_id` | `UInt64` | As `events.issue_blocked_by_edges_public`. |
| `removed_by` | `String` | As `events.issue_blocked_by_edges_public`. |
| `source` | `String` | As `events.issue_blocked_by_edges_public`. |
| `repo` | `String` | As `events.issue_blocked_by_edges_public`. |
| `pull_request` | `UInt64` | As `events.issue_blocked_by_edges_public`. |
| `blocker_pull_request` | `UInt64` | As `events.issue_blocked_by_edges_public`. |

## Pull requests that wait for others

Migration `20261222075634_prerequisite_edges` makes the objects below from two Dispatch events, each appended on every project that names the repository (its default repository, or one of its issues' own), in the transaction of the record, quiet, and naming pull requests by number alone, since a rank names an issue a reader of one of those projects may not see:

- `merge_bot.group_recorded` (`mergebotstore.RecordGroup`): each group the merge bot records for a repository, with its `judgement` and each pull request it leaves out because it waits for the layer below it (`waits`: `number`, `behind`).
- `merge_window.stack_lending_changed` (`mergewindow`'s `storeStackLending`): each completed pass of the merge window that changes a repository's stack lending, and each Dispatch process's first completed pass of it, with the pass's number (`pass`, taken from the same sequence as judgements, under the merge window's lease) and each ready upper layer that lends its rank to the open lower layer it waits for (`lending`: `lower`, `lender`, `stack`, `trunk`).

Each record is the whole set at its pass, so a wait runs from the record that holds it to the first later record of its repository and source that does not. `events.issue_blocked_by_edges` turns each wait into an edge between the pull requests' issues. `legion_dispatch_reader` reads both objects; `legion_reader` reads neither, since they name repositories and pull requests of projects not marked public, and reads the waits only as edges, through `events.issue_blocked_by_edges_public`.

A group recorded or a lending stored before the Dispatch release that appends these events has no record: a merge bot group's waits reach the store with the repository's next group, and the stack lending with the first completed pass of a Dispatch process of that release.

### events.pull_request_prerequisite_records

One row for each repository, source and record, filled by `events.pull_request_prerequisite_records_mv` from each insert into `events.dispatch_events`: Dispatch appends the same record on each project that names the repository, and the copies share the key, so `FINAL` keeps one. A source's records are in the order of (`sequence`, `pass_at`, `record`), never of `pass_at` alone: two Dispatch replicas' clocks can disagree, and two records of one time are two records. Both events are newer than the history load, so `events.dispatch_events_history` holds none.

| Column | Type | Meaning |
| --- | --- | --- |
| `repo` | `LowCardinality(String)` | The repository, `owner/name` in lower case. |
| `source` | `LowCardinality(String)` | `waits_for_layer` (a merge bot group) or `stack_lending` (the merge window's stack lending). |
| `sequence` | `UInt64` | The record's place among its source's: a group's judgement, or a lending pass's number, both from Dispatch's `merge_window_judgements` sequence. |
| `pass_at` | `DateTime64(6, 'UTC')` | The pass the record is of: the group's, or the merge window pass's completion. |
| `record` | `String` | The group's id (a recheck of the current judgement that records another group keeps the judgement and has its own id); empty for a lending. |
| `edges` | `Array(Tuple(UInt64, UInt64))` | Each wait the record holds: (the waiting pull request, the pull request it waits for). |
| `event_id` | `UInt64` | The Dispatch event of one of its copies. |
| `written_at` | `DateTime64(3, 'UTC')` | When the store wrote the row. |

### events.pull_request_prerequisites

Each wait of a pull request for another, from the first record that holds it to the first later record of its repository and source that does not, in the records' order, or to no end while it stays. A wait ends no earlier than the latest pass of the records that hold it, from its start to its end, so a record stamped by a clock that runs behind, or a run of them, ends it at that pass rather than before it began: no wait ends before it starts.

| Column | Type | Meaning |
| --- | --- | --- |
| `repo` | `LowCardinality(String)` | The repository, `owner/name` in lower case. |
| `source` | `LowCardinality(String)` | `waits_for_layer` or `stack_lending`. |
| `pull_request` | `UInt64` | The waiting pull request: the layer a group leaves out, or the upper layer that lends its rank. |
| `prerequisite` | `UInt64` | The pull request it waits for: the layer below, or the lower layer it lends to. |
| `from_at` | `DateTime64(6, 'UTC')` | The pass of the record that started the wait. |
| `to_at` | `Nullable(DateTime64(6, 'UTC'))` | The pass of the first later record without it, or the latest pass of the records that hold it where that is later; NULL while it stays. |
| `open` | `UInt8` | 1 while it stays. |
| `added_event_id` | `UInt64` | The record that started it. |
| `removed_event_id` | `UInt64` | The record that ended it; 0 while it stays. |

## Every deploy of a project's repositories

Migration `20261222073103_project_deploys` makes the views below: every deploy Dispatch records, as each project that names its repository holds it. Dispatch appends a `deploy.written` in the transaction of each write of a deploy row (`delivery/deploys.go`, `RecordDeploy`, and `RecordReceiptDeploy` for a deploy with a receipt): a deploy `dispatch deploy` records. An earlier Dispatch release also appended one for each row that its delivery timeline wrote for a production run or moved for its rerun. It appends one on each project that names the deploy's repository as its default (`projects.default_repo`) or as one of its issues' own (`issues.repo`), the projects whose repositories `events.private_repositories` lists too, and none on any other project; a repeat of a stored deploy records nothing and appends nothing. The event's payload is the row as the write left it, the shape `GET /api/v1/deploys` answers, so for a project that names a repository, the rows marked `current` are the lines `dispatch deploys --repo` prints. `events.project_deploys` is a plain view, as the timeline's are: name the projects in the query's `WHERE` by `project`, and ClickHouse moves that filter into `events.dispatch_events`, which the view reads by its sort key. It reads the live table alone: `deploy.written` is newer than the history load, so `events.dispatch_events_history` holds none. `legion_dispatch_reader` reads the view; `legion_reader` reads it through `events.project_deploys_public`, which keeps the rows of projects marked public.

A deploy recorded before the Dispatch release that appends `deploy.written` has no event, so no row, until its program deploys again.

An earlier release's write could append one more `deploy.written` than it stored rows.
Its rerun of a production run could move a row to an earlier completion and so behind a runner-up.
The pass then appended an event for the row that became current, which it did not write, with `current` true.
Without it the runner-up's newest event would still say `current` false, the selection this view reads, and the project would show no current deploy.
The extra event names a deploy id the view already holds, so it adds no row; it only moves the selection.

**Since migration `20261229070239_project_deploys_selection_fact`, `current` reads each deploy's selection fact.** A `deploy.written` payload carries a boolean `current`: true when, after that write, the current pointer of the deploy's `(repo, program)` names this row, and false when it does not. A payload written before the member existed carries none, and counts as a row the pointer may name. So the view marks current the greatest `(deployed_at, deploy_id)` of the rows whose newest payload does not say `current` false, and a stored row can hold the newest `deployed_at` or the greatest `deploy_id` and be history all the same. The member says what was true after that write; the view reads the newest payload of each deploy, so a row whose first write did not make it current and whose newest write did is current.

**Since migration `20270101102303_project_deploys_mixed_rollout`, an older release's later write reopens an earlier `current` false.** While a rollout serves an older Dispatch release beside one that writes the selection fact, the older release still writes deploy rows, and its payloads carry no `current`. Its rerun can move a row behind another and append an event for that row alone, so the other row's newest payload can still say `current` false from an earlier write of the newer release; a later write of the newer release that leaves another row current (a route's history deploy, or a history receipt after the switch) appends an event for its own row alone. So a row whose newest payload says `current` false still counts as one the pointer may name when that payload is older than the newest event of the program without `current`, and no event of the program has said `current` true since that event. Where the program's newest event carries no `current`, every row therefore counts, and the view marks current the greatest `(deployed_at, deploy_id)` of all its rows, as the older release reads it. Once an event of the program says `current` true after its newest event without `current`, every earlier false is final again, and the view reads the selection fact as the paragraph above says.

### events.project_deploys

One row for each project and deploy, the row as its newest `deploy.written` left it (the greatest event id): a production run's rerun writes the same deploy again, moved to its new build, time or attempt.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project the event was appended on: one that names the deploy's repository. |
| `deploy_id` | `UInt64` | Dispatch's id of the deploy. |
| `repo` | `String` | The deployed repository, `owner/name` in lower case. |
| `program` | `String` | The deployed program. |
| `commit_sha` | `String` | The deployed build's commit. |
| `deployed_at` | `DateTime64(6, 'UTC')` | The deployment time; for a production run, its production job's completion. |
| `source` | `String` | `route` (a deploy `dispatch deploy` recorded) or `delivery_run` (a production run that an earlier Dispatch release recorded). |
| `run_id` | `Nullable(UInt64)` | The production run; NULL for a route's deploy. |
| `run_attempt` | `Nullable(UInt32)` | The run's attempt; NULL where GitHub has not supplied one, and for a route's deploy. |
| `url` | `String` | The deploy's URL; empty where its writer gave none. |
| `recorded_at` | `DateTime64(6, 'UTC')` | When Dispatch recorded the deploy. |
| `recorded_by` | `String` | Its writer as `kind:id` (`session:<id>`, `user:<login>`, `system:delivery-timeline`). |
| `generation` | `Nullable(UInt64)` | The roll's generation its sender gave; NULL where it gave none. |
| `image_digest` | `Nullable(String)` | The image digest its sender gave; NULL where it gave none. |
| `config_fingerprint` | `Nullable(String)` | The config fingerprint its sender gave; NULL where it gave none. |
| `written_at` | `DateTime64(3, 'UTC')` | When Dispatch appended the newest `deploy.written` of the deploy on the project. |
| `event_id` | `UInt64` | That event. |
| `current` | `UInt8` | 1 for each program's deployed build as `GET /api/v1/deploys` reads it, of the events the store has ingested: of the deploys of its repository and program the project holds whose newest `deploy.written` does not say `current` false, or says it in an event older than the program's newest event without `current` with no event saying `current` true since, the greatest `deployed_at`, then the greatest `deploy_id`. 0 for every row of a program where no row counts. |

### events.project_deploys_public

`events.project_deploys`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.project_deploys`. |
| `deploy_id` | `UInt64` | As `events.project_deploys`. |
| `repo` | `String` | As `events.project_deploys`. |
| `program` | `String` | As `events.project_deploys`. |
| `commit_sha` | `String` | As `events.project_deploys`. |
| `deployed_at` | `DateTime64(6, 'UTC')` | As `events.project_deploys`. |
| `source` | `String` | As `events.project_deploys`. |
| `run_id` | `Nullable(UInt64)` | As `events.project_deploys`. |
| `run_attempt` | `Nullable(UInt32)` | As `events.project_deploys`. |
| `url` | `String` | As `events.project_deploys`. |
| `recorded_at` | `DateTime64(6, 'UTC')` | As `events.project_deploys`. |
| `recorded_by` | `String` | As `events.project_deploys`. |
| `generation` | `Nullable(UInt64)` | As `events.project_deploys`. |
| `image_digest` | `Nullable(String)` | As `events.project_deploys`. |
| `config_fingerprint` | `Nullable(String)` | As `events.project_deploys`. |
| `written_at` | `DateTime64(3, 'UTC')` | As `events.project_deploys`. |
| `event_id` | `UInt64` | As `events.project_deploys`. |
| `current` | `UInt8` | As `events.project_deploys`. |

## Each issue's review rounds

Migration `20261222150032_review_rounds` makes `events.review_rounds`: each review GitHub took on a pull request Dispatch credits to an issue, in order of submission (INFRA-979 plan row 59).

Its one source is GitHub's `pull_request_review` deliveries on the GitHub lane. They hold every review GitHub took on a repository the App is installed on, whoever posted it: a Legion reviewer, a reviewing session on a dev box or a person. A review GitHub refused is never delivered, so it is no round. The Legion daemon's own record of the reviews it posts (its table `submitted_reviews`) holds only the reviews it posted through `submit_review`, and only from daemon schema 20261217084901 on; a reviewing session's report says what it meant to post, not what GitHub took.

A Legion reviewer's footer, `<!-- legion: {"session": ..., "phase": ..., "head": ..., "entry": ...} -->`, names the session that posted the review; the view reads it from the stored body. A body can quote an earlier footer, as a reply citing the round before does, so the view reads the last footer of the body, the one its writer added (migration `20261224151320_review_rounds_last_footer`; a row stored before that migration keeps the first). The GitHub lane keeps a review's first 49,152 runes (2,048 for a delivery stored before that cap; `body_truncated` says it cut one), so a footer past them is cut off: `footer_state` is then `cut`, from the lane's `legion_footer`, which it computes from the whole body, and `session`, `phase`, `footer_head` and `entry` are empty.

Read it as the timeline's per-issue views are read: name the issues in the query's `WHERE`, by `project` and `issue_key`, and the read joins only those issues' credited pull requests (`events.pull_request_credits`) to their reviews (`events.pull_request_reviews`, by pull request), with `query_plan_join_swap_table = 0`, which the roles `legion_reader` and `legion_dispatch_reader` carry. `legion_dispatch_reader` reads the view and its table; `legion_reader` reads `events.review_rounds_public`.

The migration fills `events.pull_request_reviews` from no row already stored: one-time data work is an agent's task. After Dispatch applies the migration to a store that already holds GitHub's deliveries, an agent runs this once:

```sql
INSERT INTO events.pull_request_reviews (repository, number, review_id, action, fact_key, received_at, payload)
SELECT repository, number, toUInt64OrZero(JSONExtractString(payload, 'review_id')) AS review_id, action, fact_key, received_at, payload
FROM events.github_deliveries
WHERE kind = 'review' AND action IN ('submitted', 'dismissed') AND number != 0 AND review_id != 0;
```

### events.pull_request_reviews

GitHub's review deliveries of each pull request, filled by `events.pull_request_reviews_mv` from each insert into `events.github_deliveries`: each submission and each dismissal of a review, keyed by the pull request, the review and the action, so a copy of a delivery folds into one row once ClickHouse merges. The merge keeps the earliest delivery, whichever was inserted last: the row of the greatest `version`, which is greatest for the earliest `received_at`. Each fact is computed once from the payload, which it does not keep. `legion_reader` does not read it.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `LowCardinality(String)` | The pull request's repository, `owner/name` in lower case. |
| `number` | `UInt64` | Its number. |
| `review_id` | `UInt64` | GitHub's id of the review. |
| `action` | `LowCardinality(String)` | `submitted` or `dismissed`. |
| `fact_key` | `String` | As `events.github_deliveries`. |
| `received_at` | `DateTime64(3, 'UTC')` | As `events.github_deliveries`: when the listener received it. |
| `version` | `UInt64` | Falls as `received_at` rises, before 1970 too: the complement of `received_at`'s milliseconds (a signed count) with the sign bit flipped. A merge, which keeps the row of the greatest version, keeps the earliest delivery. |
| `payload` | `String` | `EPHEMERAL`: the delivery's payload as an insert gives it. |
| `reviewer` | `String` | The login of the review's author. |
| `state` | `LowCardinality(String)` | The review's state, in lower case: `approved`, `changes_requested` or `commented` on a submission, `dismissed` on a dismissal. |
| `commit_id` | `String` | The commit GitHub took the review at. |
| `head_sha` | `String` | The pull request's head when GitHub delivered it. |
| `submitted_at` | `Nullable(DateTime64(3, 'UTC'))` | The review's `submitted_at`; NULL where the payload holds none. |
| `body` | `String` | The review's body, as the GitHub lane keeps it: its first 49,152 runes (2,048 for a delivery stored before that cap). |
| `body_truncated` | `UInt8` | 1 where the GitHub lane cut the body. |
| `legion_footer` | `UInt8` | 1 where the whole body held a Legion footer, `<!-- legion:`. |
| `footer` | `String` | The JSON of the last Legion footer the stored body holds; empty where it holds none. |
| `url` | `String` | The review's page on GitHub. |

### events.review_rounds

Each review GitHub took on a pull request credited to an issue (`events.pull_request_credits`), one row per review: its submitted delivery, each delivery counted once, at its earliest copy. A dismissal whose submission the store does not hold (one submitted before the GitHub lane began) gives no row, and neither does an edit or a comment.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue the pull request is credited to. |
| `repo` | `String` | The pull request's repository, `owner/name` in lower case. |
| `number` | `UInt64` | Its number. |
| `review_id` | `UInt64` | GitHub's id of the review. |
| `round` | `UInt32` | The review's place among the issue's reviews, from 1, in order of `submitted_at`, then `review_id`. |
| `reviewer` | `String` | The login of the review's author. |
| `state` | `String` | Its state when submitted: `approved`, `changes_requested` or `commented`. |
| `head` | `String` | The commit GitHub took it at. |
| `pr_head` | `String` | The pull request's head when GitHub delivered it. |
| `submitted_at` | `DateTime64(3, 'UTC')` | Its `submitted_at`, else when it was delivered. |
| `dismissed_at` | `Nullable(DateTime64(3, 'UTC'))` | When its dismissal was delivered; NULL where it was not dismissed. |
| `footer_state` | `String` | `read` where the stored body holds a Legion footer, `cut` where the whole body held one and the lane's cap cut it off, `none` where the body held none. |
| `session` | `String` | The session the footer names; empty unless `footer_state` is `read`. |
| `phase` | `String` | The phase the footer names. |
| `footer_head` | `String` | The head the footer names. |
| `entry` | `UInt32` | The entry the footer names; 0 where it names none. |
| `body` | `String` | Its body, as `events.pull_request_reviews` keeps it. |
| `body_truncated` | `UInt8` | 1 where the GitHub lane cut the body. |
| `url` | `String` | Its page on GitHub. |

### events.review_rounds_public

`events.review_rounds`' rows of projects marked public, less a review of a repository in `events.private_repositories`, and none at all until Dispatch's first visibility snapshot, whose repositories alone say which are private.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.review_rounds`. |
| `issue_key` | `String` | As `events.review_rounds`. |
| `repo` | `String` | As `events.review_rounds`. |
| `number` | `UInt64` | As `events.review_rounds`. |
| `review_id` | `UInt64` | As `events.review_rounds`. |
| `round` | `UInt32` | The review's place, from 1, among the issue's reviews that this view returns, in order of submission. |
| `reviewer` | `String` | As `events.review_rounds`. |
| `state` | `String` | As `events.review_rounds`. |
| `head` | `String` | As `events.review_rounds`. |
| `pr_head` | `String` | As `events.review_rounds`. |
| `submitted_at` | `DateTime64(3, 'UTC')` | As `events.review_rounds`. |
| `dismissed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.review_rounds`. |
| `footer_state` | `String` | As `events.review_rounds`. |
| `session` | `String` | As `events.review_rounds`. |
| `phase` | `String` | As `events.review_rounds`. |
| `footer_head` | `String` | As `events.review_rounds`. |
| `entry` | `UInt32` | As `events.review_rounds`. |
| `body` | `String` | As `events.review_rounds`. |
| `body_truncated` | `UInt8` | As `events.review_rounds`. |
| `url` | `String` | As `events.review_rounds`. |

## GitHub's deliveries by kind and time

Migration `20261222150031_github_deliveries_by_kind_time` gives `events.github_deliveries` a second order of its rows, the projection `by_kind_time`: every column `SELECT *` names, ordered by (`repository`, `kind`, `received_at`).
It carries no `MATERIALIZED` column, which `SELECT *` leaves out: the parsed fields from `state` to `submitted_at` are in none of its parts, and a read that names one of them reads the table in its own order ("GitHub's parsed pull request and review fields").
A read of one kind of delivery over a window, such as the pull requests closed since a day, reads from it where it reads fewer granules than the table's own order, (`repository`, `fact_key`), through `events.github_deliveries_public` too; ClickHouse chooses (`optimize_use_projections`, on by default).
`EXPLAIN indexes = 1, projections = 1` names the step that reads it, `ReadFromMergeTree (by_kind_time)`; on ClickHouse 26.8 `system.query_log`'s `projections` names no projection that a read through a view uses.
The table's `deduplicate_merge_projection_mode` is `rebuild`: a ReplacingMergeTree takes a projection only with that setting, and a merge builds the merged part's projection again from the rows it keeps.
The projection holds a second copy of each row: in the store's test of 160,000 deliveries with 1,000-byte bodies, the table took 11.2 MB on disk, 4.9 MB of it the projection's.

A part inserted after the migration has the projection, and so does a part a merge writes. A part written before it has none, and a read reads that part in the table's own order; a part whose projection was written before a column was added to the table holds no file of that column, and a read of the column through the projection computes it from `payload`, unless the part itself holds the column: ClickHouse then reads the part in the table's own order.
After Dispatch has applied the migration, and every later migration that adds a column `SELECT *` names to the table (a `MATERIALIZED` column it does not name), an agent builds the projection of those parts once, each a mutation that every replica runs:

```sql
ALTER TABLE events.github_deliveries CLEAR PROJECTION by_kind_time SETTINGS mutations_sync = 2;
ALTER TABLE events.github_deliveries MATERIALIZE PROJECTION by_kind_time SETTINGS mutations_sync = 2;
```

`MATERIALIZE PROJECTION` alone builds it in each part that has none and leaves a part that has one as it is, so `CLEAR PROJECTION` goes first wherever the projection was added before a column; until `MATERIALIZE` ends, a read of a cleared part reads it in the table's own order and answers the same.
In the store's test the two took 0.84 to 0.89 s for 160,000 rows, and `MATERIALIZE` alone 0.43 to 0.58 s; on 3,000,000 generated deliveries of 745 bytes on average, one part of 3.55 GiB with its projection, `CLEAR` took 14 ms and `MATERIALIZE` 38.4 s, at a peak of 539 MiB (`system.part_log`), on ClickHouse 26.8 on a shared 8-core host.
The table's size, which says how long they take, is `SELECT sum(rows), formatReadableSize(sum(bytes_on_disk)) FROM system.parts WHERE database = 'events' AND table = 'github_deliveries' AND active`, and each mutation's progress `SELECT command, parts_to_do, is_done, latest_fail_reason FROM system.mutations WHERE database = 'events' AND table = 'github_deliveries' AND NOT is_done`.

## GitHub's parsed pull request and review fields

Migration `20261223092457_github_deliveries_parsed_fields` gives `events.github_deliveries` eleven `MATERIALIZED` columns, the fields a reader of GitHub's pull requests and reviews parses from each payload: `state`, `merged`, `head_sha`, `head_ref`, `base_ref`, `merge_commit_sha`, `review_id`, `review_state`, `commit_id`, `author` and `submitted_at` (their meanings are under `events.github_deliveries`).
Each column's expression is that reader's parse of the stored payload, and ClickHouse computes it at each insert, so a read of the fields reads a few bytes a row in place of the payload; none throws, and a payload that is not JSON gives `''`, `false`, `0` or NULL.
`SELECT *` leaves a `MATERIALIZED` column out: a read names the columns, `SELECT *` of the table and `events.github_deliveries_public` answer the columns they answered before the migration, and `legion_reader` reads none of the eleven.
The projection `by_kind_time` carries none of them either, so a read that names one reads the table in its own order, by the first column of its sort key, `repository`, where it filters by repository.
A `LowCardinality(String)` column reads as `LowCardinality(String)`: a view that answers `String` casts it.

Measured on 3,000,000 generated deliveries (5% pull requests, 2.5% reviews, payloads of 745 bytes on average) in one part of 3.01 million rows, 3.6 GiB with its projection, on ClickHouse 26.8 on a shared 8-core host:

- Insert: one minute of the copier's traffic, 3,000 deliveries into `events.bus_in` in 600 inserts of 5 (batches of 100 ms at that rate), took 93.8 and 95.0 s of the server's CPU without the columns and 95.7 and 98.0 s with them, each insert 252 to 261 ms (median); in 30 inserts of 100, 5.1 and 5.1 s without and 5.2 and 6.6 s with (`system.query_log`, the asynchronous inserts' flushes). The eleven parses alone take 27 ms of one thread over the same 3,000 payloads; the rest is the views under `events.bus_in`, the same with the columns as without.
- The one-time step below: `MATERIALIZE COLUMN` of the eleven took 25.0 s for the part, at a peak of 60 MiB (`system.part_log`). It read 2.1 GiB (`payload` and `kind`) and wrote 43 MiB of columns, about 15 bytes a row, and it hard-linked every file of the part's projection, as it did the part's other columns: the projection holds none of the eleven, so the mutation rewrites none of its parts. `MATERIALIZE PROJECTION by_kind_time` over the part, which had its projection already, took 4.4 s, at a peak of 11 MiB, and built nothing.
- A read of one repository's pull request and review items with their parsed fields, as the git-facts job's view reads them (`kind IN ('pr', 'review') AND number > 0 AND repository IN (...)`, 4 threads, median of 5): before the migration the live parse read the projection, 69,344 rows and 58.5 MB in 385 ms for the largest repository (25,116 items), and 28,384 rows and 18.4 MB in 84 ms for a small one (4,907 items). After the one-time step the columns read the table by `repository`, 372,448 rows and 52.0 MB in 75 ms, and 85,728 rows and 12.0 MB in 48 ms, and answer as the live parse over the same rows (their count and a hash of every row).

A part written before the migration holds none of the columns, and a read computes each from that part's payload, at the live parse's cost, until a merge rewrites the part or the step below writes them.
After Dispatch has applied the migration, an agent runs this once, each statement a mutation that every replica runs and that returns when it has finished on every replica:

```sql
ALTER TABLE events.github_deliveries MATERIALIZE PROJECTION by_kind_time SETTINGS mutations_sync = 2;
ALTER TABLE events.github_deliveries MATERIALIZE COLUMN state, MATERIALIZE COLUMN merged, MATERIALIZE COLUMN head_sha, MATERIALIZE COLUMN head_ref, MATERIALIZE COLUMN base_ref, MATERIALIZE COLUMN merge_commit_sha, MATERIALIZE COLUMN review_id, MATERIALIZE COLUMN review_state, MATERIALIZE COLUMN commit_id, MATERIALIZE COLUMN author, MATERIALIZE COLUMN submitted_at SETTINGS mutations_sync = 2;
```

The order is the point of the step: `MATERIALIZE COLUMN` starts only once `by_kind_time`'s one-time `MATERIALIZE PROJECTION` (above) has finished, never beside it, since a part that both are pending on can take them in one rewrite.
The first statement is that `MATERIALIZE PROJECTION`. ClickHouse applies a table's mutations to each part in order, so it returns only once it, and every mutation before it, an agent's run of the projection's own step among them, has finished on every replica; where that step has run already, it builds nothing.
Where the projection's step needs its `CLEAR PROJECTION` (a column `SELECT *` names was added after the projection was built), run that step whole first.
The progress query above, before the second statement, answers no row once every mutation has finished.

Three `DEFAULT` columns of the table are parsed from `payload` too: `named_repository`, `repository_id` and `repository_node_id`. No agent stores them: migration `20261227035900_github_deliveries_repository_columns_stored` runs `MATERIALIZE COLUMN` of the three, one mutation, for the parts written before they were added.
Preferably deploy a release that holds the migration after `by_kind_time`'s `MATERIALIZE PROJECTION`: if both are pending, ClickHouse may rewrite whole parts once, with the same result. The migration does not check this.
To see whether that step has finished, run both of these on each server, as a login that can see the table: `ts_health`, or `default` through `kubectl -n <namespace> exec <n>-0 -c clickhouse -- clickhouse-client`:

```sql
SELECT count() AS active_parts, countIf(NOT has(projections, 'by_kind_time')) AS without_projection, sum(rows), formatReadableSize(max(bytes_on_disk)) FROM system.parts WHERE database = 'events' AND table = 'github_deliveries' AND active;
SELECT mutation_id, command, create_time, parts_to_do, is_done, latest_fail_reason FROM system.mutations WHERE database = 'events' AND table = 'github_deliveries' ORDER BY create_time DESC LIMIT 20;
```

It has finished where `active_parts` is above 0, `without_projection` is 0 and every mutation listed has `is_done` 1.
`active_parts` 0 is not a pass: the login is blind. `system.parts` and `system.mutations` leave out a table the login holds no grant on, so for such a login the progress query above answers no row too.

The migration does not wait for its mutation: it sets no `mutations_sync`, so the runner records it once ClickHouse has queued the mutation, and the progress query shows the mutation until every part is done.
It can run again, with the same result: ClickHouse leaves a `DEFAULT` column that a Wide part already holds as it is, and writes a Compact part's data file again with the same values. A `MATERIALIZED` column, as the eleven are, it writes again at each run.
On one Wide part of 1,000,000 generated deliveries of about 1,050 bytes, 1.95 GiB with its projection, on ClickHouse 26.8 with two replicas on one 8-core host, the mutation took 4.5 and 4.8 s, read 1.01 GiB (`payload`), wrote 0.9 MiB and hard-linked every other file, the projection's among them. A Compact part keeps all its columns in one data file, which the mutation rewrites. A read of `named_repository` over the part fell from 1,083 to 19 bytes a row.

## Dispatch's reads

Migration `20261222150030_dispatch_reads` makes the views whose numbers Dispatch shows.
Dispatch computes no flow number of its own: each number its Legion board shows is a column of one of these views or of the timeline's window views (`events.stage_stats`, `events.issue_type_summaries`), read as a user of `legion_dispatch_reader` (the login `DISPATCH_CLICKHOUSE_READ_USER` names; `telemetry.Reader`).
Each of Dispatch's reads names one project, keeps the rows of the projects the viewer sees (`project = '<project>' AND has(<the viewer's projects>, project)`), and reads its view by the sort key of the table under it.

- The board of a public project reads, for its issues, each issue's segments (`events.issue_segment_figures`) and stage visits (`events.issue_stage_figures`), and the project's `events.stage_stats` and `events.issue_type_summaries` over the last 7 days. While a project is private, its board reads none of these views and shows none of their numbers, and a public project's board reads none of them for a private project's issue. The two per-issue views are plain views over the stored timelines (`events.issue_timeline_rows`): name the project and its issues in the `WHERE` (`WHERE project = 'ACME' AND issue_key IN ('ACME-1', 'ACME-2')`), and ClickHouse reads their stored rows by key. They are as far behind each issue's newest change as "Each issue's timeline" says.
- The project views, `events.project_ci_runs`, `events.project_ci_jobs` and `events.project_lead_times`, are parameterized views of one project (`project`, a project key, not a pattern) and a window (`since` and `until`, `since` included). No Dispatch page reads them since the project Delivery and Pipeline pages were removed; they stay for other readers.
- The CI views read `events.ci_runs` and `events.ci_jobs` by repository, the first column of their sort keys, for the repositories the project's newest snapshot row of `events.project_visibility` lists (its default repository and each repository one of its issues names, as Dispatch's last boot read them; a project with no snapshot row has none). They keep each run attempt's and each job's newest row, of the greatest `action_rank`, as the CI queries under "Queries" read them, and count only those whose newest action is `completed`. A conclusion counts as success (`success`), failure (`failure`, `timed_out`, `startup_failure`) or cancelled (`cancelled`); any other, such as `skipped` or `neutral`, counts in `runs` or `results` alone. Each attempt of a run counts as a run.
- The lead times read the pull requests credited to the project's issues from `events.issue_pull_requests`, which reads the credits by project, dated as that view dates them.
- The percentiles are linear between the two nearest values (`quantileExactInclusive`, a spreadsheet's `PERCENTILE.INC`), and NULL where no value is.

Each view's `_public` twin keeps the rows of projects marked public, and `legion_reader` reads the twins alone.
The CI twins also keep a repository only when no project not marked public names it (`events.private_repositories`), and none before Dispatch's first snapshot, as `events.ci_runs_public` does; the lead times' twin reads `events.issue_pull_requests_public`, which keeps out a pull request of such a repository.

### events.issue_segment_figures

Each issue's segments of one kind and name, from its stored timeline (`events.issue_timeline`), one row for each project, issue, kind and segment: the board's time of each issue. Filter by `project` and `issue_key`; an issue no refresh has stored yet has no row.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `issue_type` | `String` | As `events.issue_lives`. |
| `kind` | `String` | `stage` or `wait`, as `events.issue_intervals`. |
| `segment` | `String` | As `events.issue_intervals`. |
| `segments` | `UInt64` | The issue's segments of that kind and name. |
| `minutes` | `Float64` | Their minutes; an open one runs to now at the read. |
| `open` | `UInt8` | 1 when one of them runs to now. |
| `computed_at` | `DateTime64(3, 'UTC')` | When the refresh computed the issue's segments. |

### events.issue_stage_figures

Each issue's visits of each stage, from its stored row (`events.issue_timeline_rows`' `visits`, as `events.stage_visits` gave them), one row for each project, issue, issue type and stage: the board's visits, send-backs and repeats of each issue. Filter by `project` and `issue_key`; an issue no refresh has stored yet has no row.

Each row takes one union, of the visits of its own project, issue, issue type and stage. So two stages of an issue that run at once each count the time they share, and an issue's `minutes` can add up to more than its elapsed time: for shares that add to 1, read `events.stage_stats`, whose hours are of `events.issue_intervals`' segments.

A visit's number is a `UInt16` (`visits`' `visit`), so an issue's visits of one stage are numbered rightly up to 65,535. A row of more visits is out of range: the numbers start again at 0, `repeat_visits` misses each later visit numbered 0 or 1, and `repeat_minutes` takes each later visit numbered 1 for a first visit.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The issue's project. |
| `issue_key` | `String` | The issue. |
| `issue_type` | `String` | As `events.issue_lives`. |
| `stage` | `String` | The stage, as `events.stage_visits`. |
| `visits` | `UInt64` | The issue's visits of the stage. |
| `open_visits` | `UInt64` | Those no record has ended. |
| `minutes` | `Float64` | The length of the union of the row's ended visits, from their exact starts and ends: an instant that several of them share counts once. A visit adds none where it is open, its start or end is missing, or its end is not after its start. |
| `send_backs` | `UInt64` | The visits a return sent back (`return_row` not empty). |
| `repeat_visits` | `UInt64` | The stage's second visit and later (`visit` above 1). |
| `repeat_minutes` | `Float64` | What the ended repeat visits add to the first visit: `minutes` less the union of the row's ended visits numbered 1 that have a start and a later end, so a repeat inside the first visit adds none. All of `minutes` where the row holds no such visit: the first visit is open, its start is missing, it does not end after its start, or it is of another issue type, so that no visit of the row is numbered 1. |
| `open_since` | `Nullable(DateTime64(3, 'UTC'))` | The start of the earliest open visit; NULL where none is open or its start is missing. |
| `computed_at` | `DateTime64(3, 'UTC')` | When the refresh computed the issue's visits. |

### events.project_ci_runs

A parameterized view (`project`, `since`, `until`): the workflow runs of one project's repositories (see "Dispatch's reads") that started in the window and completed, each run attempt once, by its newest row. One row for each repository, workflow and event, for each UTC day of the runs' starts and for the whole window.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `workflow` | `String` | The workflow's name (`events.ci_runs`' `name`). |
| `event` | `String` | What started the runs, as `events.ci_runs`. |
| `period` | `String` | `day` or `window`. |
| `period_start` | `Date` | The day of the runs' start, or the window's first day (`since`'s). |
| `runs` | `UInt64` | The completed run attempts. |
| `success` | `UInt64` | Those that succeeded. |
| `failure` | `UInt64` | Those that failed, timed out or failed to start. |
| `cancelled` | `UInt64` | Those cancelled. |
| `success_rate` | `Nullable(Float64)` | `success` over `success` and `failure`; NULL where neither is. |
| `p50_minutes` | `Nullable(Float64)` | The median minutes from an attempt's start (`run_started_at`) to its end (`updated_at`), of those that succeeded or failed; NULL where none did. |
| `p90_minutes` | `Nullable(Float64)` | Their 90th percentile; NULL where none did. |

### events.project_ci_jobs

A parameterized view (`project`, `since`, `until`): the jobs of one project's repositories (see "Dispatch's reads") that completed in the window, each job once, by its newest row. One row for each repository, workflow and job name.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `repository` | `String` | The repository, `owner/name` in lower case. |
| `workflow` | `String` | The workflow's name (`events.ci_jobs`' `workflow_name`). |
| `job` | `String` | The job's name. |
| `results` | `UInt64` | Its completed jobs. |
| `success` | `UInt64` | Those that succeeded. |
| `failure` | `UInt64` | Those that failed, timed out or failed to start. |
| `cancelled` | `UInt64` | Those cancelled. |
| `p50_minutes` | `Nullable(Float64)` | The median minutes from a runner's start (`started_at`) to the completion, of those that succeeded or failed; NULL where none did. |
| `p90_minutes` | `Nullable(Float64)` | Their 90th percentile; NULL where none did. |
| `last_failed_at` | `Nullable(DateTime64(3, 'UTC'))` | The completion of its newest failure; NULL where none failed. |
| `last_failed_run_id` | `Nullable(UInt64)` | That failure's workflow run; NULL where none failed. |

### events.project_lead_times

A parameterized view (`project`, `since`, `until`): the pull requests credited to one project's issues (`events.issue_pull_requests`) that merged in the window, from their opening to their merge as that view dates them. One row for each UTC day of the merges and one for the whole window.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | The project. |
| `period` | `String` | `day` or `window`. |
| `period_start` | `Date` | The day of the merges, or the window's first day (`since`'s). |
| `merged` | `UInt64` | The pull requests that merged in it. |
| `p50_minutes` | `Nullable(Float64)` | The median minutes from opening to merge, of those whose opening the store holds; NULL where none is. |
| `p90_minutes` | `Nullable(Float64)` | Their 90th percentile; NULL where none is. |
| `max_minutes` | `Nullable(Float64)` | The longest; NULL where none is. |

### events.issue_segment_figures_public

`events.issue_segment_figures`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_segment_figures`. |
| `issue_key` | `String` | As `events.issue_segment_figures`. |
| `issue_type` | `String` | As `events.issue_segment_figures`. |
| `kind` | `String` | As `events.issue_segment_figures`. |
| `segment` | `String` | As `events.issue_segment_figures`. |
| `segments` | `UInt64` | As `events.issue_segment_figures`. |
| `minutes` | `Float64` | As `events.issue_segment_figures`. |
| `open` | `UInt8` | As `events.issue_segment_figures`. |
| `computed_at` | `DateTime64(3, 'UTC')` | As `events.issue_segment_figures`. |

### events.issue_stage_figures_public

`events.issue_stage_figures`' rows of projects marked public.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.issue_stage_figures`. |
| `issue_key` | `String` | As `events.issue_stage_figures`. |
| `issue_type` | `String` | As `events.issue_stage_figures`. |
| `stage` | `String` | As `events.issue_stage_figures`. |
| `visits` | `UInt64` | As `events.issue_stage_figures`. |
| `open_visits` | `UInt64` | As `events.issue_stage_figures`. |
| `minutes` | `Float64` | As `events.issue_stage_figures`. |
| `send_backs` | `UInt64` | As `events.issue_stage_figures`. |
| `repeat_visits` | `UInt64` | As `events.issue_stage_figures`. |
| `repeat_minutes` | `Float64` | As `events.issue_stage_figures`. |
| `open_since` | `Nullable(DateTime64(3, 'UTC'))` | As `events.issue_stage_figures`. |
| `computed_at` | `DateTime64(3, 'UTC')` | As `events.issue_stage_figures`. |

### events.project_ci_runs_public

`events.project_ci_runs` (`project`, `since`, `until`) for a project marked public, keeping only a repository no project not marked public names (`events.private_repositories`); no row before Dispatch's first snapshot, and none for any other project.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.project_ci_runs`. |
| `repository` | `String` | As `events.project_ci_runs`. |
| `workflow` | `String` | As `events.project_ci_runs`. |
| `event` | `String` | As `events.project_ci_runs`. |
| `period` | `String` | As `events.project_ci_runs`. |
| `period_start` | `Date` | As `events.project_ci_runs`. |
| `runs` | `UInt64` | As `events.project_ci_runs`. |
| `success` | `UInt64` | As `events.project_ci_runs`. |
| `failure` | `UInt64` | As `events.project_ci_runs`. |
| `cancelled` | `UInt64` | As `events.project_ci_runs`. |
| `success_rate` | `Nullable(Float64)` | As `events.project_ci_runs`. |
| `p50_minutes` | `Nullable(Float64)` | As `events.project_ci_runs`. |
| `p90_minutes` | `Nullable(Float64)` | As `events.project_ci_runs`. |

### events.project_ci_jobs_public

`events.project_ci_jobs` (`project`, `since`, `until`) for a project marked public, keeping only a repository no project not marked public names (`events.private_repositories`); no row before Dispatch's first snapshot, and none for any other project.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.project_ci_jobs`. |
| `repository` | `String` | As `events.project_ci_jobs`. |
| `workflow` | `String` | As `events.project_ci_jobs`. |
| `job` | `String` | As `events.project_ci_jobs`. |
| `results` | `UInt64` | As `events.project_ci_jobs`. |
| `success` | `UInt64` | As `events.project_ci_jobs`. |
| `failure` | `UInt64` | As `events.project_ci_jobs`. |
| `cancelled` | `UInt64` | As `events.project_ci_jobs`. |
| `p50_minutes` | `Nullable(Float64)` | As `events.project_ci_jobs`. |
| `p90_minutes` | `Nullable(Float64)` | As `events.project_ci_jobs`. |
| `last_failed_at` | `Nullable(DateTime64(3, 'UTC'))` | As `events.project_ci_jobs`. |
| `last_failed_run_id` | `Nullable(UInt64)` | As `events.project_ci_jobs`. |

### events.project_lead_times_public

`events.project_lead_times` (`project`, `since`, `until`) for a project marked public, over the pull requests `events.issue_pull_requests_public` keeps: none of a repository a project not marked public names, and none before Dispatch's first snapshot. No row for any other project. Those pull requests are the issues' stored rows (migration `20261223050000_stored_timeline_readers`), so a merge counts here once the refresh has computed its issue again.

| Column | Type | Meaning |
| --- | --- | --- |
| `project` | `LowCardinality(String)` | As `events.project_lead_times`. |
| `period` | `String` | As `events.project_lead_times`. |
| `period_start` | `Date` | As `events.project_lead_times`. |
| `merged` | `UInt64` | As `events.project_lead_times`. |
| `p50_minutes` | `Nullable(Float64)` | As `events.project_lead_times`. |
| `p90_minutes` | `Nullable(Float64)` | As `events.project_lead_times`. |
| `max_minutes` | `Nullable(Float64)` | As `events.project_lead_times`. |

## The delivery ledger

Migration `20270101115533_delivery_ledger` is the first part of the ledger that tells a reader where the store is complete for a repository and an event kind, so that it can trust the store there and read GitHub elsewhere.
The ledger sends no request of its own, to GitHub or to anything else: it has no schedule, and its tables and views read only rows that the listener and the readers write.
A reader adds a record of an authoritative read it already sends as main sends it, and the ledger checks it and compares it with the deliveries the store holds.
Migration `20270102000552_authoritative_read_objects` lets a record keep each object of its listing as GitHub returned it (`returned`), and carries it through the views to a reader (`object`, `newest_listed_object`, `events.delivery_record_answers`). No check reads it, so no reason and no coverage changes with it, and a record without it is as before.

What this part holds, and what waits for later parts:

- It keeps each `workflow_job` and `workflow_run` delivery under its GUID and its run attempt (`events.ci_job_deliveries`, `events.ci_run_deliveries`), from this migration on. A delivery stored before it is in `events.ci_jobs` or `events.ci_runs` alone. Neither table expires a row.
- No login may insert a record yet. The part that makes the readers' logins grants each INSERT on `events.authoritative_reads` and SELECT on its own `events.delivery_coverage_<login>`.
- Nothing repairs a hole. An object a record lists and the store lacks is shown (`events.delivery_absent_objects`), not stored; reading a missed delivery from GitHub's delivery log waits for the listener's redelivery work, and so does `retained_from`, the oldest delivery that log still lists.
- The readers' scopes (`events.delivery_reader_scopes`) are written in the migration from the store reads of each reader's plan row; a later migration replaces the view to change one.

Each view but the scopes takes the repository (`repository`, in any case) and the time to read from (`since`, `DateTime64(3, 'UTC')`), and reads the records of that repository whose read started at or after `since`: read `events.delivery_coverage_spend_loader(repository = 'owner/name', since = '…')`. `events.delivery_reader_kinds` takes the repository alone, and `events.delivery_coverage_by_login` takes `login` too.
A read costs what the records and the store's rows from `since` on cost, not the repository's whole history: the records sort by repository and the day the read started.
Pass the earliest time whose windows or attempts you need.
Read the views with the analyzer, ClickHouse's default: the former planner of ClickHouse 26.8.34.13 (`enable_analyzer = 0`) fails on `events.authoritative_read_checks` (`UNKNOWN_IDENTIFIER`, 47, missing columns), which each view but the scopes and `events.delivery_reader_kinds` reads.

A consumer trusts the store only inside `[origin, reconciled_through)` of a repository's `workflow_run` row, and only for an attempt whose `workflow_job` row is covered. For any other interval or attempt it makes its own read, as main does, and may record it. No row for an attempt means no coverage, not an empty one.
What a row certifies (`certifies`), by kind:

- `workflow_run` (`created runs`): which runs were created in each window, including that a workflow had none. Not the newest attempt or current status of any run: a rerun keeps the run's `created_at`, and GitHub can send no delivery for it.
- `workflow_job` (`job set`): the job set of that completed attempt. Not that no newer attempt exists, and not each job's conclusion: deliveries of one job can disagree, and `events.ci_job_deliveries` keeps each. A rerun of failed jobs copies each passed job into the new attempt under a new job id, and GitHub sends no delivery for a copy, so only a recorded jobs listing of that attempt finds the copies.
- Every other kind (`nothing`): no recorded read covers it.

### events.ci_job_deliveries

Each `workflow_job` delivery, one row per GUID, written by a view of each row inserted into `events.ci_jobs` before any merge. `events.ci_jobs` keeps one row per job attempt, so two deliveries of one action with different conclusions replace each other there; here both stay, and the same GUID delivered again is one row (read with `FINAL`).
Its columns are `repository`, `run_id`, `run_attempt`, `job_id`, `delivery_id`, `action`, `action_rank`, `status`, `conclusion`, `name`, `head_sha`, `created_at`, `started_at`, `completed_at`, `received_at` and `written_at`, each as in `events.ci_jobs`; `delivery_id` is the delivery's GUID.

### events.ci_run_deliveries

Each `workflow_run` delivery, one row per GUID, as `events.ci_job_deliveries` keeps each job's. Its columns are `repository`, `run_id`, `run_attempt`, `delivery_id`, `action`, `action_rank`, `status`, `conclusion`, `workflow_id`, `name`, `path`, `event`, `head_sha`, `created_at`, `run_started_at`, `updated_at`, `received_at` and `written_at`, each as in `events.ci_runs`.

No row of either table expires. A `workflow_job` delivery takes 55.2 bytes on disk and a `workflow_run` delivery 82.6, measured after a final merge on the 615,363 job and 57,020 run deliveries of public repositories stored from 2026-12-31T23:56Z to 2027-01-01T11:51Z. At the busiest hour the store has a record of (97,253 job and 11,159 run deliveries an hour, the `workflow_job` and `workflow_run` loads of `ciEventsLimit` in `packages/envoy/topology/topology.go`) for every hour of a day, the two tables grow by at most 151 MB a day, 55.1 GB a year, on each replica; the public deliveries of those 12 hours grow them by 77.4 MB a day.

### events.authoritative_reads

One row per authoritative read a reader sends: the whole runs listing of a `created` range (`workflow_run`), or the whole jobs listing of one run attempt (`workflow_job`). A read that a refused page ended is recorded as it ended, or not at all; the checks cover nothing with it. Read it with `FINAL`: the same read (the same `read_id`, `started_at` and content) recorded again by the same login is one row, and a read with the same `read_id` and `started_at` but other content, its `returned` objects included, is a row of its own, so it cannot erase what an earlier one listed. Rows sort by repository and the day the read started, and no row expires.
`login` and `recorded_at` are the store's: an insert that names either is refused (`ILLEGAL_COLUMN`, 44), and where the setting `insert_allow_materialized_columns = 1` lets it name them, the constraints refuse a `login` other than the inserting user, a `recorded_at` more than a minute ahead of the store's clock and a `repository` not in lower case (`VIOLATED_CONSTRAINT`, 469). So no login records a read as another's.
A record that gives `returned` gives one object for each element of `objects`, at its place: a JSON object that holds that element's `id` and `run_attempt` (as integers of at least 0), `status` (a string) and `conclusion` (a string, or null where the element's is `''`), a job the record's `run_id` (an integer of at least 0), and a run its `created_at` (null where the element's is). The constraint `returned_are_the_listed_objects` refuses any other (`VIOLATED_CONSTRAINT`, 469), so the typed keys the checks read are the returned object's own. It reads each integer's sign, since `JSONExtractUInt` reads -1 as 0: a -1 where 0 is listed is refused. A reader stores each object's text as it received it, with no field built or left out.
A job object takes about 234 bytes on disk and 2,146 bytes as text: measured on 8,540 completed jobs of 660 attempts of public repositories created on 2027-01-01, each rebuilt in the shape of GitHub's jobs listing from `events.ci_jobs_public` (its steps included), under ClickHouse's default compression. A day of 8,558 job ids so adds about 2.0 MB.

| Column | Type | Meaning |
| --- | --- | --- |
| `repository` | `String` | `owner/name`, in lower case. |
| `kind` | `LowCardinality(String)` | `workflow_run` or `workflow_job`. |
| `read_id` | `String` | The reader's id of the read. |
| `login` | `LowCardinality(String)` | `MATERIALIZED currentUser()`: the login that inserted the row. |
| `request` | `String` | The URL of the listing's first page, without its `page` parameter: `https://api.github.com/repos/owner/name/actions/runs?created=<from>..<to>&per_page=<n>` (`exclude_pull_requests` may be added), or `https://api.github.com/repos/owner/name/actions/runs/<run_id>/attempts/<run_attempt>/jobs?per_page=<n>`, with `<from>` and `<to>` as `YYYY-MM-DDTHH:MM:SSZ`. |
| `created_from`, `created_to` | `Nullable(DateTime('UTC'))` | The `created` range sent, both ends included (`workflow_run`). |
| `run_id`, `run_attempt` | `UInt64`, `UInt32` | The attempt listed (`workflow_job`); 0 for a runs listing. |
| `attempt_status` | `LowCardinality(String)` | The attempt's status as the reader knew it when it read (`workflow_job`): `completed` alone can cover. |
| `per_page` | `UInt16` | The page size sent. |
| `total_count` | `Nullable(UInt64)` | The listing's `total_count`; null where no page gave one. |
| `started_at`, `finished_at` | `DateTime64(3, 'UTC')` | When the reader sent the first page and had the last. |
| `pages` | `Array(Tuple(page UInt32, status UInt16, total_count Nullable(UInt64), objects UInt32))` | Each page sent: its number, HTTP status, `total_count` and how many objects it returned. |
| `objects` | `Array(Tuple(page UInt32, id UInt64, run_attempt UInt32, status String, conclusion String, created_at Nullable(DateTime('UTC'))))` | Each run or job returned, with the page it was on, its attempt, status and conclusion, and a run's `created_at`. The checks read these keys. |
| `returned` | `Array(String)` | Each element of `objects` as GitHub returned it, at the same place: the object's JSON text, every field GitHub gave. Empty where the reader sent none, as in each record written before `20270102000552_authoritative_read_objects`. |
| `recorded_at` | `DateTime64(3, 'UTC')` | `MATERIALIZED now64(3, 'UTC')`: the store's clock at the insert. |

### events.delivery_reader_scopes and events.delivery_reader_kinds

`events.delivery_reader_scopes` holds the repositories and kinds each reader's records count for and its view holds: `login`, `repository` (`owner/name`, `owner/*` for each repository of an owner, or `*`) and `kind`. `*` stands with the kinds no recorded read covers. A record whose login, repository and kind match no row is `out of scope` and advances nothing.
`events.delivery_reader_kinds(repository)` is each `login` and `kind` whose scope names the repository: the one match the checks and the readers' views read. It reads the scopes with the rights of the login that reads it (`SQL SECURITY INVOKER`), and the views that read it do so as their definer: with `enable_analyzer = 0`, ClickHouse 26.8.34.13 lets a login with no grant on a parameterized view of `SQL SECURITY DEFINER` read it.

### events.authoritative_read_checks

Each record of the repository from `since`, read with `FINAL`, with its columns, `in_scope`, `lists_objects` (in scope, of a known kind, and its `request` is the listing its columns name), the first check it fails as `reason`, and `complete` (`reason = ''`). No check builds an array from a number the record gives, so a wrong `total_count` is a reason, not an error. The checks, in order:

| `reason` | The record |
| --- | --- |
| `out of scope` | Its login, repository and kind match no row of `events.delivery_reader_scopes`. |
| `unknown kind` | Is of neither `workflow_run` nor `workflow_job`. |
| `other request` | Its `request` is not the listing its columns name: another host, path, repository, run or attempt, a parameter the listing form above does not have (such as `status`, `branch`, `event`, or a workflow's own runs), a parameter twice, or a `created` or `per_page` that differs from the record's. |
| `refused page` | Has a page whose status is not 200. |
| `no total count` | Has no `total_count`, or `per_page` 0. |
| `missing pages` | Does not hold pages 1 to N exactly once each, N = max(1, ceil(`total_count` / `per_page`)). |
| `inconsistent totals` | Has a page whose `total_count` differs from the record's. |
| `duplicate identities` | Lists an id twice, as when a page repeats an object where GitHub's listing moved under the read. |
| `short record` | Lists fewer or more objects than `total_count`, or 1,000 runs or more: GitHub's runs listing stops at 1,000 for a `created` filter, so the reader splits such a range. |
| `page sizes` | Has a page other than the last that is not full, or a page whose `objects` count differs from the objects listed on it. |
| `open interval` | Started after it finished, or finished after it was recorded. For `workflow_run`: lacks either end of its range, its range is reversed or ends less than 5 minutes before the read started, it names an attempt, or it lists a run created outside the range, with no `created_at` or at attempt 0. For `workflow_job`: it names a range, its attempt is not `completed`, or it lists a job that is not `completed` or is of another attempt. |

A `total_count` of 0 from pages that all answered 200 is complete: the range or the attempt had none.

### events.delivery_record_objects

Each object GitHub listed on a page answered 200 of each record that lists objects, complete or not: `repository`, `kind`, `login`, `read_id`, `complete`, `started_at`, `run_id`, `run_attempt`, `job_id` (0 for a run), `listed_status`, `listed_conclusion`, `created_at`, `window_start` (the run's 15-minute window), `listed_rank`, and what the store holds for it where consumers read it: `stored` (`events.ci_runs` holds that run attempt, or `events.ci_jobs` that job of that attempt) and `stored_rank` (the highest action there, 0 where none).
Both ranks are on the store's scale, runs `requested` 1, `in_progress` 2, `completed` 3, and jobs `queued` 1, `waiting` 2, `in_progress` 3, `completed` 4; a listed status that is none of these ranks 1.
Its last column, `object`, is the object as GitHub returned it (the record's element of `returned` at its place), or `''` where the record returned none.

### events.delivery_absent_objects

Each object of `events.delivery_record_objects` whose `stored_rank` is below its `listed_rank`, once per (`repository`, `kind`, `run_id`, `run_attempt`, `job_id`) however many records or deliveries name it: `reason` (`no delivery` where the store holds no row of it, `behind the record` where it holds an earlier action), `highest_listed_rank`, `store_rank`, the newest record's `newest_listed_status`, `newest_listed_conclusion`, `newest_login`, `newest_read_id` and `newest_started_at`, the run's `run_window_start`, and `records`, how many reads list it, a read being one `login`, `read_id` and `started_at` (two records of one read with other content count once). Its last column, `newest_listed_object`, is the object as the newest record (the record of `newest_read_id`) returned it, or `''` where that record returned none.

### events.delivery_windows

Each 15-minute UTC window of the repository, from the first window that an in-scope `workflow_run` record or an absent listed run touches (never one before the window that holds `since`) to the last closed one: `repository`, `window_start`, `window_end`, `matched` and `reason`.
A window is matched where a complete record's range holds the whole window, and the store holds, at any status, each run attempt that any record of `events.delivery_record_objects` lists as created in it, whoever recorded it and whether it is complete or not; a window in which no record lists a run is matched too.
Otherwise `reason` is the first that applies: `absent objects` (a complete record covers it and a run attempt listed there is absent), the reason of the newest in-scope record whose range overlaps it (`short record`, `refused page`, and the others above), `partly covered` (a complete record holds a part of it alone), `absent objects`, or `no record yet`.

### events.delivery_coverage

The coverage of the repository from `since`, one row per fact, with `row` saying which. Its columns are `repository`, `kind`, `row`, `origin`, `reconciled_through`, `window_start`, `window_end`, `run_id`, `run_attempt`, `covered`, `reason` and `certifies` (`created runs`, `job set` or `nothing`, see above).

- `reconciled` (`workflow_run`, always one): `origin`, the start of the first matched window, and `reconciled_through`, the end of the unbroken run of matched windows from `origin`; both null and `reason` `no matched window` where none matched. A matched window after a hole does not move `reconciled_through` past the hole.
- `hole` (`workflow_run`): each unmatched window from `reconciled_through` on, or from the first window where none matched, with its `window_start`, `window_end` and `reason`. A later complete record that a reader sends anyway fills a hole once each run listed in it is stored, and `reconciled_through` moves to the end of the new unbroken run.
- `attempt` (`workflow_job`): each run attempt an in-scope record names, `covered` where a complete record lists its job set, no record lists a job of it the store lacks or holds at an earlier status, and `events.ci_runs` holds the attempt `completed`; otherwise `reason` is `absent objects`, `attempt not stored as completed`, or the newest record's reason.

### events.delivery_coverage_by_login and events.delivery_coverage_&lt;login&gt;

`events.delivery_coverage_by_login(login, repository, since)` is each row of `events.delivery_coverage` whose kind the login's scope names for the repository, and one row (`row` `scope`) per such kind, whose `certifies` says what the store can certify for it. Each reader has a view of its own rows alone, which runs as its definer and takes `repository` and `since`: `events.delivery_coverage_spend_loader`, `_ci_lane_alert`, `_deploy_state`, `_trial_measure`, `_review_dates`, `_renovate`, `_memory_experiment`, `_board_audit` and `_ctx_context_dispatch`, with the columns of `events.delivery_coverage`.
`legion_dispatch_reader` reads every table and view of the ledger, those of `20270102000552_authoritative_read_objects` too; `legion_reader` reads none of them.

A repository's coverage from a day back, as a reader reads it:

```sql
SELECT kind, row, origin, reconciled_through, window_start, window_end, run_id, run_attempt, covered, reason, certifies
FROM events.delivery_coverage_spend_loader(repository = 'owner/name', since = now64(3, 'UTC') - INTERVAL 1 DAY)
ORDER BY kind, row, window_start, run_id, run_attempt
```

### events.delivery_reader_fields and events.delivery_record_answers

`events.delivery_reader_fields` holds, for each reader's `login` and `kind`, each top-level `field` of GitHub's object that the reader's code reads from its main read (the listing, or the one run's read, that a record stands in for); a nested field (`head_repository.full_name`) counts as its top-level one (`head_repository`). They are read from each reader's code at agent-infra commit 0859dd6a; `ci_lane_alert` reads a run's `created_at` from its one run's read. A login and kind with no row answers no record; a later migration replaces the view to change one.
`events.delivery_record_answers(login, repository, since)` is each object of `events.delivery_record_objects`, with `reader` (the login the view is read for; `login` is the login that recorded the read), `read_id`, `complete`, `started_at`, `run_id`, `run_attempt`, `job_id`, `object`, `missing` (the fields of `events.delivery_reader_fields` for that reader and kind that the object lacks, in order of name; none where the reader's scope does not name the kind for the repository) and `answers`. `answers` is 1 only where the record is complete, returned the object, the reader's scope names the kind for the repository, at least one field of that reader and kind is listed, and the object lacks none of them; it is 0 for every other object. A reader takes a run or a job from a record only where `answers` is 1. Where it is 0, the record is no answer for that reader, which sends its main read. So the view fails closed: an incomplete record, a kind outside the reader's scope, and a reader and kind with no listed field each answer 0. An object whose record returned none (`object` `''`), as each record written before `20270102000552_authoritative_read_objects`, lacks each field and answers no reader; the reader's main read finds it, and no backfill is needed.

### Rolling back the ledger

The store's migrations are forward-only: the schema holds no down migration, and a head keeps the file of each migration a store ran. So a rollback is a later migration that drops the ledger's objects, the materialized views first, so that no delivery is written after them, then the views, each before the views and tables it reads, then the tables:

```sql
DROP VIEW IF EXISTS events.ci_job_deliveries_mv;
DROP VIEW IF EXISTS events.ci_run_deliveries_mv;
REVOKE ON CLUSTER events SELECT ON events.delivery_reader_fields, SELECT ON events.delivery_record_answers FROM legion_dispatch_reader;
DROP VIEW IF EXISTS events.delivery_record_answers;
DROP VIEW IF EXISTS events.delivery_reader_fields;
DROP VIEW IF EXISTS events.delivery_coverage_spend_loader;
DROP VIEW IF EXISTS events.delivery_coverage_ci_lane_alert;
DROP VIEW IF EXISTS events.delivery_coverage_deploy_state;
DROP VIEW IF EXISTS events.delivery_coverage_trial_measure;
DROP VIEW IF EXISTS events.delivery_coverage_review_dates;
DROP VIEW IF EXISTS events.delivery_coverage_renovate;
DROP VIEW IF EXISTS events.delivery_coverage_memory_experiment;
DROP VIEW IF EXISTS events.delivery_coverage_board_audit;
DROP VIEW IF EXISTS events.delivery_coverage_ctx_context_dispatch;
DROP VIEW IF EXISTS events.delivery_coverage_by_login;
DROP VIEW IF EXISTS events.delivery_coverage;
DROP VIEW IF EXISTS events.delivery_windows;
DROP VIEW IF EXISTS events.delivery_absent_objects;
DROP VIEW IF EXISTS events.delivery_record_objects;
DROP VIEW IF EXISTS events.authoritative_read_checks;
DROP VIEW IF EXISTS events.delivery_reader_kinds;
DROP VIEW IF EXISTS events.delivery_reader_scopes;
DROP TABLE IF EXISTS events.authoritative_reads;
DROP TABLE IF EXISTS events.ci_job_deliveries;
DROP TABLE IF EXISTS events.ci_run_deliveries;
```

`events.ci_jobs` and `events.ci_runs` keep every row they hold and take each delivery after the drop as before. No code reads the ledger yet, and no login but `legion_dispatch_reader` may, so until the readers' logins get their grants the drop loses no answer a reader uses.

### Rolling back the returned objects alone

A later migration takes back the grant of the two views of `20270102000552_authoritative_read_objects` and drops them, makes `events.authoritative_read_checks`, `events.delivery_record_objects` and `events.delivery_absent_objects` again with the statements of `20270101115533_delivery_ledger` (in that order), and then drops the constraint, the sort key's last part and the column. Without the REVOKE, `legion_dispatch_reader` keeps SELECT on both names and reads any later view made under one of them. The sort key goes in an ALTER of its own: ClickHouse refuses to drop a column of the key in the ALTER that takes it out of the key (`ALTER_OF_COLUMN_IS_FORBIDDEN`, 524). After the rollback, two records that differed only in their returned objects are one row. Dropping the column deletes every returned object the records hold: a later run of this migration gives each stored record an empty `returned`, which answers no reader.

```sql
REVOKE ON CLUSTER events SELECT ON events.delivery_reader_fields, SELECT ON events.delivery_record_answers FROM legion_dispatch_reader;
DROP VIEW IF EXISTS events.delivery_record_answers;
DROP VIEW IF EXISTS events.delivery_reader_fields;
-- here: 20270101115533_delivery_ledger's CREATE OR REPLACE VIEW of authoritative_read_checks, delivery_record_objects and delivery_absent_objects
ALTER TABLE events.authoritative_reads DROP CONSTRAINT IF EXISTS returned_are_the_listed_objects;
ALTER TABLE events.authoritative_reads MODIFY ORDER BY (repository, toDate(started_at), kind, login, read_id, started_at,
    cityHash64((request, created_from, created_to, run_id, run_attempt, attempt_status, per_page, total_count, finished_at, pages, objects)));
ALTER TABLE events.authoritative_reads DROP COLUMN IF EXISTS returned;
```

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
WHERE scope_kind = 'installation' AND scope_id = '123456789' AND hour >= now() - INTERVAL 1 DAY
ORDER BY hour, program, caller, resource, status_class
```

The malformed `github_rate` messages of the last day, by field:

```sql
SELECT field, program, sum(messages) AS messages
FROM events.github_rate_malformed
WHERE hour > now() - INTERVAL 1 DAY
GROUP BY field, program
```

An issue's timeline of work, where it was at each moment from its filing (from its stored row, in milliseconds; `events.issue_intervals` gives the same segments live, in about a second):

```sql
SELECT position, from_at, to_at, round(minutes, 1) AS minutes, kind, segment, state, person, detail
FROM events.issue_timeline
WHERE project = 'ACME' AND issue_key = 'ACME-12'
ORDER BY position
```

Each event of an issue from every lane, in order:

```sql
SELECT at, source, kind, actor_id, detail
FROM events.issue_events
WHERE project = 'ACME' AND issue_key = 'ACME-12'
ORDER BY at, source, ref
SETTINGS query_plan_join_swap_table = 0
```

The open stage visits of a project, oldest first, with each issue's type:

```sql
SELECT issue_key, issue_type, stage, visit, started_at, round(age_minutes / 60, 1) AS age_hours
FROM events.stage_visits
WHERE project = 'ACME' AND issue_key LIKE 'ACME-%' AND open AND started_at IS NOT NULL AND NOT issue_done
ORDER BY age_minutes DESC
```

Where a project's time went last week, by issue type, largest share first, and each type's summary row:

```sql
SELECT issue_type, kind, segment, ended, p50_minutes, p90_minutes, round(hours, 1) AS hours, round(share, 3) AS share
FROM events.stage_stats(issues = 'ACME-%', since = now64(3) - INTERVAL 7 DAY, until = now64(3))
ORDER BY issue_type, share DESC;

SELECT *
FROM events.issue_type_summaries(issues = 'ACME-%', since = now64(3) - INTERVAL 7 DAY, until = now64(3))
```

Whether each hand-off and each check result of a project's day has its stage record (INFRA-979 plan row 73), from the stored rows: how many were recorded, how many a visit holds (`handoff_ids`, `checks`), and how many of those are a visit of their own (a hand-off that joined no visit, a check run outside every visit). `TestEveryCheckRunHasItsStageRecord` runs it:

```sql
-- Each hand-off and check result of a day, with the stage record it has.
SELECT * FROM (
    SELECT 'hand-off' AS record, count() AS recorded, countIf(v.vid != '') AS with_stage_record,
        countIf(startsWith(v.vid, 'handoff/')) AS in_a_visit_of_its_own
    FROM (
        SELECT issue_key, record_id AS id FROM events.issue_facts FINAL
        WHERE project = 'ACME' AND type = 'handoff.recorded' AND issued_at >= '2026-12-21 00:00:00' AND issued_at < '2026-12-22 00:00:00'
    ) AS r
    LEFT JOIN (
        SELECT issue_key, v.vid AS vid, id
        FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v ARRAY JOIN v.handoff_ids AS id
        WHERE project = 'ACME'
    ) AS v ON v.issue_key = r.issue_key AND v.id = r.id
    UNION ALL
    SELECT 'check result', count(), countIf(v.vid != ''), countIf(startsWith(v.vid, 'check/'))
    FROM (
        SELECT issue_key, result_id AS id FROM events.check_results FINAL
        WHERE project = 'ACME' AND type = 'result.recorded' AND issued_at >= '2026-12-21 00:00:00' AND issued_at < '2026-12-22 00:00:00'
    ) AS r
    LEFT JOIN (
        SELECT issue_key, v.vid AS vid, c.id AS id
        FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v ARRAY JOIN v.checks AS c
        WHERE project = 'ACME'
    ) AS v ON v.issue_key = r.issue_key AND v.id = r.id
)
ORDER BY record
```

An issue's spec and plan versions, and the prompts, idle releases and loaded release of each of its worker sessions:

```sql
SELECT * FROM events.document_versions_by_issue WHERE project = 'ACME' AND issue_key = 'ACME-12';

SELECT s.role, s.session, s.loaded_release, s.idle_releases, p.prompts, p.reasons
FROM events.session_releases AS s
LEFT JOIN (SELECT * FROM events.prompts_by_session WHERE project = 'ACME' AND issue_key = 'ACME-12') AS p ON p.session = s.session
WHERE s.project = 'ACME' AND s.issue_key = 'ACME-12'
ORDER BY s.launched_at
```

The blockers a project's issues waited on longest last week, and each release of its workers that week:

```sql
SELECT blocker_key, waiters, round(waiter_hours, 1) AS waiter_hours, waiting_now
FROM events.issue_blocker_waits_summary(issues = 'ACME-%', since = now64(3) - INTERVAL 7 DAY, until = now64(3))
ORDER BY waiter_hours DESC;

SELECT release, first_launch_at, last_launch_at, fresh_launches, sessions_by_role
FROM events.release_windows(issues = 'ACME-%', since = now64(3) - INTERVAL 7 DAY, until = now64(3))
ORDER BY first_launch_at
```

An issue's standing check results, the builds it last heard of, and what blocked it when:

```sql
SELECT check_id, verdict, commit_sha, recorded_at, recorded_on
FROM events.issue_check_results
WHERE project = 'ACME' AND issue_key = 'ACME-12' AND NOT retracted
ORDER BY check_id, recorded_at DESC;

SELECT repo, program, commit_sha, deployed_at, source
FROM events.issue_deploys
WHERE project = 'ACME' AND issue_key = 'ACME-12' AND current;

SELECT blocker_key, from_at, to_at, added_by, removed_by
FROM events.issue_blocked_by_edges
WHERE project = 'ACME' AND issue_key = 'ACME-12'
ORDER BY from_at
```

Each program's deployed build in a repository a project names, as the events the store has ingested show it: once they are all in, the lines `dispatch deploys --repo acme/widgets` prints:

```sql
SELECT program, commit_sha, deployed_at, source, recorded_by, url
FROM events.project_deploys
WHERE project = 'ACME' AND repo = 'acme/widgets' AND current
ORDER BY program
```

Each issue that waited on another through its pull requests, as a merge bot group or the merge window's stack lending recorded it, and since when:

```sql
SELECT issue_key, blocker_key, source, pull_request, blocker_pull_request, from_at, to_at
FROM events.issue_blocked_by_edges
WHERE project = 'ACME' AND source != 'blocked_by'
ORDER BY from_at
```

The board's numbers of two issues, as Dispatch reads them: each issue's time by stage and wait, and its visits, send-backs and repeats of each stage:

```sql
SELECT issue_key, kind, segment, segments, round(minutes, 1) AS minutes, open
FROM events.issue_segment_figures
WHERE project = 'ACME' AND issue_key IN ('ACME-12', 'ACME-13')
ORDER BY issue_key, minutes DESC;

SELECT issue_key, stage, visits, open_visits, send_backs, repeat_visits, round(repeat_minutes, 1) AS repeat_minutes, open_since
FROM events.issue_stage_figures
WHERE project = 'ACME' AND issue_key IN ('ACME-12', 'ACME-13')
ORDER BY issue_key, stage
```

A project's workflow runs of the last 7 days, for each day and for the week, as `legion_reader` reads them:

```sql
SELECT period, period_start, repository, workflow, event, runs, success, failure, cancelled, round(success_rate, 3) AS success_rate, p50_minutes
FROM events.project_ci_runs_public(project = 'ACME', since = now64(3) - INTERVAL 7 DAY, until = now64(3))
ORDER BY period, period_start, repository, workflow, event
```

A project's five slowest jobs of the last 7 days, and the jobs that failed in the last day, most failures first:

```sql
SELECT repository, workflow, job, results, round(p50_minutes, 1) AS p50_minutes, round(p90_minutes, 1) AS p90_minutes
FROM events.project_ci_jobs(project = 'ACME', since = now64(3) - INTERVAL 7 DAY, until = now64(3))
ORDER BY p50_minutes DESC NULLS LAST
LIMIT 5;

SELECT repository, workflow, job, failure, results, last_failed_at, last_failed_run_id
FROM events.project_ci_jobs(project = 'ACME', since = now64(3) - INTERVAL 1 DAY, until = now64(3))
WHERE failure > 0
ORDER BY failure DESC, last_failed_at DESC
```

The lead times of the pull requests credited to a project's issues over the last 7 days, from opening to merge:

```sql
SELECT period, period_start, merged, round(p50_minutes / 60, 1) AS p50_hours, round(p90_minutes / 60, 1) AS p90_hours, round(max_minutes / 60, 1) AS max_hours
FROM events.project_lead_times(project = 'ACME', since = now64(3) - INTERVAL 7 DAY, until = now64(3))
ORDER BY period, period_start
```
