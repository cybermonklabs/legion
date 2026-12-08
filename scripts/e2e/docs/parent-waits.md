# parent-waits.sh

- `parent-waits.sh`

  a parent starts no phase while a Dispatch child of it is open (dispatch://INFRA-3320's k14, R9 to R12), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with the child's moves as Dispatch envelopes, the opening and the merge of its pull request as GitHub envelopes, and each role's registration, turns, grants, release and completion over the daemon's own HTTP routes and worker stream:
  a root implementing in its slot, whose architect releases a child under it with `release_children`, stands in `awaiting_children` at the next admission pass, in `admission.blocked` naming the child and in neither `admission.active` nor `admission.waiting`;
  its implementer, in the middle of the phase, gets one message on its own role topic naming the child and saying the phase ended, and keeps its turn, and its architect gets one `awaiting-children` notice;
  the implementer's completion of the ended phase is refused `409 HANDOFF_NOT_CURRENT_PHASE`, and the root stays in `awaiting_children`;
  and once the child's pull request has merged and the child is done, the root stands in `implementing` with a slot, and its implementer is started with a task that names the child that merged and asks for no merge of the default branch.
  A second run seeds the child at `merging`, drives GitHub's merge to `verifying`, and closes the child on the daemon's checks while the mirror still shows `testing`.
  Repeated real admission passes keep the parent's phase, phase entry, slot and confirmed worker task unchanged before and after the close echo, with no retirement or children-wait effect in the durable outbox history.
  A newer reopen already in the mirror holds the parent before and after the issue event reaches the child record, and a filed child that was never released holds it too.
  A third run commits the child's checks close after the daemon wrote `testing` but before the child's record applied that `testing` echo, while the mirror already shows `testing`, and three real admission passes keep the parent's work and queue no parent effect.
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
Each of the six runs gets a fresh broker and JetStream store, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
The script builds one `-tags e2e` test binary and hands it to all six runs through `live_daemon_proof`'s `DRIVER` argument.
`TestParentWaitsLive` runs the four-step released-child case.
`TestParentWaitsCloseEchoLive` boots a separate daemon for the committed-close interval and its controls.
`TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive` boots a third daemon for a close that commits before C's record applies the echo of the daemon's own `testing` write.
`TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive` boots a fourth for the same close, and applies that late `testing` echo and then the close echo.
`TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive` boots a fifth for a person's reopen that reaches the mirror before the close echo reaches C's record.
`TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive` boots a sixth for a closed C that ran as a tree of its own.
Before any run, the script's `prerequisites` check validates the DSN and tools and finds or installs the broker, and its `driver` check builds that shared binary.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, made separately for each run.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | the shared test binary already built by the script; this check builds nothing |
| `proof` | `TestParentWaitsLive` in `released-child`, `TestParentWaitsCloseEchoLive` in `close-before-echo`, `TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive` in `testing-echo-before-close`, `TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive` in `late-testing-echo`, `TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive` in `reopen-before-close-echo`, or `TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive` in `closed-root-child`; the first two print what they drove and read back between their steps' `== <name>` and `ok <name>`, and the other four print their notes under no named step |

Each test boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and its own broker, and seeds one root R implementing on an open pull request at `pw1` with base `main`, holding its tree's slot, its design gate approved, its implementer's claim mid-launch, serving run 1, and its architect's claim mid-launch, both of which the boot relaunches.
R's implementer has no phases row, so its implementing phase stands under way with no start written and not delivered: the case where the admission pass stops a worker in the middle of its phase.
In the released-child case, child C is on the Dispatch stand-in alone, unlabelled in backlog under R, as an architect files a child it has not released;
the stand-in lists no issue at boot, so the daemon has no record and no mirror row of C until its release.
The close-echo, testing-echo, late-echo and reopen cases instead seed C at `merging`, with its merger's phase row, an open pull request at `pw-child` into `main`, and its slot.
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
Once Dispatch takes the daemon's `testing` write of C, a real controller tick puts that `testing` in the mirror at the next sequence, while C's record still says `retro` at the older one, and R's implementer takes its returned task.
The test then releases C's close read, and the checks close commits with C's done write held at the outbox hook: C's record says `done`, its `DispatchStatus` is still `retro`, and the mirror's `testing` is newer.
Three real admission passes keep R's phase, slot and confirmed worker task, and the durable outbox history holds none of the parent effects step 5 forbids.
The run passes when the driver prints `--- PASS: TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive`.

The `late-testing-echo` run makes the same close, then publishes the daemon's `testing` event of C at the mirror's sequence.
Once C's record applies it, C stays `done` with `DispatchStatus` `testing`, and three real admission passes keep R's work as above.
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

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), Envoy's listener is the package's `noticeListener`, GitHub is the harness's REST stand-in for R's pull request (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`) grown by the default branch's ref and the create of the issue branch C's first phase asks for, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
R, its pull request, its slot, its design gate and the two claims the boot relaunches are seeded through the store, as every daemon test seeds its fixture;
C is recorded by the daemon from its release and envelope in the first test, seeded at merging with its open pull request, merger's row and slot in the second to fifth, and seeded done as a tree of its own in the sixth.
No checks result or close is seeded: GitHub's merge enters verifying through the real workflow, and the outbox reads the real close handler's external stand-ins.
In the second to fifth runs, the `holdOutbox` and `beforeOutboxStatusWrite` hooks hold C's close read and done write, not any admission handler.
The `supervising` hook applies controller ticks through the daemon's real mirror, workflow and admission handlers.
The mirror-before-record case uses a controller observation followed by the issue event at the same sequence, not a pause between handlers of one uncommitted transaction.
`recordOutboxWrites` retains every committed outbox insert in the test's own database, including the state changes that record phase and slot transitions and effects a lane has already run and deleted.
Those records cover the whole close interval, while the persisted phase row, slot and confirmed delivery are compared after each admission pass.
The configuration, the store and its migrations, the HTTP API, the claim supervision and its worker stream, `openWorkflow`, the JetStream consumers, the admission pass and the outbox lanes — the role-message lane among them — are the real ones.
`PARENT_WAITS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) holds the combined `transcript.log` and six subdirectories, `released-child/`, `close-before-echo/`, `testing-echo-before-close/`, `late-testing-echo/`, `reopen-before-close-echo/` and `closed-root-child/`.
Each subdirectory holds that run's transcript, `nats.log`, `daemon.log` and `proof.log`.
The script prints `parent waits e2e: PASS` only after all six fresh-broker runs pass, and removes the shared driver on any exit.

Six negative controls each change the daemon and run the whole script.
Making `record.ChildOpen` (`internal/record/children_first.go`) answer false for every child fails step 2, because no phase-ended message reaches R's implementer after C's release.
That control's wait lasts until 30 s before the test binary's 20-minute deadline.
Removing the `ChildOpen` branch whose condition tests `recorded.Status == DoneStatus && child.Seq > 0` fails step 5: C's committed done is read as open while the mirror still shows testing, so the parent loses its work or queues a wait or retirement effect.
Replacing that branch's return expression with `false` fails step 6 before the issue event reaches C's record.
Dropping that expression's `recorded.DispatchStatus == DoneStatus` term fails the `testing-echo-before-close` run: C's mirrored `testing`, newer than its record's `retro`, reads as a reopen before the record applies Dispatch's close, so the parent loses its work.
Making the workflow's `echoUnderClose` (`internal/workflow/engine.go`) answer false fails the `late-testing-echo` run: the applied `testing` echo replaces C's committed done, so the parent loses its work.
Moving that `ChildOpen` branch above the rule for a child that is a tree of its own fails the `closed-root-child` run before the move's event.
The record unit test `TestARecordedChildMovedToBacklogOrTriageDoesNotHoldItsParentBeforeItsEvent` holds the rule that a newer backlog or triage parks a recorded child, and no run of this script does.
Each failed control must exit nonzero at its named assertion, not at setup.
