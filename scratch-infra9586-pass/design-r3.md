# INFRA-9586: the implementer's diagnosis and fix design for the findings at `ef808e8f`

Input to the step-back plan, from the implementer. Version 2, fitted to spec v27 and Verification v34 (approved; they replace v23/v30) and the architect's diagnosis (dispatch://INFRA-9586/comment/7fcc5356-6137-4ed8-950f-aff966f342a1). Built from the code at `ef808e8f`, the reviewer's findings there (cybermonklabs/legion#12926, comment 8039636291) and the rounds before. Nothing here is built or pushed.

## The flaw the three rounds share

I agree with the architect's root cause. In my words: each send-side fact the change adds is decided in more than one place, by code that copies a state or a rule instead of owning it, so each round fixed the copy its reviewer read and the next round found the next copy.

- **Whether the outbox may send and is ready**: the bus's `refused` bit, written by `confirmCoreSend`, `confirmCoreAfterConnect`, `ResendRefusedCore` and `onAsyncError` with no serialization between them, plus `outboxConnection.refused`, read by the probes while the fence reads the bus once per scan. Round 2 R1-ready, the fence gaps and the `/readyz` hang; round 3 C1 and C4.
- **What a stopped pass records**: decided by whichever of a send's answer and the stop the loop sees first, in a loop that serves two send kinds with different answer timing (a single publish answers on its own 5 s timer; a lane batch answers only after the bus's close). Round 1 B5, round 2 B5b, round 3 C3, and the failed-pin fallback.
- **What limits a send meets**: generic prechecks that do not know the reply the transport carries or the connection the send will be pinned to. Round 2's size-before-pin and subject cap; round 3 C2.

One process fault made it worse: the evidence ran the tests of changed test files plus a hand list, so `cmd/dispatch`'s process tests that start Dispatch against an unreachable NATS were never run, though every change to the outbox's dial and the probes reaches them. That is how C1 shipped (below).

## C1 at the head, run

`TestAProcessStartedWhileNATSIsDownServesAndConnectsLater` (`cmd/dispatch/nats_unreachable_test.go`, unchanged by this pull request) fails at `ef808e8f` in the pod: `nats_unreachable_test.go:60: testwait: ... gave up waiting for Dispatch to serve on its own port ... last read: GET /healthz: ... context deadline exceeded` (570 s at the default deadline, 120 s at `-timeout 150s`). The same test at main `83ec432b`, in the same pod: `--- PASS (34.60s)`. So the change causes it: the probes report a subscription that was never sent as unconfirmed.

## Design, fitted to spec v27

Spec v27 settles the reply path's behaviour. This section names only what the plan needs beyond the spec's text: facts of nats.go v1.56.1 (`3817e088bf1f`) and of the bus that decide whether an implementation meets it, the one place I think the spec's rule alone leaves a gap, and the code the step must touch.

### The reply path (C1, C4, gaps 1-3, mutants 29, 31, 32, 34, 35)

- **The listener's code back to main.** The listener's subscriptions and role lane are as at the base, so this pull request's edits to the shared core subscription go back to main's code: in `internal/bus/nats.go`, `registerSubscription`'s core branches (the first-send refused mark and `confirmCoreSend`), `CoreSubRefused`, `confirmCoreAfterConnect` and the confirmation added to `ResendRefusedCore`; in `recovery.go`, the clears of `refused` in `countConnectionEvent` and `restoreSubscriptions` that this change removed, and the confirmation call in `onReconnect`; the core-subscription test added to `core_permission_test.go`. The reply path is a new type with its own state; it does not reuse the shared `refused` bit.
- **Life identity, read outside the lock.** A life is the `*nats.Conn` plus its reconnect count. `Conn.Stats()` takes the connection lock (`nats.go:6857`), and `Status()` and `LastError()` take it for reading, so the type reads them before it takes its own lock and never while holding it; otherwise a probe that reads the state under the type's lock waits behind a reconnect's dial (the round-2 `/readyz` hang; `registerSubscription` at the head still calls `reconnectsOf` under `subscriptionsMu`).
- **First connect.** With `WithConnectInBackground`, nats.go's first attempt is synchronous inside `bus.Connect` (`conn.connect()`, `nats.go:3047-3108`). So the reply path subscribes either on a live connection, where its confirmation settles before `dialOutbox` returns and so before the full handler (which holds `state.outboxClient`) is built, or on a dead one: not yet subscribed, probes ready. That is how "started while NATS is down serves" (mutant 29) and "started under a grant without the row never answers ready" both hold.
- **Callback order (mutant 35).** `doReconnect` resends every subscription, sets `nc.err` from its pending flush and pushes the reconnected callback, all under the connection lock (`nats.go:3779-3812`); the read loop needs that lock to record a `-ERR` and push its async callback (`processTransientError`, `nats.go:4362-4391`). So on the callback queue a life's refusals come after its reconnected callback and before its disconnect callback, as the spec says; the type advances its life in those two callbacks and counts each refusal callback in the life current on the queue when it runs.
- **The gap: a flush can return before the refusal's callback.** The read loop sets `nc.err` and pushes the refusal's callback before it processes the PONG of a later flush, but the callback goroutine may run that callback after `FlushTimeout` has returned. Under "the latest event decides" alone, the flush's confirmation then settles first and the refusal a moment later: the fence opens for that moment, and at a start the full handler can read confirmed and answer ready, the start race the spec rules out. I propose: a confirmation flush during which the connection's last error changed settles nothing. That uses the last error only to hold the settlement, not to recognise a refusal, which the callback does by subject; a later flush with no new error confirms (a publish denial in between then costs one flush). An alternative that needs no last error: on the reply path's own connection, `nats.PermissionErrOnSubscribe(true)` with the probe as a sync subscription makes `NextMsg(0)` return that subscription's own refusal, set by the read loop before it processes the PONG and cleared by nats.go's resend at a reconnect (`nats.go:5908`, `6058`, `6446`). Its catch: each refused life also queues the error on the subscription's buffered error channel (`errCh`, 100 deep, `nats.go:5358`, `4379`), which `NextMsg` does not drain while the error stands, so a hundred refused lives without a drain would block the read loop. The planner should pick one, with a table row for "refusal callback after the flush".
- **The ordering test (the architect's ask, 17:17).** Spec v27 already forbids the transient confirmation; the plan needs the mechanism and a deterministic test of the ordering, with a mutant that settles the flush regardless.
  - *Table test, no server.* The type takes its connection through a narrow interface (life, last error, flush, the refusal callback's delivery). The fake's flush returns with the last error changed and the refusal callback not yet delivered. Assert: the state is not confirmed, the fence is shut, the probes are not ready (no settled outcome at a start; the earlier outcome after a reconnect). Then deliver the callback: refused. Mutant: the flush settles confirmed regardless of the last error; the assert after the flush finds confirmed and fails.
  - *Real server, on Dispatch's own dial.* A test hook on the reply path's async error callback holds every callback until the test releases it, so the flush always returns first. Under a grant without the inbox row: once `dialOutbox` returns (its confirmation flush done), the state is not confirmed, `/healthz` and `/readyz` answer 503 and a window send is refused by the fence; release the hook: refused. The same mutant makes `/healthz` answer 200 while the hook holds, and the case fails on that line.
  - With the alternative (`PermissionErrOnSubscribe` and a sync probe), the same two tests apply; the hook then holds the callback while `NextMsg(0)` already returns the refusal, and the mutant settles the flush without reading it.
- **One confirmation, reserved per life (mutants 31, 34).** The first subscribe, each reconnect and the resend all go through one confirmation that reserves the life before its flush, so a periodic resend cannot run beside it and send a second SUB. After a refusal, a same-life resend only tests the grant: its success ends the connection (`ForceReconnect`, as `sendRefusedAgain` does today) and the new life's confirmation is the one that opens the fence.
- **Reads.** The fence reads "confirmed in the current life"; the probes read the last settled outcome (sent-unconfirmed with no outcome yet is not ready, not yet sent is ready). Both read under the type's lock alone, so the fence can be asked before every send at the cost of one mutex.
- **Named operations only.** Dispatch gets the state, a window send, a single publish and close, and no client. So `startup_outbox.go`'s role holders go back to the shared client as at main (`roleHolderDeps(database, startup.natsClient)`; the head builds them on `outboxClient.Client`), and `KeptLanes`, `ObserveAcknowledgedSends` and the request path a role forward uses become operations of the type, or stay on the shared client where the spec allows; `/healthz`'s `outbox_nats` reads the connection's state through an operation of the type, not `outboxConnection.Client.Connected()` as at the head.

### The fence before each send (gap 2, mutant 30)

The outbox asks the reply path before each send it starts: each lane batch, each single publish, each role forward and each one-at-a-time copy after a cut. A shut fence settles that send lost and stops the pass, as a lost connection does.

### One settlement rule for every send of a pass (C3, B5b, the failed pin, mutant 33)

Per spec v27: a send's answer counts only if it arrived before the pass stopped; a run's sends that the stream's answers covered before the window stopped take that answer; every other send of the pass settles lost and is released, not backed off, whatever arrives later (success, refusal or timeout).

| Answer | Before the stop | After the stop, or none |
| --- | --- | --- |
| nil (acknowledged, or a run's covered send) | reached | lost, unless a run's send covered before the stop |
| refused before sending (`ErrRefused`) | stand-in, or refused | lost |
| connection lost, fence shut, failed pin, hold deadline | lost, the pass stops | lost |
| a run's uncovered send (`ErrBatchStopped`) | the rest goes one at a time | lost |
| denial, unanswered forward, not acknowledged, other failure | failed, backs off | lost |

Two things the plan must define:

- **"Covered before the window stopped."** Today the bus reports a stopped batch's covered count after its deferred `publisher.Close`, which waits up to the ack wait and can read acknowledgements the stream sent after the stop. Either the bus counts only acknowledgements read before the stop, or the plan accepts those read during the close as covered (the stream holds them either way, so releasing them only costs a deduplicated resend). The spec's words favour the first.
- **The loop's shape.** `sendChains` today takes any answer already in before it looks at ctx, and its stop branch drains every chain's answer after waiting for the runs. Under the rule, the stop branch waits for the runs, settles run sends by coverage, and settles every other chain lost without reading its answer channel (the channel is buffered, so the late answer is dropped). A failed pin settles the run's sends with the pin's error instead of starting a single send.

### The reply budget per reply shape (C2)

The subject cap is a function of the reply a send actually carries, chosen at the call that makes the reply:

| Send | Reply | Bytes after the prefix |
| --- | --- | --- |
| window send, `PublishMsgAsync` (`async.go:329`) | `<prefix>.<6>.<6>` (`js.go:707-740`) | 14 |
| window request (`async.go:396`, `conn.NewInbox()`) | `<prefix>.<22>` | 23 |
| sync JetStream publish, key-value read (legacy `js.PublishMsg`, request mux) | `<prefix>.<22>.<8>` | 32 |
| fast batch message (orbit v0.4.0) | `<prefix>.<22>.<n>.fail.<seq>.<op>.$FI` | orbit's constant, in `orbit_v0_4_0.go` |
| core publish (`PublishCoreContext`) | none | 0 |

never above main's 4,032. `BatchRefusals` uses the batch row, so the precheck and the send agree. Test: on the outbox's prefix, a subject between the async and request caps goes by async publish and is stored (control: today's single request-shaped cap refuses it).

### Docs and smaller items

- A manual-grant deployment grants `<inbox>.>` (`infra/docs/aws-dispatch.md`'s hand-grant subject), per spec v27 (gap 3).
- `packages/envoy/ARCHITECTURE.md` records the reply path, its states and who reads them; `.dispatch/architecture/dispatch-outbox.md`'s `depends_on` gains `envoy-listener`.
- `ARCHITECTURE.md` names ECS's replacement of a task that fails its target-group check as the one probe that restarts and reads the state; `running-dispatch.md` and `doc.go` describe the probes as reading the reply path's last settled outcome, with no cache.
- Structure: `roleHolderDeps(database, client)`; one base-build take statement in `duty/dutytest`; `baseProcess` and the take-over rows out of `message_ids_test.go`.

### Evidence

- Every row runs at the pass's final head. `delivery`, `api`, `deliveryaudit`, `graphcensus`, `duty`, `processes` and `store` reach `internal/bus` (`go list -deps -test`; only `events` does not), so a later bus commit does not carry their rows. My c-order result at `ef808e8f` claimed they did not; I retracted it and corrected the PR body.
- `cmd/dispatch`'s tests are selected by what the change reaches, not by changed test files: every test of the package that starts a Dispatch process with NATS (`nats_unreachable_test.go`, the stream-check and readiness process tests) runs in the pod, or on the heavy-run route where the pod cannot.
