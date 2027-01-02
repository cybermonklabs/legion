# dispatch-subscriber-reads.sh

- `dispatch-subscriber-reads.sh`

  Dispatch's subscriber routes ask the Envoy listener for one topic's interests and for the sessions those interests name, and never for either whole list, on the real listener and the real `envoy-dispatch` built from the checkout.
  Run with `DISPATCH_BIN` built at the pull request's base, it is the change's negative control

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/dispatch-subscriber-reads.sh     # → "dispatch subscriber reads e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun` (and this repository's `bun install`), `jq`, `curl`, `psql` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) and [`lib/held-port.py`](./lib/held-port.md)), with no Docker and no root.

The run builds `./cmd/listener` and `./cmd/dispatchd` (unless `LISTENER_BIN` and `DISPATCH_BIN` name prebuilt ones) and `./internal/testnats/cmd/fixturebuckets`.
It starts a nats-server of its own with JetStream, provisions it with the operator-managed buckets, creates a database of its own on the server `LEGION_TEST_PG_DSN` names, and starts the listener and Dispatch with NATS on, each on a port the kernel chose and held until it serves.
Between them sits [`lib/recording-proxy.ts`](../lib/recording-proxy.ts), Dispatch's `ENVOY_URL`, which forwards every request to the listener and, while its recording is on, appends each one to `recorded-requests.txt` in the evidence directory as `METHOD PATH?QUERY`.
`POST /__record/on` and `POST /__record/off` switch the recording, and `GET /__record/in-flight` answers how many forwarded requests are still unanswered; the proxy forwards none of the three.

The run makes project `SUBS`, an issue in it and a project document, and registers one session with the listener, as a plugin's heartbeat does, following the issue's topic and the document's.
Once Dispatch lists the session as the issue's subscriber and no request through the proxy is in flight, it turns the recording on, reads `GET /api/v1/issues/{key}/subscribers`, `GET /api/v2/issues/{key}/subscribers`, `GET /api/v1/artifacts/{id}/subscribers` and `GET /api/v2/artifacts/{id}/subscribers`, each of which must list the session, removes the session from the issue with `DELETE /api/v2/issues/{key}/subscribers/{session_id}`, which must answer 202, and turns the recording off.

## How it fails

The run prints each recorded line, then fails naming the first line it refuses:

- a `GET /v1/sessions` with no `ids=`, a read of the whole session list, or with an empty one, a read that names no session;

- a `GET /v1/interests/` or `GET /v1/interests/{session_id}` with no `subject=` or an empty one, a read of every interest or of a session's whole record.

It also fails when the recording holds no `GET /v1/sessions?ids=` at all, since a run that made no session read proved nothing about it.
A run that passed fails at `cleanup` when it cannot drop its database, and prints the database's name.
The recording is held to the subscriber reads because Dispatch's issue reads fetch the route roster with a whole `GET /v1/sessions` by design (`ListRouteRoster`), which is no subscriber read.

A server built at the pull request's base reads the whole session list for every subscriber list and a session's whole interest record for a removal, so the run with that `DISPATCH_BIN` fails at `recorded-reads` naming `GET /v1/sessions?include=unresponsive`.

## Inputs

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN` — required

  a loopback PostgreSQL with `pgvector` and `pg_textsearch` preloaded, as Dispatch's migrations need;
  the run creates a database of its own there and drops it on any exit;
  a DSN with an `sslpassword` is refused, since the run passes it through `pg-url.sh` to `psql`, and `pg-url.sh` takes none

- `LISTENER_BIN` — unset

  a prebuilt Envoy listener; unset, the run builds `./cmd/listener`

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch`; unset, the run builds `./cmd/dispatchd`

- `LEGION_E2E_NATS_BIN` — unset

  a nats-server; unset, the run builds the `nats-server` `packages/envoy/go.mod` links, v2.15.4, into its own work directory (`require_nats_server` in `scripts/e2e/lib/nats-server.sh`)

- `DISPATCH_SUBSCRIBER_READS_EVIDENCE_DIR` — a fresh directory under `TMPDIR`

  where the run keeps its transcript, every service's log and `recorded-requests.txt`;
  kept and printed

The script drops every inherited `DISPATCH_*`, `ENVOY_*` and `NATS_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
Everything it starts goes on any exit, by the exact pid it was started as, and its work directory under `TMPDIR` is removed.

## In CI

No CI job runs it: run it from a checkout of the commit to test, with `LEGION_TEST_PG_DSN` naming a loopback PostgreSQL server.
