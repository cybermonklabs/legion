# left-issue-reads.sh

- `left-issue-reads.sh`

  A read of an issue's checks that nothing will use ends when the issue leaves the workflow, a read that an open production check will use stays and backs off past a minute, and an issue keeps one read of its checks while its reads fail, driven through the real `envoy-dispatch` and the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with every read of the two issues' results timing out at the daemon's Dispatch client:
  a result a person records while the daemon's read of an issue is in flight asks for a second read, which the failure of the read in flight folds into its own row: that row reads again at once and keeps its climb, so the issue has one read;
  the read of an issue with no production check is gone within 15 s of a person's move of the issue to backlog, and the daemon reads that issue's results no more;
  the read of an issue whose production check is open stays, with its check's timer, and once it has failed eight times its next try comes at least two minutes after its last read ended.
  No GitHub, no cluster, no agent.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] \
  bash scripts/e2e/left-issue-reads.sh     # → "left issue reads e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster.
`LEGION_TEST_PG_DSN` is required and means what it means for [`check-states.sh`](./check-states.md#check-statessh): the driver also creates Dispatch's own database on that server, so the DSN's role must be allowed to create databases and the server must offer `pgvector`, and its host must be loopback.
The broker is the run's own, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
The four checks of the run are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s; the `driver` check builds `TestLeftIssueReadsLive` (`internal/daemon/left_issue_reads_live_test.go` and `internal/daemon/dispatch_front_live_test.go`, `-tags e2e`), unless `LEFT_ISSUE_READS_DRIVER` names a driver built that way, and the driver builds `./cmd/dispatch` from this checkout's `packages/envoy`, unless `CHECK_STATES_DISPATCH_BIN` names a binary built from it, as it does for `check-states.sh`.

The driver runs the real `envoy-dispatch` as a process of its own, on a database of its own, with its events on the run's broker and a GitHub App of the run's own, a client id and a key made for the run, whose every call goes to the check states proof's stand-in of GitHub's REST API.
It boots the whole daemon through `run` over the fake runtime, which takes Dispatch's events off the broker and launches no agent, with `production_check` at the tester.
The daemon's `dispatch_url` names a front before that Dispatch (`dispatchFront`), a reverse proxy that never forwards and never answers a `GET` of the two issues' `/api/v1/issues/<key>/results`, so each such request ends only when the daemon's Dispatch client gives it up at its 10 s timeout, as a read of a route that times out ends.
The front keeps when each held request arrived and when it ended, on the driver's own clock, which is the daemon's process's too, and forwards every other request to Dispatch unchanged.
The project, its default repository `acme/widgets` and the two issues are made through Dispatch's routes as a person makes them, each issue moved to `testing` with the `legion` label.
The daemon's record of each issue is seeded through its store: in `verifying` at generation 1 since its merge an hour ago, its merge snapshot complete, its stored wait entered then, its tree's lifecycle open, and one `close_read` row due now.
K1 has no production check, so after its leave nothing reads its checks.
K2 has an open production check of its merge, worked by the tester, its look 1 open with a look id of its own, bound 336 hours out, and that bound's `check_bound` row; the next look of an open check reads the issue's newest read of its checks.
K2 also has, in Dispatch, a Verification document with one `after_merge` check, `c-fold`, written before the boot, against which the person records a result.
Each row reads the front's held requests, the daemon's own log as it writes it, and the daemon's `outbox` rows by SQL.
The driver names each line of the daemon it reads as a string and reads the outbox by SQL, so it builds on a daemon that has neither the lines nor the rule.

| row | driven by | read back as |
| :--- | :--- | :--- |
| `reads-time-out` | the boot | within 60 s of the boot the front held two reads of each issue's results that ended, and every read it held so far ended 9 to 12 s after it arrived (`held-to-timeout`); each issue's `close_read` row then has at least one failed attempt (`row-retries`) |
| `one-read-per-issue` | once K2's `close_read` row has failed 6 times, the next read of K2's results to reach the front, attempt a of the row R that the daemon's `outbox close read starts` line names, is held, and as soon as it arrives `POST /api/v1/issues/<K2>/results` records a pass of `c-fold` as the person | the daemon logged `workflow: a read of an issue's checks is asked for` with `issue=<K2>` after the held read arrived and before it ended (`asked-while-held`, a precondition: without it the event came too late to make the case, on any build); R is leased then, so another row of K2 carries that ask's read, whatever its `outcome`: `enqueued`, or `expedited` or `kept` where an earlier ask queued a row beside R that nothing folded; within 15 s after the held read ended K2 has exactly one `close_read` row, R, and the daemon logged `outbox close read failed with another read of its issue waiting; the waiting read is folded into this row` of R (`folded`); K2's next read reaches the front within those 15 s (`event-read-now`); from the held read's end to 3 minutes after the fold the daemon logged no other such ask of K2 (`one-ask`, a precondition: a second ask during the read after the fold would queue a row the fold pulls to now, on any build); for those 3 minutes every `outbox close read starts` line of K2 names R at an attempt above a, and no read of K2's results reaches the front within 2 minutes after the end of the first read after the fold, whose failure leaves R due 2^a s ≥ 128 s later (`one-row-climbs`) |
| `backlog` | `PATCH /api/v1/issues/<key>` `{"status":"backlog"}` as the person, for K1, then K2 | the daemon logs `workflow: issue left the workflow` with the issue and `status=backlog` within a minute; that line's moment is the issue's leave, t_left (`left`) |
| `no-reader-no-row` | K1's leave | by t_left+15 s K1 has no `close_read` row (`row-gone`); the daemon logged for K1 the leave's `workflow: an issue that left the workflow drops the read of its checks that waits to run; nothing reads it`, the executor's `outbox close read finishes after its failed read: nothing reads its issue's checks now` for the read it held at the leave, or the executor's `outbox close read ended` with `outcome=unused` for a read it ran with no call (`dropped-line`); from t_left+15 s to t_left+165 s no read of K1's results reaches the front (`no-read-after-leave`) |
| `open-check-keeps-its-read` | K2's leave | K2's `close_read` row stands (`row-kept`), and so does its `check_bound` row (`timer-kept`); within 8 minutes of the boot that `close_read` row has failed 8 times, and its `next_at` is then at least 120 s after the end, at the front, of the read of its last failed attempt (`backoff-past-a-minute`); after `one-read-per-issue` it has failed 9 times or more |

Each bound is read so that a misread cannot pass.
A held read's 9 to 12 s is its end less its arrival, both read at the front.
The read of a row's last failed attempt is the first read of K2's results to reach the front after the daemon's `outbox close read starts` line of that row and attempt.
An ask while an issue's row runs, the boot's, the controller's first tick's or the person's result's, queues a second `close_read` row, which the running row's failure folds; an issue's lane runs one such row at a time, so no other row's read can stand in for it.
The climb to an hour waits 128 s after the eighth failure, where `fault.Backoff` stops at 64 s, and twice as long after each failure after it.

Each row prints `== <row>`, what it drove and read, and `ok <row> (<n>s)` or `FAIL <row> at <assertion>: …`, and every row runs whatever an earlier one did.
`LEFT_ISSUE_READS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own (`daemon.log`), Dispatch's (`dispatch.log`), every read the front held with its path, arrival and end (`front.json`), each issue's outbox rows with their id, kind, attempts, `next_at`, `lease_until` and last error, read before the backlog and after each of the last two rows (`outbox-<key>.txt`), and the driver's output.

**Negative controls.**
Each runs this script, with the same driver, over daemon code of its own, and reads from `proof.log` which rows failed, and at which assertion:

- On a checkout of the merge base (`5e7383af`) with the driver's two files copied onto it, whose leave drops no read, whose close read reads whatever the issue's state, whose failed read retries on `fault.Backoff`, and whose failed read folds no other read of its issue, `one-read-per-issue` fails at `folded`: K2 holds two `close_read` rows after the held read ends.
  `no-reader-no-row` fails at `row-gone`: K1's row stays and retries.
  `open-check-keeps-its-read` fails at `backoff-past-a-minute`: the retry after the eighth failure waits 64 s.

- With the leave's call of `dropUnreadRows` and both of the close read's checks of `workflow.ChecksReadUsed` removed, `no-reader-no-row` fails at `row-gone`: nothing ends K1's row.

- With `retryDelay` answering `fault.Backoff` for every kind, `one-read-per-issue` fails at `one-row-climbs`: the read after the first read after the fold comes 64 s or less after it.
  `open-check-keeps-its-read` fails at `backoff-past-a-minute`: the retry after the eighth failure waits 64 s.

- On a checkout of `f446dfae`, whose failed read folds no other read of its issue, with the driver's two files copied onto it, `one-read-per-issue` fails at `folded`: K2 holds two `close_read` rows after the held read ends, and no fold line is logged.

- With the read that folds taking the folded read's failed attempts in place of the greatest of its own and theirs (`FoldCloseReads`' `most = max(most, read.Attempts)` made `most = read.Attempts`), `one-read-per-issue` fails at `one-row-climbs`: R counts 1 failed attempt after the fold, so its next start names attempt 2.

- With the retry due on its backoff whatever the folded reads' due times (`retryCloseRead` passing `retryDue` no folded due time), `one-read-per-issue` fails at `event-read-now`: the event's read waits 2^(a-1) s, 64 s or more.
