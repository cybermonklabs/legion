# child-close-restart.sh

- `child-close-restart.sh`

  a Dispatch child's close survives a daemon restart and the listings the boot and the retry after the boot read, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own:
  a child C of a root R, which implements in its slot throughout, is seeded at `merging`, merged by GitHub's envelope into `verifying` and closed on its checks while the echo of the daemon's own `testing` write of C has not reached C's record;
  four runs restart the daemon after that close with its done write held unmade, and the boot's listing keeps the close over the daemon's own echo and applies a person's move, even one that comes back to the status the record last observed;
  three runs hold the boot's or the retry's listing of a verifying C across its real checks close, and the released snapshot keeps the close or applies a person's fresh move;
  two runs answer the boot's history read of a verifying C with HTTP 503 and commit the close before the retry's first pass, which applies a person's move or keeps the close over the daemon's echo;
  and one run lists a closed own-tree child at the sequence its record already applied, which keeps its close.
  No GitHub, no cluster, no agent

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/child-close-restart.sh     # → "child close restart e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent, no GitHub — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
Each of the ten runs gets a fresh broker and JetStream store.
The script builds one `-tags e2e` test binary and hands it to all ten runs through `live_daemon_proof`'s `DRIVER` argument.
Before any run, the script's `prerequisites` check validates the DSN and tools and finds or installs the broker, and its `driver` check builds that shared binary.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, made separately for each run.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | the shared test binary already built by the script; this check builds nothing |
| `proof` | `TestARestartBeforeTheLateTestingEchoKeepsTheChildsCloseLive` in `restart-late-testing-echo`, `TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheChildsCloseLive` in `restart-caught-up-listing`, `TestACaughtUpRestartListingOfAPersonsMoveReopensTheChildLive` in `restart-person-move`, `TestACaughtUpRestartListingOfAPersonsRoundTripReopensTheChildLive` in `restart-person-roundtrip`, `TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheChildsCloseLive` in `held-boot-listing`, `TestARetryListingPreparedBeforeTheChecksCloseKeepsTheChildsCloseLive` in `held-retry-listing`, `TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive` in `held-listing-person`, `TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive` in `retry-after-close-person`, `TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive` in `retry-after-close-echo`, or `TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsCloseLive` in `equal-sequence-todo`; each prints its notes under no named step |

Each test boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and its own broker, and seeds one root R implementing on an open pull request at `pw1` with base `main`, holding its tree's slot, its design gate approved, its implementer's claim mid-launch, serving run 1, and its architect's claim mid-launch, both of which the boot relaunches.
R's architect and implementer register over the daemon's own routes, and the implementer takes the task its ready is given and stays in that turn: an open child holds nothing of its parent but the parent's close, so R works on throughout, and each case judges C's own record and mirror row.
The first nine runs seed C at `merging`, with its merger's phase row, an open pull request at `pw-child` into `main`, and its slot, and drive GitHub's merge from that phase to `verifying`.
Facts enter only as production's do:
C's moves as `notifications.dispatch.issue.…` envelopes on the `ENVOY_NOTIFICATIONS` stream, or in Dispatch's event log alone where a case says so, and the merge of C's pull request as a `notifications.github.….pr.<n>` envelope on the same stream;
the daemon's own HTTP routes for each role's registration and readiness;
and the daemon's worker stream for the implementer's turns, which the driver speaks as `legion worker-shim` does (`shimwire` frames).

The four restart runs make C's checks close with its done write held unrun in the outbox (`holdOutbox`), after a real controller tick has put the daemon's `testing` of C in the mirror at the next sequence while C's record still says `retro` at the older one, so no write of the daemon's is under way when the run stops the daemon.
While no daemon runs, each changes what Dispatch and the stream hold, then boots the next daemon on the same store, broker, Dispatch stand-in and hooks, as a deploy restarts it, and R's architect and implementer reconnect with the boot tokens of their launches, the implementer still in the turn of its confirmed task.
The stand-in's listing then shows every issue it holds, C at the sequence its event log has run to.

The `restart-late-testing-echo` run publishes the daemon's `testing` event of C on the stream and keeps it in Dispatch's event log too.
The boot's listing shows C at `testing`, behind that log, so admission holds C's summary until the Dispatch consumer has applied the echo, whose actor is the daemon's, and C's record keeps the committed done (workflow's `echoUnderClose`).
The done write and its echo follow, and a person's reopen after both reopens C.
It passes when the driver prints `--- PASS: TestARestartBeforeTheLateTestingEchoKeepsTheChildsCloseLive`.

The `restart-caught-up-listing` run keeps the daemon's `testing` event of C in Dispatch's event log alone and publishes nothing.
Before the boot it reads JetStream: the stopped daemon's Dispatch consumer has no message waiting or awaiting its acknowledgement, and the stream holds no envelope of C's issue events.
So the boot reads the consumer caught up and applies its listing at once; nothing in the daemon is set to take it so.
The listing's preparation reads C's event log over the stand-in's `GET /api/v1/issues/{key}/events`, since C's record holds a close committed, and finds the daemon's own `testing` the newest status change at or below the listing's sequence.
Right after the boot, with no wait, C's record keeps the committed done, with `DispatchStatus` `testing` at that sequence.
Three real admission passes before the restart, three after it and three after the done write and its echo each find C's record done, with its mirror row at the status and sequence Dispatch showed.
Before releasing the done write, two further caught-up restarts retain a person's title edit and then a same-status write, each at a newer sequence but with no changed status.
The earlier daemon status event remains in the HTTP history, below `EventsAfter`'s applied-sequence lower bound.
Each boot must record the newer sequence with committed `done` kept.
A person's reopen after both echoes reopens C.
It passes when the driver prints `--- PASS: TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheChildsCloseLive`.

The `restart-person-move` run keeps in Dispatch's event log alone the daemon's `testing` event of C and, after it, a person's move of C to `in_progress`, a status a phase writes too, and publishes neither.
The consumer stands caught up as above, and the listing shows C at `in_progress`.
The newest status change at or below the listing's sequence is the person's, so the listing applies the move as its own event would: C's record takes `in_progress` at that sequence.
It passes when the driver prints `--- PASS: TestACaughtUpRestartListingOfAPersonsMoveReopensTheChildLive`.

The `restart-person-roundtrip` run first delivers the daemon's `testing` echo through the real consumer, after the checks close.
C then has phase `done`, committed status `done`, last observed Dispatch status `testing` and applied issue sequence 2.
While no daemon runs, a person moves C to `in_progress` at 3 and back to `testing` at 4, both retained in Dispatch's HTTP event history but absent from NATS.
The stopped consumer has no pending message or acknowledgement; its prior testing envelope may remain in the stream only if its issue sequence is already applied and its stream sequence acknowledged.
No message is deleted and no caught-up flag is set.
The listing's preparation selects the person's actual status change at 4, so the boot must record `testing` at 4, not mistake equal endpoint strings for an ordinary edit and keep `done`.
It passes when the driver prints `--- PASS: TestACaughtUpRestartListingOfAPersonsRoundTripReopensTheChildLive`.

The `held-boot-listing` and `held-retry-listing` runs restart before the checks close, while C is still verifying with committed status `testing`, DispatchStatus `retro` and LastDispatchSeq 1.
The daemon's actual testing write has reached Dispatch; its status-change event at sequence 2 stays in HTTP history but never reaches NATS.
The listing shows testing at observation sequence 2, equal to the preparation-time committed status, with no open marked write.
An unrelated unrecorded labelled triage root supplies a different real Dispatch envelope.
Its label-setter HTTP history read waits in repository preparation, before `ApplyFact` and its advisory fact lock.
Admission therefore retains C's original prepared listing until that consumer reaches the measured stream target, without blocking the independent checks close.
The native admission-held log identifies C and the listing's observation sequence; consumer information establishes the outstanding delivery.
Neither run waits for C's history read to be made, so a read-gate mutation that skips that read still reaches its outcome assertion.
Only after that hold is observed does the test release C's close read.
The real done-write barrier then proves the checks close committed while the hold still exists.
At that barrier C must be done on checks, at unchanged generation 1, still showing retro at sequence 1, and Dispatch must not yet have received done.
The unrelated consumer's acknowledgement floor must remain below the target, with a delivery still outstanding.
Releasing its HTTP response lets delivery finish; admission then applies the original held snapshot.
The test waits for the measured target and C's observed sequence, not for the desired status.
Its child assertion requires done, unchanged generation, and testing observed at 2.
The done write and its echo follow.

The retry case answers the boot's first child-history read at `after=1` with HTTP 503.
The boot leaves C out and records its retry obligation; the actual refresher then reads the listing and history successfully while C is still verifying and the unrelated delivery remains held.
The admission-held log, the retry's successful post-commit log and at least two child-history HTTP requests establish that this is the retry's prepared snapshot.
The close and release ordering is otherwise identical to the boot case.
The request-count assertion follows the child outcome, so a source gate that skips the read can still reach its close/release failure rather than stop on instrumentation.

The `held-listing-person` counterpart retains the daemon's testing at 2, then a genuine user's in_progress at 3 and testing at 4, all absent from NATS.
It prepares the same status-equal verifying record, holds the listing at observation sequence 4, commits the real checks close and releases the original snapshot through the same boundary.
The recovered status change at sequence 4 is authored by a person by `dispatch.Actor.Person()`, not merely another session.
Its outcome assertion requires testing at 4 and unchanged generation; the fresh move must not stay hidden behind done.
These runs use `testwait` milestones and release blocked HTTP requests before daemon/database cleanup, including on failure.

The `retry-after-close-person` and `retry-after-close-echo` runs restart while C is still verifying, with committed status `testing`, DispatchStatus `retro` and LastDispatchSeq 1, as the held runs do.
The daemon's testing at 2 is in HTTP history alone, and the person run also retains a genuine user's `in_progress` at 3 and `testing` at 4 there; the listing shows C at the last of them.
No unrelated delivery is held: the stopped consumer stands caught up (`dispatchCaughtUp`), so the retry's listing applies rather than waiting for the consumer.
The test's HTTP server answers C's history read at `after=1` with HTTP 503 `DATABASE_UNAVAILABLE` until the test restores it.
The boot logs its server-error line for C, leaves C out of admission and owes C the retry after the boot, whose first pass runs 30 seconds after the refresher starts.
Only after that line does the test release C's close read.
The done-write barrier then proves the real checks close committed before that first pass: C is done on checks at generation 1, still showing `retro` at 1, Dispatch has not received done, and the daemon has logged no retry pass's post-commit line.
The test then restores the history read and waits for the first retry pass's post-commit line, not for C's sequence or a second history read.
The done write stays held through the outcome assertions, because the stand-in would list C as done at the listing's sequence once it lands.
The close moved no applied sequence, so the retry still owes C its read, and C's preparation reads its history as a committed done/done record's does.
In the person run, the outcome assertion starting `the retry after the checks close did not apply the person's testing round trip` requires `testing` at 4 at unchanged generation 1.
In the echo run, the daemon's own `testing` is the newest status change, so the close stands.
Its assertion starting `the retry after the checks close did not keep the close over the daemon's testing` requires C done on checks at generation 1 with `testing` at 2; a dropped obligation leaves C at `retro` at 1.
They pass when the driver prints `--- PASS: TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive` and `--- PASS: TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive`.

Only an actual changed-status event strictly after the record's applied sequence and at or below the listing's sequence can supply this history proof.
`listedWrite` calls `EventsAfter(record.LastDispatchSeq)`, which reads through the log's current end.
`intake.NewestStatusChange(events, listed.Seq)` then selects only a status change at or below the listing's sequence; that sequence does not bound the network read.
Every newer listing of a record still in `record.InWorkflow` reads that history, even if the listed status matches or no marked-write identity is open, because the record can close before application.
Comments, messages and claims can advance the log without advancing the issue record's `LastDispatchSeq`, so each qualifying issue can add a paged log walk at boot or retry.
Outside the workflow, a different listed status reads for committed done/done or an open marked-write identity; equal or older sequenced listings still read no history.
The listing sets `StatusMoveSeq` to the selected change's sequence only when that change's `dispatch.Actor.Person()` is true (`Kind == "user"`), preserving `DaemonActor` and marked-write identity independently.
The engine takes that proof as a move only while `0 < StatusMoveSeq <= Seq` (workflow's `statusMoved`).
The deciding transaction also reads the current record, and `statusMoved` refuses the proof once that record has applied the event at `StatusMoveSeq` (`Outdates(EventSeq, StatusMoveSeq)`).
So a retry prepared from an older record replays no move that the consumer applied while the retry read the log, however new the listing.
A comment, message, ordinary edit, same-status write or future move supplies no authority, and another session's round trip is no person's move.

The `equal-sequence-todo` run seeds C closed as a tree of its own under R.
During the restart, the fixture keeps C at phase `done`, status `done`, generation 1 and applied issue sequence 1.
Its last observed Dispatch status is `todo`, with its legion label retained, and the boot listing shows `todo` at sequence 1.
No new stream event or status-move proof is supplied.
Immediately after the real boot listing, the child-state assertion requires C's phase, status, generation and sequence to remain unchanged.
This run seeds the close and does not execute the close handler, and gets a 5-minute test deadline.
It passes when the driver prints `--- PASS: TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsCloseLive`.

For a recorded issue, `applyListed` (`internal/admit/admit.go`) first uses `stored.Outdates(record.ReadSeq, summary.Seq)` to reject older listings.
`ReadSeq` still permits equality, so an equal-sequence read can refresh permitted observation data.
The existing workflow resolution then handles a different status at a strictly newer sequence (`record.Issue.Behind`).
If the workflow leaves the listing to admission, the re-admission condition uses `!stored.Outdates(record.EventSeq, summary.Seq)`.
This is the existing event fence that `applyObservation` uses, applied here only to the re-admission decision.
An already-applied nonzero sequence cannot re-admit the closed root.
Instead, `recordObservation` can refresh its title, rank and shown Dispatch status while retaining the selected committed status.
A genuinely newer todo can still reach `readmit` when the workflow leaves it to admission.
For sequence-zero listings, `record.Issue.Outdates` returns false, preserving the native legacy re-admission exception.

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, and Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which pages retained issue history as Dispatch does.
Restart cases enable its project listing while stopped.
Envoy's listener is the package's `noticeListener`.
GitHub is the harness's REST stand-in for R's pull request (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), which answers the default branch's ref and C's pull request.
This proof and [held-merge-close](./held-merge-close.md#held-merge-closesh) reuse that file's `liveIssueProof.serveGitHub` and `seedGatedRoot` fixtures.
`seedGatedRoot` records only the running root, its approved design gate and its interrupted claims; each constructor supplies the child its case needs.
The two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
R, its pull request, its slot, its design gate and the two claims the boot relaunches are seeded through the store, as every daemon test seeds its fixture;
C is seeded at merging with its open pull request, merger's row and slot in the first nine runs, and seeded done as a tree of its own in the tenth.
In the first nine runs no checks result or close is seeded in the daemon: GitHub's merge enters verifying through the real workflow, and the outbox reads the real close handler's external stand-ins.
In the four restart runs, `holdOutbox` holds the done write unrun until the run lets it go.
The held-listing and retry runs keep the close-read and done-write barriers, and wrap only the test's HTTP server to hold the unrelated delivery's preparation or refuse C's history read.
No admission handler, catch-up decision or production seam is replaced.
The `supervising` hook applies controller ticks through the daemon's real mirror, workflow and admission handlers.
The configuration, the store and its migrations, the HTTP API, the claim supervision and its worker stream, `openWorkflow`, the JetStream consumers, the admission pass and the outbox lanes are the real ones.
`CHILD_CLOSE_RESTART_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) holds the combined `transcript.log` and ten subdirectories, `restart-late-testing-echo/`, `restart-caught-up-listing/`, `restart-person-move/`, `restart-person-roundtrip/`, `held-boot-listing/`, `held-retry-listing/`, `held-listing-person/`, `retry-after-close-person/`, `retry-after-close-echo/` and `equal-sequence-todo/`.
Each subdirectory holds that run's transcript, `nats.log`, `daemon.log` and `proof.log`.
The script prints `child close restart e2e: PASS` only after all ten fresh-broker runs pass, and removes the shared driver on any exit.

## Negative controls

Each control changes the daemon, keeps every test unchanged and must exit nonzero at its named assertion, not at setup, a log wait, compilation or source preparation.

- Making the workflow's `echoUnderClose` (`internal/workflow/engine_dispatch.go`) answer false, the whole script must fail the `restart-late-testing-echo` run at the assertion starting `the late testing echo replaced the committed close across the restart`: the applied `testing` echo replaces C's committed done.
- Removing the line of `reconcileListing` (`internal/daemon/workflow.go`) that copies the status change's `DaemonActor` onto the listed fact, the whole script must fail the `restart-caught-up-listing` run right after the restart: the caught-up listing's `testing` replaces C's committed done.
  The same mutant, run on `TestARetryListingPreparedBeforeTheChecksCloseKeepsTheChildsCloseLive` alone, must pass the real 503, actual retry preparation, held-snapshot and real checks-close milestones, then fail the child assertion starting `the original retry listing prepared before the checks close replaced that close`.
- Removing the adjacent `fact.StatusMoveSeq = change.Seq` assignment, the whole script must fail the `restart-person-roundtrip` run at its immediate post-boot assertion: `the caught-up listing treated the person's testing round trip … as an edit of the committed close`.
  Forcing `DaemonActor = true` is not a control for this rule: a history-proven person's `StatusMoveSeq` still identifies the move.
- Removing only `!stored.Outdates(record.EventSeq, summary.Seq)` from `applyListed`'s re-admission condition in `internal/admit/admit.go`, the whole script must fail the `equal-sequence-todo` run at its child-state assertion starting `equal-sequence todo listing re-admitted the committed close of own-tree child`.
- Making `listedWrite` (`internal/daemon/listed_writes.go`) return no source for a status-equal listing, and otherwise read only for committed done/done or an open marked-write identity, the whole script must fail the `held-boot-listing` run, after the real close and release, at its child-state assertion starting `the original held boot listing prepared before the checks close replaced that close`, observing testing replacing done at sequence 2, not a timeout waiting for the mutation to make a history read.
- Removing both `!fact.DaemonActor` and `fact.StatusMoveSeq != 0` from `echoUnderClose`'s rejection condition in `internal/workflow/engine_dispatch.go`, which preserves a close for every such phase-status observation, `TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive` alone must fail the assertion starting `the held listing hid the person's fresh testing round trip behind the checks close`, after delivery and observation advance to 4.
  Clearing only one distinction is not this control: either the recovered person classification or its movement proof still prevents blanket preservation.
- Restoring `retryListedWritesOnce`'s keep rule in `internal/daemon/listed_writes.go` to `recorded.Behind(left.seq) && (!left.inWorkflow || record.InWorkflow(*recorded))`, which drops an owed issue once it leaves the workflow, `TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive` alone must pass the boot's HTTP 503, the real checks close and the first retry pass's post-commit line, then fail the outcome assertion starting `the retry after the checks close did not apply the person's testing round trip`: the mutant's pass drops C's obligation, so C stays `done` with `retro` at 1.

An admission that takes every listing as caught up is no control: the boot's listing of a closed C reads who made the status it shows from Dispatch's event log, so the `restart-late-testing-echo` run keeps the close whether admission holds its summary or not.

For an isolated live control, in a subshell at the repository root set `set -euo pipefail` and `root=$PWD`, source `scripts/e2e/lib/live-daemon-proof.sh`, then call `live_daemon_proof LABEL SLUG TEST EVIDENCE`.
Use the exact test above and a separate evidence directory for each control; the helper builds that mutant's driver and starts a fresh broker.
Alternatively supply `'' DRIVER` after `EVIDENCE` to reuse a driver built from that exact mutant.

The daemon package tests hold the listing's rules where no run of this script does:
`TestABootListingOfAClosedChildTakesTheAuthorOfItsNewestStatusChange` holds 16 consumer-state cases, including same-status person round trips, a different-status person move, daemon echoes, comments, ordinary edits, same-status writes, future changes and a non-daemon session round trip;
`TestABootListingEditDoesNotReuseAPersonsAlreadyAppliedStatusChange` drives the boot through the HTTP listing and event-history routes, so an old person status change at the applied sequence gives a newer title edit no authority to replace the committed close;
`TestTheRetryAfterTheBootTakesAnIssueTheListingLeftOutOnAServerError` holds the listing read's failure and retry;
`TestARetryListingEditDoesNotReplayAPersonsAppliedMove` holds the apply-time source-sequence fence: with `reconcileListing`'s assignment changed from `fact.StatusMoveSeq = change.Seq` to `fact.StatusMoveSeq = fact.Seq`, that one test, run with the native PostgreSQL and NATS server its unchanged run uses, must exit nonzero at its final assertion, whose message starts `the retry's title edit at 5 replayed the already-applied person round trip at 4 over a newer close`;
and `TestABootListingOfAClosedChildReadsAcrossAnEventPageBoundary` holds the listing's read of the child's event log past one page of 200 events.
