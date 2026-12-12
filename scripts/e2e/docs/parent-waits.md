# parent-waits.sh

- `parent-waits.sh`

  a parent starts no phase while a Dispatch child of it is open (dispatch://INFRA-3320's k14, R9 to R12), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with the child's moves as Dispatch envelopes, the opening and the merge of its pull request as GitHub envelopes, and each role's registration, turns, grants, release and completion over the daemon's own HTTP routes and worker stream:
  a root implementing in its slot, whose architect releases a child under it with `release_children`, stands in `awaiting_children` at the next admission pass, in `admission.blocked` naming the child and in neither `admission.active` nor `admission.waiting`;
  its implementer, in the middle of the phase, gets one message on its own role topic naming the child and saying the phase ended, and keeps its turn, and its architect gets one `awaiting-children` notice;
  the implementer's completion of the ended phase is refused `409 HANDOFF_NOT_CURRENT_PHASE`, and the root stays in `awaiting_children`;
  and once the child's pull request has merged and the child is done, the root stands in `implementing` with a slot, and its implementer is started with a task that names the child that merged and asks for no merge of the default branch.

  - A second run seeds the child at `merging`, drives GitHub's merge to `verifying`, and closes the child on the daemon's checks while the mirror still shows `testing`.
    Repeated real admission passes keep the parent's phase, phase entry, slot and confirmed worker task unchanged before and after the close echo, with no retirement or children-wait effect in the durable outbox history.
    A newer reopen already in the mirror holds the parent before and after the issue event reaches the child record, and a filed child that was never released holds it too.

  - A third run puts the daemon's own `testing` of the child in the mirror, newer than the child's record, and then commits the real checks close: the close's own read of the child's Dispatch event log finds that `testing` the daemon's phase echo, the child keeps its close, and three real admission passes keep the parent's work and queue no parent effect.

  - A fourth run makes that close with the mirror at the record's own sequence and delivers the late `testing` echo through its own event afterwards.

  - Four more runs restart the daemon after the fourth run's close, its done write held unmade: with the `testing` echo on the stream and in Dispatch's event log, with that echo in the event log alone, with a person's later `in_progress` in that log alone, and with a history-only person round trip back to the already observed `testing`.
    The parent keeps its work through the first two and their done write, and each person's move holds it.
    The history-only daemon-echo run also restarts on a newer ordinary edit and a same-status write; neither replaces the committed close or interrupts the parent.

  - An eleventh run seeds a closed own-tree child whose last observed Dispatch status is `todo` at sequence 1, with its legion label retained.
    It restarts through the real boot listing with no new stream event.
    The child keeps its phase, status, generation and sequence, and the parent keeps its work with no parent effect in durable history.
    This case seeds the close rather than executing the close handler.

  - Three further runs prepare a verifying child's listing before its independent real checks close, with the daemon's `testing` already in the mirror.
    In the boot and retry runs the close's own source read consumes that echo, and the snapshots, held behind an unrelated stream event, release over the kept close and the parent's work.
    The retry starts with a real HTTP 503 on boot preparation.
    A person's later history-only round trip under the same hold must apply and hold the parent.

  - Two more runs answer the boot's history read with HTTP 503 and commit the close before the first retry, which then applies the person's round trip, or finds the close already kept over the daemon's testing.

  - Three runs read mirror-only todos of a closed child through the actual controller: a stale marked next-change todo keeps the parent's work, and a fresh unmarked todo and a `rerun_child` todo hold it.

  - Three outage runs repeat the held boot listing, the held retry listing and the retry after the close with the close's own history read from sequence 0 answered HTTP 503: the parent waits on the child with a Warn naming it, and only the held release or the retry proves the echo and ends the wait through admission.

  - One run holds a person's `in_progress` reading's event and the close echo back, and the reading holds the parent before the event applies and after.

  - The last run fails the close's history read the same way, and the next actual controller reading proves the echo and ends the wait.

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
Each of the twenty-four runs gets a fresh broker and JetStream store, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
The script builds one `-tags e2e` test binary and hands it to all twenty-four runs through `live_daemon_proof`'s `DRIVER` argument.
`TestParentWaitsLive` runs the four-step released-child case.
`TestParentWaitsCloseEchoLive` boots a separate daemon for the committed-close interval and its controls.
`TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive` boots a third daemon for a close that commits before C's record applies the echo of the daemon's own `testing` write, while the mirror already shows that `testing`.
`TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive` boots a fourth for a close that commits with the mirror at C's own sequence, and applies the late `testing` echo and then the close echo.
`TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive` boots a fifth for a person's reopen that reaches the mirror before the close echo reaches C's record.
`TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive` boots a sixth for a closed C that ran as a tree of its own.
`TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive` boots a seventh, and restarts it after the fourth run's close with the late `testing` echo on the stream.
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
`TestAHeldBootListingReleasedAfterACloseSourceOutageEndsTheWaitLive` boots a twentieth for the twelfth run's ordering, with the close's own history read from sequence 0 answered HTTP 503.
`TestAHeldRetryListingReleasedAfterACloseSourceOutageEndsTheWaitLive` boots a twenty-first for the thirteenth run's ordering, with the same outage.
`TestARetryAfterACloseSourceOutageKeepsTheCloseAndEndsTheWaitLive` boots a twenty-second for the sixteenth run's ordering, with the same outage.
`TestAPersonsNewerInProgressReadingHoldsBeforeItsEventAndTheCloseEchoLive` boots a twenty-third for a person's `in_progress` that the actual controller reads while its event and the close echo are withheld.
`TestAFailedCloseSourceReadHoldsUntilTheNextControllerReadingProvesTheEchoLive` boots a twenty-fourth for the same outage of the close's history read, ended by the next actual controller reading.
Before any run, the script's `prerequisites` check validates the DSN and tools and finds or installs the broker, and its `driver` check builds that shared binary.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, made separately for each run.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | the shared test binary already built by the script; this check builds nothing |
| `proof` | `TestParentWaitsLive` in `released-child`, `TestParentWaitsCloseEchoLive` in `close-before-echo`, `TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive` in `testing-echo-before-close`, `TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive` in `late-testing-echo`, `TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive` in `reopen-before-close-echo`, `TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive` in `closed-root-child`, `TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive` in `restart-late-testing-echo`, `TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive` in `restart-caught-up-listing`, `TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive` in `restart-person-move`, `TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive` in `restart-person-roundtrip`, `TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive` in `equal-sequence-todo`, `TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheParentLive` in `held-boot-listing`, `TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive` in `held-retry-listing`, `TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive` in `held-listing-person`, `TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive` in `retry-after-close-person`, `TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive` in `retry-after-close-echo`, `TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive` in `stale-marked-todo`, `TestANewerUnmarkedTodoReadingHoldsTheParentBeforeItsEventLive` in `unmarked-mirror-todo`, `TestARerunChildsUnmarkedTodoReadingHoldsBeforeTheRouteAppliesLive` in `rerun-before-apply`, `TestAHeldBootListingReleasedAfterACloseSourceOutageEndsTheWaitLive` in `held-boot-listing-outage-recovery`, `TestAHeldRetryListingReleasedAfterACloseSourceOutageEndsTheWaitLive` in `held-retry-listing-outage-recovery`, `TestARetryAfterACloseSourceOutageKeepsTheCloseAndEndsTheWaitLive` in `retry-after-close-echo-outage-recovery`, `TestAPersonsNewerInProgressReadingHoldsBeforeItsEventAndTheCloseEchoLive` in `person-reading-before-close-echo`, or `TestAFailedCloseSourceReadHoldsUntilTheNextControllerReadingProvesTheEchoLive` in `failed-history-read-recovery`; the first two print what they drove and read back between their steps' `== <name>` and `ok <name>`, and the other twenty-two print their notes under no named step |

Each test boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and its own broker, and seeds one root R implementing on an open pull request at `pw1` with base `main`, holding its tree's slot, its design gate approved, its implementer's claim mid-launch, serving run 1, and its architect's claim mid-launch, both of which the boot relaunches.
R's implementer has no phases row, so its implementing phase stands under way with no start written and not delivered: the case where the admission pass stops a worker in the middle of its phase.
In the released-child case, child C is on the Dispatch stand-in alone, unlabelled in backlog under R, as an architect files a child it has not released;
the stand-in lists no issue at boot, so the daemon has no record and no mirror row of C until its release.
The close-echo, testing-echo, late-echo, reopen, four restart, three held-listing, two retry-after-close, three todo, three outage, person-reading and failed-read cases instead seed C at `merging`, with its merger's phase row, an open pull request at `pw-child` into `main`, and its slot.
Each drives GitHub's merge from that phase to `verifying`, rather than assuming a merge moves a still-planning child there.
Facts enter only as production's do:
C's moves as `notifications.dispatch.issue.…` envelopes on the `ENVOY_NOTIFICATIONS` stream, and the opening and the merge of C's pull request as `notifications.github.….pr.<n>` envelopes on the same stream;
the daemon's own HTTP routes for each role's registration, readiness and grants, the architect's `release_children` and the implementer's completion;
and the daemon's worker stream for the implementer's turns, which the driver speaks as `legion worker-shim` does (`shimwire` frames).
Each step prints `GET /legion/v1/state`'s `admission` member as the route served it, and R's and C's phase, status, tree, slot, implementer and phase entries, which is the answer the step was judged on.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-a-root-in-implementing-holds-a-slot-and-its-implementer-is-registered` | the architect's and the implementer's registration and readiness on the launches the boot made, and the implementer's `agent_start` of a turn of its own | R in `implementing` with a slot and in `admission.active`, its implementer `working` on its registered session, its architect on its own, nothing in `admission.blocked`, and no record of C |
| `step2-a-released-child-moves-the-root-to-awaiting-children-and-its-worker-and-architect-are-told` | the architect's `POST /legion/v1/waves/release` of C, then Dispatch's echo of the release's write (status todo under R, actor `legion-daemon:<project>`, the next sequence) | 200, and the Dispatch stand-in took the release's status write of C to todo; one message on `notifications.role.<R's implementer's claim>` saying the daemon ended its implementing phase, that R is in `awaiting_children`, that a completion of implementing is refused `HANDOFF_NOT_CURRENT_PHASE` and that the next task comes once the children are finished, naming `C (todo)`, printed in full; R in `awaiting_children`, status `in_progress`, with no slot, in `admission.blocked` waiting on C and in neither `admission.active` nor `admission.waiting`, and C recorded in R's tree; one `awaiting-children` notice on R's architect topic saying R holds the start of implementing, naming `C (todo)`; over three seconds no second message and no second notice, and the implementer's claim still `working` its turn |
| `step3-the-implementers-completion-of-the-ended-phase-is-refused` | from that turn, the implementer's own implement record and its `POST /legion/v1/handoff/complete` naming it at `pw1`; then its `agent_end` | `409 HANDOFF_NOT_CURRENT_PHASE` in the engine's words; over three seconds R stays in `awaiting_children` with no slot |
| `step4-the-childs-merge-and-done-take-the-root-back-to-implementing-naming-the-child` | GitHub's events of the opening of C's pull request and of its merge into `main`, then Dispatch's event of a person's move of C to done | C's pull request recorded open, then merged; C at `done`; R in `implementing` with a slot, out of `admission.blocked`, its implementer given the phase entry the return raised; the implementer's connection is sent its start, the task R held, ending with `These Dispatch children of R merged during the wait: C (pull request #<n>).` and asking for no merge of the default branch, printed in full |
| `close-setup-the-childs-merge-reaches-verifying-and-the-parent-takes-its-returned-task` | the second test registers R's architect and implementer, the implementer acknowledges and starts the phase task its ready is given, and a real controller observation of seeded C in retro is applied; after R waits, the implementer ends its turn and GitHub's merge envelope arrives; Dispatch echoes testing | R first waits on C alone without a slot; C then reaches `verifying` with its pull request merged, R returns to `implementing` with its slot and new phase entry, and its implementer acknowledges and works the next prompt, which is the confirmed delivery the store holds for that entry |
| `step5-a-committed-child-close-keeps-the-parents-slot-entry-and-task-before-and-after-echo` | the close read is released only after C is observed verifying and R has taken its returned task; the done write then waits at the outbox hook after the close commits | C recorded done on its checks while its mirror still shows testing; three real admission passes at each boundary, before the done write, after Dispatch accepts it but before its echo, and after the echo; R keeps its phase, entry, slot index and admission time, and its persisted confirmed delivery and task; the durable outbox history contains no parent phase, slot or wait transition, replacement worker start, task retirement or awaiting-children effect |
| `step6-a-newer-mirrored-reopen-holds-before-and-after-the-record-applies-it` | a real controller tick first observes C at todo at a newer sequence, then C's issue envelope arrives at that same sequence | the mirror already shows the reopen while C's record still says done at its older applied sequence; R waits in awaiting_children with no slot on C alone, both before and after C's record applies the reopen |
| `step7-a-filed-never-released-child-still-holds-the-parent` | the tick observes a new backlog child filed under R and C closed, then C's close event arrives | R waits on the filed child alone over further real admission passes; no record or worker start of that child exists |

The `testing-echo-before-close` run has no named steps.
Its test registers R's architect and implementer, applies a real controller observation of C in retro, and drives GitHub's merge of C to `verifying`, as the close setup does.
Once Dispatch takes the daemon's `testing` write of C, the stand-in keeps that write in C's event log at the next sequence, a real controller tick puts that `testing` in the mirror at the same sequence, while C's record still says `retro` at the older one, and R's implementer takes its returned task.
The test then releases C's close read, and the checks close commits with C's done write held at the outbox hook.
Before that close the workflow reads C's complete row and C's whole event log from sequence 0 (`readCloseSource`), outside the closing fact's transaction, and finds the daemon's own `testing` the newest status change at the mirror's sequence.
The close consumes that reading as the daemon's phase echo (`consumeClose`, `keepClosedReading`) before admission judges R, so C's record says `done` and the mirror's `testing` no longer stands ahead of it.
Three real admission passes keep R's phase, slot and confirmed worker task, and the durable outbox history holds none of the parent effects step 5 forbids.
The run judges that outcome, not the sequence C's record observed.
The run passes when the driver prints `--- PASS: TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive`.

The `late-testing-echo` run makes the same close with no controller tick before it, so the mirror shows C at its record's own sequence and the close has no newer reading to read or consume.
It then publishes the daemon's `testing` event of C at the next sequence, the first the daemon reads of that `testing`.
Once C's record applies it, C stays `done` with `DispatchStatus` `testing` (`echoUnderClose`), and three real admission passes keep R's work as above.
The test then releases the done write, publishes its echo, and three more passes keep R's work, with C's record `done` at phase `done`.
It passes when the driver prints `--- PASS: TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive`.

The `reopen-before-close-echo` run takes C's merge to `verifying` and its checks close as far as Dispatch's acceptance of the done write.
A person's move of C to `todo` then reaches the mirror through a real controller tick, at a sequence past the done, while C's record still says `done` with `DispatchStatus` `testing`.
Once C's record applies the close echo, an admission pass holds R on C, and once the reopen applies too and C is back in the workflow, three more passes hold it.
It passes when the driver prints `--- PASS: TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive`.

The `closed-root-child` run seeds C done under R as the root of a tree of its own, done in Dispatch at the first sequence.
A person's move of C to `in_progress`, with no legion label, reaches the mirror through a real controller tick before its event.
R keeps its work before the event, with no parent effect in the durable history, and three passes after the event keep it too.
It passes when the driver prints `--- PASS: TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive`.

The four restart runs make the `late-testing-echo` run's close, the mirror at C's own sequence, with C's done write held unrun in the outbox (`holdOutbox`), rather than at its barrier, so no write of the daemon's is under way when the run stops the daemon.
The daemon's `testing` has stood in Dispatch's event log at 2 since its write landed, and each run's own event or restart listing is the first the daemon reads of it, so no consumption at the close has outdated that path.
While no daemon runs, each changes what Dispatch and the stream hold, then boots the next daemon on the same store, broker, Dispatch stand-in and hooks, as a deploy restarts it, and R's architect and implementer reconnect with the boot tokens of their launches, the implementer still in the turn of its confirmed task.
The stand-in's listing then shows every issue it holds, C at the sequence its event log has run to.

The `restart-late-testing-echo` run publishes that retained `testing` event of C on the stream while no daemon runs.
The boot's listing shows C at `testing`, behind that log, while the Dispatch consumer has not reached the stream target the boot measured, so admission would hold C's summary, and its pass in the listing's transaction judges R from the mirror the summary was just written to.
The listing's own read of C's event log after its record (`listedWrite`) finds the daemon's `testing` at 2, and the workflow records that reading with the committed done kept before admission's pass (`KeepListedClosedReadings`, `keepClosedReading`), so the pass reads C closed.
The echo's own event, once the consumer applies it, is outdated by that recorded observation.
Three passes keep R's work after the restart, three more after the done write and its echo, and a person's reopen after both holds R.
It passes when the driver prints `--- PASS: TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive`.

The `restart-caught-up-listing` run keeps the daemon's `testing` event of C in Dispatch's event log alone and publishes nothing.
Before the boot it reads JetStream: the stopped daemon's Dispatch consumer has no message waiting or awaiting its acknowledgement, and the stream holds no envelope of C's issue events.
So the boot reads the consumer caught up and applies its listing at once; nothing in the daemon is set to take it so.
The listing's preparation reads C's event log over the stand-in's `GET /api/v1/issues/{key}/events`, since C's record holds a close committed, and finds the daemon's own `testing` the newest status change at or below the listing's sequence.
Right after the boot, with no wait, C's record keeps the committed done, with `DispatchStatus` `testing` at that sequence.
Three passes before the restart, three after it and three after the done write and its echo each keep R's phase, phase entry, slot, admission place and confirmed task, with no parent effect in the durable history, and a person's reopen after both echoes holds R.
Before releasing the done write, two further caught-up restarts retain a person's title edit and then a same-status write, each at a newer sequence but with no changed status.
The earlier daemon status event remains in the HTTP history, below `EventsAfter`'s applied-sequence lower bound.
Each boot must record the newer sequence with committed `done` kept, and three passes keep the same parent work, admission place and durable outbox history.
It passes when the driver prints `--- PASS: TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive`.

The `restart-person-move` run keeps in Dispatch's event log alone the daemon's `testing` event of C and, after it, a person's move of C to `in_progress`, a status a phase writes too, and publishes neither.
Three passes before the restart keep R's work as in the `restart-caught-up-listing` run.
The consumer stands caught up as above, and the listing shows C at `in_progress`.
The newest status change at or below the listing's sequence is the person's, so the listing applies the move as its own event would: C's record takes `in_progress` at that sequence, and the next pass holds R on C.
It passes when the driver prints `--- PASS: TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive`.

The `restart-person-roundtrip` run first delivers the daemon's `testing` echo through the real consumer, after the checks close.
C then has phase `done`, committed status `done`, last observed Dispatch status `testing` and applied issue sequence 2.
Three passes preserve R's work before the restart.
While no daemon runs, a person moves C to `in_progress` at 3 and back to `testing` at 4, both retained in Dispatch's HTTP event history but absent from NATS.
The stopped consumer has no pending message or acknowledgement; its prior testing envelope may remain in the stream only if its issue sequence is already applied and its stream sequence acknowledged.
No message is deleted and no caught-up flag is set.
The listing's preparation selects the person's actual status change at 4, so the boot must record `testing` at 4, not mistake equal endpoint strings for an ordinary edit and keep `done`.
The next pass holds R on C.
It passes when the driver prints `--- PASS: TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive`.

The `held-boot-listing` and `held-retry-listing` runs restart before the checks close, while C is still verifying with committed status `testing`, DispatchStatus `retro` and LastDispatchSeq 1.
The daemon's actual testing write has reached Dispatch; its status-change event at sequence 2 stays in HTTP history but never reaches NATS, and a real controller tick before the restart has put that `testing` in the mirror at 2.
The listing shows testing at observation sequence 2, equal to the preparation-time committed status, with no open marked write.
An unrelated unrecorded labelled triage root supplies a different real Dispatch envelope.
Its label-setter HTTP history read waits in repository preparation, before `ApplyFact` and its advisory fact lock.
Admission therefore retains C's original prepared listing until that consumer reaches the measured stream target, without blocking the independent checks close.
The native admission-held log identifies C and the listing's observation sequence; consumer information establishes the outstanding delivery.
Neither run waits for C's history read to be made.

Only after that hold is observed does the test release C's close read.
The close's own source read takes C's complete row at 2 and C's whole event log from sequence 0, finds the daemon's `testing` at 2, and consumes the mirror's newer reading as the daemon's echo before admission judges R.
The real done-write barrier proves the checks close committed while the hold still exists: C is done on checks at unchanged generation 1, and Dispatch has not yet received done.
The unrelated consumer's acknowledgement floor must remain below the target, with a delivery still outstanding.
Releasing its HTTP response lets delivery finish; admission then releases the original held snapshot.
The test waits for the measured target and then for the hold-release poll's closing pass (an event id `dispatch-position:<project>:<boot>:closing:<n>` in `processed_events`), which commits only once a release has cleared the hold; it waits for neither C's sequence nor its status.
Its child assertion requires done on checks at generation 1, with the mirror's newer `testing` no longer holding C open (`record.ChildOpen`).
`parentKeeps` requires the parent's phase, entry, slot, admission time and confirmed task to remain unchanged, and rejects parent transitions or worker effects in durable outbox history.
The done write and its echo follow, with the same parent checks afterwards.

The retry case answers the boot's first child-history read at `after=1` with HTTP 503.
The boot leaves C out and records its retry obligation; the actual refresher then reads the listing and history successfully while C is still verifying and the unrelated delivery remains held.
The admission-held log, the retry's successful post-commit log and at least two child-history HTTP requests at `after=1` establish that this is the retry's prepared snapshot.
The close and release ordering is otherwise identical to the boot case.
The request-count assertion follows the child outcome and `parentKeeps`.

The `held-listing-person` counterpart retains, after the daemon's testing at 2, a genuine user's in_progress at 3 and testing at 4, all absent from NATS.
It prepares the same status-equal verifying record, holds the listing at observation sequence 4, commits the real checks close and releases the original snapshot through the same boundary.
The close's own source read finds the person's change at 4, which is no phase echo, so the close consumes nothing, and the mirror's newer reading holds R from the close on.
The recovered status change at sequence 4 is authored by a person by `dispatch.Actor.Person()`, not merely another session.
Its outcome assertion requires testing at 4 and unchanged generation; the fresh move must not stay hidden behind done.
A real admission pass must hold the parent on C with no slot.
These runs use `testwait` milestones and release blocked HTTP requests before daemon/database cleanup, including on failure.

The `retry-after-close-person` and `retry-after-close-echo` runs restart while C is still verifying, with committed status `testing`, DispatchStatus `retro` and LastDispatchSeq 1, and the daemon's testing at 2 in the mirror, as the held runs do.
The daemon's testing at 2 is in HTTP history alone, and the person run also retains a genuine user's `in_progress` at 3 and `testing` at 4 there; the listing shows C at the last of them.
No unrelated delivery is held: the stopped consumer stands caught up (`dispatchCaughtUp`), so the retry's listing applies rather than waiting for the consumer.
The test's HTTP server answers C's history read at `after=1` with HTTP 503 `DATABASE_UNAVAILABLE` until the test restores it; C's read from sequence 0 is answered.
The boot logs its server-error line for C, leaves C out of admission and owes C the retry after the boot, whose first pass runs 30 seconds after the refresher starts.
Only after that line does the test release C's close read.
The done-write barrier then proves the real checks close committed before that first pass: C is done on checks at generation 1, Dispatch has not received done, and the daemon has logged no retry pass's post-commit line.
The test then restores the history read and waits for the first retry pass's post-commit line, not for C's sequence, a second history read or the parent's hold.
The done write stays held through the outcome assertions, because the stand-in would list C as done at the listing's sequence once it lands.
In the echo run, the close's own source read finds the daemon's `testing` at 2 and consumes it, so the retry finds C at the listing's sequence and owes it no read.
Its assertion starting `the retry after the checks close did not keep the close over the daemon's testing` requires C done on checks at generation 1, with the mirror's newer `testing` no longer holding C open (`record.ChildOpen`), and `parentKeeps` then requires R's work to remain unchanged, with no parent effect in durable history.
In the person run, the close's source read finds the person's change at 4 and consumes nothing, so R waits on C from the close on.
The close moved no applied sequence, so the retry still owes C its read, and C's preparation reads its history after its record as a committed done/done record's does.
The outcome assertion starting `the retry after the checks close did not apply the person's testing round trip` requires `testing` at 4 at unchanged generation 1, and a real admission pass must then hold R on C.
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
A comment, message, ordinary edit, same-status write or future move supplies no authority; another session's round trip keeps its existing behavior.
A held listing of a closed member whose read after the record finds no status change at all, only comments, messages or edits, keeps the close: the read certifies that interval, and the workflow records the reading with done kept before admission's pass (`keepClosedReading`), so a comment or an edit alone does not stop the running parent.
Decoded ordinary events, route-confirmed own writes and requester/person attribution are unchanged.

The `equal-sequence-todo` run seeds C closed as a tree of its own under R.
During the restart, the fixture keeps C at phase `done`, status `done`, generation 1 and applied issue sequence 1.
Its last observed Dispatch status is `todo`, with its legion label retained, and the boot listing shows `todo` at sequence 1.
No new stream event or status-move proof is supplied.
Immediately after the real boot listing, the child-state assertion requires C's phase, status, generation and sequence to remain unchanged.
The test then calls `parentKeeps` to require R's work to remain unchanged and to reject parent effects in the durable outbox history.
Both the child-state assertion and the parent assertions must pass.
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

The `held-boot-listing-outage-recovery`, `held-retry-listing-outage-recovery` and `retry-after-close-echo-outage-recovery` runs repeat the `held-boot-listing`, `held-retry-listing` and `retry-after-close-echo` orderings.
The test's HTTP server also answers every read of C's event log from sequence 0 (`GET /api/v1/issues/{key}/events?after=0`, never a read-back by `ids`) with HTTP 503 `DATABASE_UNAVAILABLE`, for the whole run.
That read is the close's own source read (`readCloseSource`'s `EventsAfter(key, 0)`), not the listing's read after C's record at `after=1`.
The close's done write is held unrun in the outbox (`holdDone`) rather than at its barrier, so no outbox lane waits while R later returns.
The daemon log written after the test released the close read must then hold the preparation's Warn `workflow: the source of a prospective close could not be read; its newer reading will hold its parent` and the commit's Warn `workflow: a closed member's newer reading has no valid prepared source; the reading holds its parent`, each at `level=WARN` with `issue=<C>`.
At least one read from sequence 0 must have been refused since then, and R must stand in `awaiting_children` on C alone, with no slot and in neither `admission.active` nor `admission.waiting`.
R's work does not go on through the outage: R holds, and its implementer ends its turn, as a worker does once its phase has ended.
No controller tick is sent, since the daemon's controller ticks only on the test's own channel, so the controller's source recovery cannot end the wait; nothing else is published for C, and no done write lands.
In the held runs the test then releases the unrelated delivery and waits for the hold's closing pass; in the retry run it restores the read at `after=1`, having checked that no retry pass committed before the hold was observed, and waits for the first retry pass's post-commit line.
Neither wait reads C or R, so a fault in what the release or the retry does with C still reaches the outcome assertion.
The release's or the retry's listing, whose history read after C's record found the daemon's own `testing`, is the only source left, and it must keep the close (`echoUnderClose`).
The child assertion, starting `the held boot listing's release did not keep the close over the daemon's testing after the close-source outage`, `the held retry listing's release did not keep the close over the daemon's testing after the close-source outage` or `the retry after the close-source outage did not keep the close over the daemon's testing`, requires C done on checks at generation 1, with the mirror's newer `testing` no longer holding C open (`record.ChildOpen`).
Admission must then end R's wait itself (`returnsAfterTheHold`): R back in `implementing` with a slot, in `admission.active`, blocked on nothing, at a phase entry newer than its entry before the close, given to its implementer.
The implementer's shim, reconnected after the restart, acknowledges that start, its agent starts the turn that takes it, and the store must hold that start as the confirmed delivery of the new entry, a delivery other than the one before the close.
The held retry run then also requires at least two child-history reads at `after=1`.
They pass when the driver prints `--- PASS: TestAHeldBootListingReleasedAfterACloseSourceOutageEndsTheWaitLive`, `--- PASS: TestAHeldRetryListingReleasedAfterACloseSourceOutageEndsTheWaitLive` and `--- PASS: TestARetryAfterACloseSourceOutageKeepsTheCloseAndEndsTheWaitLive`.

The `person-reading-before-close-echo` run applies the daemon's `testing` echo to C through the real consumer, then commits C's real checks close with its done write held unrun, so no close echo exists.
A person's `in_progress` at the next sequence is retained in Dispatch's event history alone, and the listing is turned on.
The actual controller turn (`readControllerTurn`) reads that `in_progress` into the mirror and reads C's whole event log from sequence 0: the newest status change there is the person's, no phase echo, so the reading stays ahead of C's record.
Before the move's own event applies, R must be in `awaiting_children` with no slot, held on C alone, while C's record still says `done` at its applied sequence and Dispatch holds no done.
That assertion starts `the person's newer in_progress reading did not hold its parent before its own event`.
The person's retained event is then published and applied natively: C's record takes `in_progress` at its sequence, the close echo still withheld, and three real admission passes keep R held on C.
It passes when the driver prints `--- PASS: TestAPersonsNewerInProgressReadingHoldsBeforeItsEventAndTheCloseEchoLive`.

The `failed-history-read-recovery` run starts as the held runs do, but holds no listing: C is verifying, the daemon's `testing` at 2 is in Dispatch's event history and in the mirror, and R works its confirmed task.
A restart only points the daemon at the test's HTTP server, which answers C's reads from sequence 0 with HTTP 503 until the test restores them; the stand-in still lists nothing.
The real checks close commits with its done write unrun, and the same Warn lines, refused read and hold as in the outage runs must follow; R's implementer ends its turn.
No listing, retry or event of C follows.
The test restores the read, turns the listing on and sends one tick through the controller's own channel, waiting for that turn's committed `processed_events` row, not for C's state.
That turn's source recovery (`sourceClosedReadings`, `keepClosedReading`) must prove the daemon's own phase echo.
The child assertion, starting `the next controller reading after the failed close-source read did not keep the close over the daemon's testing`, requires C done on checks at generation 1, with the mirror's newer `testing` no longer holding C open (`record.ChildOpen`); the workflow must have logged `workflow: a reading of a closed member is the daemon's own phase echo. The record keeps its close` naming C; and admission must end R's wait as in the outage runs.
R waits from the close until that reading: the run claims no continuity of the parent's work through the outage.
It passes when the driver prints `--- PASS: TestAFailedCloseSourceReadHoldsUntilTheNextControllerReadingProvesTheEchoLive`.

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, and Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which pages retained issue history as Dispatch does.
Restart cases enable its project listing while stopped; the todo, person-reading and failed-read cases enable it after their real close.
For the todo cases it retains the actual marked status request's UUID, actor, event and sequence, plus subsequent status requests and result/comment events.
Envoy's listener is the package's `noticeListener`, GitHub is the harness's REST stand-in for R's pull request (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`) grown by the default branch's ref and the create of the issue branch C's first phase asks for, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
R, its pull request, its slot, its design gate and the two claims the boot relaunches are seeded through the store, as every daemon test seeds its fixture;
C is recorded by the daemon from its release and envelope in the first test, seeded at merging with its open pull request, merger's row and slot in the second to fifth, seventh to tenth and twelfth to twenty-fourth, and seeded done as a tree of its own in the sixth and eleventh.
In the second to fifth, seventh to tenth and twelfth to twenty-fourth runs, no checks result or close is seeded in the daemon.
GitHub's merge enters verifying through the real workflow, and the outbox reads the real close handler's external stand-ins.
The stand-in keeps the daemon's `testing` write of C in C's event log from the moment it lands, and answers C's row and detail reads at the sequence its retained log has reached, so the close's own source read sees what Dispatch would show it.
The sixth and eleventh runs seed an already closed own-tree child instead.
In the second to fifth runs, the `holdOutbox` and `beforeOutboxStatusWrite` hooks hold C's close read and done write, not any admission handler.
In the seventh to tenth runs, `holdOutbox` holds the done write unrun until the run lets it go.
The twelfth to sixteenth keep the existing close-read and done-write barriers, and wrap only the test's HTTP server to hold the unrelated delivery's preparation or refuse C's history read.
The seventeenth and nineteenth hold later phase and close status writes after the next-change marked request, and the nineteenth holds the actual rerun's HTTP reply before its route applies.
The eighteenth and twenty-third hold the real close's done write unrun.
The twentieth to twenty-second hold the done write unrun, and wrap the test's HTTP server as the twelfth, thirteenth and sixteenth do, also refusing C's history read from sequence 0; the twenty-fourth wraps it for that refusal alone.
No admission handler, catch-up decision or production seam is replaced.
The `supervising` hook applies controller ticks through the daemon's real mirror, workflow and admission handlers.
The mirror-before-record case uses a controller observation followed by the issue event at the same sequence, not a pause between handlers of one uncommitted transaction.
`recordOutboxWrites` retains every committed outbox insert in the test's own database, including the state changes that record phase and slot transitions and effects a lane has already run and deleted.
Those records cover the whole observed interval, while the persisted phase row, slot and confirmed delivery are compared after each admission pass.
The configuration, the store and its migrations, the HTTP API, the claim supervision and its worker stream, `openWorkflow`, the JetStream consumers, the admission pass and the outbox lanes — the role-message lane among them — are the real ones.
`PARENT_WAITS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) holds the combined `transcript.log` and twenty-four subdirectories, `released-child/`, `close-before-echo/`, `testing-echo-before-close/`, `late-testing-echo/`, `reopen-before-close-echo/`, `closed-root-child/`, `restart-late-testing-echo/`, `restart-caught-up-listing/`, `restart-person-move/`, `restart-person-roundtrip/`, `equal-sequence-todo/`, `held-boot-listing/`, `held-retry-listing/`, `held-listing-person/`, `retry-after-close-person/`, `retry-after-close-echo/`, `stale-marked-todo/`, `unmarked-mirror-todo/`, `rerun-before-apply/`, `held-boot-listing-outage-recovery/`, `held-retry-listing-outage-recovery/`, `retry-after-close-echo-outage-recovery/`, `person-reading-before-close-echo/` and `failed-history-read-recovery/`.
Each subdirectory holds that run's transcript, `nats.log`, `daemon.log` and `proof.log`.
The script prints `parent waits e2e: PASS` only after all twenty-four fresh-broker runs pass, and removes the shared driver on any exit.

## Negative controls

Twenty-two negative controls cover these rules.
Each changes the daemon alone and keeps every test unchanged.
Each must exit nonzero at the assertion named below, after the setup milestones named with it; a nonzero exit at compilation, in setup, in a wait or at an earlier assertion is not the catch, and neither is a pass.
CI runs the script unchanged and runs none of these controls.

Ten run the whole script, and the run named is the first to fail:

- `record.ChildOpen` (`internal/record/children_first.go`) answers false for every child: its body becomes `return false`.
  The `released-child` run fails at step 2, because no phase-ended message reaches R's implementer after C's release.
  That control's wait lasts until 30 s before the test binary's 20-minute deadline.

- The close consumes no prepared source: `consumeClose` (`internal/workflow/close_prepare.go`) loses its `if err := e.keepClosedReading(ctx, tx, issue.Key, *prepared.source); err != nil { return issue, err }`, so a valid source is checked and dropped.
  The `testing-echo-before-close` run fails at the assertion starting `the child's pending testing echo interrupted its parent after the close`: the mirror's newer `testing` stays ahead of C's record and holds R.
  The `close-before-echo` run passes under it, because its mirror shows `testing` at the record's own sequence.
  Removing `ChildOpen`'s branch for a closed child with a sequenced reading is no control: `closedByRecord` and the default arm give every answer that branch gives.

- `ChildOpen` holds on no closed member's todo: `return ClosedMemberReading(*recorded, child.Status, child.Seq)` becomes `return child.Status != "todo" && ClosedMemberReading(*recorded, child.Status, child.Seq)`.
  The `close-before-echo` run fails at step 6, before the issue event reaches C's record, at the assertion starting `the newer mirrored reopen did not hold the parent's persisted work before its issue event`.

- Every newer phase-status source is a reopen: in `judgeSource` (`internal/workflow/stale_todo.go`), the non-todo branch loses its `if echoUnderClose(&issue, intake.DispatchIssue{Status: reading.Status, DaemonActor: change.DaemonActor}) { … }` arm, so `keepClosedReading` logs the reopen line for every non-todo source and records nothing.
  The `testing-echo-before-close` run fails at the assertion starting `the child's pending testing echo interrupted its parent after the close`: the close's own source read finds the daemon's `testing`, the close keeps nothing, and the delayed echo holds R.

- The issue event of a phase echo is no echo under a close: in `statusReactionOf` (`internal/workflow/engine.go`), `echoUnderClose(recorded, fact)` is removed from the case that answers `statusKept`, so `dispatchIssue` keeps no status for it, and the close and controller paths keep theirs.
  The `late-testing-echo` run fails at the assertion starting `the late testing echo interrupted the parent after the child's close`: the late echo's own event replaces C's committed done.
  Making `echoUnderClose` answer false everywhere fails the `testing-echo-before-close` run first, through the close's own consumption, so it is not this control.

- A tree's own root loses its own-record precedence: `ChildOpen`'s branch for a closed child with a sequenced reading moves above its rule for a handed-over child or a tree of its own, and `ClosedMemberReading` loses `!claim.IsTreeRoot(recorded.Key, recorded.Tree) &&`.
  The `closed-root-child` run fails before the move's event, at the assertion starting `moving the closed child that is a tree of its own to in_progress interrupted its parent before the event`.
  Moving the branch alone changes no answer, because `ClosedMemberReading` itself excludes a root.

- The held listing keeps no closed member's reading: `reconcileListing` (`internal/daemon/workflow.go`) loses its `if !position.Reached(target) { if err := w.engine.KeepListedClosedReadings(ctx, tx, sources); err != nil { return err } }`, so the source the listing's own read after C's record built is dropped.
  The `restart-late-testing-echo` run fails at the assertion starting `the restart before the late testing echo interrupted the parent`: admission holds C's summary, and its pass reads the mirror's `testing` at 2, newer than C's record at 1, and moves R to `awaiting_children` until the echo applies.
  No run before it restarts on a listing of a closed C, so each passes under it.

- A listing carries no author: in `listedWriteFact` (`internal/daemon/listed_writes.go`), `fact.DaemonActor = change.DaemonActor` becomes `fact.DaemonActor = false`.
  The `restart-caught-up-listing` run fails right after the restart, at the assertion starting `the caught-up listing of the daemon's own testing at 2 replaced the committed close across the restart`.

- A listing carries no move proof: in `listedWriteFact`, the `if change.Actor.Person() { fact.StatusMoveSeq = change.Seq }` block is removed.
  The `restart-person-roundtrip` run fails at its immediate post-boot assertion starting `the caught-up listing treated the person's testing round trip at 3 through 4 as an edit of the committed close`: C keeps `done` instead of taking the person's `testing` at 4.
  Forcing `DaemonActor = true` is not a control for this rule: a history-proven person's `StatusMoveSeq` still identifies the move.

- Admission has no event fence for re-admission: `&& !stored.Outdates(record.EventSeq, summary.Seq)` is removed from `applyListed`'s re-admission condition (`internal/admit/admit.go`).
  The `equal-sequence-todo` run fails at its child-state assertion starting `equal-sequence todo listing re-admitted the committed close of own-tree child`, which precedes `parentKeeps`, so its failure proves no parent task or slot loss.

Twelve run one test alone, on a fresh broker:

- The read gate: `listedWrite` (`internal/daemon/listed_writes.go`) loses `inWorkflow := record.InWorkflow(recorded)`, `if !inWorkflow && listed.Status == recorded.Status {` becomes `if listed.Status == recorded.Status {`, and `if !inWorkflow && (recorded.Phase != phase.Done || recorded.Status != record.DoneStatus) {` becomes `if recorded.Phase != phase.Done || recorded.Status != record.DoneStatus {`, so a status-equal listing gets no source.
  Run `TestAHeldBootListingReleasedAfterACloseSourceOutageEndsTheWaitLive`.
  It must pass the held listing (`original listing testing at 2 held across the real checks close`), the outage's hold (`the close's history read from sequence 0 was refused`) and the release's closing pass, then fail at `the held boot listing's release did not keep the close over the daemon's testing after the close-source outage`: the released listing has no daemon author, and C takes `testing` over its close.
  The `held-boot-listing` run passes under it, because the close's own source read has consumed the echo before the release.

- The recovered author: `fact.DaemonActor = false`, as in the whole-script control above, with the read gate and the boot's HTTP 503 kept.
  Run `TestAHeldRetryListingReleasedAfterACloseSourceOutageEndsTheWaitLive`.
  It must pass the boot's 503, the retry's own preparation and post-commit line, the held listing, the outage's hold and the release's closing pass, then fail at `the held retry listing's release did not keep the close over the daemon's testing after the close-source outage`.

- The retry obligation: `retryListedWritesOnce`'s keep rule (`internal/daemon/listed_writes.go`) becomes `recorded.Behind(left.seq) && (!left.inWorkflow || record.InWorkflow(*recorded))`, which drops an owed issue once it leaves the workflow.
  Run `TestARetryAfterACloseSourceOutageKeepsTheCloseAndEndsTheWaitLive`.
  It must pass the boot's HTTP 503 (its server-error line), the real close before the first retry pass (`its real checks close committed before the first retry pass`), the outage's hold and the first retry pass's post-commit line, then fail at `the retry after the close-source outage did not keep the close over the daemon's testing`: the pass drops C's obligation, C stays `done` with `retro` at 1, and R stays held.

- The old non-todo waiting decision, with no non-todo recovery: in `ChildOpen`, `return ClosedMemberReading(*recorded, child.Status, child.Seq)` is preceded by `if child.Status != "todo" { return recorded.DispatchStatus == DoneStatus && recorded.Behind(child.Seq) && !OutOfWorkflow(child.Status) }`; in `closedByRecord`, `!ClosedMemberReading(*child, row.Status, row.Seq)` becomes `!(row.Status == "todo" && ClosedMemberReading(*child, row.Status, row.Seq))`; and in the controller's `sourceClosedReadings` (`internal/daemon/controller_tick_reread.go`), `!record.ClosedMemberReading(issue, status.Status, status.Seq)` becomes `status.Status != "todo" || !record.ClosedMemberReading(issue, status.Status, status.Seq)`, so no non-todo reading gets a source.
  Run `TestAPersonsNewerInProgressReadingHoldsBeforeItsEventAndTheCloseEchoLive`.
  It must pass the real close and the controller turn's committed row (`the actual controller tick and its HTTP source recovery committed`), then fail at `the person's newer in_progress reading did not hold its parent before its own event`: with the close echo withheld, C's `DispatchStatus` is `testing`, and the old decision reads the person's newer `in_progress` as no reopen.

- Close preservation that ignores who wrote the status: `echoUnderClose` (`internal/workflow/engine.go`) loses both `!fact.DaemonActor ||` and `fact.StatusMoveSeq != 0 ||` from its rejection condition, keeping its committed-close and phase-status checks.
  Run `TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive`.
  It must pass the held listing at 4 (`held across the real checks close`) and the release's closing pass, then fail at `the held listing hid the person's fresh testing round trip behind the checks close`: the close's own source read takes the person's `testing` at 4 for a phase echo and keeps done.
  Clearing only one distinction is not this control: either the recovered person classification or its movement proof still prevents blanket preservation.

- The listing's move proof at the listing's own sequence: in `listedWriteFact`, `fact.StatusMoveSeq = change.Seq` becomes `fact.StatusMoveSeq = fact.Seq`.
  Run `TestARetryListingEditDoesNotReplayAPersonsAppliedMove` (`internal/daemon/boot_listing_write_test.go`, below), not a run of `parent-waits.sh`, with the native PostgreSQL and NATS server its unchanged run uses (`LEGION_TEST_PG_DSN`, `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`).
  It must fail at its final assertion, starting `the retry's title edit at 5 replayed the already-applied person round trip at 4 over a newer close`.

- The certified interval with no status change: in `provenSource` (`internal/workflow/stale_todo.go`), `return source.NoStatusChange` becomes `return false`, so a source whose complete read after the record holds no status change proves nothing again.
  Run `TestAHeldBootListingOfAnEditOnlyReadingOfAClosedChildKeepsTheParentsWork` (`internal/daemon/held_listing_no_status_change_test.go`, below), not a run of `parent-waits.sh`, with the native PostgreSQL and NATS server its unchanged run uses (`LEGION_TEST_PG_DSN`, `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`).
  It must pass its premises, the Dispatch consumer behind the stream's end and the parent's confirmed work, then fail at its parent assertion, starting `the held boot listing's edit-only reading of its closed child interrupted the parent's work`.

- A closed taker of a link covers its ancestors: in `closeProjection.takeLinks` (`internal/workflow/close_projection.go`), the `issue.Phase != phase.Done` condition around the taker's `p.affect` is removed, so the taker's `p.affect` runs again for a done taker, and the source of a closed child's link edit covers the child's ancestors, for which a boot listing prepares nothing.
  Run `TestAHeldBootListingOfALinkEditOnAClosedChildKeepsTheParentsWork` (`internal/daemon/held_listing_no_status_change_test.go`, below) as the certified-interval control above is run.
  It must pass its premises, the Dispatch consumer behind the stream's end and the parent's confirmed work, then fail at its parent assertion, starting `the held boot listing's link edit of its closed child interrupted the parent's work`.

- The four todo controls under "Mirror-only readings of a closed member" below.

For an isolated live control, in a subshell at the repository root set `set -euo pipefail` and `root=$PWD`, source `scripts/e2e/lib/live-daemon-proof.sh`, then call `live_daemon_proof LABEL SLUG TEST EVIDENCE`.
Use the exact test above and a separate evidence directory for each control; the helper builds that mutant's driver and starts a fresh broker.
Alternatively supply `'' DRIVER` after `EVIDENCE` to reuse a driver built from that exact mutant.

An admission that takes every listing as caught up is no control: the boot's listing of a closed C reads who made the status it shows from Dispatch's event log, so the `restart-late-testing-echo` run keeps the close whether admission holds its summary or not.
The record unit test `TestARecordedChildMovedToBacklogOrTriageDoesNotHoldItsParentBeforeItsEvent` holds the rule that a newer backlog or triage parks a recorded child, and no run of this script does.
The daemon unit test `TestABootListingOfAClosedChildTakesTheAuthorOfItsNewestStatusChange` holds 16 consumer-state cases, including same-status person round trips, a different-status person move, daemon echoes, comments, ordinary edits, same-status writes, future changes and a non-daemon session round trip.
`TestABootListingEditDoesNotReuseAPersonsAlreadyAppliedStatusChange` drives the boot through the HTTP listing and event-history routes: an old person status change at the applied sequence must not give a newer title edit authority to replace the committed close.
`TestTheRetryAfterTheBootTakesAnIssueTheListingLeftOutOnAServerError` retains the listing read's failure and retry coverage.

`TestARetryListingEditDoesNotReplayAPersonsAppliedMove`, in `internal/daemon/boot_listing_write_test.go`, holds the apply-time source-sequence fence.
No run of `parent-waits.sh` holds that already-applied-person retry race.
In that test, a server error on the boot's read of the child's event log leaves the child to the retry after the boot.
The retry prepares an edit at observation sequence 5 from the child's record at 2.
While the retry reads the log, live events apply the person's round trip, `in_progress` at 3 and `testing` at 4, and then the child's close commits.
The retry's `StatusMoveSeq` names the person's change at 4, which the current record has already applied.
The retry must advance the child's observed Dispatch data to `testing` at 5 and keep phase `done` with status `done`.

The same file's `TestABootListingOfAClosedChildReadsAcrossAnEventPageBoundary` holds the listing's read of the child's event log past one page of 200 events.
In its first case, 200 title edits fill the first page, and the daemon's change to `testing` at 202 must keep the committed `done`.
In its second case, 200 title edits come before the person's changes to `in_progress` at 203 and back to `testing` at 204, and the child must take `testing`.

`TestAHeldBootListingOfAnEditOnlyReadingOfAClosedChildKeepsTheParentsWork`, in `internal/daemon/held_listing_no_status_change_test.go`, holds the certified interval with no status change.
No run of `parent-waits.sh` holds it.
In that test, the boot's listing is held behind a Dispatch envelope the consumer has not taken.
The closed child's record observed `testing` at 2, and the listing shows `testing` at 3 after a person's title edit.
The listing's read of the child's event log after its record finds no status change, so the workflow records the reading with the close kept before admission's pass.
The parent must keep its phase, phase entry, slot and confirmed task, with no retirement of that task queued.
The child must keep its close with Dispatch's `testing` at 3.

`TestAHeldBootListingOfALinkEditOnAClosedChildKeepsTheParentsWork`, in the same file, holds that a closed child's edit of its links alone moves nothing above it.
Its person's edit at 3 changes only the child's links, to a pull request no other issue holds, and the parent's work and the child's close are kept as in the test above.
`TestAHeldBootListingOfALinkTheClosedChildTakesFromAVerifyingHolderHoldsTheParent` holds the hold that remains: the link names a pull request that another member of the tree holds while it stands in verifying.
Taking the link moves it from that holder, whose effects the boot listing has not prepared, so the reading is not recorded, the mirror's reading at 3 holds the parent open, and admission's pass moves the parent to `awaiting_children`.

## Mirror-only readings of a closed member

The controller's event-log recovery runs for a recorded member with committed status `done` whose real mirror-only reading shows a status in the workflow, or one it does not know, at observation sequence V strictly above the record's LastDispatchSeq (`record.ClosedMemberReading`).
A root or handed-over child keeps its own-record precedence.
The controller reads the issue's whole event log with `EventsAfter(key, 0)`, outside intake transactions, once per eligible issue per reading (`sourceClosedReadings`).
`intake.NewestStatusChange` selects its newest actual status change S at or below V.
It does not infer provenance from the mirror, a daemon actor, an identity unrelated to that newest change, or V's freshness.
A real checks close prepares the same source for its own member before the closing fact's transaction (`readCloseSource`) and consumes it at the committed done, through the same judgement.

In the deciding transaction, `keepClosedReading` re-reads the current record and L, its LastDispatchSeq.
The consumed-source branch runs first: a decoded actual change with `0 < S <= L` is already consumed, as `record.Issue.Outdates(EventSeq, S)` and workflow's `statusMoved` define it.
While the record remains a done/done member, the reading keeps that decision without an identity the native sweep may have retired.
A complete read whose interval after the record holds no status change at all is consumed too (`consumedReading`).
Only the daemon's reader certifies such an interval (`intake.ReadingSource.NoStatusChange`), and only after the log reaches V, every event of the interval decodes, no event names unreadable links and the interval's last issue event shows the reading's status.
The workflow keeps done for a certified interval while the record is a done/done member and the read's L is at or below the current one, and it collects the coverage of the reading's links as it does for a consumed change.
A nil change without that certification, which a failed, partial or absent read leaves, proves nothing and holds the parent.
For `S > L`, a status other than todo keeps the close only for the daemon's own phase echo (`echoUnderClose`), and any other source of it is a reopen.
For a todo, the positive witness instead requires the newest change's exact WriteID, a kept identity of this same issue, `ReadSeq < S`, and `MatchedSeq == 0` or `MatchedSeq == S`, with current phase done, status done and NextChange zero.
Anything missing, failed or inconclusive leaves the mirror row ahead and holds the parent, including a fresh person's todo and a route's unmarked todo.

Only `StartNextChange` queues the marked row, atomically writing its generation, NextChange and status todo.
Its marked event never moves the record: `ownNextChangeWrite` consumes it before re-entry.
Current done with NextChange zero therefore follows either the change's end in `endChange`/`changeMerged`, or a fresh-generation writer that superseded it with an admitted todo before the current generation closed.
`writeEntered` is that fresh-generation writer: ReenterChild reaches it through `reenteredChild`, adoption's todo branch through `enterChild`.
Adoption's non-todo branch copies NextChange, and a person's or owner's done during an open change leaves it set.
`readmit` clears it but makes an own root with HandedOverFrom, which this predicate excludes.

The durable result is the actual Dispatch observation recorded through `recordOwnWrite`/`keepStatus`, not a stored permission.
The original summary or single-issue reading retains its title, rank, priority, resolved priority, parent and hand-over.
A single-issue reading keeps its known links.
For a summary, the same fetched history supplies the newest known links in `(L, V]` through the native issue decoder; no links event there leaves LinksKnown false, and an unreadable links field makes the read inconclusive.
`takeLinks` applies known links before the observation advances LastDispatchSeq, so the shared fence loses no unseen links edit.
The mirror still contains only values Dispatch read.
A `ReadingSource` lives only in the daemon's process, between its read and the transaction that judges it: a ControllerTick's `IssueStatus.Source`, a prospective close's prepared source (`CloseSourceReader`, `preparedClose.source`, `PreparedCloseSource`), and a held boot or retry listing's source, which `listedWrite` builds and `reconcileListing` hands to `KeepListedClosedReadings`.
None is decoded from a client field or serialized as API, event or database state.
Mirror status grants no move, person-confirmation or readmission authority.

In `stale-marked-todo`, the failed after-merge HTTP result starts generation 2 and its real marked request creates the kept identity.
A passing HTTP read then ends the change without a pull request, and the real checks close commits while the later phase and done writes remain unrun.
The test prints the actual UUID, request fence, S, generation, resolved change and committed close before it reads the mirror.
A later person's same-status todo supplies no changed-status event.
The actual controller channel drives HTTP listing and source recovery; `parentKeeps` then drives admission passes with no reading and compares phase, entry, slot, admission time, confirmed delivery and task, plus durable parent effects.
The native marked envelope then applies, and the same assertions run again.
The native status repair retires the finished identity, a real non-status comment advances V, and a new real reading must preserve the consumed S and the same parent work through another no-read pass.
Finally a person moves away and back to todo in retained history: that fresh source must hold before native application even though the endpoint equals DispatchStatus, and its native events keep the parent held.

`unmarked-mirror-todo` takes a real checks close, reads a fresh person's unmarked todo through the actual controller source, and requires a hold before native delivery and afterward.
`rerun-before-apply` takes the real change/end/close setup and applies the real close echo without a tick sweeping the earlier unmatched identity.
The architect's actual rerun_child PATCH then records a new unmarked todo, and the board holds its HTTP reply before the route can apply it.
A real controller read must hold the parent while the child still records done.
Releasing the reply applies the native route fact and the parent stays held.

The four todo controls run on separate fresh brokers, with no test changes:

- In `judgeSource` (`internal/workflow/stale_todo.go`), the todo arm loses its `markedTodoWitness` call and its witnessed verdict, so every todo source the record has not consumed is unwitnessed and `keepClosedReading` records nothing for it.
  Run `TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive`.
  It must fail at the parent-work assertion beginning `the stale marked todo reading interrupted its parent's work`, after the actual next-change request, resolving read, close and mirror-read milestones.

- In `keepClosedReading`, immediately before its first `switch judged.keep`, insert `if (judged.keep == sourceWitnessed || judged.keep == sourceUnwitnessed) && change.DaemonActor { return e.recordOwnWrite(ctx, tx, *issue, reading) }`.
  Run `TestARerunChildsUnmarkedTodoReadingHoldsBeforeTheRouteAppliesLive`.
  It must fail at `the real rerun_child todo did not hold its parent before route apply`, after the actual PATCH was retained and its HTTP reply is held (`rerun_child's actual unmarked todo landed at`).

- At that same point, for those same two verdicts, instead preserve through `recordOwnWrite` whenever `e.store.OpenStatusWrites(ctx, tx, issue.Key, 0)` reports an identity, irrespective of the newest change's WriteID.
  Run the same rerun-before-apply test.
  It must fail at the same parent-work assertion; the test requires the actual earlier unmatched identity before it sends the rerun.

- Remove only the `case consumedReading(issue, source):` arm of `judgeSource`'s keep stage (`internal/workflow/stale_todo.go`).
  Run `TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive`.
  It must pass the initial exact-source and native-delivery assertions, retire the identity through the native sweep, append the non-status comment and commit the new actual reading (`native identity sweep complete, then a non-status comment advanced V`), then fail at the parent-work assertion beginning `a comment after the native identity sweep interrupted its parent's work`.

Each control must reach its named consumer-visible outcome, not fail in setup, a log wait, compilation or source preparation.
`TestAReadingUsesItsNewestBoundedSourceWithoutLosingLinks` covers bounded source choice and link recovery.
`TestTheControllerReadsHistoryOnlyForAClosedMembersNewerReading` covers the read gate, sequence-zero/equal/older exclusions, one read per issue and the sequence-zero log origin.
`TestAReadingSourceRechecksTheCurrentCommittedClose` covers current-transaction state and consumed-source fences.
`TestANewerTodoOfAClosedMemberHoldsItsParentUntilItsRecordTakesIt` covers ChildOpen and closedByRecord's same-endpoint todo hold without changing root precedence.
