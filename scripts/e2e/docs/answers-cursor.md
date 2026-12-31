# answers-cursor.sh

- `answers-cursor.sh`

  A session's answers read after a cursor answers exactly what changed since the read that returned the cursor, at less database time than a full read, driven over HTTP through the real `envoy-dispatch` against a loopback PostgreSQL the caller names and a NATS of the run's own:
  a full read with no `max_chars` carries a cursor;
  after a person answers an ask, the read after that cursor names that answer alone, as the full read renders it;
  after the person edits a comment older than the cursor, the next read names that comment alone, at its new words;
  after an answer is retracted, the next read names that answer removed and nothing changed;
  a read with nothing new names nothing;
  a cursor with the right event and another time answers 409 `ANSWERS_CURSOR_STALE`;
  `after` beside `max_chars` answers 400 `INVALID_QUERY`;
  and, for each step's reads after a cursor that named its change, the least `db_ms` of the server's access-log lines is under the least of the full read's.
  Run against a build without the cursor (`DISPATCH_BIN`), the run fails at its full read, which is the proof's negative control.

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] bash scripts/e2e/answers-cursor.sh     # → "answers cursor e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql`, `openssl` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) and [`lib/held-port.py`](./lib/held-port.md#libheld-portpy)) — no Docker.
It proves the answers read by cursor (`listSessionAnswers` and `listSessionAnswerChanges` in `packages/envoy/internal/dispatch/api/session_answers.go`, and `sessionanswers.Changes`) on the wire:
`GET /api/v1/agents/{session_id}/answers` with no `max_chars` answers `{session_id, since, total, items, cursor}`, and with `?after=<cursor>` answers `{session_id, cursor, changed, removed}`, where `changed` holds each item a write since the cursor touched, exactly as a full read renders it then, `removed` names by kind and id each touched item the session reached that the full read no longer renders, and `cursor` is the next read's.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, sequence, routine and type goes, and the extensions stay.
  In a Legion pod, the database `LEGION_E2E_PG_DSN` names serves.
  The run leaves what it wrote there for inspection.
  The driver reads it too, as `ANSWERS_CURSOR_E2E_DATABASE_URL`, with `psql`: how many person's events the outbox has yet to publish, and, in `retraction`, the one write that goes through no route (below)

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch` to run; unset, the script builds `./cmd/dispatch` with `-tags testhooks` from this checkout's `packages/envoy`

The script drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `FAKE_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
It starts a NATS of its own (`internal/testnats/cmd/natsd`, JetStream on), the harness's fake Envoy listener (`packages/dispatch/e2e/fake-envoy.ts`), and the server with NATS on, dev sign-in, an insecure cookie and an agent token minted for the run, in an environment holding nothing else.
Every one of them serves on a port the kernel picks:
NATS (`-p -1`) on a loopback address natsd claims for itself, read back with [`lib/rig.sh`](./lib/rig.md#librigsh)'s `report_address`;
the fake listener on port 0 of 127.0.0.1, read back with `report_port`;
and the server on a socket the script holds until the server serves on it, handed over as `DISPATCH_LISTEN_FD` (`start_held`).
Dispatch makes no stream and no listener makes a bucket it copies, so the run's own server is provisioned as a deployment's is: natsd makes `ENVOY_NOTIFICATIONS` (`-envoy-stream`), which holds the session's topic `notifications.agent.<session>` the outbox publishes to, and `internal/testnats/cmd/fixturebuckets` makes the buckets a listener copies.
One part is not as a deployment's: `provision_fixture_buckets` also makes the `envoy_private_projects` bucket and writes in it a finished list that names no private project (`-private-projects-synced`, which it gives a rig that names neither private-projects flag), where a deployment's bucket waits for Dispatch's first write.
The server writes one access-log line for each request to its log, which the driver reads.

The driver, `answers-cursor.ts`, acts as the session `answers-cursor-e2e` with the agent token (each write naming the session as `actor`) and as the person `alice` through `GET /auth/_dev/signin`, and reads the session's answers with the agent token, as an agent host reads them.
Its setup makes the project `ANS` and its issue `ANS-1`, routed to `session:answers-cursor-e2e`; the session opens two asks on it; the person answers the second, writes the older comment, and seeds 400 comments of their own, so a full read renders 402 items and costs measurably more database time than a read after a cursor.

A change shows on a read after a cursor only once the outbox has recorded the session's topic on the event that reached it, and a cursor taken while a person's event was still unpublished names that event again on the next read, by design.
So before each read after a write the driver waits, 60 s at most, until no person's event of the five types that carry a person's words is unpublished, which is the condition the server reads for that (`positionQuery` in `sessionanswers/changes.go`), then reads with the same cursor until the change shows, 30 s at most, and only then requires the answer to be exactly that change.

The full read and each step's read after a cursor are made three times in a row, and each must name the same items or the same change: what changed since a cursor does not change with the reading.
A connection's first run of a statement it has not run before plans it, which costs the render of a read after a cursor several times running it, and Dispatch runs each read many times on each of its pooled connections, so `db-ms` compares the least `db_ms` of each three.

Each item below names a step and how it is driven, then what must hold for it to pass.

- `full-read` — once the outbox has published every person's event, a read with no `max_chars`

  200 with a `cursor`, listing exactly the answer to the second ask, the older comment and the 400 seeded comments, `total` 402, and two more full reads listing the same items

- `answer` — the person answers the first ask (`POST /api/v1/asks/{id}/answer`)

  the read after the full read's cursor names that answer alone in `changed`, deep-equal to the item a full read then renders for it, at the person's words, and `removed` empty

- `edit` — the person edits the older comment (`PATCH /api/v1/comments/{id}`)

  the read after the `answer` step's cursor names that comment alone in `changed`, at its new words, deep-equal to the full read's item, and `removed` empty

- `retraction` — one transaction on the run's database writes the retraction of the second ask's answer (below)

  the read after the `edit` step's cursor names exactly `[{kind: "answer", id: <second ask>}]` in `removed` and nothing in `changed`, and a full read no longer lists that answer

- `nothing-new` — a read after the `retraction` step's cursor

  `changed` and `removed` both empty

- `stale-cursor` — that cursor's event id with a `created_at` one microsecond later

  409 `ANSWERS_CURSOR_STALE`

- `after-with-max-chars` — `after` beside `max_chars=1000`

  400 `INVALID_QUERY`

- `db-ms` — the server's access-log lines

  for each step whose reads after a cursor answered 200, the least `db_ms` of those reads that named the step's change (every read of `after-nothing-new`, which names nothing by design) is under the least of the three full reads of `full-read`.
  A read that touched nothing returns before the render, so it would be the cheapest of its step and hide the render's cost.
  Every answers read sends a `User-Agent` of its own, `answers-cursor-e2e/<n>-<label>`, which its line carries as `user_agent`, since the line holds the path and never the query; the step prints each read's `status`, `db_ms`, `db_calls` and `elapsed_ms`, and each pair of least values it compares
  The reader takes the request's own members from structured JSON and legacy slog text, so quoted user-agent text cannot supply timing fields.

The retraction is the one write that goes through no route.
No route of this build takes an answer back: a resolve, retraction or decline of an answered ask answers 409 `ASK_ANSWERED` (`Asks.close` in `usecases/asking/endings.go`), a document's settlement retracts only an open ask (`docs/ask_blocks.go`), and `asks_answer_state_check` holds a row answered exactly when it carries an answer.
A retracted answer exists only as the rows a release before those rules left, which the driver writes as such a settlement wrote them, in one transaction under `ANS-1`'s owner lock (`store.QueueLockOwner`, then the issue's row `for no key update`, taking the transaction's id before the event's insert as `events.lockEventOwner` does):
the ask's row resolved with no answer and the resolution `retracted` in the name of the system actor `document-settlement`, with the reason `removed from the document in version <n>`, its graph node (`node_kind`, `node_address`) cleared so the row is read as such a row is (`rows.NodeAnswerJSONOf` in `asks/rows`);
and that resolution's `ask.resolved` event appended on `ANS-1` at the issue's next seq, its payload the ask's `ask.answered` payload with no answer, the state `resolved` and that resolution, moving the issue's `last_seq` as the event broker does.

Every step prints `== <step>`, what it read, and `ok <step> (<n>s)` or `FAIL <step>: <why>`; the first FAIL ends the run, exit 1, and a failed setup exits 2 naming what failed.
The work directory, under `TMPDIR`, holds the binaries, the server's port file and the logs of natsd, the fake listener and the server, its access log among them:
removed when the run passes, kept (without the binaries) and printed when it fails.
Every process the run started is stopped on any exit.

**Negative control.**
Built from main at `e3ffe20cd5e`, whose answers read carries no cursor, the same run fails at `full-read`:

```sh
mkdir -p "$TMPDIR/main-src"
git --git-dir=<the checkout's git directory> archive e3ffe20cd5e packages/envoy | tar -x -C "$TMPDIR/main-src"
go -C "$TMPDIR/main-src/packages/envoy" build -o "$TMPDIR/envoy-dispatch-main" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-main" bash scripts/e2e/answers-cursor.sh
# → FAIL full-read: the full read of the present with no max_chars answers no cursor
#   (members items, session_id, since, total), want one; exit 1
```
