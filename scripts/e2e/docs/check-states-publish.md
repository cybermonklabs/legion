# check-states-publish.sh

- `check-states-publish.sh`

  Dispatch stores each change of the state of a `before_merge` check at an open head of a pull request and at a head an open pull request left, and publishes no `check.state_changed` event, and a `test` handoff waits for no check state and stores no check states serial, driven through the real `envoy-dispatch` and the real `dispatch` command against a loopback PostgreSQL the caller names, a NATS of the run's own and the e2e harness's fake GitHub, reading the stored states off the database and the events off the bus:
  a fail at a new head stores its state;
  a pass at the head a push left stores its state there;
  the same pass again settles and changes nothing;
  a `test` handoff after a fail answers within 20 s, its serial unset, and the fail's state is then stored;
  and a `test` handoff whose states cannot settle is recorded within 20 s, its serial unset, while the state stays as it was and its mark is owed.
  No `check.state_changed` envelope comes for any of them.
  This release withholds the event, because its rollback target does not know the type (the header of `packages/envoy/internal/dispatch/api/check_states.go`).
  A release may append the event again once its rollback target knows the type; then the cases that read the event's envelope and the handoff's serial, and the handoff's wait for the states its tester's results changed, come back in place of these.
  Run against a build that appends the event (`DISPATCH_BIN`), the run fails, which is the proof's negative control: each case that reaches its window fails on its no-envelope assertion, and where that build's `test` handoff waits for its issue's due marks, as main's does, `test-handoff-unsettled` fails before its window, on the handoff's exit 1 naming `CHECK_STATES_UNSETTLED`

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [CHECK_STATES_PUBLISH_E2E_CASES=<case>[,<case>...]] \
  bash scripts/e2e/check-states-publish.sh     # → "check states publish e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql`, `openssl` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) and [`lib/held-port.py`](./lib/held-port.md#libheld-portpy)) — no Docker.
It proves the check states settler (`packages/envoy/internal/dispatch/api/check_states.go`) and a `test` handoff (`recordHandoff` in `api/handoffs.go`) on the wire:
the real `envoy-dispatch` computes the state of each `before_merge` check of an issue at each head of its pull request, stores each change of a state in `check_states` with no event named (`event_seq` 0), deletes the marks of `check_states_owed` it settled, and appends no `check.state_changed` event, which the run looks for on its own NATS, where the Legion daemon would read it.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, sequence, routine and type goes, and the extensions stay.
  In a Legion pod, a database that `createdb` makes on the server `LEGION_TEST_PG_DSN` names holds `vector`, so it serves.
  The run leaves what it wrote there for inspection.
  The driver reads it too, as `CHECK_STATES_PUBLISH_E2E_DATABASE_URL`, with `psql`: the states the settler stored (`check_states`, with the pull requests `check_state_sets` names at each head), the marks `ACME-1` owes (`check_states_owed`), each handoff's stored `check_states_serial`, and the one connection of its own on which `test-handoff-unsettled` holds the settler's lease of the issue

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
No setting and no test hook touches the settler: it runs on the schedule a deployment runs, and a `test` handoff answers as a deployment's does, waiting for no state.

The driver, `check-states-publish.ts`, acts as one session with the agent token (each write naming the session as `actor`) and as the person `alice` through `GET /auth/_dev/signin`.
It records every result with this checkout's `dispatch result` and writes every handoff with its `dispatch handoff-write`, each run as a process with a home of its own.
It makes those runs, and the psql sessions that read the run's database and hold the settler's lease, through `check-states-publish-processes.ts` beside it.
It subscribes to `notifications.dispatch.issue.ACME-1.>`, which holds the subject the daemon's durable consumes (`notifications.dispatch.issue.>`), and keeps every event it reads there.
Any `check.state_changed` envelope it reads fails the case it comes in, and the run: the summary counts them over the whole run, the setup's heads included.
Its setup seeds the fake GitHub with `acme/app`, whose commits are the heads H1 and H2 (the record route refuses a result at a commit the repository does not hold), makes the project `ACME` with `acme/app` as its default repository, waits for the delivery intake to bind its durable, and makes the issue `ACME-1` with a Verification document holding the `before_merge` checks `k1` and `k2`, with the run's session as its tester.
The pull request is `acme/app#70` on the branch `legion/ACME-1`, published as the normalized `pull_request` envelope on `notifications.github.acme.app.pr.70`.
A case that needs the pull request at a head brings it there itself, once a run: the `opened` envelope at H1, then the `synchronize` envelope from H1 to H2, each followed by the states of `k1` and `k2` stored at that head, which it waits for.
So each case runs alone, and a case that runs after another finds the pull request where that one left it.

A state is "stored" when the row of `check_states` of the check at the head holds it, with the pull requests the row of `check_state_sets` at that head names, read once `ACME-1` owes no mark of `check_states_owed`, within 30 s of the write.
A case asserts after its window that every state it reads stored names no event (`event_seq` 0).

"No envelope" is none in a window that ends at the envelope of a later event of `ACME-1`: a comment the driver posts once it has read the state stored (the sentinel), in a case that writes a test handoff too, since the handoff waits for no state.
A build that appends the event commits it in the transaction that stores the state, so its id is below that later event's.
The outbox sends an issue's events to the issue's topic family one at a time in id order (`planChains`' chain of `ownerTopicKey`, and `sendChains`, in `packages/envoy/internal/dispatch/outbox/batch.go`), so the state envelope of such a build comes before the later envelope, whatever the timing.
The later envelope has 30 s to come; a window it does not end within them fails the case, since such a window shows nothing.

A no-envelope, `event_seq` or serial assertion that fails does not stop its case: the case goes on through the retractions that leave the issue as the next case needs it, and its FAIL line names each such failure.
So a build that appends the event fails every case it lets reach its window on its no-envelope assertion, and on no state an earlier case left; a build whose `test` handoff also waits for its issue's due marks fails `test-handoff-unsettled` before its window, on the handoff's exit code (below).

Each item below names a case and how it is driven, then what must hold for it to pass.

- `open-head` — the `opened` envelope at H1, then a fail of `k1` at H1 recorded with `dispatch result`

  `k1` at H1 stored `no` for `fail`, naming `acme/app` and `[70]`, and no envelope.
  The case then retracts the fail, so that the pass `former-head` records at H1 counts there alone: `k1` at H1 stored `no` for `no_result`, and no envelope

- `former-head` — the `synchronize` envelope with `before` H1 and head H2, then a pass of `k1` at H1, the head #70 left

  `k1` at H1 stored `yes` from the tester, naming `[70]`, and no envelope

- `no-change` — a pass of `k2` at H2, then the same pass again

  `k2` at H2 stored `yes` from the tester after the first, and no envelope; after the second, its mark settled and `k2` at H2 stored as it was, and no envelope.
  The case then retracts the two passes, so that the fail `test-handoff` records at H2 counts there alone: `k2` at H2 stored `no` for `no_result`, and no envelope

- `test-handoff` — a fail of `k2` at H2, then at once `dispatch handoff-write --issue ACME-1 --phase test --body-file -`

  the command exits 0 within 20 s (the time the command waits on a silent write before it asks again), and the issue holds exactly one new `test` handoff, whose `check_states_serial` is unset: the stored column is null, and `GET /api/v1/handoffs/{id}`, read with the agent token, has no `check_states_serial` member;
  then `k2` at H2 stored `no` for `fail`, and no envelope

- `test-handoff-unsettled` — the settler's lease of `ACME-1` held on a `psql` session of the driver's own, as another process's settle would hold it: `select pg_advisory_lock(1280266064, hashtext('check-states:ACME-1'))`, the waiting form of the two-key lock `duty.Exclusive` tries (`internal/dispatch/duty/exclusive.go`, the namespace `LOOP`, and the lease name `check-states:<issue>` of `api/check_states.go`), so a settle running at that moment ends first; the driver reads that its session holds the lock from `pg_locks`, by the session's `application_name`.
  Then a pass of `k1` at H2 and `dispatch handoff-write --issue ACME-1 --phase test --body-file -`; then the lease let go

  the command exits 0 within 20 s, and the issue holds exactly one new `test` handoff, its `check_states_serial` unset as in `test-handoff`, while `k1` at H2 is stored as it was before the pass and `ACME-1` still owes the pass's mark: the handoff waited for no state.
  With the lease let go, `k1` at H2 stored `yes` from the tester, and no envelope.
  A build whose test handoff waits for its issue's due marks fails the case: its command exits 1 naming `CHECK_STATES_UNSETTLED` once the server's 30 s wait ends

Every case prints `== <case>`, what it read, and `ok <case> (<n>s)` or `FAIL <case>: <why>`; every chosen case runs, a summary follows, and any FAIL, or any `check.state_changed` envelope the run read, exits 1.
The work directory, under `TMPDIR`, holds the binaries, the server's port file and the logs of natsd, the two fakes and the server:
removed when the run passes, kept (without the binaries) and printed when it fails.
Every process the run started is stopped on any exit.

**Negative control.**
Built from a commit whose server appends `check.state_changed`, such as `0ba29150f1a6`, the same run fails: every case but `test-handoff-unsettled` fails on its no-envelope assertion, the state envelope coming before the sentinel's, and `test-handoff-unsettled` fails before its window, since that commit's `test` handoff waits for its issue's due marks and its command exits 1 naming `CHECK_STATES_UNSETTLED`:

```sh
git -C <checkout> worktree add --detach "$TMPDIR/<appending tree>" 0ba29150f1a6
go -C "$TMPDIR/<appending tree>/packages/envoy" build -o "$TMPDIR/envoy-dispatch-appends" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-appends" bash scripts/e2e/check-states-publish.sh
# → FAIL open-head, FAIL former-head, FAIL no-change, FAIL test-handoff and
#   FAIL test-handoff-unsettled, each "check.state_changed envelope(s) of ACME-1 came after …", exit 1
git -C <checkout> worktree remove --force "$TMPDIR/<appending tree>"
```
