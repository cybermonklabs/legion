# check-states-publish.sh

- `check-states-publish.sh`

  Dispatch publishes one `check.state_changed` event for each change of the state of a `before_merge` check at an open head of a pull request and at a head an open pull request left, and a `test` handoff waits until those states are published and carries the serial of the newest, driven through the real `envoy-dispatch` and the real `dispatch` command against a loopback PostgreSQL the caller names, a NATS of the run's own and the e2e harness's fake GitHub, reading the events off the bus:
  a fail at a new head publishes its state;
  a pass at the head a push left publishes its state there;
  the same pass again publishes nothing;
  a `test` handoff comes after the state its tester's fail caused and carries that state's serial;
  and a `test` handoff whose states cannot settle is refused `CHECK_STATES_UNSETTLED` after the server's 30 s wait and records nothing.
  Every received state payload is checked with the canonical contracts schema.
  The driver looks up that schema only when a state payload arrives, so a source base without the publisher or schema still runs the selected cases and fails their assertions.
  A payload the schema refuses, or a schema that cannot validate it, fails the run.
  Run against main's binary (`DISPATCH_BIN`), every case fails, which is the change's negative control

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [CHECK_STATES_PUBLISH_E2E_CASES=<case>[,<case>...]] \
  bash scripts/e2e/check-states-publish.sh     # → "check states publish e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql`, `openssl` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) and [`lib/held-port.py`](./lib/held-port.md#libheld-portpy)) — no Docker.
It proves the check states settler (`packages/envoy/internal/dispatch/api/check_states.go`) and the wait of a `test` handoff (`api/check_states_fence.go`, `recordHandoff` in `api/handoffs.go`) on the wire:
the real `envoy-dispatch` computes the state of each `before_merge` check of an issue at each head of its pull request, publishes one `check.state_changed` event for each change of a state, and the run reads each event's envelope on the run's own NATS, where the Legion daemon reads it.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, sequence, routine and type goes, and the extensions stay.
  In a Legion pod, a database that `createdb` makes on the server `LEGION_TEST_PG_DSN` names holds `vector`, so it serves.
  The run leaves what it wrote there for inspection.
  The driver reads it too, as `CHECK_STATES_PUBLISH_E2E_DATABASE_URL`, for the one connection of its own on which `test-handoff-unsettled` holds the settler's lease of the issue

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch` to run; unset, the script builds `./cmd/dispatch` from this checkout's `packages/envoy`

- `CHECK_STATES_PUBLISH_E2E_CASES` — unset

  the cases to run, a comma- or space-separated list; unset or empty, every case.
  The cases run in the order below whatever order the list gives, and a name that is no case stops the driver with exit 2 before its setup.
  `scripts/red-at-base.sh` runs one case of an `e2e` line through it

The script drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `FAKE_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
It starts a NATS of its own (`internal/testnats/cmd/natsd`, JetStream on), the harness's fake Envoy listener (`packages/dispatch/e2e/fake-envoy.ts`), the harness's fake GitHub (`packages/dispatch/e2e/fake-github.ts`, which the server reads as `DISPATCH_GITHUB_API_BASE`), and the server with NATS on, dev sign-in, an insecure cookie, an agent token minted for the run and a throwaway RSA App key, in an environment holding nothing else.
Every one of them serves on a port the kernel picks.
NATS (`-p -1`) listens on a loopback address natsd claims for itself, never 127.0.0.1 on Linux, and logs that address and its port, which the script reads back and dials with [`lib/rig.sh`](./lib/rig.md#librigsh)'s `report_address`.
Dispatch makes no stream and no listener makes a bucket it copies, so the run's own server is provisioned as a deployment's is: natsd makes `ENVOY_NOTIFICATIONS` (`-envoy-stream`), and `internal/testnats/cmd/fixturebuckets` makes the buckets a listener copies, among them the CI record's bucket the check states settler reads.
The two fakes, whose `FAKE_ENVOY_PORT` and `FAKE_GITHUB_PORT` the sweep above drops, bind port 0 on 127.0.0.1 themselves and log the port they got, which the script reads back with `report_port`.
The server serves on a socket the script holds from the kernel's pick until the server serves on it, handed over as `DISPATCH_LISTEN_FD` (`start_held`).
The App key is what makes the delivery intake run at all, and every GitHub call the server makes goes to the fake.
No setting and no test hook touches the settler: it runs on the schedule a deployment runs, and a `test` handoff waits the 30 s a deployment waits.

The driver, `check-states-publish.ts`, acts as one session with the agent token (each write naming the session as `actor`) and as the person `alice` through `GET /auth/_dev/signin`.
It records every result with this checkout's `dispatch result` and writes every handoff with its `dispatch handoff-write`, each run as a process with a home of its own.
It subscribes to `notifications.dispatch.issue.ACME-1.>`, which holds the subject the daemon's durable consumes (`notifications.dispatch.issue.>`), and parses the payload of every `check.state_changed` event it reads with `CheckStateChangedEventPayloadSchema` of `packages/contracts`: a payload the schema refuses fails the case that reads it, and the run.
Its setup seeds the fake GitHub with `acme/app`, whose commits are the heads H1 and H2 (the record route refuses a result at a commit the repository does not hold), makes the project `ACME` with `acme/app` as its default repository, waits for the delivery intake to bind its durable, and makes the issue `ACME-1` with a Verification document holding the `before_merge` checks `k1` and `k2`, with the run's session as its tester.
The pull request is `acme/app#70` on the branch `legion/ACME-1`, published as the normalized `pull_request` envelope on `notifications.github.acme.app.pr.70`.
A case that needs the pull request at a head brings it there itself, once a run: the `opened` envelope at H1, then the `synchronize` envelope from H1 to H2, each followed by the first states of `k1` and `k2` at that head, which it waits for.
So each case runs alone, and a case that runs after another finds the pull request where that one left it.

Each item below names a case and how it is driven, then what must hold for it to pass.

- `open-head` — the `opened` envelope at H1, then a fail of `k1` at H1 recorded with `dispatch result`

  exactly one envelope of `k1` at H1 within 30 s of the fail and none in the 3 s after it: `no` for `fail`, naming `acme/app` and `[70]`.
  The case then retracts the fail, so that the pass `former-head` records at H1 counts there alone, and reads exactly one envelope of `k1` at H1, `no` for `no_result`

- `former-head` — the `synchronize` envelope with `before` H1 and head H2, then a pass of `k1` at H1, the head #70 left

  exactly one envelope of `k1` at H1: `yes` from the tester, naming `[70]`

- `no-change` — a pass of `k2` at H2, then the same pass again

  exactly one envelope of `k2` at H2 after the first, `yes` from the tester, and none in the 10 s after the second

- `test-handoff` — a fail of `k2` at H2, then at once `dispatch handoff-write --issue ACME-1 --phase test --body-file -`

  the command exits 0; the envelope of `k2` at H2 comes before the `handoff.recorded` envelope, both by the event's id in the issue's log and in the order the run read the bus;
  and `GET /api/v1/handoffs/{id}` of the handoff that `handoff.recorded` names, read with the agent token, carries `check_states_serial` equal to the `serial` of `k2`'s envelope.
  `dispatch handoff-read` prints no serial, so the case does not read it

- `test-handoff-unsettled` — the settler's lease of `ACME-1` held on a `psql` session of the driver's own, as another process's settle would hold it: `select pg_advisory_lock(1280266064, hashtext('check-states:ACME-1'))`, the waiting form of the two-key lock `duty.Exclusive` tries (`internal/dispatch/duty/exclusive.go`, the namespace `LOOP`, and the lease name `check-states:<issue>` of `api/check_states.go`), so a settle running at that moment ends first; the driver reads that its session holds the lock from `pg_locks`, by the session's `application_name`.
  Then a pass of `k1` at H2 and `dispatch handoff-write --issue ACME-1 --phase test --body-file -`; then the lease let go, and a second `dispatch handoff-write` of the same kind

  the first command exits 1 naming `CHECK_STATES_UNSETTLED`, after the server's 30 s wait and the command's own asks under its key (a 20 s silence, then an ask every 3 s up to 55 s); `GET /api/v1/issues/ACME-1/handoffs` lists no new `test` handoff, and no state of `k1` at H2 was published while the lease was held.
  Once the lease is let go, the envelope of `k1` at H2 comes, `yes` from the tester; the second command exits 0, the issue holds exactly one new `test` handoff, and `GET /api/v1/handoffs/{id}` of it carries `check_states_serial` equal to that envelope's `serial`

Every case prints `== <case>`, what it read, and `ok <case> (<n>s)` or `FAIL <case>: <why>`; every chosen case runs, a summary follows, and any FAIL exits 1.
The work directory, under `TMPDIR`, holds the binaries, the server's port file and the logs of natsd, the two fakes and the server:
removed when the run passes, kept (without the binaries) and printed when it fails.
Every process the run started is stopped on any exit.

**Negative control.**
Built from main, whose server has no check states settler, the same run fails every case: no case finds its first envelope, and `test-handoff-unsettled`'s first `dispatch handoff-write` is recorded at once and exits 0:

```sh
git -C <checkout> worktree add --detach "$TMPDIR/<main tree>" "$(git -C <checkout> merge-base HEAD origin/main)"
go -C "$TMPDIR/<main tree>/packages/envoy" build -o "$TMPDIR/envoy-dispatch-main" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-main" bash scripts/e2e/check-states-publish.sh
# → FAIL open-head, FAIL former-head, FAIL no-change, FAIL test-handoff and
#   FAIL test-handoff-unsettled, exit 1
git -C <checkout> worktree remove --force "$TMPDIR/<main tree>"
```
