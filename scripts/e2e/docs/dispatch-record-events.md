# dispatch-record-events/run.sh

- `dispatch-record-events/run.sh`

  Dispatch publishes each step and plan write of the Legion daemon that sets a field as a record:
  a row of the events log that no issue owns, published once on `notifications.dispatch.record.<PROJECT>.<KEY>.<type>` and on no issue subject, carrying the issue's key and project, the route's answer and `changed`.
  A record never moves the issue's `last_seq`, so no `expected_sequence` fence refuses a write for it and no reader's unread dot lights for it.
  The rig drives real `envoy-dispatch` builds over HTTP against a loopback PostgreSQL the caller names, a NATS of the run's own, the e2e harness's fake Envoy and fake GitHub, and, for one mode, a real `cmd/listener`

```sh
# On any Linux host with the tools below, after `bun install --frozen-lockfile` at the checkout's root,
# with builds made by packages/envoy/scripts/build-dispatch-build.sh --commit <commit> --out <dir>:
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_RECORD_EVENTS_EVIDENCE_DIR=<dir>] \
  bash scripts/e2e/dispatch-record-events/run.sh <mode> <label> <build> [<build>]
  # → "dispatch record events <mode> <label>: PASS in <n>s (evidence: <dir>)", exit 0
```

It needs `go`, `bun`, `curl`, `psql`, `openssl`, `python3`, `jq`, `git` and `tar`, and starts no container unless the event store's read is asked for: with `EVENT_STORE_BIN` set, `core` starts Keeper and ClickHouse through `docker compose` (`store.sh`), which needs `docker` too.
For a local PostgreSQL, start CI's image with the flags `.github/workflows/ci-job-envoy-go.yaml` gives it and name it in `DATABASE_URL`.
Each run creates one database there and drops it when the run passes.
`DATABASE_URL` must be a `postgres://` or `postgresql://` URL, and `run.sh` refuses any other form before it builds anything.
`acc.ts` gets that URL as `ACC_DATABASE_URL` and the run's database name as `ACC_DATABASE_NAME`; `acc.ts` and `run.sh` give `psql` the URL without its password and the password in `PGPASSWORD`, so no process's arguments hold it.
The evidence directory keeps each process's log, `driver.log` with every `ok` and `FAIL` line, `state.json`, which acc.ts passes between a mode's phases, and `bus.jsonl`, every message the run's NATS carried under `notifications.dispatch.>`.

## What each mode proves, and its negative control

| Mode | Builds | What it proves | The build that fails it |
| --- | --- | --- | --- |
| `core` | the head | One record per write that sets a field, none for a resend or a plan at or below the held version; its payload is the route's answer and the steps read's record plus `changed`; it is published once, on the record family alone; no issue event list holds it, and `GET /api/v1/events/log` lists it with `issue_key` null; the issue's `last_seq` and `updated_at` do not move, alice's dot stays off, and four fenced writes sent at the sequence read before a step write answer 200; the record family alone rebuilds each run as the steps read gives it; a change of role holders still lights the dot | `main`, which writes no record; the branch before the record family, which publishes records on the issue subjects and moves `last_seq`; a build whose fence counts every event, which answers the fenced writes 409 |
| `txn` | the head | A trigger that refuses the record's insert fails the step or plan write with no record kept and nothing published, and the write allowed again leaves one of each | a build that appends the record in a second transaction after the write commits |
| `scope` | the head | Through a real `cmd/listener` edge, a session that holds project PA keeps the topic `notifications.dispatch.record.PA.>`, is refused `notifications.dispatch.record.PB.>` and the family's wildcard `notifications.dispatch.record.>` (the edge admits a topic only under a project the session holds), and receives exactly PA-1's records; a session that holds PA and PB receives the records of both | the head with the record family's row taken out of the subject-project table, where the edge refuses every record topic |
| `roll` | the head, the release before | While the release before holds the outbox and the head serves beside it, the record rows the head writes are settled unpublished and every other event keeps publishing, with no ERROR line repeated; once the release before stops, the head holds the outbox, later records publish, and the head is announced only then, after every record the release before settled | none: it records what an older outbox does |
| `rollback` | the head, the release before | The release before starts on the migrated database and writes steps with no record; with both serving and the release before holding the outbox, the head's record rows are settled unpublished, and once the release before serves alone and is announced, each of those rows falls inside a window of the event store's history copy, by the rule `packages/envoy/README.md` gives it ("A rollback below that release opens a window in the cut") | none |
| `browser` | a server, a web build | In Chromium, an issue alice read that got only record writes shows no dot on the project list and the board, before and after a live step write, and bob's live message lights it with no reload (`DISPATCH_RECORD_EVENTS_BROWSER_EXPECT=records-dark`, the default) | the server of the branch before the record family with `main`'s web build, under `records-lit` |

A mode passes only when every check of its run passes, and a check that counted nothing fails.
`run.sh` exits non-zero at the first failed check and keeps the run's database and evidence.

## The driver

`acc.ts` runs one phase of a mode per call, as `bun acc.ts <phase> --dispatch <url> --nats <url> --bus <bus.jsonl> --state <state.json>`, and exits 1 when a check failed; `run.sh` and `browser.ts` call it.
It parses the command line, holds the table of phases and sets the exit status.
`driver/` holds what the phases share: `options.ts` (the parsed command line and the environment), `report.ts` (the `ok` and `FAIL` lines and the count of failed checks), `http.ts`, `db.ts`, `bus.ts` (the recorder `run.sh` starts as the `record` phase, and the reads of `bus.jsonl` and of `ENVOY_NOTIFICATIONS`), `state.ts` (`state.json` and the sessions of alice and bob), `reads.ts` and `writes.ts`.
`scenarios/` holds the phases, one module per mode: `core.ts`, `txn.ts`, `listener-scope.ts` (`scope`), `roll.ts`, `rollback.ts` and `browser-writes.ts` (the writes `browser.ts` runs around what Chromium shows).

## The listener of the scope mode

`scope` builds the listener and `fixturebuckets` of the build's commit with `build-listener.sh` beside the rig, unless `DISPATCH_RECORD_EVENTS_LISTENER` names a directory that holds both, such as a mutant's.
`scope.ts` provisions the run's NATS with the buckets a listener copies, starts the listener in edge mode beside a stand-in broker, and holds two sessions there:
s1 holds PA, s2 holds PA and PB.
Each session asks for the family's wildcard and each project's topic, keeps what the edge admits, and sends itself one probe through the edge, so a session that received no record frame received nothing for a reason, not because its socket was dead:
`scope.ts` exits 3 when a probe never came, and the run fails it as unknown.
acc.ts writes a plan and a step on PA-1 and PB-1 once both sessions hold their topics, and judges `scope.jsonl`, the line scope.ts writes for each registration, frame and its end.

## Two servers on one database

`roll` and `rollback` run two servers on the run's database at once, which refuse each other unless both sign cookies with one key.
Under the dev sign-in that key derives from `DISPATCH_DEV_SIGNIN_SHARED_KEY`, which the run mints and gives every server.
`rollback` moves the outbox hold to the release before by stopping the head with `SIGSTOP` until the release before takes the hold, which lasts 6 s past its last renewal (`packages/envoy/internal/dispatch/outbox/lease.go`), and then sends `SIGCONT`.

## The event store's read of the core mode

With `EVENT_STORE_BIN` (a build of `packages/envoy/cmd/event-store`) and `EVENT_STORE_SCHEMA_DIR` (a checkout of the event store's schema repository) set, `core` starts the INFRA-979 event store beside the server with `store.sh start`, and after the writes `store.sh read` judges what the store holds against what `ENVOY_NOTIFICATIONS` holds:
each Dispatch event is an item of family `dispatch` in `events.bus_items` with its issue and project, and `events.steps` gives each run its newest write, the step a failed run went back to among them.
`store.sh read` exits 0 when both hold, 1 on a failure and 2 when the stream held nothing to judge, and exports `events.bus` to `dispatch-record-bus.jsonl`, the input of the schema repository's `TestDispatchsCapturedRecordEventsReachTheSteps`.
`store.sh build <dir>` builds the consumer from `git archive` of `EVENT_STORE_REF`, and `store.sh stop` removes the store's process and its compose project, `dispatch-record-events-store-<suffix>`.
The consumer writes columns of `events.bus` that the schema repository's `events_0001_bus.sql` does not make yet, so `start` loads the consumer's own `testdata/schema.sql` before the schema repository's `events_*.sql`, as `store.sh`'s header says.
