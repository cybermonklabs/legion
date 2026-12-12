# admission-continuation.sh

- `admission-continuation.sh`

  Started runs return at a full ceiling without readmission, while every configured signal and the ceiling hold new runs.
  The proof retains the original three live scenarios and adds all five complete reference entries before any compiled fault.
  Those entries compare highest-eligible-first ordering, transitive rank inheritance and its removal, continuation in-process and across a current-process restart, and finite-capacity progress.
  The proof uses the real daemon, scratch Dispatch HTTP writes, PostgreSQL and JetStream.
  It records actual agent-runtime requests, task deliveries and committed transitions, and uses the real Sandbox runtime to inspect pod priority metadata after ordinary P0/P3 edits.
  The restart uses the current `legion` executable, private tmux and the existing RPC agent stand-in.
  No live model service, Docker invocation, cluster or deployed service is needed.

  See [admission-continuation.sh](#admission-continuationsh).

Build each current program separately before a prepared run.
The script requires a prebuilt Dispatch and accepts the existing prebuilt driver, current `legion` and RPC stand-in inputs.
It builds an absent optional input once before the live tests; no Go comparison builds a missing program during its deadline.
The compiled controls rebuild only the production producer changed by each patch.

```sh
export LEGION_E2E_ADMISSION_DISPATCH_BIN="$TMPDIR/dispatch"
export LEGION_E2E_ADMISSION_CURRENT_BIN="$TMPDIR/legion"
export LEGION_E2E_ADMISSION_OMP_STANDIN="$TMPDIR/omp-standin"
GOMAXPROCS=2 go -C packages/envoy build -p=1 -o "$LEGION_E2E_ADMISSION_DISPATCH_BIN" ./cmd/dispatch
GOMAXPROCS=2 go -C packages/daemon build -p=1 -o "$LEGION_E2E_ADMISSION_CURRENT_BIN" ./cmd/legion
GOMAXPROCS=2 go -C packages/daemon build -p=1 -o "$LEGION_E2E_ADMISSION_OMP_STANDIN" ./internal/runtime/tmux/testdata/omp-standin.go
GOMAXPROCS=2 go -C packages/daemon test -p=1 -c -o "$TMPDIR/admission.test" ./internal/daemon
LEGION_TEST_PG_DSN='<loopback PostgreSQL with pgvector and pg_textsearch>' \
  ADMISSION_CONTINUATION_DRIVER="$TMPDIR/admission.test" \
  ADMISSION_CONTINUATION_EVIDENCE_DIR="$TMPDIR/admission-evidence" \
  bash scripts/e2e/admission-continuation.sh
```

`TestAdmissionContinuationLive` is untagged and works with either the explicit untagged driver above or the helper's default `-tags e2e` driver.
The delivery-rank driver requires that tag.

In a shared issue pod, a build that takes over 180 seconds runs outside the pod.
Run the builds and proofs one at a time.
The script checks the PostgreSQL address with `lib/live-daemon-proof.sh` and keeps that helper's normal 20-minute deadline for the original live test.
`ADMISSION_CONTINUATION_TIMEOUT` changes only that original deadline.
Each reference entry runs separately with its existing 150-second test deadline and an exact top-level selector, with no subcase omitted.
All builds run serially, using one build cache and one stable scratch source path.
`LEGION_E2E_ADMISSION_DISPATCH_BIN` is required.
Hosted CI's existing `Build Dispatch for the admission continuation proof` preparation step builds this executable from the job's own checkout and keeps its command, raw exit, duration and complete output in `preparation-dispatch.log`.
The fixtures pass the selected executable to `scratchDispatchOptions.binary`, including the rebuilt Dispatch in each transitive-rank control.
Fixture inputs keep the `LEGION_E2E_` names that `fixtureenv.Guard` preserves.

When `LEGION_E2E_NATS_BIN` names no executable, the script selects the existing `.github/ci-tools.yaml` `nats-server` or `nats-server-aarch64` row.
It uses `.github/scripts/ci-tools.sh`'s `ci_tools_fetch` to verify the pinned archive and `ci_tools_field` to derive its pinned member for `ci_tools_extract`.
The current rows pin version 2.15.3; there is no new version, digest or fetch policy in this proof.
A supplied `LEGION_E2E_NATS_BIN` must also satisfy the existing `testnats` minimum of 2.15.3.
The same compatible executable is passed to the original live helper, rather than using its older default.

The original live proof still gets its own helper-owned broker through `LEGION_E2E_NATS_URL`.
After it ends, the script claims another private loopback address with the existing NATS-host helper and starts a JetStream broker with both client and HTTP-monitor ports assigned by the kernel.
It exports both `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` for every reference run and clears the live-only URL from those runs.
This is required even for the synchronous order and inheritance fixtures, which call `testnats.URL` directly.
One test-server URL without its monitor is an error, and omitting both would let that pool start Docker.
The pool retains its own external-server serialization, reset and leak checks; the shell copies none of them.
Both bound URLs, the owned PID and the complete server log are kept as evidence.

The existing workflow is `.github/workflows/e2e.yaml`, named `E2E proofs`, with job `proof`, matrix proof `admission-continuation` and existing step `Run the proof`.
That step runs `bash scripts/e2e/admission-continuation.sh`, with `ADMISSION_CONTINUATION_EVIDENCE_DIR` set to the job's `EVIDENCE_DIR`.
Select only this proof at the issue branch with `gh workflow run e2e.yaml --ref '<branch>' -f script=admission-continuation`.
The existing hosted row remains at `timeout_minutes: 25`; this extension adds no job, gate, label or larger bound.
Only a complete genuine hosted run supplies the hosted assurance result, and no runtime or performance claim is made here.

The literal top-level result must be `--- PASS: TestAdmissionContinuationLive (`.
The helper checks that prefix as fixed text, not as a regular expression.
A skipped test, an empty selection, a failed baseline or a control with the wrong disagreement cannot print the whole script's final `admission continuation e2e: PASS` line.
Every baseline requires raw exit 0, its own literal top-level `--- PASS` line, all of its existing subcase passes and no skip.
The original live helper runs in its own subshell, so its end mark cannot pass the enclosing proof during a later control.
The whole-script end mark is set only after all five complete reference baselines and all six comparisons for the five fault patches succeed.

The daemon runs through `run`, real workflow construction, migrations, admission, HTTP routes, worker streams and outbox lanes.
The handover setup is `personHandoverRig`; the agents are `stepRecordsRig`'s protocol-speaking claimants.
In the first two steps only the agent-runtime boundary records rather than launches agents.
The five admission readings come from the approved `overrides.admissionSignals` callback to `Admission.UseSignals`, with a recorded reading and a limit for every `signals.Names()` entry.
Production leaves that callback nil; this proof claims no production signal collection.
The names are crossed in the package's own order.

The three steps are:

1. At ceiling 1, A starts, waits for a person and for design approval, waits for child X and a prerequisite, then is sent back from accepting.
   Each return reaches its next actual task while B keeps its unchanged row.
   The inserted slot and the wait-ending Dispatch event's processed mark must have the same PostgreSQL transaction ID.
   Every wait counts zero, and acceptance, retro and merging each count once.
   Each of the five binding signals separately refuses new work with free capacity, and A's returns continue under those readings.
   Removing A's label preserves its started run; B and C have no permission, row, runtime start or queued start before admission permits them.
   C starts only after both A and B end and the signals clear.

2. New starts recover in Dispatch's shared effective rank rather than creation order.
   A three-level parent/child chain and a three-root dependency chain each exceed capacity 1.
   Each newly admitted member receives its planner task; each waiting ancestor returns and each issue reaches done through the person's real Dispatch status write.
   The link-write API refuses a closing dependency cycle with `DEPENDENCY_CYCLE` naming the issue that would wait on itself, and a literal self-link with `BLOCKED_BY_INPUT`.

3. Ordinary Dispatch edits set two real issues to P3 and another to P0.
   A separate ordinary P3 launch consumes the initial burst; the controller itself is unpaced.
   The daemon then queues the three architect launches behind the exhausted burst.
   The existing wave clock releases one real pacer turn at a time, and the next actual Sandbox creation must follow FIFO, including the P0 launch.
   This case uses the idle-wake rig's real `sandbox.New` factory over its Kubernetes API/controller stand-in.
   Production's pod-template builder renders every observed pod, including the controller's.
   The configured `legion` class remains on each pod, with no numeric priority or level label.
   A Sandbox launch returns only once its pod's role launcher has taken the start, and the pacer runs each launch inside its turn.
   So each issue pod's architect runs the idle-wake rig's real `legion launcher` (`idleRigPods`), which starts the rig's role process from this same driver binary.
   That process registers with the daemon and then holds before Envoy (`idleRigPlan.HoldsBeforeEnvoy`), and the step requires each contender's launcher and registration after its turn.
   The controller's pod gets no launcher; its rendered template is read all the same.
   The ordinary message/death exceptions remain covered by `sandbox.TestNoLevelWeightsAWakeOrMarksAPod`; no classifier or manifest logic is copied into the driver.

`ADMISSION_CONTINUATION_EVIDENCE_DIR` keeps the whole-script `transcript.log`, `commands.log`, per-command raw exits and durations in `durations.tsv`, source and program digests, and the five copied patch files with their digests.
The source digest covers an archive of this checkout's tracked working-copy bytes, not a different historical checkout.
The `live/` directory retains the original helper's `transcript.log`, `proof.log`, `daemon.log`, `dispatch.log`, `nats.log` and `continuation.jsonl`.
The JSONL contains Dispatch edits, transition snapshots, runtime requests, actual task text/delivery IDs, their confirmations, return transaction IDs, cycle refusals, and the actual Sandbox objects and rendered pods.
It contains no session transcript or launch credential.
The `baselines/` and `controls/` directories keep each complete driver output, the exact selected producer digests and the reference/runtime JSONL files that the existing fixtures emit.
Each control also keeps its intended fields and the structured disagreements extracted from the real test log, separately from that unmodified log.
The read fault's intended and detected older-request freshness refusals are kept separately in `intended-barrier-refusals.json` and `detected-barrier-refusals.jsonl`.
They are not included in the structured model-disagreement records.
The root keeps `reference-nats.log`, `reference-broker.txt`, the fetched pin details when used, build logs, and each patch's apply/restore logs and before/mutated/restored source digests.
`durations.tsv` records the script's total elapsed seconds on failure as well as success; the workflow's preparation duration is recorded separately.
The script stops and waits for only its owned brokers, releases only its claimed addresses, and removes only its own work directories.
The Go fixtures stop their own daemons, Dispatch, HTTP servers and runtime readers before dropping their scratch databases.

The independent reference surface is:

| Entry | Complete cases | Native surface |
| --- | --- | --- |
| `TestAdmissionReferenceSelectsHighestEligibleFirst` | Both eight-hour boards complete every admitted run. | The synchronous Dispatch-event decoder, handler and commit-hook chain compares ordinary grants against an independent reference. |
| `TestAdmissionReferenceInheritsTransitiveRankAndRemovesIt` | All six-hour `inherited`, `link-removed` and `lender-finished` variants finish. | Real Dispatch rank SQL supplies the synchronous native comparison, without a second daemon consumer or a runtime-launch claim. |
| `TestAdmissionReferenceContinuesStartedRunWithoutNewAdmission` | The full twenty-logical-hour instance completes. | The real in-process daemon, outbox and protocol-speaking recording agents observe committed returns before expected-phase waits. |
| `TestAdmissionReferenceContinuationSurvivesProcessRestart` | The full six-hour current-process instance completes. | The real current executable restarts on the same store with private tmux and new RPC stand-in worker processes. |
| `TestAdmissionReferenceCompletesAcyclicWorkAtFiniteCapacity` | Both parent/child and cross-dependency families complete. | The real daemon consumer and task confirmations compare committed slots against the unchanged simulator. |

These are completed directed instances, not exhaustive searches or induction.
The two continuation entries cover one property, and the hosted proof requires both.

## Independent continuation comparisons

`TestAdmissionReferenceContinuesStartedRunWithoutNewAdmission` and `TestAdmissionReferenceContinuationSurvivesProcessRestart` are untagged, directed completed-instance comparisons against the existing admission simulator.
They are not exhaustive searches or induction.
Each builds one complete reference from raw Dispatch identity facts and prescribed work before starting its daemon.
The native run compares committed slot transitions once after each scripted producer, before waiting for the expected phase or runtime recovery.
All four wait returns also require the slot and processed fact to share a PostgreSQL transaction.

The live comparison has capacity one, three labelled roots, an unlabelled child and an unlabelled prerequisite, over twenty logical hours.
It covers person and design waits, child and prerequisite waits, phase changes, send-back, periodic idle release and operator resume.
Only the actual pod-start gate uses driven time through the existing supervising seam.
Its full post-registration settle runs through the gate's own callbacks and per-generation completion records.
Machine, workflow, database, state, totals-read and periodic idle/outbox clocks remain real.
The RPC agents and runtime release boundary are recording stand-ins, not live model processes or Kubernetes pods.

The restart comparison has capacity one, three labelled roots and one unlabelled prerequisite over six logical hours.
It stops and waits for the current executable, destroys its private tmux server, then starts the same executable on the same store and Dispatch.
Both workers must have new process incarnations and post-restart ready reports.
This is separate from an in-process reboot and from the historical two-build rollout below.
Every started run in both references must finish and return its slot and permit.

The hosted script runs both full comparisons automatically after the ordering and inheritance baselines.
For a separate prepared invocation, run each comparison with the current prebuilt inputs, `LEGION_TEST_PG_DSN` and both private `testnats` URLs configured:

```sh
"$TMPDIR/admission.test" -test.run '^TestAdmissionReferenceContinuesStartedRunWithoutNewAdmission$' -test.count=1 -test.timeout=150s -test.v
"$TMPDIR/admission.test" -test.run '^TestAdmissionReferenceContinuationSurvivesProcessRestart$' -test.count=1 -test.timeout=150s -test.v
```

The restart comparison also accepts `LEGION_E2E_ADMISSION_CURRENT_BIN` and `LEGION_E2E_ADMISSION_OMP_STANDIN` from the current checkout.
Without those inputs it builds each program once, outside the restarted process.
For a separate timed invocation, prebuild them as the commands above show.
`LEGION_E2E_ADMISSION_EVIDENCE_DIR` keeps the reference inputs, committed-transition readings, same-pass returns and runtime evidence.

## Finite-capacity progress

`TestAdmissionReferenceCompletesAcyclicWorkAtFiniteCapacity` compares two completed directed instances against the unchanged simulator.
Each has three P2 runs, capacity one, hourly reference ticks and prescribed finite external completions.
Neither is an exhaustive or inductive result.

- The six-hour parent/child reference has root R, child C and grandchild G.
  Its physical slots are R `[0,1),[4,5)`, C `[1,2),[3,4)` and G `[2,3)`.
  Real parent edits and releases move work down the chain.
  Each ancestor returns in the transaction that processes its last child's completion.

- The four-hour cross-dependency reference has front waiting on middle, and middle waiting on end.
  Their physical slots are end `[0,1)`, middle `[1,2)` and front `[2,3)`.
  Actual cycle and self-link writes are refused, and each refusal leaves the stored graph unchanged.

Both references complete before their daemons start.
The native comparison reads physical rows once after each scripted producer, before an expected phase or task wait.
An ordinary start requires an accepted rank request begun after the producer fence, strict todo-sequence coverage and coherent holder scope.
The rank read set is not a completion ledger: a completed prerequisite can be absent, but a present stale sequence is refused.
Every started run finishes and returns its slot and permit.

The hosted script runs both families automatically as one complete baseline and later as one complete compiled-control entry.
For a separate invocation with the same prebuilt driver and server inputs:

```sh
"$TMPDIR/admission.test" -test.run '^TestAdmissionReferenceCompletesAcyclicWorkAtFiniteCapacity$' -test.count=1 -test.timeout=150s -test.v
```

## Two-build rollout

`TestAnOldAndANewDaemonOverOneDispatch` is untagged.
Only an absent `LEGION_E2E_ADMISSION_OLD_BIN` skips ordinary CI.
When it is supplied, missing or wrong fixture inputs fail rather than skip.
The released executable must report `v27.3.0 commit 1dbd77d96f91ad4ef9db6da8ac056ab708d33354`.
Its contract is read from that executable's `version --contracts` output and passed to the existing RPC stand-in.
Neither release sources nor current production files are overlaid onto it.

```sh
export LEGION_E2E_REPO_ROOT="$PWD"
export LEGION_E2E_ADMISSION_OLD_BIN='<verified legion-v27.3.0 executable>'
export LEGION_E2E_ADMISSION_OMP_STANDIN='<internal/runtime/tmux/testdata/omp-standin.go, built from this head>'
export LEGION_E2E_ADMISSION_DISPATCH_BIN='<prebuilt Dispatch from this head>'
export LEGION_E2E_ADMISSION_CURRENT_BIN='<prebuilt legion from this head>'
export LEGION_TEST_NATS_URL='nats://127.0.0.1:<client-port>'
export LEGION_TEST_NATS_MONITOR_URL='http://127.0.0.1:<monitor-port>'
export LEGION_E2E_ADMISSION_EVIDENCE_DIR="$TMPDIR/rollout-evidence"
mkdir -p "$LEGION_E2E_ADMISSION_EVIDENCE_DIR"
GOMAXPROCS=2 go -C packages/daemon test -p=1 -c -o "$TMPDIR/daemon-proof" ./internal/daemon
timeout 180s "$TMPDIR/daemon-proof" -test.count=1 -test.v -test.timeout=170s \
  -test.run '^TestAnOldAndANewDaemonOverOneDispatch$'
```

The later-project legacy cutover has a separate admission-package check:

```sh
GOMAXPROCS=2 go -C packages/daemon test -p=1 -count=1 -v -timeout=170s \
  ./internal/admit -run '^TestRunsInFlightAtTheReleaseContinue$'
```

`LEGION_TEST_PG_DSN` remains required and is the only database input.
Both NATS variables are needed by the ordinary `testnats` pool; the separate two-build invocation must supply them itself.
The old process launcher is shared with the delivery-rank proof.
It uses an isolated tmux server, fixture repository and loopback GitHub TLS server, never GitHub itself.
The config-retirement path also needs Bun and this checkout's installed `node_modules`; it runs the current tool's TypeScript source without building a bundle.
The two projects share one real Dispatch but have separate daemon databases.

Under `gates: {design: off}` each root still waits for its architect to register its design gate, which then opens at once.
The stand-in does that for a root architect whose issue the file `LEGION_STANDIN_GATE_ARTIFACTS` names, in its first turn, through the daemon's own `/legion/v1/grants` and `/legion/v1/gates/register` routes with its own registration's session and secret.
The launcher (`releasedDaemon.registerGateDocument`) fills that file before each root is handed over, for both the released executable and the current one, and empties it once every root of the released executable has registered, so a relaunched architect registers nothing.
So the stand-in must be built from this head; an older build registers no gate and the old project's planner never starts.

The old executable writes a slot holder and a run released for a prerequisite wait.
At a full ceiling, an ordinary P0 edit starts another run under its old bypass.
The new project refuses the same extra start.
The current daemon then boots on the old database and performs its own migration and first admission pass.
Both old holders and the released waiter receive permits and actual next planner tasks; the waiter returns above the ceiling when its real prerequisite finishes.
The test executes the exact commented project rollback from `20261208082032_run_permit.up.sql`.
It compares every table and column the old schema could read before and after that rollback, including identities, payloads, retries and leases.
Then the actual old executable boots and reads the preserved issues and holders.
The new project's real idle tick, release outbox, workspace check and runtime release boundary run before a real claim-resume request and a daemon restart; its permission and counted row survive them.

A third isolated project boots the current executable through the real YAML loader with `admission_p0_bound: 0`.
The same file must pass `legion config check`, and both the check and the serving daemon's boot log must warn that the key changes nothing.
P0 still waits at the full ceiling and starts below it despite that retired zero bound.
All four retired routes must return the standard 404 and write no setting, outbox row or fact.
The actual `createLegionTool` and daemon client first read that reachable daemon successfully.
Both removed operations must then be absent from the live schema and client, return the standard unavailable-operation error, mint no grant and make no HTTP request.

The literal required prefixes are:

```text
--- PASS: TestRunsInFlightAtTheReleaseContinue (
--- PASS: TestAnOldAndANewDaemonOverOneDispatch (
```

`rollout.jsonl` records the old version, actual old task confirmations, old/new state readings, upgrade tasks, the preserved old-reader rows, the old build's rollback reading, and restart/idle-release evidence.
`old-daemon.log` records both boots of the released executable.
`current-config-daemon.log` records the real current executable's legacy-file boot.
The rollout trace also keeps the actual tool refusals and the legacy-file P0 observations.

## Scratch-only negative controls

The hosted script applies the five checked-in production-only patches independently to one owned scratch source copy, after every complete baseline passes.
It restores and checks the exact source bytes after each control, never patching a human checkout.
The comparisons, simulator, test source and expected results are unchanged.
Every control needs raw test exit 1, its literal top-level `--- FAIL` line and bare final `FAIL`, exactly the intended structured `admissionReferenceFixture.fail` records, and passes from every unaffected variant.
The SQL read fault also requires exactly one separate older-request freshness refusal from `lender-finished`.
Neither transitive-rank control accepts duplicate or malformed test outcomes, a missing required failure or pass, or any unrelated source diagnostic.
A generic nonzero, setup or SQL failure, panic, timeout, skip, empty selection or unrelated failing comparison is not detection.
No expected-phase wait or retry supplies a control result.

| Automated patch | Rebuilt producer actually used | Required outcomes |
| --- | --- | --- |
| `reverse-shared-rank.patch` | Rebuild the daemon driver that executes `record.OrderLine` in both full ordering boards. | Require family `admission-highest-eligible-first`, kind `ordinary-grant-order`, state `2` and action `free-initial-capacity`, with `occupant,p3` versus `occupant,p0` on `reverse-filing-order` and `occupant,p1` versus `occupant,p0` on `middle-filed-first`. |
| `drop-transitive-rank-read.patch` | Rebuild only `packages/envoy/cmd/dispatch` from the mutated `deliveryrank/load.go` SQL and pass that executable to the unchanged baseline driver and current program. | Require the `inherited` variant of family `admission-transitive-rank`, kind `ordinary-grant-order`, state `3` and action `free-initial-capacity`, with expected `occupant,prerequisite` versus actual `occupant,rival` and distinct native issue IDs; separately require the exact older-request freshness refusal from `lender-finished` and an explicit PASS of `link-removed`. |
| `drop-transitive-rank-propagation.patch` | Rebuild only `packages/envoy/cmd/dispatch` after changing `Highest(effective, lender.effective)` to `Highest(effective, lender.base)` in `deliveryrank/resolve.go`, retaining recursive resolution and all closure/read-set code, and use the unchanged baseline driver and current program. | Require the same exact `inherited` rank disagreement as the read fault, with explicit PASSES of both `link-removed` and `lender-finished` and no freshness refusal. |
| `require-free-slot-for-continuation.patch` | Rebuild the driver for the full live continuation and rebuild `legion` for the full restart comparison, which reuses the unchanged driver. | Require family `admission-continuation`, kind `holder-transition` and state `2`, at `answer-person-ask` for live and `finish-prerequisite-after-restart` for restart, with expected `took one of the cap's slots` versus actual `neither took a slot nor gave one back`. |
| `parent-holds-child-capacity.patch` | Rebuild the driver that executes the mutated `record.HoldersOf` and run the complete two-family progress entry. | Require family `admission-bounded-progress`, kind `holder-transition`, state `1` and action `release-first-child`, with expected `took one of the cap's slots` versus actual `neither took a slot nor gave one back`. |

The SQL read fault omits transitive dependents from the rank read set.
Finishing an omitted dependent does not invalidate the existing decision, so `lender-finished` reaches the older-request branch of the fresh-rank barrier before a model comparison.
Only that exact subtest's `admission_reference_inheritance_test.go:118` diagnostic is accepted: `observe the completed fact/rank barrier: no fresh valid rank read after the scripted fact: {Decision:0x… Unread:<nil>}`, with a nonzero hexadecimal decision pointer.
The nonnil decision and nil unread state identify the older-request branch; a missing decision, unread state or any other barrier error is rejected.
This refusal is required in addition to the inherited rank disagreement, not instead of it, and earns no model-agreement credit.
The propagation fault retains the full read set and must pass both removal variants without a barrier refusal.
Each fault has its own apply, build, run and restore logs, program digests and before/mutated/restored source digests.

A complete prepared run can establish the baseline and fault-control behavior, but not the genuine hosted result or its timing.
The unchanged 25-minute hosted bound covers the whole job, including program preparation and every compiled control, not only the `Run the proof` step.

The additional independent controls below remain separate from those automated comparisons.
Restore each manual fault on a scratch copy, rebuild only its affected producer, and run the same named check.
Do not add a production fault flag.
The admission package's lower-level named tests remain independent checks; the real-daemon scenario adds the runtime and producer assertions below.

| Fault | Minimal production edit sites | Assertion that must fail |
| --- | --- | --- |
| Require free capacity for a started return | Apply `packages/daemon/internal/daemon/testdata/admission/require-free-slot-for-continuation.patch` to cap `restoreContinuations` and the `capHold` continuation branch without blocking an entry that already holds its row. | After the full passing baseline, require an immediate `holder-transition` failure at `answer-person-ask` in the live comparison and `finish-prerequisite-after-restart` in the restart comparison, with expected `took one of the cap's slots` and actual `neither took a slot nor gave one back`; a timeout or expected-phase wait is not detection. |
| Offer A to signals | In `restoreContinuations`, read `a.gateFor(ctx, tx, signals.PassEvent)` and skip a run when `gate.bySignals` and `facts.Rule.SignalsLet(signals.PassEvent, gate.snapshot, 0, a.cap) != signals.Starts`; in `capHold`'s `record.Continues` branch, return `record.PassedSignal` under the same `SignalsLet(gate.kind, gate.snapshot, 0, a.cap)` test, using holder count 0 to isolate signal eligibility from capacity. | With Idle binding, A's actual ask answer leaves it `awaiting_person`; `waitPhaseOf(A, admitted)` fails. |
| Admit B at a full ceiling | In `capHold`, set `capped := 0` in place of `facts.Rule.CapCounted(held)`, so a new run ignores counted holders while signals are still read. | The first holder snapshot, `A fills the ceiling`, reports all three roots active at ceiling 1. |
| Admit B under a binding signal | In `capHold`, skip the `gate.bySignals` switch (`if false && gate.bySignals`), keeping the counted-holder cap check. | B takes the row A released for its person wait while Idle binds; the `a person wait reserves nothing` snapshot fails. |
| Count a waiting parent | Apply `packages/daemon/internal/daemon/testdata/admission/parent-holds-child-capacity.patch` to count an `AwaitingChildren` parent without a physical row in `record.HoldersOf`. | After the complete two-family baseline, require an immediate `holder-transition` failure at state 1, `release-first-child`, with expected `took one of the cap's slots` and actual `neither took a slot nor gave one back`; a timeout or expected-phase wait is not detection. |
| Release acceptance, retro or merging capacity | Remove that phase from `record/slot_rule.go:MainRule.KeepsSlotIn`. | The scenario's exact active-set snapshot for that phase fails: the still-runnable run must count once. |
| Keep a permit on backlog or a new generation | Restore the old permit in `record.Postgres.PutIssue` where the workflow-leave/generation write clears its columns. | `TestEndsOfARunEndItsPermit`; the script's done-run assertion also rejects a live permit after a run ends. |
| P0 outside-capacity start | Add a P0-only no-hold return in `capHold`, before the ordinary count/signal check. | The new daemon's ordinary P0 edit produces a forbidden start in the untagged rollout test. |
| Retired route answers success | Register any retired `project/p0-bound` or `/clear` handler as a successful route in `api/server.go`. | The real-process rollout and `TestRetiredP0BoundOperationsAreNotFound` reject the success even if it writes nothing. |
| Refuse the legacy config key or activate its bound | Move `admission_p0_bound` from `config/config.go:warnedKeys` to refused keys, or restore its descriptor and old admission use. | The real current executable fails config check/boot, omits its warning, starts P0 at a full ceiling or holds it below the ceiling under the retired zero bound. |
| Restore a retired tool operation | Put `set_p0_bound` or `clear_p0_bound` back in `pi-legion/src/tools.ts:OPERATIONS` or its schema. | The current tool's live-schema/unavailable-operation assertions fail; the successful real-daemon read runs first. |
| P0-weighted wake | In `daemon/outbox.go:(*outbox).supervise`'s `supervise.StateQueued` branch, when a wake pacer is configured and the actual `issue.Priority == record.P0`, join `wakepace.First` and pass that `Place` on `supervise.RequestSpawn` without forging a wake kind or message marking. | `level-weighted wake jump`: the actual P0 Sandbox is created before the older P3 one, while the controller's class and path stay unchanged. |
| P0-only high-class issue pod | In `packages/daemon/internal/runtime/sandbox/relaunch.go`, right after `template := r.podTemplate(l)` and before patching `/spec/podTemplate`, for `issuePod` query `select coalesce(priority = 0, false) from issues where key = $1` on `r.store.(*store.Store).Pool()` with `spec.Issue` and set `template.Metadata.Labels["legion.dev/gateway-class"] = "high"` when true, leaving controller pods and the Kubernetes scheduling class unchanged. | The P0-vs-P3 gateway-class mismatch on the Sandbox template and rendered pod fails: the P0 issue's `legion.dev/gateway-class` mark differs from the P3 baseline. |
| Omit legacy bootstrap | Omit the permit fill in `20261208082032_run_permit.up.sql` and the equivalent grant in `record/run_permit.go:CutOverRunPermits`; leaving either grant intact is not omission. | The actual old writer's released waiter lacks a permit/return task in the rollout test; `TestRunsInFlightAtTheReleaseContinue` also covers a later project's first pass. |
| Drop an old-reader row on rollback | Add a delete from `slots`, `issues`, `phases`, `claims` or `outbox` to the migration's documented project rollback. | The all-old-columns/all-old-tables equality assertion fails before the actual old boot. |
| Accept the dependency cycle | In Dispatch's `api/issue_parent.go:writeBlockedBy`, pass `from[:0]` to the real `assertNoWaitPath` traversal, keeping the link writes and literal self-link refusal (`BLOCKED_BY_INPUT`); rebuild the Dispatch input, not just the driver. | The real cycle-closing link write returns 200 and commits the `blocked_by` edge; `real dependency-cycle refusal` fails. |
| Publish rank before continuation promotion | Restore the pre-promotion `needRank` calls in `admit.go:promoteHolds` and omit the final-snapshot call, or omit `SettleFact`'s replacement after settlement writes. | The approved-root/children-first named regressions and real scenario fail when the validated answer no longer covers the committed line, with every stale-answer rejection kept in `rank.go:applyRankRead`. |
