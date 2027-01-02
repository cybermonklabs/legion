**Outcome:** Legion's daemon and `legion rank-readers` read their project from Dispatch at the three addresses under `/api/internal`, so the old addresses of `/api/v2` can go. A fault of Dispatch's order no longer stops the daemon's starts: its last order counts until a newer one takes its place.

**Why:** the four calls that these programs make today go with Dispatch's old request decoder on 6 January (INFRA-10582). #22664 brings the addresses that take their place.

**Change:**
- The daemon reads the order in which its issues start from `GET /api/internal/projects/{key}/work`. It no longer calls `rank-order` or `POST …/delivery-rank`.
- One order is in force, and only a newer one takes its place, in one transaction. A read that gives no order (Dispatch answers with an error, too late, without the route, or that it can read none) leaves it in force. The `rank:` line of `legion state` then says why there is no newer one, and a reader in the background asks again. So a free slot is given at once, whatever Dispatch answers.
- Where Dispatch can read no order, the same answer holds the ranks of the open issues, and these order the line, at the daemon's start too. An issue whose rank Dispatch left unread stays behind the issue that it followed in the order before. Without a place there, it goes last.
- The daemon no longer hears the events of other projects for its order, because each pass reads the order before it gives a slot.
- The daemon reads the tasks of other projects' issues that its teams hold from `GET /api/internal/projects/{key}/held-tasks`. A 404 there is a read that failed. Before, the daemon took it for an empty list.
- `legion rank-readers` lists the projects and reads the block of each from `GET /api/internal/projects/{key}/admission-block`. Only `404 ADMISSION_BLOCK_NOT_FOUND` means that a project has no block. Any other refusal is `UNKNOWN`, exit 3. What it prints and its exit codes stay as they are.

**Proven by:** a daemon and a Dispatch server of this tree on real Postgres and NATS, on the build cluster.
- `scripts/e2e/delivery-rank.sh --rollback` passes, all eight steps. This daemon starts on the database and the consumer of an earlier one (`c-event-upgrade`), and daemons of both releases work beside each other with one Dispatch (`c-compat-mixed`). A daemon reads the order of its project and stores its admission block, and `legion rank-readers` then reads that block: exit 1 and the project's name for a block from before the deploy time, `CLEAR` for a later one, and `UNKNOWN`, exit 3, for a Dispatch with no project and for a refused token (steps `c-release-read-stale`, `-clear`, `-no-list`).
- `TestComposedOutsideScopedWakeReachesWorkerReceipt` passes: a daemon reads the held tasks at the new address before it wakes the worker. With an address that Dispatch does not serve, it fails.
- The tests under "Verification" cover each answer. What ran, and where, stands there too.

**Not proven:** `legion rank-readers` and the daemon against production, which does not serve the three addresses yet. One real run of `legion rank-readers` follows when it does, before this merges; its output goes here.

Chain: this stands on #22664 (`legion/INFRA-10582.project-calls` at `0ee247d02530ed1451bf01505536115a34993cb5`). It is ready for review. It must not land before production serves the three addresses, since a daemon that calls them before that reads no newer order.

## Contract change census

| Contract | Producer | Readers | What changes for them |
| --- | --- | --- | --- |
| The three addresses | Dispatch's server, in #22664 | the daemon (`internal/dispatch/project_work.go`, `task_workflow.go`) and `legion rank-readers` | they call these in place of `rank-order`, `delivery-rank`, `outside-task-grants` and `admission-blocks` |
| `admission.rank.noOrder` of `GET /legion/v1/state`, new | the daemon | `legion state`, and who reads the daemon's state | contract entry `20270102050941_rank-without-an-order`: a caller below it gets the state without the member |
| `admission.rank.unread` of the same answer | the daemon | the same | beside an order that counts, it says why there is no newer one. Without one, it says as before why nothing starts. |
| `waitingLine.priority` and the setting `priority_first` | the daemon | the same | only an order that an older daemon stored still has them; an order of Dispatch never does |
| The stored order of a project (`admission_rank`) | the daemon | the daemon after an update or a rollback | `ranks` and `no_newer` are new. This daemon reads what an older one stored. An older one takes an order with `no_newer` for an order, and `ranks` for none, and reads again. |
| The subjects of the daemon's Dispatch consumer | the daemon | NATS | the events of other projects are out of its filters; the daemon updates a consumer that an older one made |

- **The old addresses stay** and answer as before. Releases of the daemon before this one call them.
- **Search for a caller that is left:** `git grep -nE '/(rank-order|delivery-rank|outside-task-grants|admission-blocks)\b' -- packages/daemon packages/pi-legion packages/pi-envoy packages/claude-envoy packages/pi-shared plugins scripts skills docs`. No program of this tree calls the four old addresses any more. What it still finds:
  - `delivery_rank_proxy_live_test.go` records the calls of an earlier release of the daemon, which it starts (`c-no-setting-reader`).
  - `delivery_rank_across_live_test.go`, the site's pages and a skill scenario name `POST /delivery-rank`, the rank of any issues, which is another call, or describe the server.
- **Order of the rollout:** #22664 in production, then this, then a release of the daemon, then the deletion of the old addresses.

## Verification

| What must hold | Test, under `packages/daemon/` |
| --- | --- |
| The order, its absence and each answer that the daemon cannot use | `internal/dispatch/client_test.go` |
| No 404 is an empty list of held tasks, or a project with no work | `internal/dispatch/client_test.go`, `internal/daemon/rank_order_read_test.go`, `internal/daemon/task_outside_test.go` |
| A free slot is given, whatever Dispatch answers of the order | `internal/daemon/rank_order_read_test.go`, `internal/daemon/admission_liveness_test.go` |
| The daemon starts by each answer, with a stored order and without one | `internal/daemon/rank_order_test.go`, `internal/daemon/boot_rank_order_test.go`, `internal/daemon/unread_rank_order_test.go` |
| The reader in the background asks until Dispatch gives an order | `internal/daemon/rank_order_test.go` |
| An issue whose rank is unread, or that has no place, stands where the description says | `internal/record/admission_rank_test.go` `TestStartOrder`, `internal/daemon/unread_rank_order_test.go` |
| Which revision replaces the order in force, from a read and from an event | `internal/admit/rank_test.go` |
| The stored order of an older daemon orders the line, and an older daemon takes this one's | `internal/record/admission_rank_test.go`, `internal/blockers/admission_rank_test.go`, `scripts/e2e/delivery-rank.sh --rollback` |
| `legion rank-readers`: each answer, each refusal, a redirect and a token that Dispatch repeats | `cmd/legion/rank_readers_test.go` |

What ran on the build cluster, for the repair of the review of 2 January:
- **The daemon:** every test of `packages/daemon/internal/daemon`, `admit`, `record`, `blockers`, `projection`, `intake`, `dispatch`, `api`, `workflow` and `testrank`, and of `cmd/legion`, passes at @@RUN@@, and so do the other readers of the changed answers: `packages/envoy/internal/dispatch/{legion,telemetry}`, `packages/envoy/internal/contracts`, `packages/contracts`, and the Claude Code plugin's `legion-tool.test.ts` and `legion-pane-mcp.test.ts`.
- `cmd/legion:codex_child_shell_test` and `cmd/legion:codex_guard_routing_test` need user namespaces, so they ran on a machine that gives them: @@CODEX@@.
- `scripts/e2e/delivery-rank.sh --rollback`: @@ROLL@@
- **Controls:** each of these breaks of the code makes the tests fail that prove the behaviour.

  | Break | Tests that then fail |
  | --- | --- |
  | A read without an order takes the order out of force | `TestAFreedSlotIsGivenWhateverDispatchAnswersOfTheOrder`, `TestAdmissionRefillsFreedSlotsByItsOrderWhenDispatchStopsAnswering`, `TestTheOrderOfABootWhileDispatchCanReadNone`, `TestAStartGivesNoSlotBeforeDispatchAnswers` |
  | A read without an order wakes no reader | `TestTheReaderAsksAgainUntilDispatchGivesAnOrder`, `TestTheReaderBringsAnOrderThatWasTooSlowForAPass`, `TestARootThatArrivesAfterTheLastReadStartsInItsTurn` |
  | A read at the revision in force is ignored | `TestARunningDaemonFollowsTheRanksWhileDispatchCanReadNoOrder`, `TestTheRanksAndTheNextOrderAreTakenAtOneRevision` |
  | An event at an older revision is taken | `TestAnOlderOrderNeverTakesThePlaceOfANewerOne`, `TestOneFreeSlotFollowsOnlyTheRankDispatchCommitted` |
  | A missing route counts as a read that failed | `TestWhatADaemonWithoutAnOrderStartsByEachAnswer` |
  | An issue whose rank is unread loses its place | `TestStartOrder`, `TestAFreedSlotIsGivenWhateverDispatchAnswersOfTheOrder`, `TestTheOrderOfABootWhileDispatchCanReadNone` |

- `go vet` with the tag `e2e`, `//:gazelle_test`, `//:changelog_fragments_test` and the `delivery_rank` and broker tests of `//scripts` pass.
- **Three tests that failed for a reason of their own:**
  - `TestABlockerThatFinishesWakesTheWorkerThatIsNotStopped` found a fault of the daemon that the old rank question hid: a wait that ended as a fact settled asked admission for no pass, so an issue whose worker a person retried did not get its free slot back. It asks now. @@WAIT@@
  - `TestBlockedIssuesAreNotStartedAgainstScratchDispatch` ran without a listener. A tree closes only after the end of its tasks went out to its architect, so the test hung when that message stood before the close in the daemon's queue. It failed in 1 of 5 runs, then passed in 25 of 25 without a change. It has a listener now: @@SLOW@@.
  - The step `c-no-setting-reader` of `delivery-rank.sh --rollback` starts an earlier release of the daemon, which still calls `/api/v1/…/delivery-rank`. The step's proxy recorded `/api/v2` in its place, so the step failed. It records the address of that release now.
- **The server** is the one of `1312523ae3`, where its tests ran: this repair changes no file under `packages/envoy`.

The server's tests of the three reads gain what the second review of #22664 asked for: a whole admission block in the comparison with the old list, more callers in the comparison with the old addresses, and a change of the block after each read of the caller (`packages/envoy/internal/dispatch/api/tests/legion/project_admission_block_test.go`, `…/delivery/project_work_test.go`).

`TestComposedOutsideScopedWakeReachesWorkerReceipt` (`internal/daemon/composed_workflows_take_live_test.go`) waits for the daemon's call of the held tasks, so its address changes here. No script and no CI job runs it. It ran by hand at @@RUN@@, with a NATS server of this tree, and passed. At `1312523ae3`, with the daemon's address changed to one that Dispatch does not serve, it failed: "timed out waiting for the executing daemon's initial grant census".

Checks: `dispatch results --issue INFRA-10582`, at `@@HEAD@@`.
