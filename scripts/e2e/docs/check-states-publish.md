# check-states-publish.sh

- `check-states-publish.sh`

  Dispatch publishes one `check.state_changed` event for each change of the state of a `before_merge` check, or of the results that decide it, at an open head of a pull request and at a head an open pull request left, and stores each state with the seq of the event that carried it; it publishes a stored state that names no event with no mark; and a `test` handoff waits for no check state and stores no check states serial, driven through the real `envoy-dispatch` and the real `dispatch` command against a loopback PostgreSQL the caller names, a NATS of the run's own and the e2e harness's fake GitHub, reading the stored states off the database and the events off the bus:
  a fail at a new head publishes its state;
  a pass at the head a push left publishes its state there;
  a second pass of the same check publishes the same state with the new result;
  a `test` handoff after a fail answers within 20 s, its serial unset, and the fail's state is then published;
  a `test` handoff whose states cannot settle is recorded within 20 s, its serial unset, while the state stays as it was and its mark is owed;
  and the states a settle that withholds the event stored, naming no event, with no mark owed, are published by the settler's next pass once the issue's lease is free.
  The contracts schema reads every state payload the run reads, and the serials of the run's state events run 1, 2, 3 and on with no gap.
  Run against a build that withholds the event (`DISPATCH_BIN`), the run fails, which is the proof's negative control: every case fails on its first envelope assertion, or, for `withheld-row` and `withheld-set` after the others, on rows that never name an event

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [CHECK_STATES_PUBLISH_E2E_CASES=<case>[,<case>...]] \
  bash scripts/e2e/check-states-publish.sh     # → "check states publish e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql`, `openssl` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) and [`lib/held-port.py`](./lib/held-port.md#libheld-portpy)) — no Docker.
It proves the check states settler (`packages/envoy/internal/dispatch/api/check_states.go`) and a `test` handoff (`recordHandoff` in `api/handoffs.go`) on the wire:
the real `envoy-dispatch` computes the state of each `before_merge` check of an issue at each head of its pull request, appends one `check.state_changed` event for each change of a state or of its result references, in the transaction that stores the state in `check_states` with that event's seq (`event_seq`), and deletes the marks of `check_states_owed` it settled in the settle's last transaction, and the run reads each event's envelope on the run's own NATS, where the Legion daemon reads it.
A row of `check_states` or `check_state_sets` whose `event_seq` is 0, as a release that withholds the event stores it, is published by the settler's next pass, which finds the issue by that row with no mark.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, sequence, routine and type goes, and the extensions stay.
  In a Legion pod, a database that `createdb` makes on the server `LEGION_TEST_PG_DSN` names holds `vector`, so it serves.
  The run leaves what it wrote there for inspection.
  The driver reads it too, as `CHECK_STATES_PUBLISH_E2E_DATABASE_URL`, with `psql`: the states the settler stored (`check_states`, with the pull requests and the `event_seq` that `check_state_sets` holds at each head), the seq of each event an envelope carried (`events`), the marks `ACME-1` owes (`check_states_owed`), its check states serial (`check_state_serials`), each handoff's stored `check_states_serial`, and, in `test-handoff-unsettled`, `withheld-row` and `withheld-set`, a connection of its own that holds the settler's lease of the issue, on which `withheld-row` and `withheld-set` write what a settle that withholds the event writes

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
One part is not as a deployment's: `provision_fixture_buckets` also makes the `envoy_private_projects` bucket and writes in it a finished list that names no private project (`-private-projects-synced`, which it gives a rig that names neither private-projects flag), where a deployment's bucket waits for Dispatch's first write.
The two fakes, whose `FAKE_ENVOY_PORT` and `FAKE_GITHUB_PORT` the sweep above drops, bind port 0 on 127.0.0.1 themselves and log the port they got, which the script reads back with `report_port`.
The server serves on a socket the script holds from the kernel's pick until the server serves on it, handed over as `DISPATCH_LISTEN_FD` (`start_held`).
The App key is what makes the delivery intake run at all, and every GitHub call the server makes goes to the fake.
No setting and no test hook touches the settler: it runs on the schedule a deployment runs, and a `test` handoff answers as a deployment's does, waiting for no state.

The driver, `check-states-publish.ts`, acts as one session with the agent token (each write naming the session as `actor`) and as the person `alice` through `GET /auth/_dev/signin`.
It records every result with this checkout's `dispatch result` and writes every handoff with its `dispatch handoff-write`, each run as a process with a home of its own.
It makes those runs, and the psql sessions that read the run's database and hold the settler's lease, through `check-states-publish-processes.ts` beside it.
It subscribes to `notifications.dispatch.issue.ACME-1.>`, which holds the subject the daemon's durable consumes (`notifications.dispatch.issue.>`), keeps every event it reads there, and parses the payload of every `check.state_changed` event with `CheckStateChangedEventPayloadSchema` of `packages/contracts`.
After its cases it checks every `check.state_changed` envelope it read over the whole run, the setup's heads included: the schema reads each payload, and their `serial`s, in the order of their event ids, run 1, 2, 3 and on with no gap.
A run that read no such envelope fails that check, having nothing to count.
Its setup seeds the fake GitHub with `acme/app`, whose commits are the heads H1 and H2 (the record route refuses a result at a commit the repository does not hold), makes the project `ACME` with `acme/app` as its default repository, waits for the delivery intake to bind its durable, and makes the issue `ACME-1` with a Verification document holding the `before_merge` checks `k1` and `k2`, with the run's session as its tester.
The pull request is `acme/app#70` on the branch `legion/ACME-1`, published as the normalized `pull_request` envelope on `notifications.github.acme.app.pr.70`.
A case that needs the pull request at a head brings it there itself, once a run: the `opened` envelope at H1, then the `synchronize` envelope from H1 to H2, each followed by the states of `k1` and `k2` stored at that head, which it waits for, with one envelope of each (below) and none of another check or head, and the row of `check_state_sets` at that head naming the seq of one of the two: the head is new, and a check's event carries the head's set of checks, so no set-form event comes for it.
So each case runs alone, and a case that runs after another finds the pull request where that one left it.

A state is "stored" when the row of `check_states` of the check at the head holds it, with the pull requests the row of `check_state_sets` at that head names, read once `ACME-1` owes no mark of `check_states_owed`, within 30 s of the write.

A case reads the envelopes a write caused in a window that ends at the envelope of a later event of `ACME-1`: a comment the driver posts once it has read the state stored (the sentinel).
A state event commits in the transaction that stores the state, so its id is below the sentinel's.
The outbox sends an issue's events to the issue's topic family in id order (`planChains`' chain of `ownerTopicKey` in `packages/envoy/internal/dispatch/outbox/plan_chains.go`, and `sendChains` in `batch.go` beside it), so the state envelope comes before the sentinel's, whatever the timing.
The sentinel's envelope has 30 s to come; a window it does not end within them fails the case, since such a window shows nothing.
"One envelope" of a check at a head is exactly one `check.state_changed` envelope in the window, of that check at that head: the schema reads its payload, which carries the state stored (its state, reason and roles, the pull requests `[70]` and the repository `acme/app`) and the head's set of checks, `k1` and `k2`; it names the system actor `dispatch-check-states`; and its event's seq in the issue's log, read from `events` by the event's id and carried by the envelope too, is the stored row's `event_seq`.

An envelope, `event_seq` or serial assertion that fails does not stop its case: the case goes on through the retractions that leave the issue as the next case needs it, and its FAIL line names each such failure.
So a build that withholds the event fails every case on its first envelope assertion, or, for `withheld-row` and `withheld-set` after the others, on rows that never name an event, and on no state an earlier case left.

Each item below names a case and how it is driven, then what must hold for it to pass.

- `open-head` — the `opened` envelope at H1, then a fail of `k1` at H1 recorded with `dispatch result`

  `k1` at H1 stored `no` for `fail`, naming `acme/app` and `[70]`, and one envelope of it.
  The case then retracts the fail, so that the pass `former-head` records at H1 counts there alone: `k1` at H1 stored `no` for `no_result`, and one envelope of it

- `former-head` — the `synchronize` envelope with `before` H1 and head H2, then a pass of `k1` at H1, the head #70 left

  `k1` at H1 stored `yes` from the tester, naming `[70]`, and one envelope of it

- `new-result` — a pass of `k2` at H2, then a second pass of it

  `k2` at H2 stored `yes` from the tester after the first, and one envelope of it; after the second, stored `yes` again, naming a later event, and one envelope of that.
  The case then retracts the two passes, the older one first, so that the fail `test-handoff` records at H2 counts there alone.
  In the other order, a settle between the two would find another deciding result and publish one more event.
  After both: `k2` at H2 stored `no` for `no_result`, and one envelope of it

- `test-handoff` — a fail of `k2` at H2, then at once `dispatch handoff-write --issue ACME-1 --phase test --body-file -`

  the command exits 0 within 20 s (the time the command waits on a silent write before it asks again), and the issue holds exactly one new `test` handoff, whose `check_states_serial` is unset: the stored column is null, and `GET /api/v1/handoffs/{id}`, read with the agent token, has no `check_states_serial` member;
  then `k2` at H2 stored `no` for `fail`, and one envelope of it

- `test-handoff-unsettled` — the settler's lease of `ACME-1` held on a `psql` session of the driver's own, as another process's settle would hold it: `select pg_advisory_lock(1280266064, hashtext('check-states:ACME-1'))`, the waiting form of the two-key lock `duty.Exclusive` tries (`internal/dispatch/duty/exclusive.go`, the namespace `LOOP`, and the lease name `check-states:<issue>` of `api/check_states.go`), so a settle running at that moment ends first; the driver reads that its session holds the lock from `pg_locks`, by the session's `application_name`.
  Then a pass of `k1` at H2 and `dispatch handoff-write --issue ACME-1 --phase test --body-file -`; then the lease let go

  the command exits 0 within 20 s, and the issue holds exactly one new `test` handoff, its `check_states_serial` unset as in `test-handoff`, while `k1` at H2 is stored as it was before the pass and `ACME-1` still owes the pass's mark: the handoff waited for no state.
  With the lease let go, `k1` at H2 stored `yes` from the tester, and one envelope of it.
  A build whose test handoff waits for its issue's due marks fails the case: its command exits 1 naming `CHECK_STATES_UNSETTLED` once the server's 30 s wait ends

- `withheld-row` — the settler's lease of `ACME-1` held as in `test-handoff-unsettled`; then, on the lease's own `psql` session, one transaction that writes what a settle that withholds the event writes under the lease: `select check_states_owe('ACME-1')`, whose `pg_notify` Postgres delivers at the commit and so wakes the settler, `event_seq = 0` on the rows of `check_states` of `k1` and `k2` at H2 and on the row of `check_state_sets` at H2, and the deletion of `ACME-1`'s due marks of `check_states_owed`; the driver reads that psql ran the transaction from a line it echoes after it.
  Then the lease let go

  while the lease is held, no envelope comes within 3 s, the three rows still name no event, and `ACME-1` owes no mark.
  With the lease let go, within 30 s: `k1` and `k2` at H2 stored as before the transaction, each row of the three naming an event, and `ACME-1` owing no mark; one envelope of each of `k1` and `k2` at H2, each carrying the state stored before, and no other, the set form included; the row of `check_state_sets` at H2 naming the seq of one of the two; and their serials the two after `ACME-1`'s check states serial before the transaction.
  The settler's pass finds the issue by those rows alone; while the driver holds the issue's lease, the pass skips it and tries again a second later.
  A build that does not publish a row that names no event fails the case: `k1` and `k2` at H2 still name no event 30 s after the lease is let go

- `withheld-set` — as `withheld-row`, but the transaction sets `event_seq = 0` on the row of `check_state_sets` at H1 alone, the head #70 left, whose states keep the events that carried them.
  Then the lease let go

  while the lease is held, no envelope comes within 3 s, the set still names no event, each state still names the event it named, and `ACME-1` owes no mark.
  With the lease let go, within 30 s: `k1` and `k2` at H1 stored as before, each naming the event it named, `ACME-1` owing no mark, and exactly one envelope in the window, the set form at H1 (no check), carrying the checks `k1` and `k2`, `[70]` and `acme/app` and the serial after `ACME-1`'s serial before, whose seq the set's row names.
  A build that does not publish such a row fails the case: the set at H1 still names no event 30 s after the lease is let go

Every case prints `== <case>`, what it read, and `ok <case> (<n>s)` or `FAIL <case>: <why>`; every chosen case runs, then the check of the run's state envelopes prints `ok envelopes (<n>, serials 1 to <n>)` or `FAIL envelopes: <why>`: their serials run 1, 2, 3 and on with no gap, and each came in the window of a case, since one that came between two windows is one no write of the run caused.
A summary follows, and any FAIL exits 1.
The work directory, under `TMPDIR`, holds the binaries, the server's port file and the logs of natsd, the two fakes and the server:
removed when the run passes, kept (without the binaries) and printed when it fails.
Every process the run started is stopped on any exit.

**Negative control.**
Built from main at `c508a7cd4444f`, whose server withholds `check.state_changed`, the same run fails: the setup's heads and every case find no state envelope before the sentinel's, `withheld-row` and `withheld-set` find their rows still naming no event 30 s after the lease is let go, and the check of the run's state envelopes finds none to count:

```sh
git -C <checkout> worktree add --detach "$TMPDIR/<withholding tree>" c508a7cd4444f
go -C "$TMPDIR/<withholding tree>/packages/envoy" build -tags testhooks -o "$TMPDIR/envoy-dispatch-withholds" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-withholds" bash scripts/e2e/check-states-publish.sh
# → FAIL open-head, FAIL former-head, FAIL new-result, FAIL test-handoff,
#   FAIL test-handoff-unsettled, FAIL withheld-row and FAIL withheld-set, each on "0
#   check.state_changed envelope(s) of ACME-1 came after …" or, for the last two, on rows that
#   still name no event;
#   FAIL envelopes; exit 1
git -C <checkout> worktree remove --force "$TMPDIR/<withholding tree>"
```
