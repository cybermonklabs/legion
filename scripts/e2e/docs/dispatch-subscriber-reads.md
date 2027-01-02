# dispatch-subscriber-reads.sh

- `dispatch-subscriber-reads.sh`

  Dispatch's subscriber routes ask the Envoy listener for one topic's followers and read the presence of the sessions that follow it, and never ask for either whole list, on the real listener and the real `envoy-dispatch` built from the checkout

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/dispatch-subscriber-reads.sh     # → "dispatch subscriber reads e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun` (and this repository's `bun install`), `jq`, `curl`, `psql` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) and [`lib/held-port.py`](./lib/held-port.md)), with no Docker and no root.

The run builds `./cmd/listener` and `./cmd/dispatch` (unless `LISTENER_BIN` and `DISPATCH_BIN` name prebuilt ones) and `./internal/testnats/cmd/fixturebuckets`.
It starts a nats-server of its own with JetStream, provisions it with the operator-managed buckets, creates a database of its own on the server `LEGION_TEST_PG_DSN` names, and starts the listener and Dispatch with NATS on, each on a port the kernel chose and held until it serves.
Dispatch has the machine id of the listener, which serves the endpoints that Dispatch asks over NATS (`ENVOY_DISPATCH_ENDPOINTS=on`).
[`lib/recording-nats.ts`](../lib/recording-nats.ts) subscribes to those endpoints' subjects and to JetStream's own requests (`$JS.API.>`), and appends each request of Dispatch's to `recorded-requests.jsonl` in the evidence directory as `{"request": …, "subject": …}`.
It knows Dispatch's requests by their reply subject, which begins with `_INBOX_envoy.dispatch.<machine id>.`, since the listener reads presence on the same server.

The run makes project `SUBS`, an issue in it and a project document, and registers one session with the listener, as a plugin's heartbeat does, following the issue's topic and the document's.
Once Dispatch lists the session as the issue's subscriber, it reads `GET /api/v1/issues/{key}/subscribers`, `GET /api/v2/issues/{key}/subscribers`, `GET /api/v1/artifacts/{id}/subscribers` and `GET /api/v2/artifacts/{id}/subscribers`, each of which must list the session, removes the session from the issue with `DELETE /api/v2/issues/{key}/subscribers/{session_id}`, which must answer 202.
It judges what the recorder holds from the first of those reads to the request that removes the follow, and keeps it in `subscriber-requests.jsonl`.
It then asks `GET /api/v1/agents`, which reads every session, and waits until the recorder holds that read, which shows that the recorder sees a read of a whole list.
That request answers `503`: it also asks the role service who holds each role, and this rig runs none.

## How it fails

The run prints each recorded request, then fails naming each that asks for a whole list:

- a read of the presence bucket's keys (`$JS.API.STREAM.INFO.KV_envoy_presence`) whose `subjects_filter` names no session;

- a request for every session and its roles (`envoy.sessions.v1.roles.dispatch.<machine id>`);

- a question about follows (`envoy.interests.v1.list.dispatch.<machine id>`) with no `subject` or an empty one.

It also fails when the recording holds no read of the following session's presence, since a run that made no session read proved nothing about it.
A run that passed fails at `cleanup` when it cannot drop its database, and prints the database's name.
The recording is held to the subscriber reads because Dispatch reads every session where it lists the agents and the routes of an issue, by design.

## Inputs

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN` — required

  a loopback PostgreSQL with `pgvector` and `pg_textsearch` preloaded, as Dispatch's migrations need;
  the run creates a database of its own there and drops it on any exit;
  a DSN with an `sslpassword` is refused, since the run passes it through `pg-url.sh` to `psql`, and `pg-url.sh` takes none

- `LISTENER_BIN` — unset

  a prebuilt Envoy listener; unset, the run builds `./cmd/listener`

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch`; unset, the run builds `./cmd/dispatch`

- `LEGION_E2E_NATS_BIN` — unset

  a nats-server; unset, the run builds the `nats-server` `packages/envoy/go.mod` links, v2.15.4, into its own work directory (`require_nats_server` in `scripts/e2e/lib/nats-server.sh`)

- `DISPATCH_SUBSCRIBER_READS_EVIDENCE_DIR` — a fresh directory under `TMPDIR`

  where the run keeps its transcript, every service's log, `recorded-requests.jsonl` and `subscriber-requests.jsonl`;
  kept and printed

The script drops every inherited `DISPATCH_*`, `ENVOY_*` and `NATS_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
Everything it starts goes on any exit, by the exact pid it was started as, and its work directory under `TMPDIR` is removed.

## In CI

No CI job runs it: run it from a checkout of the commit to test, with `LEGION_TEST_PG_DSN` naming a loopback PostgreSQL server.
