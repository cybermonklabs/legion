# Dispatch engine contract proofs

Run one case against a scratch Dispatch, the pinned Envoy listener and a new NATS server.
The proof does not start the daemon, an agent or a model.
Use `dispatch/<case>` on the [engine case runner](engine-cases.md).

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  scripts/e2e/engine-cases.sh dispatch/tap-control
```

Use a loopback test PostgreSQL with the Dispatch extensions described in the [live rig guide](../../../packages/daemon/internal/daemon/RIG.md#the-inputs).
The script builds the listener, the test driver and the tap from their respective sources.
To use prebuilt inputs, set `LIVE_RIG_PREBUILT` to a directory containing `envoy-listener`, `grants.json`, `driver` and `engine-tap`.
Set `LEGION_E2E_NATS_BIN` to use an installed NATS server instead of building the pinned binary.
Set `ENGINE_CONTRACT_EVIDENCE_DIR` to keep output in a directory you choose, or use the fresh directory printed in the verdict.

### `tap-control`

The tap records a valid engine report and an issue report.
It exits 1 on the extra `evidence` field inside an engine report or a nonempty `payload_summary` on its transport envelope.

### `hold-control`

An issue update holds its events and the issue's later comment for 10 seconds.
After restart, the held event precedes the later event on both issue subjects.
A restart with the gate unset publishes another update even though the hold setting is present.

### `tokens`

Dispatch distinguishes a personal token, the project's daemon token and two separate session tokens.
It refuses an invalid token.

### `runtime-token`

Dispatch accepts the runtime credential for a work-record read.
The case prints `SKIP` with a reason if the build does not serve the route.

### `obligations`

A person's answer and its obligation commit together. A failed obligation write leaves the question open.
When a person answers on a parked issue, Dispatch records the answer without changing its status.

### `workflow-handover`

The API part of `v-workflow-handover`.
A receiving architect moves two workflows under its own issue with `PATCH /api/v2/issues/{key}`.
The receiving issue names its own repository and priority.

The first workflow ran on its own, and its manager released its claim before the move.
It has a done task with a credited report, a branch, commits and a pull request, a task whose step failed to start, a task with no request, a failed verdict on a check, and an open question.
Its move transfers no custody, so the receiving architect claims it after the move.

The second workflow is a child that inherits its priority and the project's default repository.
It has a live manager, and its worker runs the current step.
The receiving architect's move of it is refused, and nothing changes, until its manager acknowledges the handover.
The move then transfers custody.

Dispatch restarts after the acknowledgement and again after both custody changes commit.
Then the case checks the following:

- Each work record keeps its epochs, plan, document version, tasks, steps, requests, attempts, sessions and reports. Only its custodian and architect kind change.
- Each old manager can no longer read the record. The receiving architect can.
- The receiving issue holds no copied task.
- Each workflow keeps its spec, its effective repository and its priority. The first also keeps its title and labels, its open question and its one failed verdict. Transfer records no pass.
- Each old manager's late plan or acceptance is refused with `not_custodian` and changes nothing.
- The current worker's report is credited on time to its own request and attempt.

The case does not run a worker process and does not push a branch.
The single-node case `architect-a2-e4` ([engine cases](engine-cases.md)) shows the original worker's completion and the retained remote branch.
The case does not register the managers with Envoy, so it does not check a claim taken from a gone holder through `PUT /claim`.

### `partial-work-claim`

The API part of `v-partial-work-claim`.
The case uses one composition: a parent issue whose architect is the contributor, and a child source issue with its own manager.

- The source manager's worker runs the source task `continuing`.
- The contributor's plan needs the source task `original` and claims it. The source manager can still start its unrelated task `followup`.
- The contributor's plan for the source issue is refused with `not_custodian`, and the source record does not change.
- The contributor's claim of the source task `race` runs at the same time as the source manager's own start of it. Only one execution results, and the losing request names the holder and changes nothing.
- The contributor executes and reviews `original` from the parent's record. With the claim removed, the worker's report is refused and changes nothing. With the claim restored, the report is credited.
- The source record keeps both reports with their authors, the tested commit and the reviewer's attestation. The source plan does not change, and the parent's record holds only its own tasks.
- The source manager marks `original` done. The contributor's `dependent` task needs it, and the dependent's runtime handle gives both reports as inputs.
- The source worker's own report is credited to it. The source stays open with its remaining tasks.
- The project gates `spec` approval. A second child source waits for that approval, and a third source of another project sits under the same parent.
  - A plan that needs the other project's task is refused with `unresolved_need`.
  - With only the parent's spec approved, the gated source's task is refused with `source_approval_pending`, and the other project's task is refused with `writer_not_permitted`.
  - With both sources approved, only the gated source's task starts.

The case removes and restores the claim directly in the database, as the API tests in `work_decisions_test.go` do.
It does not check the independent-attestation rule.

`PASS` and `SKIP` both exit 0.
The combined runner reads the verdict line to tell them apart.

The tap uses a NATS user that can subscribe to `notifications.dispatch.>` but cannot publish.
The verdict names the evidence directory.
The two tap cases keep `proof.log` and `tap.jsonl` there.
Each line in `tap.jsonl` records `subject`, `event_id`, `event_seq`, `type`, sorted `payload_keys` and `payload`.
For wrapped engine events, the tap also records sorted `envelope_keys`.
The wrapper-leak control keeps its separate capture in `tap-wrapper.jsonl`.
For events from before the typed feed, `event_seq` is the event's legacy sequence on its issue, document or project.
Do not compare those sequences across owners.

One issue write can produce a status, label and parent fact with the same issue `revision`.
Each fact has a distinct `event_seq` in its project.
NATS can deliver these facts out of sequence; replay with `GET /api/v2/engine/events` reads them in `event_seq` order.

Use `engine-tap -check` to check traffic on `notifications.dispatch.engine.>` against the matching `<type>.engine` definition in `packages/contracts/schemas/engine-events.schema.json`.
The tap also checks that the subject matches the event's project and issue and that the wrapper carries no content outside the transport fields.
The issue and project subjects can carry fields that the engine must not receive, so the tap records those envelopes without applying the engine schema to them.

The Dispatch test settings apply only with `DISPATCH_TEST_HOOKS=1`:

Set `DISPATCH_TEST_HOLD_PUBLISH_TYPES` to a comma-separated list of event types.
An unpublished held row also holds its owner's pending publications until Dispatch restarts without the setting.

Set `DISPATCH_TEST_LOSE_ANSWER_KINDS` to a comma-separated list of request kinds.
For each listed kind, the engine request ledger can close the HTTP connection after committing the first new request but before returning its answer.
A retry of the stored answer does not consume the hook.

For a new Dispatch-only case, register it with `registerEngineContractCase` in its own `rig_engine_<case>_live_test.go` file.
Start the parts with `startEngineContract`; use `startDispatch` before making an HTTP request and `startTap` before publishing an event the proof will read.
The engine case runner forwards each Dispatch case name to that registry.

## Controls

A control copies the working-tree files named by `scripts/e2e/controls/engine-contract/<control>.patch`.
It applies the patch with `patch --batch --forward --fuzz=0 -p1` and builds scratch Dispatch with Go's source overlay.
The control passes only when the case fails with the control's assertion in `run/proof.log`.
If the case passes, or fails before that assertion, the control fails.

```sh
scripts/e2e/engine-cases/dispatch/engine-contract.sh workflow-handover --control discard-work-record
```

| Case | Control | Mutation | Assertion that must fail |
| --- | --- | --- | --- |
| `workflow-handover` | `discard-work-record` | A takeover deletes the issue's work record, tasks, requests, reports and session facts. | `handover discarded the original work record` |
| | `ignore-management-fence` | Decisions and delivery sets skip the custodian check. | `old manager's late command acted after handover` |
| | `move-without-acknowledgement` | A takeover of a claimed issue needs no acknowledgement. | `a live claim moved without an acknowledged handover` |
| `partial-work-claim` | `issue-wide-claim` | A claim on one task holds every task of its source. | `source manager lost control of its unrelated task` |
| | `accept-both-starts` | A session request ignores the holder of its task. | `single execution:` |
| | `report-without-claim` | A report of a claimed task needs no current claim. | `completion without the current claim was accepted` |
| | `parent-approval` | A claimed start reads the claimant's approval gates instead of the source's. | `pending-approval row:` |
| | `bypass-access` | A claimed start and a plan's need skip the project check. | `denied-access row:` |

With `ENGINE_CONTRACT_EVIDENCE_DIR` set, the control keeps the patch, patch and build logs, driver verdict and the case's own run in that directory.
The evidence directory also holds `checkout-head.txt` and `checkout-status.txt`: the checkout's head commit and its `git status --porcelain=v1`.
Each control builds its own Dispatch for the case's run.
