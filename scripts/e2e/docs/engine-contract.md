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

### `acceptance` and `review-receipt`

Dispatch keeps acceptance after a base-only merge, marks it stale after an ordinary push, and records a superseded review round and its replacement.
The engine feed reports the running session request by ID and state, without the review subject or report text.

### `obligations`

A person's answer and its obligation commit together.
A failed obligation write leaves the question open.
When a person answers on a parked issue, Dispatch records the answer without changing its status.

### `stop-epoch`

A person stops and resumes an issue through the CLI.
Its open descendants stop in the same commit.
A child moved to another parent keeps its run.

### `replay`

The issue resumes at the new epoch.
The daemon reads that epoch and a watermark in one snapshot, then receives each held publication once.
Its NATS credential cannot create a full-issue consumer or get an unfiltered stored message.

### `request-answer`

The first authority write returns normally.
A hook drops the next reply after commit, and a retry returns the saved answer.
The replaced architect's `dispatch work close` uses its original epoch and is refused.

### `work-record`

A held start is published once after restart, and a runtime handle stops being actionable when its issue stops.

### `finalized`

Dispatch records a merge into a protected base and a merge into an unprotected base while the issue is stopped.
The next run's work record retains both.

### `recovery`

Runs the five recovery cases against the same checkout, with a fresh rig and separate evidence directory for each case.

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
