From INFRA-9586's reviewer: my findings at head `ef808e8fe6e2467005d4c43de286b5ce073a5fe6`, for the tester's return. This is not a review round. I read the seven commits since `2b49c616` against spec v23, Verification v30 and plan v26, and checked each answer in [the implementer's map](https://github.com/cybermonklabs/legion/pull/12926#issuecomment-8037239495) in the code. I checked every blocking finding below in the source, but I ran none of them, so each one is untested.

## What the round fixed

- **B5b, fixed for runs.** On a stop, each issued run's covered sends are settled reached in chain order before the rest is settled lost (`batch.go:884-894`, `lane_batch.go:148-166`). There is no new circular wait.
- **R-lock, fixed.** `set local idle_in_transaction_session_timeout` comes before the state lock in the announcing transaction, so the shared pool's default stays as it is (`message_ids.go:235-259`). Only the testhooks pause lifts the bound.
- **L1, fixed** (`architecture-kinds.sh:172-173`).
- **The rollout wiring, as spec v23 asks.** GCP probes `/livez` for startup and liveness, `/healthz` for readiness, and `/readyz` in migrate mode. AWS's container check is `/livez`, and its target group probes `/healthz`. Compose records unhealthy without a restart, and `autodeploy.sh` stops the release after a migration change. Both probes read the cached refusal and take no lock of nats.go's.
- **Smaller findings fixed:**
  - The revert runs in one transaction, through a cursor, 1,000 rows a statement. The update still waits on an open forms write and checks the row again.
  - `CarryBuild` is gone, and the other five holds keep their results.
  - The second cut no longer leaks the batch's subscription, and `BatchRefusals` pins before it reads the limit.
  - orbit's error text has one classifier.
  - `stand_in.go` and `lanes.go` move code with no change, so `batch.go` is 955 lines and `lease.go` 913.
  - The duplicated settings and role-holder code is shared.
  - The take-over table rows each have their own setup function.
  - Mutant 24's test now uses Dispatch's own dial.

## Findings that block an approval

**C1. Spec v23 / correctness: a Dispatch started while NATS is down answers 503 until NATS answers, and an unchanged test fails.**
- `dialOutbox` stores `refused = true` (`cmd/dispatch/outbox_connection.go:40`), and `registerSubscription` marks the core subscription refused until a flush confirms it (`internal/bus/nats.go:1217`, `confirmCoreSend`). That flush returns early when there is no connection.
- With background connect (`startup_message_bus.go:52`, `serverBus()`), nats.go sends no SUB until it connects. So with NATS down at start, nothing has been sent or refused, yet `/healthz` answers 503 (`startup_healthz.go:218`).
- Spec v23 says: "a lost or reconnecting NATS connection leaves Dispatch ready and its API serving, as at the base, since probes that followed the connection would take every replica out of service at once in a NATS outage". A pod that starts during an outage now never gets ready. That covers a GCP replacement, an ECS task after a failed health check, and compose's deployer.
- `TestAProcessStartedWhileNATSIsDownServesAndConnectsLater` (`cmd/dispatch/nats_unreachable_test.go`, unchanged) requires `/healthz` 200 with `nats` false while NATS is down, so it should fail at this head. The stream-check process tests that start against an unreachable or late NATS wait for the same 200.
- Fix: tell apart a subscription not sent yet (no connection so far), a sent one awaiting confirmation, and a refused one. The send fence stays shut in all three, but only a refusal, or a sent subscription still unconfirmed, reaches the probes' status.
- Structure, the same fix: `outboxConnection` keeps a second copy of the bus's flag (`refused atomic.Bool`, `:27`). It is set by hand at `:40`, refreshed only after the tick's resend (`observe`, `:96-99`), and read by the probes, while the send fence reads the bus directly. `CoreSubRefused()` takes only `subscriptionsMu` and no lock of nats.go's, so the probes can read the bus's record directly. Delete the copy, so the probes and the fence read one state. The docs that promise "at most two seconds" (`doc.go:30-31`, `running-dispatch.md:550`) then describe the direct read.

**C2. Correctness: the new subject cap refuses subjects that a plain publish can send.**
- `sendSubjectCap` (`nats.go:2120-2143`) budgets a request-mux reply, a 22-byte NUID plus an 8-byte token, for every send.
- A JetStream async publish's reply is `<prefix>.<6>.<6>` (nats.go `js.go`), 18 bytes shorter.
- On the outbox connection (`_INBOX_envoy.dispatch.<id>.outbox`), the cap therefore refuses subjects of 4,009 to 4,026 bytes. Those fit the 4,096-byte control line, and the base sent them (`window.send` checks `checkSendSubject`, then calls `PublishMsgAsync`).
- Such a subject comes from a document event of a long existing slug (`notifications.dispatch.document.<project>.<slug>.artifact.version`). The stand-in keeps the subject, is refused again, and the event is recorded with its owner topic copy refused for good.
- Fix: budget each send by the reply it actually carries: the async publish's for `PublishMsgAsync`, the request mux's for requests, and orbit's for a batch message. Test a subject between the two caps.

**C3. Correctness (R2's stop contract): a stop now backs off a single publish that was in flight, where it used to release it.**
- In the ctx branch, `sendChains` waits for every run's `done` (`batch.go:885-887`), then reads `firstAnswered` across every chain in flight, not only the runs' (`:888-893`).
- A single publish of another owner can time out during that wait. Its timeout is 5 s, while the batch's first `AddMsg` waits up to 6 s on its own timer. The drain then reads `ErrNotAcknowledged`, which is not the context's error, so `settle` takes the `default` branch (`:826-849`). It counts a failure and an attempt, and `settleEvent` backs the event off.
- At the base, a send still in flight when ctx ended was settled lost and released (`lostToContextEnd`). `lease.go`'s doc still promises that. The new stop test answers its batch before cancelling, so it never reaches this order.
- Fix: in the ctx branch, read only answers already in, or answers of run sends, after the wait. Settle every other chain in flight lost. Test a stop with a single publish unanswered while a run is still pending.

**C4. Correctness: the core subscription's confirmation is not serialized with the refusal callback or the periodic resend.**
- Gap 1 is mostly fixed, but this class remains, with two cases.
- **A second SUB, which can drop a role message.** `confirmCoreAfterConnect` (`nats.go:1415-1449`) checks `binding == nil` but reserves nothing while it waits on its flush. In that window, the periodic `ResendRefusedCore` (the listener's self-health tick, `cmd/listener/main.go:427-438`, or `outboxConnection.sendRefusedAgain`) passes its checks and sends a second SUB, even though nats.go already restored the first.
  - A message still queued on the old subscription when `refused.Unsubscribe()` runs is discarded with it. One already handed to its handler is not lost.
  - The listener's role lane is core-only, with no replay.
  - Before this change, a reconnect cleared `refused` at once (`recovery.go`), so the resend could not run in that window.
- **A refusal overwritten.** Both confirmations read `LastError()` before taking `c.mu`, then clear `refused`. A revocation whose callback sets `refused = true` in that gap (`onAsyncError`, `:1616-1626`) is overwritten. The subscription then reads OK while the server has removed it, and the watcher never resends it.
- Structure, the cause: the confirmation is written three times in `nats.go`, and the three copies already differ. They are `confirmCoreSend` (`:1234-1256`), `confirmCoreAfterConnect` (`:1416-1449`) and `sendCore`/`ResendRefusedCore` (`:1451-1565`), and they differ in their error test, their final connection check and their guard. `registerSubscription`, which serves both transports, also gains core-only branches (`:1217`, `:1223`, `:1228-1230`).
- Fix: one confirmation, used by all three paths, that reserves the bind for each connection life before it waits on its flush, makes the resend skip while one is pending, and clears `refused` only if no refusal came after the confirmation's send (for example a generation counter that `onAsyncError` bumps). Move the core branches into `subscribeCore`, and the core subscription's state into a file of its own: `nats.go` grew from 2,543 to 2,658 lines.

## Smaller findings

- **A failed pin falls back to a single publish** (`lane_batch.go:80-108`). `BatchRefusals` now answers a failed pin's `ErrUnavailable` for every item, so the run is cut to nothing and `issue` falls through to a single send without checking ctx again. If ctx ended during the pin wait, that is a fresh send after the stop began. That single send also checks its size against the unpinned limit, as single sends did at the base. Settle the send with the pin's error instead, and check ctx before the fallback.
- **Gap 2: the answer claims more than the code does.** A grant revoked during a scan lets the scan start new batches, not only finish sends already handed off. `scan` launches the next batch on a wake or a full batch without checking `Connected()`, and the watcher's own wake can start one. R2 holds, since each send goes again under its recorded id. But spec v23's "the outbox sends nothing" does not hold there. Check the fence before each batch and each fallback copy.
- **Gap 3, on AWS's manual grants.** `infra/aws/natsservice.go` renders caller-supplied subscribe rules, and `infra/docs/aws-dispatch.md` supports that path and promises a 503 when the inbox grant is missing. A rule that admits `<inbox>.ready` and `<inbox>.*` but not `<inbox>.<nuid>.>` passes the probe and still refuses orbit's batch replies. Probe a subject of the batch's shape, or say in the doc that the grant must cover `<inbox>.>`.
- **Docs.**
  - `packages/envoy/ARCHITECTURE.md:90` says "No probe that restarts a process reads that state". ECS replaces a task that fails its target-group check, as `aws-dispatch.md` itself says. Name that exception.
  - `running-dispatch.md:550-551` promises a cached state at most two seconds old. But the tick resends before it refreshes the cache, and the resend can wait for a flush, so describe the polling period instead.
  - The PR body says the packages run at `da9d1fa1` do not import `internal/bus`. The `delivery`, `api`, `deliveryaudit` and `graphcensus` packages do.
- **The rig's grant pin** is still `0fb5a4e5` (`testenvoy/pinned.go:18-19`). Plan v26 makes moving it a step before the merge, so it is not a finding at this head.
- **More structure.**
  - `roleHolderDepsOn` plus a one-line `roleHolderDeps` and a nil unwrap add more than the two lines they save. Give `roleHolderDeps` the client as a parameter (`startup_outbox.go:52-56`, `:90-92`).
  - The base build's take statement is pasted twice (`outbox/message_ids_test.go:151-156`, `duty/hold_build_test.go:16-21`). Put one helper in `duty/dutytest`.
  - `message_ids_test.go` is 1,666 lines. Move `baseProcess` and the take-over rows to files of their own.
  - `batchReplyTailBytes` (`nats.go:2117`) is orbit v0.4.0's reply shape; move it into `orbit_v0_4_0.go`.

