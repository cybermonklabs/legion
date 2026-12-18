# admission-continuation.sh

- `admission-continuation.sh`

  Started runs return at a full ceiling without readmission, while every configured signal and the ceiling hold new runs.
  The proof uses the real daemon, scratch Dispatch HTTP writes, PostgreSQL and JetStream.
  It records actual agent-runtime requests, task deliveries and committed transitions, and uses the real Sandbox runtime to inspect pod priority metadata after ordinary P0/P3 edits.
  No model, Docker, cluster or deployed service.

  See [admission-continuation.sh](#admission-continuationsh).

Build each program separately before the timed run.
The driver accepts prebuilt inputs and never builds Dispatch or an agent fixture inside a test.

```sh
export LEGION_E2E_ADMISSION_DISPATCH_BIN="$TMPDIR/dispatch"
GOMAXPROCS=2 go -C packages/envoy build -p=1 -o "$LEGION_E2E_ADMISSION_DISPATCH_BIN" ./cmd/dispatch
GOMAXPROCS=2 go -C packages/daemon test -p=1 -c -o "$TMPDIR/admission.test" ./internal/daemon
LEGION_TEST_PG_DSN='<loopback PostgreSQL with pgvector and pg_textsearch>' \
  LEGION_E2E_NATS_BIN='<prebuilt nats-server>' \
  ADMISSION_CONTINUATION_DRIVER="$TMPDIR/admission.test" \
  ADMISSION_CONTINUATION_EVIDENCE_DIR="$TMPDIR/admission-evidence" \
  bash scripts/e2e/admission-continuation.sh
```

`TestAdmissionContinuationLive` is untagged and works with either the explicit untagged driver above or the helper's default `-tags e2e` driver.
The delivery-rank driver requires that tag.

In a shared issue pod, a build that takes over 180 seconds runs outside the pod.
Run the builds and proofs one at a time.
The script checks the PostgreSQL address with `lib/live-daemon-proof.sh`, starts its own JetStream server on a kernel-assigned port, and uses that helper's normal 20-minute deadline.
`ADMISSION_CONTINUATION_TIMEOUT` changes that deadline.
Without `ADMISSION_CONTINUATION_DRIVER` the helper builds the driver once before running it.
`LEGION_E2E_ADMISSION_DISPATCH_BIN` is required.
Hosted CI's `e2e.yaml` proof job builds this executable from the job's own checkout before it runs the script.
The proof passes it to `scratchDispatchOptions.binary`.
All proof inputs use the `LEGION_E2E_` prefix so `fixtureenv.Guard` keeps them without restoring the pod's environment.
For a prepared 180-second outer bound, set `ADMISSION_CONTINUATION_TIMEOUT=170s` and run the script under `timeout 180s`.

The literal top-level result must be `--- PASS: TestAdmissionContinuationLive (`.
The helper checks that prefix as fixed text, not as a regular expression.
A skipped test or an empty selection cannot print the script's final `admission continuation e2e: PASS` line.

The daemon runs through `run`, real workflow construction, migrations, admission, HTTP routes, worker streams and outbox lanes.
The handover setup is `personHandoverRig`; the agents are `stepRecordsRig`'s protocol-speaking claimants.
In the first two steps only the agent-runtime boundary records rather than launches agents.
The five admission readings come from the approved `overrides.admissionSignals` proof hook, with a recorded reading and a limit for every `signals.Names()` entry.
The daemon registers a concrete transaction-aware `Admission.UseSignals` callback that forwards only the pass time to this private hook.
The hook receives no context, transaction or other SQL-capable object.
Production leaves that hook nil; this proof claims no production signal collection.
The names are crossed in the package's own order.

The three steps are:

1. At ceiling 1, A starts, waits for a person and for design approval, waits for child X and a prerequisite, then is sent back from accepting.
   Each return reaches its next actual task while B keeps its unchanged row.
   The inserted slot and the wait-ending Dispatch event's processed mark must have the same PostgreSQL transaction ID.
   Every wait counts zero, and acceptance, retro and merging each count once.
   Each count is read after the step's own phase or applied Dispatch fact, once owed admission passes and a current delivery-rank decision settle, never by waiting for the expected holders, so a transient row retained from the preceding phase fails the count itself.
   Each of the five binding signals separately refuses new work with free capacity, and A's returns continue under those readings.
   Removing A's label preserves its started run; B and C have no permission, row, runtime start or queued start before admission permits them.
   Each check that a new run has not started reads only once the daemon has paid every admission pass owed for the facts it applied before the check and a current delivery-rank decision covers the line, so a start that the owed pass or the rank read's pass makes fails the check.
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

`ADMISSION_CONTINUATION_EVIDENCE_DIR` keeps `transcript.log`, `proof.log`, `daemon.log`, `dispatch.log`, `nats.log` and `continuation.jsonl`.
The JSONL contains Dispatch edits, transition snapshots, runtime requests, actual task text/delivery IDs, their confirmations, return transaction IDs, cycle refusals, and the actual Sandbox objects and rendered pods.
It contains no session transcript or launch credential.
The script removes the broker store and driver work directory after stopping its broker; the Go fixtures stop their own daemons, Dispatch, HTTP servers and runtime readers before dropping their scratch databases.

## Two-build rollout

`TestAnOldAndANewDaemonOverOneDispatch` is untagged.
Only an absent `LEGION_E2E_ADMISSION_OLD_BIN` skips ordinary CI.
When it is supplied, missing or wrong fixture inputs fail rather than skip.
The released executable must report `v28.4.0 commit fd466c8eb29549598b0eaa4e26aba8b8429543ab`.
It is `legion-v28.4.0`, whose `legion-linux-amd64.tar.gz` has the digest `sha256:b693f1eecbed69be23980052bf1c1e39bbabf9656fd583a9ab512cc9c0513e2f`: the newest release that is an ancestor of this head, read again after every merge of `main` and before every push.
Before this build migrates the old store, the test reads the versions the release applied from `schema_version`.
Its documented rollback then runs the way back in the header of every migration this head applied beyond them, newest first, as a real rollback from this head to that release does.
A migration whose header says it carries no way back stays in place.
At `legion-v28.4.0` the rollback runs this change's `20261208082032_run_permit` way back, and `rollout.jsonl` records it as `documented-rollback`.
Its contract is read from that executable's `version --contracts` output and passed to the existing RPC stand-in.
Neither release sources nor current production files are overlaid onto it.

```sh
export LEGION_E2E_REPO_ROOT="$PWD"
export LEGION_E2E_ADMISSION_OLD_BIN='<verified legion-v28.4.0 executable>'
export LEGION_E2E_ADMISSION_OMP_STANDIN='<internal/runtime/tmux/testdata/omp-standin.go, built from this head>'
export LEGION_E2E_ADMISSION_DISPATCH_BIN='<prebuilt Dispatch from this head>'
export LEGION_E2E_ADMISSION_CURRENT_BIN='<prebuilt legion from this head>'
export LEGION_TEST_NATS_URL='nats://127.0.0.1:<client-port>'
export LEGION_TEST_NATS_MONITOR_URL='http://127.0.0.1:<monitor-port>'
export LEGION_E2E_ADMISSION_EVIDENCE_DIR="$TMPDIR/rollout-evidence"
mkdir -p "$LEGION_E2E_ADMISSION_EVIDENCE_DIR"
GOMAXPROCS=2 go -C packages/daemon test -p=1 -c -o "$TMPDIR/daemon-proof" ./internal/daemon
timeout 310s "$TMPDIR/daemon-proof" -test.count=1 -test.v -test.timeout=300s \
  -test.run '^TestAnOldAndANewDaemonOverOneDispatch$'
```

The test runs for about two and a half minutes.
A 300-second deadline is about twice that, so a slower machine does not end a passing run.
Its state waits (`settled`) give up 30 seconds before that deadline (`testwait.Remaining`), while each `admissionWait` gives up after its own 90 seconds.

The later-project legacy cutover has a separate admission-package check:

```sh
GOMAXPROCS=2 go -C packages/daemon test -p=1 -count=1 -v -timeout=170s \
  ./internal/admit -run '^TestRunsInFlightAtTheReleaseContinue$'
```

`LEGION_TEST_PG_DSN` remains required and is the only database input.
Both NATS variables are needed by the ordinary `testnats` pool; they do not select the broker the script starts.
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
That check, and each later check that the new project's P0 issue has not started, reads only once the daemon has paid every admission pass owed for the facts it applied before the check and a current delivery-rank decision covers the line.
The current daemon then boots on the old database and performs its own migration and first admission pass.
Before the count that follows this boot, and before the permit check and the count that follow the later restart, the test waits until the daemon has applied that boot's own fact (`intake.DaemonBooted`), whose admission pass runs after the boot's readiness.
Both old holders and the released waiter receive permits and actual next planner tasks; the waiter returns above the ceiling when its real prerequisite finishes.
The test executes that documented rollback, the commented way back of each migration the release lacks, `20261208082032_run_permit.up.sql`'s among them.
It compares every table and column the old schema could read before and after the rollback, including identities, payloads, retries and leases.
Of `schema_version` it compares the versions the release applied: those are the rows the old release wrote.
A migration's whole way back deletes its own version row, as a real rollback does, while `20261208082032_run_permit`'s per-project way back keeps its row for the other projects.
A failure names each table whose rows the rollback changed.
Then the actual old executable boots and reads the preserved issues and holders.
The new project's real idle tick, release outbox, workspace check and runtime release boundary run before a real claim-resume request and a daemon restart; its permission and counted row survive them.

A third isolated project boots the current executable through the real YAML loader with `admission_p0_bound: 0`.
The same file must pass `legion config check`, and both the check and the serving daemon's boot log must warn that the key changes nothing.
After an ordinary P0 edit at the full ceiling, the step waits until the project's committed delivery rank state is current, has read that edit and lists the P0 issue as waiting.
Dispatch's answer and the admission pass that judges the line against it commit in one transaction, so that pass has committed by then.
P0 must then hold no slot and no run permit, and no `admission: slot taken` line the daemon logged since the edit may name it.
A grant is logged only once its transaction commits, so each such line is a grant that committed.
The wait ends on that rank state only where the pass left P0 waiting, since a pass that grants P0 a slot leaves no current decision that lists it waiting.
After such a grant the wait runs on until the grant's line is logged, and the assertion then names that line.
P0 still starts below the ceiling despite that retired zero bound.
Every `admission: slot taken` line logged since the edit must then show `slots` at most `cap`, and one of them must name P0; the rollout trace keeps those lines.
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

Restore each fault on a scratch copy, rebuild only the affected program/driver, and run the same named check.
Do not add a production fault flag.
A compile error, a skip or an empty selection is not a control result.
The admission package's lower-level named tests remain part of the check; the real-daemon scenario adds the runtime and producer assertions below.

| Fault | Minimal production edit sites | Assertion that must fail |
| --- | --- | --- |
| Require free capacity for A's return | In `admit/continuation.go:restoreContinuations`, skip a run once `a.cap > 0 && count >= a.cap`; in `admit/admit.go:capHold`'s `record.Continues` branch, return `record.PassedCap` when `facts.Rule.CapCounted(held) >= a.cap`, preserving the signal bypass. | After A's actual ask answer, `waitPhaseOf(A, admitted)` fails: A stays `awaiting_person` instead of returning beside B at the full ceiling. |
| Offer A to signals | In `restoreContinuations`, read `a.gateFor(ctx, tx, signals.PassEvent)` and skip a run when `gate.bySignals` and `facts.Rule.SignalsLet(signals.PassEvent, gate.snapshot, 0, a.cap) != signals.Starts`; in `capHold`'s `record.Continues` branch, return `record.PassedSignal` under the same `SignalsLet(gate.kind, gate.snapshot, 0, a.cap)` test, using holder count 0 to isolate signal eligibility from capacity. | With Idle binding, A's actual ask answer leaves it `awaiting_person`; `waitPhaseOf(A, admitted)` fails. |
| Admit B at a full ceiling | In `capHold`, set `capped := 0` in place of `facts.Rule.CapCounted(held)`, so a new run ignores counted holders while signals are still read. | The `A fills the ceiling` step fails: its holder snapshot reports all three roots active at ceiling 1, or, where the extra start lands after that snapshot reads, the forbidden-start check that follows it names B or C started. |
| Admit B under a binding signal | In `capHold`, skip the `gate.bySignals` switch (`if false && gate.bySignals`), keeping the counted-holder cap check. | B takes the row A released for its person wait while Idle binds; the `a person wait reserves nothing` snapshot fails. |
| Count a waiting parent | In `record/slot_rule.go:HoldersOf`, add each `phase.AwaitingChildren` issue to `held.Count` without retaining a physical row. | At capacity 1 the child stays queued with no active row; the `child takes its parent's released capacity` snapshot fails. |
| Release acceptance, retro or merging capacity | Remove that phase from `record/slot_rule.go:MainRule.KeepsSlotIn`. | The scenario's exact active-set snapshot for that phase fails: the still-runnable run must count once. |
| Keep a permit on backlog or a new generation | Restore the old permit in `record.Postgres.PutIssue` where the workflow-leave/generation write clears its columns. | `TestEndsOfARunEndItsPermit`; the script's done-run assertion also rejects a live permit after a run ends. |
| P0 outside-capacity start | Add a P0-only no-hold return in `capHold`, before the ordinary count/signal check. | Built into the driver, the fault fails the cross-project forbidden-start assertion on the new project's ordinary P0 edit in the untagged rollout test; built into the current `legion` executable alone, it fails the legacy-config step's no-grant-at-the-full-ceiling assertion, which names P0's `admission: slot taken` line. |
| Retired route answers success | Register any retired `project/p0-bound` or `/clear` handler as a successful route in `api/server.go`. | The real-process rollout and `TestRetiredP0BoundOperationsAreNotFound` reject the success even if it writes nothing. |
| Refuse the legacy config key or activate its bound | Move `admission_p0_bound` from `config/config.go:warnedKeys` to refused keys, or restore its descriptor and old admission use. | The real current executable fails config check/boot, omits its warning, starts P0 at a full ceiling or holds it below the ceiling under the retired zero bound. |
| Restore a retired tool operation | Put `set_p0_bound` or `clear_p0_bound` back in `pi-legion/src/tools.ts:OPERATIONS` or its schema. | The current tool's live-schema/unavailable-operation assertions fail; the successful real-daemon read runs first. |
| P0-weighted wake | In `daemon/outbox.go:(*outbox).supervise`'s `supervise.StateQueued` branch, when a wake pacer is configured and the actual `issue.Priority == record.P0`, join `wakepace.First` and pass that `Place` on `supervise.RequestSpawn` without forging a wake kind or message marking. | `level-weighted wake jump`: the actual P0 Sandbox is created before the older P3 one, while the controller's class and path stay unchanged. |
| P0-only high-class issue pod | In `packages/daemon/internal/runtime/sandbox/relaunch.go`, right after `template := r.podTemplate(l)` and before patching `/spec/podTemplate`, for `issuePod` query `select coalesce(priority = 0, false) from issues where key = $1` on `r.store.(*store.Store).Pool()` with `spec.Issue` and set `template.Metadata.Labels["legion.dev/gateway-class"] = "high"` when true, leaving controller pods and the Kubernetes scheduling class unchanged. | The P0-vs-P3 gateway-class mismatch on the Sandbox template and rendered pod fails: the P0 issue's `legion.dev/gateway-class` mark differs from the P3 baseline. |
| Omit legacy bootstrap | Omit the permit fill in `20261208082032_run_permit.up.sql` and the equivalent grant in `record/run_permit.go:CutOverRunPermits`; leaving either grant intact is not omission. | The actual old writer's released waiter lacks a permit/return task in the rollout test; `TestRunsInFlightAtTheReleaseContinue` also covers a later project's first pass. |
| Drop an old-reader row on rollback | Add a delete from `slots`, `issues`, `phases`, `claims` or `outbox` to `20261208082032_run_permit.up.sql`'s documented project rollback. | The old-reader equality assertion fails before the actual old boot and names that table. |
| Accept the dependency cycle | In Dispatch's `api/issue_parent.go:writeBlockedBy`, pass `from[:0]` to the real `assertNoWaitPath` traversal, keeping the link writes and literal self-link refusal (`BLOCKED_BY_INPUT`); rebuild the Dispatch input, not just the driver. | The real cycle-closing link write returns 200 and commits the `blocked_by` edge; `real dependency-cycle refusal` fails. |
| Publish rank before continuation promotion | Restore the pre-promotion `needRank` calls in `admit.go:promoteHolds` and omit the final-snapshot call, or omit `SettleFact`'s replacement after settlement writes. | The approved-root/children-first named regressions and real scenario fail when the validated answer no longer covers the committed line, with every stale-answer rejection kept in `rank.go:applyRankRead`. |
