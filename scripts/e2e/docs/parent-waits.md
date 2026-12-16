# parent-waits.sh

- `parent-waits.sh`

  a parent starts no phase while a Dispatch child of it is open (dispatch://INFRA-3320's k14, R9 to R12), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with the child's moves as Dispatch envelopes, the opening and the merge of its pull request as GitHub envelopes, and each role's registration, turns, grants, `set_child_todo` and completion over the daemon's own HTTP routes and worker stream:
  a root implementing in its slot, whose architect sets a child under it todo with `set_child_todo`, keeps its phase, its slot and its implementer's turn, since an open child stops no phase under way, and no message reaches the implementer;
  the implementer's completion of the phase is taken, and the start that follows waits: the root stands in `awaiting_children` holding the start of `testing`, in `admission.blocked` naming the child and in neither `admission.active` nor `admission.waiting`, and its architect gets one `awaiting-children` notice;
  and once the child's pull request has merged and the child is done, the root stands in `testing` with a slot, and its tester is started with a task that names the child that merged and asks for no merge of the default branch.
  A second run seeds the child at `merging`: admission passes leave the parent's implementer at work while that open child stands under it, and the implementer's completion has the child hold the parent's next start, `testing`, in `awaiting_children`.
  It then drives GitHub's merge to `verifying`, which takes the parent back to `testing`, where its tester takes the returned task, and closes the child on the daemon's checks while the mirror still shows `testing`.
  Repeated real admission passes keep the parent's phase, phase entry, slot and confirmed worker task unchanged before and after the close echo, with no replacement start or children-wait effect in the durable outbox history; then its tester fails its round and its next start, `implementing`, runs, since the keep checks read the parent's phase alone and only its worker's completion reads the closed child.
  A newer reopen already in the mirror stops no worker, and holds the parent's next start, which the current worker's completion raises, before and after the issue event reaches the child record; a filed child that was never released holds it too.
  Every later run reads the child the same way: admission passes leave a running parent alone whatever its children, so the parent's worker completes its phase where a run asks whether the child is open, and the parent's next start must run where the child reads closed and wait in `awaiting_children` where it reads open.
  A third run commits the child's checks close after the daemon wrote `testing` but before the child's record applied that `testing` echo, while the mirror already shows `testing`; three real admission passes keep the parent's work and queue no parent effect, and the parent's next start runs.
  Four more runs restart the daemon after that close, its done write held unmade: with the `testing` echo on the stream and in Dispatch's event log, with that echo in the event log alone, with a person's later `in_progress` in that log alone, and with a history-only person round trip back to the already observed `testing`.
  The parent keeps its work through the first two and their done write, and each person's move holds its next start.
  The history-only daemon-echo run also restarts on a newer ordinary edit and a same-status write; neither replaces the committed close or interrupts the parent.
  An eleventh run seeds a closed own-tree child whose last observed Dispatch status is `todo` at sequence 1, with its legion label retained.
  It restarts through the real boot listing with no new stream event.
  The child keeps its phase, status, generation and sequence, the parent keeps its work with no parent effect in durable history, and the parent's next start runs.
  This case seeds the close rather than executing the close handler.
  Three further runs prepare a verifying child's listing before its independent real checks close.
  Boot and retry snapshots wait behind an unrelated stream event, then keep the close and the parent's work when that original snapshot releases.
  The retry starts with a real HTTP 503 on boot preparation.
  A person's later history-only round trip under the same hold must apply and hold the parent's next start.
  Two more runs answer the boot's history read with HTTP 503 and commit the close before the first retry, which then applies the person's round trip, holding the parent's next start, or keeps the close over the daemon's testing.
  No GitHub, no cluster, no agent

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/parent-waits.sh     # → "parent waits e2e: PASS in <n>s", exit 0
```

dispatch://INFRA-3320's check k14: a parent starts no phase while a Dispatch child of it is open (R9), its worker and its architect are told (R10), it waits holding no slot (R11), and once no open child is left it comes back as the step its return takes (`record.ReturnStep`: the start it held, or for a held testing, reviewing or accepting the first step of its walk after the implementer's), on a task that names each child that merged during the wait and asks for no forward merge (R12).
Runs on any Linux host with `go`, `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent, no GitHub — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
Each of the nineteen runs gets a fresh broker and JetStream store, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
The script builds one `-tags e2e` test binary and hands it to all nineteen runs through `live_daemon_proof`'s `DRIVER` argument.
`TestParentWaitsLive` runs the four-step released-child case.
`TestParentWaitsCloseEchoLive` boots a separate daemon for the committed-close interval and its controls.
`TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive` boots a third daemon for a close that commits before C's record applies the echo of the daemon's own `testing` write.
`TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive` boots a fourth for the same close, and applies that late `testing` echo and then the close echo.
`TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive` boots a fifth for a person's reopen that reaches the mirror before the close echo reaches C's record.
`TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive` boots a sixth for a closed C that ran as a tree of its own.
`TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive` boots a seventh, and restarts it after the third run's close with the late `testing` echo on the stream.
`TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive` boots an eighth, and restarts it with that echo in Dispatch's event log alone.
`TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive` boots a ninth, and restarts it with a person's move of C after that echo, both in the event log alone.
`TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive` boots a tenth, applies the testing echo through the real consumer, and restarts with a person's later `in_progress` and `testing` in the event log alone.
`TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive` boots an eleventh and restarts it with a seeded closed own-tree child, still showing its already-applied `todo` at sequence 1.
That run gives the shared driver a 5-minute test deadline.
It restarts a seeded fixture and waits for no merge or held close.
`TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheParentLive` boots a twelfth and restarts while C is still verifying, with a boot listing held across the real checks close.
`TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive` boots a thirteenth, fails that boot preparation with HTTP 503, and holds the actual retry's listing across the close.
`TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive` boots a fourteenth, with a person's later status round trip retained in history before the held boot listing is prepared.
`TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive` boots a fifteenth, answers the boot's history read of C with HTTP 503, and commits the real checks close before the first retry pass, with a person's later round trip in history.
`TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive` boots a sixteenth for the same ordering, with only the daemon's `testing` in history.
`TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive` boots a seventeenth for an actual next change's stale marked todo, its consumed source after a native sweep and comment, and a person's later same-endpoint todo reopen.
`TestANewerUnmarkedTodoReadingHoldsTheParentBeforeItsEventLive` boots an eighteenth for a real close followed by a newer unmarked todo reading, before and after its native event.
`TestARerunChildsUnmarkedTodoReadingHoldsBeforeTheRouteAppliesLive` boots a nineteenth for the architect's actual rerun_child request, with Dispatch's response held after its todo is recorded and before the route applies it.
Before any run, the script's `prerequisites` check validates the DSN and tools and finds or installs the broker, and its `driver` check builds that shared binary.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, made separately for each run.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | the shared test binary already built by the script; this check builds nothing |
| `proof` | `TestParentWaitsLive` in `released-child`, `TestParentWaitsCloseEchoLive` in `close-before-echo`, `TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive` in `testing-echo-before-close`, `TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive` in `late-testing-echo`, `TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive` in `reopen-before-close-echo`, `TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive` in `closed-root-child`, `TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive` in `restart-late-testing-echo`, `TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive` in `restart-caught-up-listing`, `TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive` in `restart-person-move`, `TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive` in `restart-person-roundtrip`, `TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive` in `equal-sequence-todo`, `TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheParentLive` in `held-boot-listing`, `TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive` in `held-retry-listing`, `TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive` in `held-listing-person`, `TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive` in `retry-after-close-person`, `TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive` in `retry-after-close-echo`, `TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive` in `stale-marked-todo`, `TestANewerUnmarkedTodoReadingHoldsTheParentBeforeItsEventLive` in `unmarked-mirror-todo`, or `TestARerunChildsUnmarkedTodoReadingHoldsBeforeTheRouteAppliesLive` in `rerun-before-apply`; the first two print what they drove and read back between their steps' `== <name>` and `ok <name>`, and the other seventeen print their notes under no named step |

Each test boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and its own broker, and seeds one root R implementing on an open pull request at `pw1` with base `main`, holding its tree's slot, its design gate approved, its implementer's claim mid-launch, serving run 1, and its architect's claim mid-launch, both of which the boot relaunches.
R's implementer has no phases row, so its implementing phase stands under way with no start written and not delivered: the phase an open child must not stop.
In the released-child case, child C is on the Dispatch stand-in alone, unlabelled in backlog under R, as an architect files a child it has not set todo yet;
the stand-in lists no issue at boot, so the daemon has no record and no mirror row of C until the architect's `set_child_todo` of it.
The close-echo, testing-echo, late-echo, reopen, four restart, three held-listing and two retry-after-close cases instead seed C at `merging`, with its merger's phase row, an open pull request at `pw-child` into `main`, and its slot.
Each drives GitHub's merge from that phase to `verifying`, rather than assuming a merge moves a still-planning child there.
Every test but the released-child one also seeds the start of R's run an hour back, as R's own first phase writes it for a run of this release, so R's completions follow the task-attestation rules from the first: with no row, the first phase of a child beneath R would write it mid-run, and R's tester's next completion would be refused `ATTESTATION_INPUT_RUNNING`, since no implementation pass of R was recorded under those rules.
Facts enter only as production's do:
C's moves as `notifications.dispatch.issue.…` envelopes on the `ENVOY_NOTIFICATIONS` stream, and the opening and the merge of C's pull request as `notifications.github.….pr.<n>` envelopes on the same stream;
the daemon's own HTTP routes for each role's registration, readiness and grants, the architect's `set_child_todo` (`POST /legion/v1/children/todo`) and the implementer's and the tester's completions;
and the daemon's worker stream for the implementer's and the tester's turns, which the driver speaks as `legion worker-shim` does (`shimwire` frames).
Each step prints `GET /legion/v1/state`'s `admission` member as the route served it, and R's and C's phase, status, tree, slot, implementer and phase entries, which is the answer the step was judged on.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-a-root-in-implementing-holds-a-slot-and-its-implementer-is-registered` | the architect's and the implementer's registration and readiness on the launches the boot made, and the implementer's `agent_start` of a turn of its own | R in `implementing` with a slot and in `admission.active`, its implementer `working` on its registered session, its architect on its own, nothing in `admission.blocked`, and no record of C |
| `step2-a-released-child-stops-no-phase-under-way` | the architect's `set_child_todo` of C, then Dispatch's echo of that call's write (status todo under R, actor `legion-daemon:<project>`, the next sequence) | 200, and the Dispatch stand-in took the call's status write of C to todo; C recorded in R's tree; over three seconds R in `implementing` with its slot and in `admission.active`, nothing on `notifications.role.<R's implementer's claim>`, no `awaiting-children` notice on R's architect topic, and the implementer's claim still `working` its turn |
| `step3-the-implementers-completion-is-taken-and-the-next-start-waits-for-the-child` | from that turn, the implementer's own implement record and its `POST /legion/v1/handoff/complete` naming it at `pw1`; then its `agent_end` | 200; R in `awaiting_children`, status `in_progress`, with no slot, in `admission.blocked` waiting on C and in neither `admission.active` nor `admission.waiting`; one `awaiting-children` notice on R's architect topic saying R holds the start of testing because the implementer completed implementing, naming `C (todo)`; over three seconds R still in `awaiting_children` with no slot, no second notice and nothing on the implementer's role topic |
| `step4-the-childs-merge-and-done-take-the-root-back-to-testing-naming-the-child` | GitHub's events of the opening of C's pull request and of its merge into `main`, then Dispatch's event of a person's move of C to done; then the tester's registration and readiness on the launch the return made | C's pull request recorded open, then merged; C at `done`; R in `testing` with a slot, out of `admission.blocked`; the tester's connection is sent its start, the task R held, holding `These Dispatch children of R merged during the wait: C (pull request #<n>).` and asking for no merge of the default branch, printed in full |
| `close-setup-the-childs-merge-reaches-verifying-and-the-parent-takes-its-returned-task` | the second test registers R's architect and implementer, the implementer acknowledges and starts the phase task its ready is given, and a real controller observation of seeded C in retro is applied; three real admission passes; the implementer's own implement record and its `POST /legion/v1/handoff/complete` naming it at `pw1`, then its `agent_end`; GitHub's merge envelope; Dispatch echoes testing; then the tester's registration and readiness on the launch the return made | over the passes R keeps its phase, entry, slot and confirmed task, with none of step 5's parent effects in the durable history; the completion answers 200 and R waits on C alone in `awaiting_children` without a slot; C then reaches `verifying` with its pull request merged, R returns to `testing` with its slot and new phase entry, and its tester acknowledges and works the next prompt, which is the confirmed delivery the store holds for that entry |
| `step5-a-committed-child-close-keeps-the-parents-slot-entry-and-task-before-and-after-echo` | the close read is released only after C is observed verifying and R's tester has taken its returned task; the done write then waits at the outbox hook after the close commits; after the close echo R's tester fails its round, its `agent_end`, then its implementer takes the implementing start | C recorded done on its checks while its mirror still shows testing; three real admission passes at each boundary, before the done write, after Dispatch accepts it but before its echo, and after the echo; R keeps its phase, entry, slot index and admission time, and its tester's persisted confirmed delivery and task; the durable outbox history contains no parent phase, slot or wait transition, replacement start of the tester or awaiting-children effect; then R's next start, `implementing`, runs — a child left falsely open would hold it — and its implementer takes that task for step 6 |
| `step6-a-newer-mirrored-reopen-holds-before-and-after-the-record-applies-it` | a real controller tick first observes C at todo at a newer sequence; three real admission passes; the implementer's own implement record and its `POST /legion/v1/handoff/complete` naming it at `pw1`, then its `agent_end`; then C's issue envelope arrives at that same sequence | the mirror already shows the reopen while C's record still says done at its older applied sequence; over the passes R keeps its implementer's work, which step 5 left it in; the completion answers 200, and R waits in awaiting_children with no slot on C alone, holding the start of testing, both before and after C's record applies the reopen |
| `step7-a-filed-never-released-child-still-holds-the-parent` | the tick observes a new backlog child filed under R and C closed, then C's close event arrives | R waits on the filed child alone over further real admission passes; no record or worker start of that child exists |

The `testing-echo-before-close` run has no named steps.
Its test registers R's architect and implementer, applies a real controller observation of C in retro, has the implementer complete implementing while C holds the next start, and drives GitHub's merge of C to `verifying`, as the close setup does.
Once Dispatch takes the daemon's `testing` write of C, a real controller tick puts that `testing` in the mirror at the next sequence, while C's record still says `retro` at the older one, and R's tester takes its returned task.
The test then releases C's close read, and the checks close commits with C's done write held at the outbox hook: C's record says `done`, its `DispatchStatus` is still `retro`, and the mirror's `testing` is newer.
Three real admission passes keep R's phase, slot and confirmed worker task, and the durable outbox history holds none of the parent effects step 5 forbids.
An admission pass leaves a running parent alone whatever its children, so the tester then fails its round, and R's next start, `implementing`, must run: R in `implementing` with its slot, out of `admission.blocked`, its implementer given the new entry.
The run passes when the driver prints `--- PASS: TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive`.

The `late-testing-echo` run makes the same close, then publishes the daemon's `testing` event of C at the mirror's sequence.
Once C's record applies it, C stays `done` with `DispatchStatus` `testing`, three real admission passes keep R's work as above, and R's next start after the tester's failed round, `implementing`, runs; the implementer takes that task.
The test then releases the done write, publishes its echo, and three more passes keep R's work, with C's record `done` at phase `done`, and R's next start after the implementer's completion, `testing`, runs.
It passes when the driver prints `--- PASS: TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive`.

The `reopen-before-close-echo` run takes C's merge to `verifying` and its checks close as far as Dispatch's acceptance of the done write.
A person's move of C to `todo` then reaches the mirror through a real controller tick, at a sequence past the done, while C's record still says `done` with `DispatchStatus` `testing`.
Once C's record applies the close echo, three admission passes keep R's tester at work, its completion then has the reopen hold R on C, and once the reopen applies too and C is back in the workflow, three more passes hold it.
It passes when the driver prints `--- PASS: TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive`.

The `closed-root-child` run seeds C done under R as the root of a tree of its own, done in Dispatch at the first sequence.
A person's move of C to `in_progress`, with no legion label, reaches the mirror through a real controller tick before its event.
R keeps its work before the event, with no parent effect in the durable history, and its next start after the implementer's completion, `testing`, runs; the tester takes that task.
After the event three passes keep R's work, and its next start after the tester's failed round, `implementing`, runs.
It passes when the driver prints `--- PASS: TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive`.

The four restart runs make the `testing-echo-before-close` run's close with C's done write held unrun in the outbox (`holdOutbox`), rather than at its barrier, so no write of the daemon's is under way when the run stops the daemon.
While no daemon runs, each changes what Dispatch and the stream hold, then boots the next daemon on the same store, broker, Dispatch stand-in and hooks, as a deploy restarts it, and R's architect, implementer and tester reconnect with the boot tokens of their launches, the tester still in the turn of its confirmed task.
The stand-in's listing then shows every issue it holds, C at the sequence its event log has run to.
Where a run below says a move holds R's next start, R's tester, still in that turn, fails its round, and R waits in `awaiting_children` on C alone with no slot.

The `restart-late-testing-echo` run publishes the daemon's `testing` event of C on the stream and keeps it in Dispatch's event log too.
The boot's listing shows C at `testing`, behind that log, so admission holds C's summary until the Dispatch consumer has applied the echo, whose actor is the daemon's, and C's record keeps the committed done.
Three passes keep R's work after the restart, three more after the done write and its echo, and a person's reopen after both holds R's next start.
It passes when the driver prints `--- PASS: TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive`.

The `restart-caught-up-listing` run keeps the daemon's `testing` event of C in Dispatch's event log alone and publishes nothing.
Before the boot it reads JetStream: the stopped daemon's Dispatch consumer has no message waiting or awaiting its acknowledgement, and the stream holds no envelope of C's issue events.
So the boot reads the consumer caught up and applies its listing at once; nothing in the daemon is set to take it so.
The listing's preparation reads C's event log over the stand-in's `GET /api/v1/issues/{key}/events`, since C's record holds a close committed, and finds the daemon's own `testing` the newest status change at or below the listing's sequence.
Right after the boot, with no wait, C's record keeps the committed done, with `DispatchStatus` `testing` at that sequence.
Three passes before the restart, three after it and three after the done write and its echo each keep R's phase, phase entry, slot, admission place and confirmed task, with no parent effect in the durable history, and a person's reopen after both echoes holds R's next start.
Before releasing the done write, two further caught-up restarts retain a person's title edit and then a same-status write, each at a newer sequence but with no changed status.
The earlier daemon status event remains in the HTTP history, below `EventsAfter`'s applied-sequence lower bound.
Each boot must record the newer sequence with committed `done` kept, and three passes keep the same parent work, admission place and durable outbox history.
It passes when the driver prints `--- PASS: TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive`.

The `restart-person-move` run keeps in Dispatch's event log alone the daemon's `testing` event of C and, after it, a person's move of C to `in_progress`, a status a phase writes too, and publishes neither.
Three passes before the restart keep R's work as in the `restart-caught-up-listing` run.
The consumer stands caught up as above, and the listing shows C at `in_progress`.
The newest status change at or below the listing's sequence is the person's, so the listing applies the move as its own event would: C's record takes `in_progress` at that sequence, and the open child holds R's next start.
It passes when the driver prints `--- PASS: TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive`.

The `restart-person-roundtrip` run first delivers the daemon's `testing` echo through the real consumer, after the checks close.
C then has phase `done`, committed status `done`, last observed Dispatch status `testing` and applied issue sequence 2.
Three passes preserve R's work before the restart.
While no daemon runs, a person moves C to `in_progress` at 3 and back to `testing` at 4, both retained in Dispatch's HTTP event history but absent from NATS.
The stopped consumer has no pending message or acknowledgement; its prior testing envelope may remain in the stream only if its issue sequence is already applied and its stream sequence acknowledged.
No message is deleted and no caught-up flag is set.
The listing's preparation selects the person's actual status change at 4, so the boot must record `testing` at 4, not mistake equal endpoint strings for an ordinary edit and keep `done`.
The open child holds R's next start.
It passes when the driver prints `--- PASS: TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive`.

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
`parentKeeps` requires the parent's phase, entry, slot, admission time and confirmed task to remain unchanged, and rejects parent transitions or worker effects in durable outbox history.
The done write and its echo follow, with the same parent checks afterwards.
Then, because `parentKeeps` reads the parent's phase alone and an admission pass never moves a running parent, R's tester fails its round and R's next start, `implementing`, must run: a listing that left C falsely open would hold it in `awaiting_children` instead.

The retry case answers the boot's first child-history read at `after=1` with HTTP 503.
The boot leaves C out and records its retry obligation; the actual refresher then reads the listing and history successfully while C is still verifying and the unrelated delivery remains held.
The admission-held log, the retry's successful post-commit log and at least two child-history HTTP requests establish that this is the retry's prepared snapshot.
The close and release ordering is otherwise identical to the boot case.
The request-count assertion follows the child outcome and `parentKeeps`, so a source gate that skips the read can still reach its close/release failure rather than stop on instrumentation.

The `held-listing-person` counterpart retains the daemon's testing at 2, then a genuine user's in_progress at 3 and testing at 4, all absent from NATS.
It prepares the same status-equal verifying record, holds the listing at observation sequence 4, commits the real checks close and releases the original snapshot through the same boundary.
The recovered status change at sequence 4 is authored by a person by `dispatch.Actor.Person()`, not merely another session.
Its outcome assertion requires testing at 4 and unchanged generation; the fresh move must not stay hidden behind done.
R's tester must then fail its round, and C must hold R's next start with no slot.
These runs use `testwait` milestones and release blocked HTTP requests before daemon/database cleanup, including on failure.

The `retry-after-close-person` and `retry-after-close-echo` runs restart while C is still verifying, with committed status `testing`, DispatchStatus `retro` and LastDispatchSeq 1, as the held runs do.
The daemon's testing at 2 is in HTTP history alone, and the person run also retains a genuine user's `in_progress` at 3 and `testing` at 4 there; the listing shows C at the last of them.
No unrelated delivery is held: the stopped consumer stands caught up (`dispatchCaughtUp`), so the retry's listing applies rather than waiting for the consumer.
The test's HTTP server answers C's history read at `after=1` with HTTP 503 `DATABASE_UNAVAILABLE` until the test restores it.
The boot logs its server-error line for C, leaves C out of admission and owes C the retry after the boot, whose first pass runs 30 seconds after the refresher starts.
Only after that line does the test release C's close read.
The done-write barrier then proves the real checks close committed before that first pass: C is done on checks at generation 1, still showing `retro` at 1, Dispatch has not received done, and the daemon has logged no retry pass's post-commit line.
The test then restores the history read and waits for the first retry pass's post-commit line, not for C's sequence, a second history read or the parent's hold.
The done write stays held through the outcome assertions, because the stand-in would list C as done at the listing's sequence once it lands.
The close moved no applied sequence, so the retry still owes C its read, and C's preparation reads its history as a committed done/done record's does.
In the person run, the outcome assertion starting `the retry after the checks close did not apply the person's testing round trip` requires `testing` at 4 at unchanged generation 1, and C must then hold R's next start after its tester's failed round.
In the echo run, the daemon's own `testing` is the newest status change, so the close stands.
Its assertion starting `the retry after the checks close did not keep the close over the daemon's testing` requires C done on checks at generation 1 with `testing` at 2; a dropped obligation leaves C at `retro` at 1.
`parentKeeps` then requires R's work to remain unchanged, with no parent effect in durable history, and in the echo run R's tester then fails its round and R's next start, `implementing`, must run over the record's committed close, since the daemon's own `testing` is no reopen.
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
The test then calls `parentKeeps` to require R's work to remain unchanged and to reject parent effects in the durable outbox history.
R's implementer, still in its turn, then completes implementing, and R's next start, `testing`, must run: C's listed `todo` is no reopen.
The child-state assertion, the parent assertions and the next start must all pass.
This run seeds the close and does not execute the close handler.
It passes when the driver prints `--- PASS: TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive`.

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
Restart cases enable its project listing while stopped; the todo cases enable it after their real close.
For the todo cases it retains the actual marked status request's UUID, actor, event and sequence, plus subsequent status requests and result/comment events.
It also serves the checks and Verification documents a test supplies, captures each uploaded close-wait.md and can refuse one unmarked status write with `409 ISSUE_CHANGED`, as the held-merged-child proof needs.
Envoy's listener is the package's `noticeListener`.
GitHub is the harness's REST stand-in for R's pull request (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), which answers the default branch's ref and the create of the issue branch C's first phase asks for.
The parent-waits and [held-merge-close](./held-merge-close.md#held-merge-closesh) proofs reuse that file's `liveIssueProof.serveGitHub` and `seedGatedRoot` fixtures.
`seedGatedRoot` records only the running root, its approved design gate and its interrupted claims; each parent-waits constructor supplies the child its case needs.
The two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
R, its pull request, its slot, its design gate, the two claims the boot relaunches and, past the first test, its run's start are seeded through the store, as every daemon test seeds its fixture;
C is recorded by the daemon from the architect's `set_child_todo` of it and its envelope in the first test, seeded at merging with its open pull request, merger's row and slot in the second to fifth, seventh to tenth and twelfth to nineteenth, and seeded done as a tree of its own in the sixth and eleventh.
In the second to fifth, seventh to tenth and twelfth to nineteenth runs, no checks result or close is seeded in the daemon.
GitHub's merge enters verifying through the real workflow, and the outbox reads the real close handler's external stand-ins.
The sixth and eleventh runs seed an already closed own-tree child instead.
In the second to fifth runs, the `holdOutbox` and `beforeOutboxStatusWrite` hooks hold C's close read and done write, not any admission handler.
In the seventh to tenth runs, `holdOutbox` holds the done write unrun until the run lets it go.
The twelfth to sixteenth keep the existing close-read and done-write barriers, and wrap only the test's HTTP server to hold the unrelated delivery's preparation or refuse C's history read.
The seventeenth and nineteenth hold later phase and close status writes after the next-change marked request, and the nineteenth holds the actual rerun's HTTP reply before its route applies.
The eighteenth holds the real close's done write unrun.
No admission handler, catch-up decision or production seam is replaced.
The `supervising` hook applies controller ticks through the daemon's real mirror, workflow and admission handlers.
The mirror-before-record case uses a controller observation followed by the issue event at the same sequence, not a pause between handlers of one uncommitted transaction.
`recordOutboxWrites` retains every committed outbox insert in the test's own database, including the state changes that record phase and slot transitions and effects a lane has already run and deleted.
Those records cover the whole observed interval, while the persisted phase row, slot and confirmed delivery are compared after each admission pass.
The configuration, the store and its migrations, the HTTP API, the claim supervision and its worker stream, `openWorkflow`, the JetStream consumers, the admission pass and the outbox lanes — the role-message lane among them — are the real ones.
`PARENT_WAITS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) holds the combined `transcript.log` and nineteen subdirectories, `released-child/`, `close-before-echo/`, `testing-echo-before-close/`, `late-testing-echo/`, `reopen-before-close-echo/`, `closed-root-child/`, `restart-late-testing-echo/`, `restart-caught-up-listing/`, `restart-person-move/`, `restart-person-roundtrip/`, `equal-sequence-todo/`, `held-boot-listing/`, `held-retry-listing/`, `held-listing-person/`, `retry-after-close-person/`, `retry-after-close-echo/`, `stale-marked-todo/`, `unmarked-mirror-todo/` and `rerun-before-apply/`.
Each subdirectory holds that run's transcript, `nats.log`, `daemon.log` and `proof.log`.
The script prints `parent waits e2e: PASS` only after all nineteen fresh-broker runs pass, and removes the shared driver on any exit.

Nineteen negative controls cover these rules, in nineteen runs: ten controls run the whole script, the ninth runs the stale-person retry regression alone, the seventh's mutant also runs the held retry regression alone, the twelfth runs the held-person counterpart alone, the thirteenth runs the retry-after-close person test alone, the fourteenth runs the restart's person-move case alone, four more run the todo cases alone, and one more makes a committed-done child read open across the keep-only runs.
The first eight each change the daemon and run the whole script.
Making `record.ChildOpen` (`internal/record/children_first.go`) answer false for every child must fail step 3, because the implementer's completion then moves R into `testing`, not `awaiting_children`.
That control's wait lasts until 30 s before the test binary's 20-minute deadline.
Removing the `ChildOpen` branch whose condition tests `recorded.Status == DoneStatus && child.Seq > 0` fails the `testing-echo-before-close` run at the wait for `the parent's next start, implementing, running after the close while the child's testing echo is pending`: C's mirrored `testing`, newer than its record's `retro`, is read as a reopen of the committed done, so C holds R's next start after the tester's failed round.
The `close-before-echo` run passes under that mutation, because its mirror shows `testing` at the record's own sequence and `record.closedByRecord` closes C before `ChildOpen` reads it.
Replacing the todo arm's `return ClosedMemberTodo(*recorded, child.Status, child.Seq)` with `return false` fails step 6 at the wait for `the newer mirrored reopen holds the parent before its issue event`, before the issue event reaches C's record.
Dropping the phase-status return's `recorded.DispatchStatus == DoneStatus` term fails the `testing-echo-before-close` run at the same wait: C's mirrored `testing`, newer than its record's `retro`, reads as a reopen before the record applies Dispatch's close, so C holds R's next start.
Making the workflow's `echoUnderClose` (`internal/workflow/engine_dispatch.go`) answer false fails the `late-testing-echo` run at the wait for `the parent's next start, implementing, running after the late testing echo`: the applied `testing` echo replaces C's committed done, so C holds R's next start.
Moving that `ChildOpen` branch above the rule for a child that is a tree of its own fails the `closed-root-child` run at the wait for `the parent's next start, testing, running while the move to in_progress is in the mirror alone`, before the move's event.
Making `record.ChildOpen` (`internal/record/children_first.go`) return `true` for a child whose mirror shows `done` reverses the committed close for the runs that end on a keep and then a next start: run each of `step5` (inside `close-before-echo`), `held-boot-listing` and `held-retry-listing` alone, and each fails at its wait for `the parent's next start, implementing, running after …`, because after that run's done echo C's mirror shows `done`, so the parent's worker completion reads C open and the next start is held in `awaiting_children`.
That mutation does not touch the earlier keep checks, which read the parent's phase alone while a running parent is never moved, nor the merge-to-verifying setup, where C's mirror is never `done`; only the worker's completion reads it.
The `retry-after-close-echo` run's own next start is instead reversed by the `recorded.Status == DoneStatus && child.Seq > 0` branch removal above: with C's mirror `testing` at 2 over the record's committed `done`, the fall-through reads C open, so that run also fails at its `the parent's next start, implementing, running after the retry kept the close over the daemon's echo` wait, after its child-state assertion.
Removing the line of `reconcileListing` (`internal/daemon/workflow.go`) that copies the status change's `DaemonActor` onto the listed fact fails the `restart-caught-up-listing` run right after the restart: the caught-up listing's `testing` replaces C's committed done.
Removing the adjacent `fact.StatusMoveSeq = change.Seq` assignment fails the `restart-person-roundtrip` run at `TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive`'s immediate post-boot assertion: `the caught-up listing treated the person's testing round trip … as an edit of the committed close`.
The child incorrectly keeps status `done` instead of taking the person's `testing` at 4.
Forcing `DaemonActor = true` is not a control for this rule: a history-proven person's `StatusMoveSeq` still identifies the move.
An admission that takes every listing as caught up is no control: the boot's listing of a closed C reads who made the status it shows from Dispatch's event log, so the `restart-late-testing-echo` run keeps the close whether admission holds its summary or not.
The record unit test `TestARecordedChildMovedToBacklogOrTriageDoesNotHoldItsParentBeforeItsEvent` holds the rule that a newer backlog or triage parks a recorded child, and no run of this script does.
The daemon unit test `TestABootListingOfAClosedChildTakesTheAuthorOfItsNewestStatusChange` holds 16 consumer-state cases, including same-status person round trips, a different-status person move, daemon echoes, comments, ordinary edits, same-status writes, future changes and a non-daemon session round trip.
`TestABootListingEditDoesNotReuseAPersonsAlreadyAppliedStatusChange` drives the boot through the HTTP listing and event-history routes: an old person status change at the applied sequence must not give a newer title edit authority to replace the committed close.
`TestTheRetryAfterTheBootTakesAnIssueTheListingLeftOutOnAServerError` retains the listing read's failure and retry coverage.
Each failed control must exit nonzero at its named assertion, not at setup.

`TestARetryListingEditDoesNotReplayAPersonsAppliedMove`, in `internal/daemon/boot_listing_write_test.go`, holds the apply-time source-sequence fence.
No run of `parent-waits.sh` holds that already-applied-person retry race.

In that test, a server error on the boot's read of the child's event log leaves the child to the retry after the boot.
The retry prepares an edit at observation sequence 5 from the child's record at 2.
While the retry reads the log, live events apply the person's round trip, `in_progress` at 3 and `testing` at 4, and then the child's close commits.
The retry's `StatusMoveSeq` names the person's change at 4, which the current record has already applied.
The retry must advance the child's observed Dispatch data to `testing` at 5 and keep phase `done` with status `done`.

The ninth negative control runs that regression alone, not `parent-waits.sh`.
It changes the assignment in `reconcileListing` from `fact.StatusMoveSeq = change.Seq` to `fact.StatusMoveSeq = fact.Seq`.
With the mutant, `StatusMoveSeq` names the edit at 5, which the current record has not applied, so the engine takes the edit as a move.
Run that one test on the mutant with the native PostgreSQL and NATS server that its unchanged run uses (`LEGION_TEST_PG_DSN`, `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`).
It must exit nonzero at its final assertion, whose message starts `the retry's title edit at 5 replayed the already-applied person round trip at 4 over a newer close`.
A failure in setup or compilation is not the catch.

The same file's `TestABootListingOfAClosedChildReadsAcrossAnEventPageBoundary` holds the listing's read of the child's event log past one page of 200 events.
In its first case, 200 title edits fill the first page, and the daemon's change to `testing` at 202 must keep the committed `done`.
In its second case, 200 title edits come before the person's changes to `in_progress` at 203 and back to `testing` at 204, and the child must take `testing`.

The tenth negative control removes only `!stored.Outdates(record.EventSeq, summary.Seq)` from `applyListed`'s re-admission condition in `internal/admit/admit.go`.
Run the whole script with that mutation and every test unchanged.
The `equal-sequence-todo` run must fail at its child-state assertion starting `equal-sequence todo listing re-admitted the committed close of own-tree child`.
That assertion precedes `parentKeeps` and the next start, so its failure does not prove a lost task, a lost slot or a held next start.
A setup or compilation failure is not the catch.

The eleventh negative control changes only `listedWrite`'s read gate in `internal/daemon/listed_writes.go`.
It returns no source for a status-equal listing and otherwise reads only for committed done/done or an open marked-write identity.
Keep every test unchanged and run the whole script with that mutation.
The `held-boot-listing` run must execute the real close and release, then fail its child-state assertion starting `the original held boot listing prepared before the checks close replaced that close`.
That assertion must observe testing replacing done at sequence 2, not a timeout waiting for the mutation to make a history read.
The child error is nonfatal so the run continues into `parentKeeps`; retain any resulting parent work or durable-effect failure as separate evidence of disruption, though admission passes no longer move a running parent for a reopened child.

The retry close race also needs an outcome-sensitive run of the seventh control: remove the `fact.DaemonActor = change.DaemonActor` assignment while keeping `listedWrite`'s read gate and the initial HTTP 503.
Run only `TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive`, on a fresh broker through `live_daemon_proof`.
It must pass the real 503, actual retry preparation, held-snapshot and real checks-close milestones, then fail the child assertion starting `the original retry listing prepared before the checks close replaced that close`.
The eleventh control's read gate makes no history read for this status-equal listing, so it can prevent entry into retry; a failure waiting for retry setup is not evidence of this race.

The twelfth control removes both `!fact.DaemonActor` and `fact.StatusMoveSeq != 0` from `echoUnderClose`'s rejection condition in `internal/workflow/engine_dispatch.go`, leaving its committed-close and phase-status checks.
That mutation preserves a close for every such phase-status observation, including a genuine fresh person's move.
Run only `TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive`, with its own fresh broker.
It must fail the assertion starting `the held listing hid the person's fresh testing round trip behind the checks close`, after delivery and observation advance to 4.
Clearing only one distinction is not this control: either the recovered person classification or its movement proof still prevents blanket preservation.
Every earlier control remains required.

The thirteenth control restores `retryListedWritesOnce`'s keep rule in `internal/daemon/listed_writes.go` to `recorded.Behind(left.seq) && (!left.inWorkflow || record.InWorkflow(*recorded))`, which drops an owed issue once it leaves the workflow.
Run only `TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive`, on a fresh broker through `live_daemon_proof`.
It must pass the boot's HTTP 503, the real checks close and the first retry pass's post-commit line, then fail the outcome assertion starting `the retry after the checks close did not apply the person's testing round trip`.
With the mutant, that pass drops C's obligation, so C stays `done` with `retro` at 1 and the person's `testing` at 4 is not applied.
A failure at setup or in a wait is not the catch.

The fourteenth control makes `record.closedByRecord` (`internal/record/children_first.go`) close a child by its phase alone: `OutOfWorkflow(child.Status)` becomes `child.Phase == phase.Done`.
A person's reopen that the daemon has applied leaves C at phase `done` with a status in the workflow, and the mutant reads C as closed anyway.
Run only `TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive`, on a fresh broker through `live_daemon_proof`.
It must pass the restart and the listing's application of the person's `in_progress` to C's record and mirror, then, after the tester's failed round, fail at its parent-hold wait, `the person's in_progress the caught-up listing applied holds the parent`.
A failure before that wait is not the catch.

For an isolated live control, in a subshell at the repository root set `set -euo pipefail` and `root=$PWD`, source `scripts/e2e/lib/live-daemon-proof.sh`, then call `live_daemon_proof LABEL SLUG TEST EVIDENCE`.
Use the exact test above and a separate evidence directory for each control; the helper builds that mutant's driver and starts a fresh broker.
Alternatively supply `'' DRIVER` after `EVIDENCE` to reuse a driver built from that exact mutant.
A nonzero exit at setup, compilation or an earlier assertion is not the required outcome-sensitive failure.

## Mirror-only todo sources

The additional event-log recovery runs only for a recorded member with committed status `done` whose real mirror-only reading shows `todo` at observation sequence V strictly above the record's LastDispatchSeq.
A tree's root, and an orphan re-admitted as a root of its own whose tree is not open yet (`record.Issue.HandedOverFrom` set), keep their own-record precedence.
The controller reads the issue's whole event log with `EventsAfter(key, 0)`, outside intake transactions, once per eligible issue per reading.
`intake.NewestStatusChange` selects its newest actual status change S at or below V.
It does not infer provenance from the mirror, a daemon actor, an identity unrelated to that newest change, or V's freshness.
Phase echoes in `in_progress`, `testing`, `needs_review` and `retro` keep their existing bounded handling without a next-change UUID.

In the deciding transaction, `keepStaleTodoReading` re-reads the current record and L, its LastDispatchSeq.
The consumed-source branch runs first: a decoded actual change with `0 < S <= L` is already consumed, as `record.Issue.Outdates(EventSeq, S)` and workflow's `statusMoved` define it.
While the record remains a done/done member, the reading keeps that decision without an identity the native sweep may have retired.
For `S > L`, the positive witness instead requires the newest change's exact WriteID, a kept identity of this same issue, `ReadSeq < S`, and `MatchedSeq == 0` or `MatchedSeq == S`, with current phase done, status done and NextChange zero.
Anything missing, failed or inconclusive leaves the mirror row ahead and holds the parent's next start, including a fresh person's todo and a route's unmarked todo.

Only `StartNextChange` queues the marked row, atomically writing its generation, NextChange and status todo.
Its marked event never moves the record: `ownNextChangeWrite` consumes it before re-entry.
Current done with NextChange zero therefore follows either the change's end in `endChange`/`changeMerged`, or a fresh-generation writer that superseded it with an admitted todo before the current generation closed.
`enterChild` is that fresh-generation writer for ReenterChild and adoption's todo branch.
Adoption's non-todo branch copies NextChange, and a person's or owner's done during an open change leaves it set.
`readmit` clears it but makes an own root with HandedOverFrom, which this predicate excludes.

The durable result is the actual Dispatch observation recorded through `recordOwnWrite`/`keepStatus`, not a stored permission.
The original summary or single-issue reading retains its title, rank, priority, resolved priority, parent and whether its labels carry `legion` (`HandedOver`).
A single-issue reading keeps its known links.
For a summary, the same fetched history supplies the newest known links in `(L, V]` through the native issue decoder; no links event there leaves LinksKnown false, and an unreadable links field makes the read inconclusive.
`takeLinks` applies known links before the observation advances LastDispatchSeq, so the shared fence loses no unseen links edit.
The mirror still contains only values Dispatch read.
`IssueStatus.Source` and `TodoSource` live only in the in-process ControllerTick between preparation and its transaction; they are neither decoded client fields nor serialized API/event/database state.
Mirror status grants no move, person-confirmation or readmission authority.

In `stale-marked-todo`, the failed after-merge HTTP result starts generation 2 and its real marked request creates the kept identity; the open change holds R's next start once its tester fails its round.
A passing HTTP read then ends the change without a pull request, and the real checks close commits while the later phase and done writes remain unrun; R returns to `implementing`, the start it held, and its implementer takes that task.
The test prints the actual UUID, request fence, S, generation, resolved change and committed close before it reads the mirror.
A later person's same-status todo supplies no changed-status event.
The actual controller channel drives HTTP listing and source recovery; `parentKeeps` then drives admission passes with no reading and compares phase, entry, slot, admission time, confirmed delivery and task, plus durable parent effects.
Since those passes leave a running parent alone whatever its children, R's worker then completes its phase, and R's next start must run; the next phase's worker takes its task, R's implementer and tester in turn.
The native marked envelope then applies, and the same assertions and next start run again.
The native status repair retires the finished identity, a real non-status comment advances V, and a new real reading must preserve the consumed S and the same parent work through another no-read pass, and R's next start must run.
Finally a person moves away and back to todo in retained history: that fresh source must hold R's next start, which R's tester's failed round raises, before native application even though the endpoint equals DispatchStatus, and its native events keep the parent held.

`unmarked-mirror-todo` takes a real checks close, reads a fresh person's unmarked todo through the actual controller source, and requires it to hold R's next start, which R's tester's failed round raises, before native delivery and afterward.
`rerun-before-apply` takes the real change/end/close setup and applies the real close echo without a tick sweeping the earlier unmatched identity.
The architect's actual rerun_child PATCH then records a new unmarked todo, and the board holds its HTTP reply before the route can apply it.
A real controller read must hold R's next start, which R's implementer's completion raises, while the child still records done.
Releasing the reply applies the native route fact and the parent stays held.

Four additional negative controls run on separate fresh brokers, with no test changes:

- Remove only the `markedTodoWitness` call and its witnessed-recording arm in `keepStaleTodoReading`, leaving the consumed-source branch and default hold.
  Run `TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive`.
  It must fail at the wait for `the parent's next start, testing, running after the stale marked todo reading`, after the actual next-change request, resolving read, close and mirror-read milestones and the `parentKeeps` passes that follow the reading.

- Insert `if change.DaemonActor { return e.recordOwnWrite(ctx, tx, *issue, reading) }` immediately before `markedTodoWitness` in `keepStaleTodoReading`.
  Run `TestARerunChildsUnmarkedTodoReadingHoldsBeforeTheRouteAppliesLive`.
  It must fail at `the real rerun_child todo did not hold its parent before route apply`, read right after the implementer's completion, after the actual PATCH was retained and its HTTP reply is held.

- At that same point, instead preserve through `recordOwnWrite` whenever `e.store.OpenStatusWrites(ctx, tx, issue.Key, 0)` reports an identity, irrespective of the newest change's WriteID.
  Run the same rerun-before-apply test.
  It must fail at the same parent-work assertion; the test requires the actual earlier unmatched identity before it sends the rerun.

- Remove only the `if consumedTodoSource(*issue, *change)` arm in `keepStaleTodoReading`.
  Run `TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive`.
  It must pass the initial exact-source and native-delivery assertions, retire the identity through the native sweep, append the non-status comment and commit the new actual reading, then fail at the wait for `the parent's next start, testing, running after the comment's reading`.

Each control must reach its named consumer-visible outcome, not fail in setup, a log wait, compilation or source preparation.
`TestATodoReadingUsesItsNewestBoundedSourceWithoutLosingLinks` covers bounded source choice and link recovery.
`TestTheControllerReadsTodoHistoryOnlyForANewerClosedMember` covers the read gate, sequence-zero/equal/older exclusions, one read per issue and the sequence-zero log origin.
`TestATodoSourceRechecksTheCurrentCommittedClose` covers current-transaction state and consumed-source fences.
`TestANewerTodoOfAClosedMemberHoldsItsParentUntilItsRecordTakesIt` covers ChildOpen and closedByRecord's same-endpoint todo hold without changing root precedence.
