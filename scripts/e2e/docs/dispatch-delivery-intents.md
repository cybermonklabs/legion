# dispatch-delivery-intents.sh

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/dispatch-delivery-intents.sh [--timing [--build-from <commit>]]
# → "dispatch delivery intents e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql` and `python3` (for [`lib/held-port.py`](lib/held-port.md) and [`lib/loopback-dsn.py`](lib/loopback-dsn.md)) — no Docker.
It is the live proof of dispatch://INFRA-7343:
every mention, direct post and broadcast Dispatch commits is delivered exactly once, from the delivery intent its own write committed, however the server dies around it.
Nothing here is a stand-in for Envoy:
the listener is the real one, built from the checkout (`packages/envoy/cmd/listener`), and the two sessions hold the consumers it relays to.

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN` — required

  a scratch PostgreSQL server with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](lib/loopback-dsn.md) asks libpq which host the DSN names, and the run refuses every other answer.
  The run creates a database of its own there, which every process it starts is given, and drops it on exit

- `DELIVERY_INTENTS_E2E_BASE_REPO` — this checkout

  the git repository `--build-from` takes its worktree of that commit from, for a tree extracted without its history (a build Job's)

- `DELIVERY_INTENTS_E2E_EVIDENCE_DIR` — unset

  when set, save the Dispatch server log as `dispatch.log` in this directory, on a pass or failure; the run fails if it cannot save the log

- `DELIVERY_INTENTS_E2E_CASE` — unset, which runs every case

  one case's name below: the run does its setup and then that case alone.
  A name that is no case runs nothing and fails the run, so a misspelled name never passes

Neither port is an input.
The listener serves on a port the kernel chose, held from that choice until it serves on it (`lib/rig.sh`'s `start_held`), and the server's port is one keeper's for the whole run (`keep_port`):
each of the nine or so starts the driver makes serves on a copy of that one listening socket (`held-port.py exec --from`, `DISPATCH_LISTEN_FD`), so no other process can take the port between two servers.

The script drops every inherited `DISPATCH_*`, `ENVOY_*` and `NATS_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
It starts a NATS of its own (`internal/testnats/cmd/natsd`, JetStream on, on a port the kernel picks and a loopback address natsd claims, both read back from its log), provisions it with the buckets a listener copies (`internal/testnats/cmd/fixturebuckets`; no listener creates one, and a listener that finds one missing answers `/healthz` 503 `waiting` until it appears), `cmd/dev-oidc-issuer` (`lib/dispatch-identity.sh`), which gives Dispatch the identity a listener takes a role-marked send from, and the real listener with that issuer's audience and principal.
The server itself is the driver's: `dispatch-delivery-intents.ts` starts it with the environment the script wrote for it and nothing else, `SIGKILL`s it where a case asks for that, and starts it again on the keeper's socket, which is the same port every time.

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
  the role's holder at delivery is handed the comment, and the holder at the write is handed nothing (R2).
  The hold is what makes that certain rather than likely:
  the write wakes the first process's outbox at its commit, and that outbox would resolve the role and send while the write's answer was still in flight.
  The case takes the hold through `psql` and waits for the server to report `outbox_publisher` false (`/healthz`) before it writes, so the only relay of the intent is the restarted server's, after the claim has moved

- `direct-post` — the person posts to `dintents-a` directly (`POST /api/v1/agents/{session_id}/comments`)

  one copy for `dintents-a`, none for `dintents-b`, and the create answers its attempt `sent` rather than `pending` (R5)

- `direct-post-during-registration` — the driver leaves a direct post pending, restarts Dispatch with PostgreSQL holding its admission lock, then sends a second direct post to the retained listening socket before releasing the lock

  no send before admission, then one copy of each post for `dintents-a`, none for `dintents-b`, and the second create answers `sent` within its normal wait.
  The driver also reads the log the new server wrote while the lock held its registration, up to just before the lock's release:
  an outbox takes its publisher hold only once its server is admitted, so a line `dispatch outbox: took the publisher hold` there fails the case with `the outbox tried to send before registration`, and the case notes the line it found, or that it found none, before it judges the create's answer

- `direct-post-killed` — the person posts to `dintents-a` directly; the driver kills and restarts the server after the create answers

  one copy for `dintents-a`:
  the copy the killed process relayed is not sent a second time

- `broadcast` — the person broadcasts to both sessions (`POST /api/v1/broadcasts`)

  one copy each

- `broadcast-killed` — the same, with the server `SIGKILL`ed on its answer and started again

  one copy each

- `rolled-back` — the server is restarted with `DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_DELIVERY_COMMIT=rollback`, which fails every delivery write inside its own transaction, and the person's comment is written there; the server is then restarted with no hook

  no copy for either session, the write answered no 201, `delivery_intents` holds the rows it held before it, and the rolled-back write left no comment of its own and no delivery attempt (R1).
  The rows are read for the same reason `killed-before-the-commit` reads them, below

- `killed-before-the-commit` — the server is restarted with `DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_DELIVERY_COMMIT=hold`, which holds every delivery write inside its transaction and logs `test hold: delivery write held before commit`; the comment is written, the server is `SIGKILL`ed the moment it logs that line, and it is started again with no hook

  no copy for either session, `delivery_intents` holds the rows it held before it, and the killed write left no comment of its own and no delivery attempt:
  a kill between a write's delivery intents and its commit leaves nothing at all (R1).
  The rows are read because the copies alone would not see a comment and an attempt that did commit without their intents: nothing of this build sends such an attempt until the relay's adoption takes it, a claim lease after the write

A case that expects a copy waits up to 60 s for it and 4 s more, in which a second copy of the same write would show;
one that expects none listens 25 s with the server up and its outbox holding the publisher hold throughout.
The 60 s is for the kill cases:
a process that is killed holds its outbox hold until its successor reports it lost, which is within six seconds of its last renewal, and the successor relays the intent on the pass after that.

Every case runs, or the one `DELIVERY_INTENTS_E2E_CASE` names, and prints `== <case>`, what it read, and `ok <case>` or `FAIL <case>: <why>`;
a summary follows, and any FAIL exits 1.
The work directory, under `TMPDIR`, holds the binaries and the logs of natsd, fixturebuckets, the issuer, the listener and every server the driver started:
removed when the run passes, kept (without the binaries) and named when it fails.
Every process the run started is stopped on any exit, the server the driver owns among them, and the run's database is dropped.

**The timing run.**
`--timing` runs no case.
It sends 200 direct posts to a running session and prints p50, p95 and p99 of the server's own time of each create, read from the server's own access lines (`msg="dispatch: request"`, `elapsed_ms`), which is what R5 of dispatch://INFRA-7343 bounds:
at this checkout's build the run holds p95 to 500 ms and p99 to 2 s and fails when either is over.
It then sends a burst of 10 and a burst of 40 direct posts at once to that same session, each on a server started just before it: the server before it gets `SIGTERM`, which hands the outbox's publisher hold back, and the burst waits for the new server's `/healthz` to report `outbox_publisher`, so its relay runs from the burst's first create.
Before each burst it prints a `pools:` line, each pool's open and idle connections to the run's database from `pg_stat_activity` (a separate pool names itself by its `application_name`, such as `dispatch-relay`; `(no name)` is the shared pool with any other pool that names none), and after it a `burst:` line: what its creates answered, counted by state, and p50, p95 and p99 of the server's own time of those creates alone, read from the access lines the burst itself left.
Those are the numbers `c-answers-keep` reads beside the same burst at the base, the head's p99 at most the base's plus the 1 s a create waits for the relay, each build's burst starting from a server with its pools at their boot size.
A burst also fails the run at any build, this one or a base one, when the creates left fewer access lines than the burst sent, when an answer is neither an outcome of the relay nor pending, or when a copy does not reach the session exactly once.
`--build-from <commit>` builds `envoy-dispatch` from that commit instead, in a `git worktree` under `TMPDIR`, for the numbers to read beside this build's;
that commit's server must serve `POST /api/v1/agents/{session_id}/comments`, which a build before direct posts answers 404.
Those numbers are judged by nothing here, since the bound is this change's to meet, and a base build's bursts are still held to those three faults.
It is given with `--timing` alone:
the cases of a build before this change fail by design, and this script claims no negative control.

```sh
LEGION_TEST_PG_DSN=… bash scripts/e2e/dispatch-delivery-intents.sh --timing
# → timing: 200 direct posts to dintents-a in <n>s; the server's own time of each create:
#   p50 <n>ms p95 <n>ms p99 <n>ms (min <n>ms, max <n>ms)
# → pools: before the burst of 10, on a server just started: (no name) <n> open, <n> idle; …
# → burst: 10 direct posts at once to dintents-a; answers sent x<n>, pending x<n>; the server's
#   own time of each create: p50 <n>ms p95 <n>ms p99 <n>ms (max <n>ms)
LEGION_TEST_PG_DSN=… bash scripts/e2e/dispatch-delivery-intents.sh --timing \
  --build-from <commit>   # a commit whose server serves direct posts
```
