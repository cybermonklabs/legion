# dispatch-delivery-intents.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/dispatch-delivery-intents.sh [--timing [--build-from <commit>]]
# → "dispatch delivery intents e2e: PASS in <n>s", exit 0
```

Bazel runs it sealed, one `small` test per case: `//scripts:dispatch_delivery_intents_<case>_test`, with the case's `-` as `_`, generated from `DELIVERY_INTENTS_CASES` in `scripts/BUILD.bazel`, and `bazel test //scripts:dispatch_delivery_intents_test` runs them all.
Each target sets `DELIVERY_INTENTS_E2E_CASE` to its case and hands the run the seven programs of `//packages/envoy:delivery_intents_binaries` in `DELIVERY_INTENTS_E2E_BINARIES`, the driver's bundle (`//scripts:delivery_intents_driver_bundle`, the driver with the `nats` client built in) in `DELIVERY_INTENTS_E2E_DRIVER`, a PostgreSQL server of its own (the `postgres` service, which sets `LEGION_TEST_PG_DSN`) and Bun.
So the run builds nothing and unpacks no dependency install, and each program writes its log in the test's undeclared outputs while the run goes, so a target killed at its deadline keeps the lines written until then.
The `loopback_libpq` tool supplies the absolute path of the declared PostgreSQL client library in `LOOPBACK_LIBPQ`.
A new case needs its own name in `DELIVERY_INTENTS_CASES`, and the case must pass alone within the 60 s deadline, the setup and the Postgres service included.

Runs on any Linux host with `bun`, `curl`, `python3` and libpq (for [`lib/held-port.py`](lib/held-port.md), [`lib/delivery-intents-db.py`](lib/delivery-intents-db.md) and [`lib/loopback-dsn.py`](lib/loopback-dsn.md)), and `go` where it builds the programs — no Docker.
It is the live proof of Dispatch's delivery intents:
every mention, direct message and broadcast Dispatch commits is delivered exactly once, from the delivery intent its own write committed, however the server dies around it.
Nothing here is a stand-in for Envoy:
the listener is the real one, built from the checkout (`packages/envoy/cmd/listener`), and the two sessions hold the consumers it relays to.

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN` — required

  a scratch PostgreSQL server with `pgvector` available and `pg_textsearch` in `shared_preload_libraries`, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](lib/loopback-dsn.md) asks libpq which host the DSN names, and the run refuses every other answer.
  The run creates two databases of its own there, Dispatch's and the broker's, and attempts to drop both on exit.
  Shell create/drop reads this variable by name through [`lib/delivery-intents-db.py`](lib/delivery-intents-db.md).
  The driver uses the same helper to read `DATABASE_URL` from the private `dispatch-env.json`.
  The helper validates the loopback address with the existing libpq parser and gives the unchanged connection string directly to libpq, so passwords and TLS key passphrases retain their quoting and never reach a process's arguments.
  SQL or connection failures exit nonzero; result rows use `|` between fields, a newline between rows, and empty text for NULL.
  The preflight and each SQL connection refuse every `service` parameter, including an empty value or an encoded parameter name.
  Preflight and connection failures print fixed categories without DSN-derived values; SQL failures print safe operation context and SQLSTATE.

- `DELIVERY_INTENTS_E2E_BASE_REPO` — this checkout

  the git repository `--build-from` takes its worktree of that commit from, for a tree extracted without its history (a build Job's)

- `DELIVERY_INTENTS_E2E_BINARIES` — unset, which builds every program from this checkout

  a directory holding `listener`, `natsd`, `fixturebuckets`, `dispatch`, `dev-oidc-issuer`, `broker` and `role-service`, the names `//packages/envoy:delivery_intents_binaries` gives them:
  the run takes those and builds nothing, and refuses `--build-from` beside it.
  A relative path is read under `TEST_SRCDIR`, as a Bazel target's `$(rlocationpath)` names it

- `DELIVERY_INTENTS_E2E_EVIDENCE_DIR` — `TEST_UNDECLARED_OUTPUTS_DIR` under `bazel test`, else unset

  when set, each program writes its log in this directory while the run goes, the Dispatch server's as `dispatch.log`, so a run stopped before its cleanup keeps the lines written until then; the run fails before its cases if it cannot write there

- `DELIVERY_INTENTS_E2E_CASE` — unset, which runs every case

  one case's name below: the run does its setup and then that case alone.
  A name that is no case runs nothing and fails the run, so a misspelled name never passes

- `DELIVERY_INTENTS_E2E_DECLARED_CASES` — unset

  the case names Bazel declares a target for, in the driver's order and separated by spaces, as each target sets it from `DELIVERY_INTENTS_CASES`.
  When set, the run fails unless it names exactly the driver's cases, so a case with no target fails every target

- `DELIVERY_INTENTS_E2E_DRIVER` — `scripts/e2e/dispatch-delivery-intents.ts` of this checkout

  the driver Bun runs, such as its bundle with the `nats` client built in (`//scripts:delivery_intents_driver_bundle`).
  A relative path is read under `TEST_SRCDIR`

- `LOOPBACK_LIBPQ` — unset by hand; the exact declared library under Bazel

  an absolute file path used by both the loopback parser and SQL executor, with no discovery or fallback when supplied.
  An explicitly empty, relative, missing or unloadable path refuses the run.
  With this input absent, libpq is discovered as [`lib/loopback-dsn.py`](lib/loopback-dsn.md) documents

Neither port is an input.
The listener serves on a port the kernel chose, held from that choice until it serves on it (`lib/rig.sh`'s `start_held`), and the server's port is one keeper's for the whole run (`keep_port`):
each of the nine or so starts the driver makes serves on a copy of that one listening socket (`held-port.py exec --from`, `DISPATCH_LISTEN_FD`), so no other process can take the port between two servers.

The script drops every inherited `BROKER_*`, `DISPATCH_*`, `ENVOY_*` and `NATS_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
Bun runs with `--no-env-file`, for both the checkout driver and its bundle, so a working-directory `.env` cannot restore those connection-routing variables.
The rig starts its own JetStream server using `internal/testnats/cmd/natsd` and reads the server's chosen loopback address and port from its log.
It runs `internal/testnats/cmd/fixturebuckets` to provision the operator-managed buckets before starting the listener.
The listener reports `/healthz` 503 `waiting` while a required bucket is missing.
The rig starts `cmd/dev-oidc-issuer` through `lib/dispatch-identity.sh` to give Dispatch an identity accepted for role-marked sends.
It starts the real listener with that issuer's audience and principal.
The NATS server stands behind the auth callout that the secrets broker (`cmd/cipherd`) answers: a listener takes a send that the role service passes on only there.
The issuer writes a token of an account of its own for each of the two listeners, Dispatch and the role service, and the broker gives each the rights that a deployment has.
`fixturebuckets` and the driver, which are none of those programs, share one static user that natsd admits by itself (`-callout-static-seed`).
`fixturebuckets` also makes the role service's stores (`-role-stores`), with a record that leaves every role to the listeners, so the role service passes each send on to the listener, except in the two cases that give it the roles.
It makes what the listener's endpoints for Dispatch read, too (`-dispatch-endpoints`).
A second listener serves them in every case, under the machine id that it shares with Dispatch, and no session registers at it: the broker lets only the listener beside Dispatch serve them.
The role service (`cmd/role-service`) is the driver's, as the server is, and only the cases at `DISPATCH_ROLE_DELIVERY=service` start it.
The server itself is the driver's: `dispatch-delivery-intents.ts` starts it with the environment the script wrote for it and nothing else, `SIGKILL`s it where a case asks for that, and starts it again on the keeper's socket, which is the same port every time.
That environment sets `DISPATCH_NATIVE_REMOVAL_STEP=off`, as every launcher of the server in this repository does: a build that reads it refuses to start in server mode without it, and an older one accepts it and reads none of it.

The two sessions, `dintents-a` and `dintents-b`, register through `POST /v1/interests/subscribe` asking for their own consumers, and the driver stands in for both:
it answers each relay frame on `notifications.envoy.deliver.<session>` `received` and then `done`, as a plugin does, answers the send route's connection probe, and counts the copies each consumer was handed.
`dintents-a` claims the role `dintents-role` through `POST /v1/roles/set`.
The person every write names is `delivery-intents`, through the trusted header (`DISPATCH_IDENTITY=header:X-Dispatch-User`), and the issue is `DIN-1`.

Each item below names a case and how it is driven, then what each session's consumer must have been handed for the case to pass.

- `mention-session` — the person comments on `DIN-1` mentioning `session:dintents-a`

  one copy for `dintents-a`, none for `dintents-b`

- `mention-session-killed` — the same, with the server `SIGKILL`ed the moment its answer arrives and started again

  one copy for `dintents-a`, none for `dintents-b`:
  the intent its write committed is relayed by the process that follows it, exactly once

- `mention-role` — the person comments mentioning `role:dintents-role`, which `dintents-a` holds

  one copy for `dintents-a`, none for `dintents-b`

- `mention-role-moved` — the same, with the run holding the outbox's publisher hold `dispatch-outbox` from before the write until after the move, the server `SIGKILL`ed on its answer, the claim moved to `dintents-b` while it is down, and the server started again

  one copy for `dintents-b`, none for `dintents-a`:
  the role's holder at delivery is handed the comment, and the holder at the write is handed nothing.
  The hold is what makes that certain rather than likely:
  the write wakes the first process's outbox at its commit, and that outbox would resolve the role and send while the write's answer was still in flight.
  The case takes the hold through the SQL helper and waits for the server to report `outbox_publisher` false (`/healthz`) before it writes, so the only relay of the intent is the restarted server's, after the claim has moved

- `message-direct` — the person sends a direct message to `dintents-a` (`POST /api/v2/agents/{session_id}/comments`)

  one copy for `dintents-a`, none for `dintents-b`, and the attempt settles `sent`: the create answers that, or `pending` once it has waited one second for the relay, and the message then reads `sent`

- `message-direct-during-registration` — the driver leaves a direct message pending, adds a live row to `server_processes` whose signing keys no server of the run holds, restarts Dispatch with `DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_PROCESS_HEARTBEAT=2s` (a live window of three heartbeats, 6 s, and a wait of 8 s after the first refusal), keeps that row's heartbeat fresh until the server logs `a live server process refuses this one's signing keys`, then sets it 4 s old, so it lapses about 2 s later inside that wait, and sends a second direct message to the retained listening socket while the server waits at admission

  no publisher hold and no send before admission: the refusal line comes first (a server that reaches admission without waiting there fails the case); no `dispatch-outbox` row stands in `duty_holds` when the server starts, the log holds no `dispatch outbox: took the publisher hold` line before `dispatch: registered this server process` (one queue writes both lines, in the order the server logged them), and neither a `dispatch-outbox` row nor a copy of the pending message is there before the server's own row stands in `server_processes`; after the registration the hold's row and its line appear, the second create's attempt settles `sent`, and `dintents-a` gets one copy of each message, `dintents-b` none.
  The server is held where its outbox already stands built, so the case does not rest on which boot step takes the registry lock first.
  The case judges what it read inside the window before the create's answer:
  a hold taken there fails it with `the outbox took the publisher hold before registration` (`… took the publisher hold and tried to send before registration` when the message from before the restart also arrived), and an early copy alone with `the outbox tried to send before registration`

- `message-direct-killed` — the person sends a direct message to `dintents-a`; the driver kills and restarts the server after the create answers

  one copy for `dintents-a`:
  the copy the killed process relayed is not sent a second time

- `broadcast` — the person broadcasts to both sessions (`POST /api/v2/broadcasts`)

  one copy each

- `broadcast-killed` — the same, with the server `SIGKILL`ed on its answer and started again

  one copy each

- `order-burst` — the person sends 10 direct messages to `dintents-a`, each once the one before it has answered

  each message stored once in `dintents-a`'s stream, in the order they were written:
  each one's `Envoy-Stream-Seq` is higher than the one before it

- `order-burst-killed` — 10 direct messages to `dintents-a` with the run holding the outbox's publisher hold while the person writes, each sent once the one before it has committed its delivery intent (read in `delivery_intents`) rather than once it has answered, and the server `SIGKILL`ed on the last answer and started again

  every create answers `pending`, and, as in `order-burst`, the stream holds each message once, in the order they were written:
  the next process relays the whole burst, its intent pass and its event batches side by side

- `rolled-back` — the server is restarted with `DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_DELIVERY_COMMIT=rollback`, which fails every delivery write inside its own transaction, and the person's comment is written there; the server is then restarted with no hook

  no copy for either session, the write answered the hook's 500, `delivery_intents` holds the rows it held before it, and the rolled-back write left no comment of its own and no delivery attempt.
  The rows are read for the same reason `killed-before-the-commit` reads them, below

- `killed-before-the-commit` — the server is restarted with `DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_DELIVERY_COMMIT=hold`, which holds every delivery write inside its transaction and logs `test hold: delivery write held before commit`; the comment is written, the server is `SIGKILL`ed the moment it logs that line, and it is started again with no hook

  no copy for either session, `delivery_intents` holds the rows it held before it, and the killed write left no comment of its own and no delivery attempt:
  a kill between a write's delivery intents and its commit leaves nothing at all.
  The rows are read because the copies alone would not see a comment and an attempt that did commit without their intents: nothing of this build sends such an attempt until the relay's adoption takes it, a claim lease after the write

Every case above runs with `DISPATCH_ROLE_DELIVERY=listener`, the default.
The seven below run with `DISPATCH_ROLE_DELIVERY=service`, where Dispatch sends to a role through the role service, and with `DISPATCH_SESSION_DELIVERY=listener`, the default.
Dispatch's NATS user may itself publish to a session and to a role, so no copy says who sent it.
So each of the first five also reads the role service's own count, `envoy_role_service_sends_total` for `caller_kind="dispatch"`: it must equal the number of Dispatch's messages to a role that the stream stored since the case began, and a send that went around the service makes the two differ.

- `mention-role-service` and `mention-role-moved-service` — as `mention-role` and `mention-role-moved`

  the same copies

- `role-held` — `dintents-a` holds the role and the role service is stopped; the person comments mentioning the role, sends a message to it, and comments on an issue that is routed to it; after 10 seconds the driver starts the role service

  no copy in those 10 seconds, for either session or in the stream, though the waiting event's `attempt_count` shows that the outbox tried it; then one copy of each for `dintents-a`, as Dispatch's, one of each in the stream, and Dispatch takes the reply of `dintents-a` to the comment

- `role-unheld` — the person comments mentioning `role:dintents-unheld`, which nobody holds, and comments twice on an issue that is routed to it; then `dintents-a` claims it

  the stream keeps each on the role's lane, `notifications.envoy.kept.role.dintents-unheld`; after the claim, one copy of each for `dintents-a`, the two events in their order

- `controller-feed` — the driver writes an event of the controller feed of the project into the database, since nothing writes one yet, while nobody holds `legion-din-controller`; it moves the event's next try an hour away, and `dintents-a` claims the role

  nothing in the stream before the claim; after it, one copy for `dintents-a` within 30 seconds

- `claimed-role-kept` — `dintents-a` holds `dintents-claimed-role`, which a listener serves, claims an issue and stops; the person comments on that issue, mentioning the role

  the mention reads `queued`, and the comment is stored once, where the listener keeps the mention: no second copy for the session that claimed the issue

- `claimed-role-moved` — the driver gives the roles to the role service, where `dintents-a` takes `dintents-claimed-role`, and claims an issue; the person comments on that issue, mentioning the role

  the mention reads `sent`, and the comment is stored once, in the role's mailbox at the role service; the session took the role through a listener, so the role service sends it no push for that message

The five below run with `DISPATCH_SESSION_DELIVERY=envoy` as well, where Dispatch reaches sessions through NATS alone.
Dispatch's `ENVOY_URL` is then a server of the driver's that refuses and records every request.
Each of the five fails where it recorded one, and where a message of Dispatch's to a session lies on `notifications.agent.`, the subject of the listener's send route.
Only the last two send to a role, so the role service runs for them alone.

- `native-running` — `dintents-running` follows an issue; the person sends it a direct message, mentions it on `DIN-1`, and comments on the issue that it follows

  one copy of each for `dintents-running`, none for `dintents-b`, and the message reads `sent`

- `native-stopped` — `dintents-stopped` registers and ends; the person sends it a direct message, and it registers again

  the message reads `queued`; then one copy for `dintents-stopped`, none for `dintents-b`

- `native-private` — the person makes an issue in a private project and mentions `dintents-member` and `dintents-outside` in one comment on it; the token of the first session names the project, and that of the second does not

  one copy for `dintents-member`, none for `dintents-outside`

  The driver issues both tokens itself and serves the listener the route that says what a token holds ([`lib/scoped-sessions.ts`](../lib/scoped-sessions.ts)), since the run's broker has no sign-in for a person

- `native-role` — `dintents-aside`, which takes only the mode `aside`, holds `dintents-aside-role`; the person sends the role a message in the mode `aside`, and one in the mode `steer`

  one copy of the first for `dintents-aside`; the second reads `failed` with the name of the holder, which Dispatch read from the role service, and the stream holds none

- `native-claimed-role` — as `claimed-role-moved`

  the same

A case that expects a copy waits up to 30 s for it and 4 s more, in which a second copy of the same write would show;
one that expects none waits until the restarted server reports that it holds the outbox's publisher hold (`/healthz`'s `outbox_publisher`), whose first intent pass runs at once, and listens 4 s more.

`native-claimed-role` and `claimed-role-moved` run last, since they leave the roles at the role service.
Every case runs, or the one `DELIVERY_INTENTS_E2E_CASE` names, and prints `== <case>`, what it read, and `ok <case>` or `FAIL <case>: <why>`;
a summary follows, and any FAIL exits 1.
The work directory, under `TMPDIR`, holds the binaries and, with no evidence directory, the logs of natsd, fixturebuckets, the issuer, the broker, the two listeners, the role service and every server the driver started.
It is removed when the run passes and named when it fails.
Failed runs retain diagnostic logs, but cleanup removes the binaries, NATS data, `dispatch-env.json`, the keys of the callout and the identity tokens that the run made.
Shell tracing stops before the listener token, agent token and signing key are generated.
Cleanup stops every process the run started, including the server and the role service that the driver owns, and attempts to drop the run's databases.
If a database cannot be dropped, cleanup warns; that warning alone does not change the run's exit status.

**The timing run.**
`--timing` runs no case.
It sends 200 direct messages to a running session and prints p50, p95 and p99 of the server's own time of each create, read from the server's own access lines (`dispatch: request`, `elapsed_ms`):
at this checkout's build the run holds p95 to 500 ms and p99 to 2 s and fails when either is over.
It then sends a burst of 10 and a burst of 40 direct messages at once to that same session, each on a server started just before it: the server before it gets `SIGTERM`, which hands the outbox's publisher hold back, and the burst waits for the new server's `/healthz` to report `outbox_publisher`, so its relay runs from the burst's first create.
Before each burst it prints a `pools:` line, each pool's open and idle connections to the run's database from `pg_stat_activity` (a separate pool names itself by its `application_name`, such as `dispatch-relay`; `(no name)` is the shared pool with any other pool that names none), and after it a `burst:` line: what its creates answered, counted by state, and p50, p95 and p99 of the server's own time of those creates alone, read from the access lines the burst itself left.
Those are the numbers to read beside the same burst at the base, the head's p99 at most the base's plus the 1 s a create waits for the relay, each build's burst starting from a server with its pools at their boot size.
A burst also fails the run at any build, this one or a base one, when the creates left fewer access lines than the burst sent, when an answer is neither an outcome of the relay nor pending, or when a copy does not reach the session exactly once.
`--build-from <commit>` builds `envoy-dispatch` from that commit instead, in a `git worktree` under `TMPDIR`, for the numbers to read beside this build's;
those numbers are judged by nothing here, since the bound is this change's to meet, and a base build's bursts are still held to those three faults.
It is given with `--timing` alone:
the cases of a build before this change fail by design, and this script claims no negative control.

```sh
LEGION_TEST_PG_DSN=… bash scripts/e2e/dispatch-delivery-intents.sh --timing
# → timing: 200 direct messages to dintents-a in <n>s; the server's own time of each create:
#   p50 <n>ms p95 <n>ms p99 <n>ms (min <n>ms, max <n>ms)
# → pools: before the burst of 10, on a server just started: (no name) <n> open, <n> idle; …
# → burst: 10 direct messages at once to dintents-a; answers sent x<n>, pending x<n>; the server's
#   own time of each create: p50 <n>ms p95 <n>ms p99 <n>ms (max <n>ms)
LEGION_TEST_PG_DSN=… bash scripts/e2e/dispatch-delivery-intents.sh --timing \
  --build-from "$(git merge-base HEAD main)"   # the commit this change forks from
```
