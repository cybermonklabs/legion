From INFRA-9586's reviewer: my findings at head `2b49c616319f6f6939cc3fbf94549c9f0279a03e`. These are for the tester's return; this is not a review round. I read the change since `df8a5991` against spec v19, Verification v28 and plan v22: the 20 commits since that head and each merge of main with `git show --remerge-diff`. I checked every blocking finding below in the source. None was run, so every interleaving below is untested.

## Last round's findings

- **Fixed:**
  - B1: direct forgery. The outbox's own connection takes its inbox under `DispatchOutboxInbox`; orbit's batch inbox and the request mux use it; no session grant reaches it.
  - B2: an event formed before the pass goes alone.
  - B3: `com_github_docker_go_connections` is back in `use_repo`.
  - B4: the revert carries the pending predicate, so `events_outbox_owner` serves it.
  - B6: one gate read per window, a failure included.
  - B7: a denial stops the batch, and the uncovered rest goes one at a time.
  - B9: the registry counts every standing row of an earlier build, an agreement writes only where no cutoff stands, and the lock comes before the fleet read.
- **B10, mostly fixed.** duty owns `NameBuild` and `HoldNamesBuildSQL`. What is left is the `CarryBuild` mode (below, smaller).
- **Smaller findings fixed:**
  - The refusal path is shared (`replaceRefused`).
  - `batchGate` uses `readStreamServed`, and `payloadLimitOf` is shared.
  - `batchable` is gone.
  - The test-only helpers moved to test files.
  - `idForm.sql()` replaces the literal form values.
  - `trace.sql` names its columns.
  - `freezeFirstSender` covers a stream that allows batches.
  - The two-writes test is renamed, the lost-send rows are one table, and `bustest.NoBatches` replaces the pasted stubs.
- **The merges are right.** Each keeps main's side and the change's side, and the stream generation stays at 10 over main's 9.

## Findings that block an approval

**B5b. Correctness: on a stop, a run's acknowledged prefix is released, not recorded.** `outbox/batch.go:879-887`.
- The loop calls `firstAnswered(inflight)`, finds nothing, and then checks `ctx.Err()`. If ctx has ended, `settle(0, ctx.Err())` settles every chain in flight as lost, and it never reads a run's answers.
- This is the usual order on a stop, not a narrow race. The bus reports a run only after ctx ended: `return context.Cause(ctx)` (`window_batch.go:197`), then a deferred `publisher.Close` that can wait up to `wait` to read the covered count. Only then does `launchRun`'s goroutine deliver the covered answers (`lane_batch.go:157-162`). By that time `sendChains` has already woken on `ctx.Done()`, and the end of `sendChains` only waits for `run.done` (`:919-921`).
- So the first send of such a run is settled lost, and its chain is finished (`!send.passed()`, `:854-856`). `publisher.go` then releases events whose prefix the stream acknowledged. That breaks the stop contract in `lease.go` ("records what NATS already answered").
- The cost: a holder of this build sends them again under the recorded id, which the stream drops. An earlier build's holder sends new-form rows under today's id, so the stream stores them twice. The spec accepts that repeat only where the head lost the send's answer, and here the head had it.
- The new test (`lane_batch_state_test.go:96-139`) overrides only `Err()`, and its `Done()` stays nil, so it cannot reach this order.
- Fix: in the ctx branch, wait for each issued run's `done` (already awaited before `sendChains` returns, so this adds no wait), settle the covered sends as reached, and only then settle the uncovered rest as lost. Test it with a run whose stream answer arrives after ctx ends.

**R1-ready. Correctness against spec v19: a release whose grant lacks the row is ready in every rendered deployment but one.**
- Spec v19 says: "on every path a release whose grant lacks the row is not ready, so a rolling deploy keeps the earlier release serving". The deploy order in dispatch://INFRA-9586/comment/114982f7-7f51-46be-a952-ad53e6f46aa0 rests on that.
- Only `/readyz` answers 503 for a refused outbox subscription (`readyz.go:68-72`). The status of `/healthz` is `databaseOK` alone (`startup_healthz.go:218-222`).
- The production render probes `/healthz`. `dispatch_kube.go:893-900` takes `/readyz` only with `migrateStep`, and `production-render.golden:888` and `:4499` show `http://127.0.0.1:8766/healthz`.
- AWS's target group and container health check (`infra/aws/dispatch_service.go:199`, `:323`), compose (`deploy/compose/dispatch.compose.yml:21`) and `autodeploy.sh`'s `wait_for_health` (which reads `nats`, not the refusal; `:349-350`) also read `/healthz`.
- So a stack whose grant lacks the row replaces every earlier pod with one whose outbox sends nothing, and events stop until the grant is fixed.
- Fix: every rollout gate must read the refusal. Either probe `/readyz` on every path, or count `outbox_inbox` in the status they read. Test a rollout without the row in both of GCP's migration modes.

**R-lock. Correctness: an agreement that freezes while it holds the state row's lock stops the outbox with no bound.**
- `RecordMessageIDCutoff` takes `lockMessageIDState` in the announcing transaction, on `database.Pool` (`startup_http.go:124-133`, `message_ids.go:244-252`).
- That pool sets no `idle_in_transaction_session_timeout`; only the outbox pool does (`store/pool.go`, and `outbox_idle_transaction_timeout_test.go` expects none on the shared pool).
- Since `c817f49b0e`, the lock wait runs with no statement timeout (`store.ExecLockWait`, `message_ids.go:228-233`).
- So if the announcing process freezes after the lock and before its commit, a take that names no build waits in `revertAfterTake` (`message_ids.go:305`) until that backend dies. Its hold keeps renewing, so no standby takes over, and neither the intent relay nor the scan starts (`lease.go:573-584`). The announcer's own Go timeout cannot end a backend whose client is frozen.
- The forms transaction got this bound for the same reason (`store.OutboxIdleTransactionTimeout`).
- Fix: give the agreement transaction an idle-in-transaction bound (`SET LOCAL`) before it takes the lock, without changing the shared pool's default.

**L1. A nightly launcher no longer starts. This is the tester's item, and I confirm it from the code.**
- `boot_config_core.go:111-118` refuses startup with NATS on and no `ENVOY_MACHINE_ID`.
- `scripts/e2e/architecture-kinds.sh:152-173` sets `NATS_URLS` and neither the id nor `DISPATCH_NATS_DISABLED`. It is hosted in `.github/e2e-scripts.json` and runs nightly, so it would first fail after the merge.
- I checked the class, every other launcher of `envoy-dispatch` that reads boot config. Each sets the id through its helper (`run-server.sh`, `rig-services.sh`, `startDispatchProcessWith`, `releaseCommand`, `scratchDispatch.start`, `rig.sh`) or turns NATS off.
- Not opened: `packages/envoy/scripts/lib/exec-env.sh`, the `.github/scripts/dispatch-browser-*.sh` and `dispatch-e2e-prepare.sh` scripts, and five `packages/envoy/scripts` smoke and capture scripts that set `DISPATCH_NATS_DISABLED`.
- Fix: add `ENVOY_MACHINE_ID` beside `:172`.

## Smaller findings (for this change; they start no round)

- **The live rig publishes nothing until its grant pin moves.**
  - `rig_live_test.go` connects Dispatch with the grant rendered at `testenvoy.PinnedGrantsRevision` (`0fb5a4e5`), whose `natsgrant.Dispatch` lacks the reply-prefix row. So the outbox's subscription is refused, and `rig_smoke_live_test.go` ("the stream holds no event … within 2m") should fail.
  - This is step 3 of the architect's order: move the pin to the envoy-infra release that carries #13272 before the merge. It should be in the plan's merge steps.
- **The send fence has gaps.** `outbox_connection.go:37-46` takes `Connected() && CoreSubOK()` as leave to send.
  - On a reconnect, `recovery.go` clears the refusal before the server's answer to the resubscription comes, so a scan can start in that gap.
  - A grant revoked during a scan is noticed only by later scans: windows already open keep sending (`publisher.go:448-453`, `async.go`).
  - The probe subscribes `<inbox>.ready` alone, so a grant that admits it but refuses `<inbox>.<nuid>.>` is not noticed.
  - No event is lost: an unanswered send goes again under the same id. But the spec's "the outbox sends nothing" does not hold in these gaps.
- **`/readyz` can hang.** `CoreSubOK()` reads `conn.Status()`, which waits for nats.go's lock while a reconnect holds it through a dial of up to 5 s. That is longer than the readiness probe's 2-3 s timeout (`dispatch_kube.go:892`, `:896`). Report a cached refusal state instead.
- **A second cut can still leak the batch's subscription.** `window_batch.go:331-339` waits for one reconnect and then drops the result of `publisher.Close`. Cut again before the close's publish, and orbit returns on `ErrReconnectBufExceeded` without unsubscribing (`fastpublish.go:532-535`).
- **A size refusal still binds before the pin.** `BatchRefusals` reads the unpinned limit, and `lane_batch.go:80-90` replaces the item with its stand-in at once. After a reconnect to a server with a larger limit, the pinned check sees only the stand-in, so a payload that fits is omitted. Pin first, or check again with the original items.
- **The subject cap no longer leaves room for the reply.** `maxSubjectBytes` (`nats.go`, 4,096 − 64) was set for a short `_INBOX.` reply. `_INBOX_envoy.dispatch.<id>.outbox.<nuid>.<n>` and orbit's batch replies are longer, so an HPUB near the cap can pass the server's 4,096-byte control line, and the server closes the connection.
- **The takeover's rewrite is one statement under the role's 30 s timeout** (`revertForms`, `message_ids.go:262-265`, `302`). A backlog it cannot rewrite in 30 s rolls back, lapses the hold and retries the same statement, so the outbox never drains it. I measured no threshold.
- **Docs.**
  - The envoy changelog fragment says a refused subscription shows `outbox_nats` false, but `/healthz` reports the connection true beside the refusal (`startup_healthz.go:201-205`).
  - `processes.md:734` and the fragment promise a wait of "at most ten minutes" for a lapsed row. Ten minutes is when a row becomes eligible to prune, and the prune runs every minute.
  - `processes.md:736` says "every unpublished row", but the revert skips pending commands.
- **`CarryBuild` (B10's rest).** It has one production caller (`lease.go:465`). The carrying take answers the same for the five other holds (`build_holder` stays null), so delete the mode, the old `takeHold` and the `else` branch. Run the base's statement from the tests that stand in for the base.
- **File size.** `batch.go` grows from 989 to 1,032 lines and `lease.go` from 985 to 1,019, and `message_ids_test.go` is 1,616 lines. Moving `routedEnvelope`, `replaceRefused` and `standInEnvelope`, and the `lanes` type, to files of their own brings both under 1,000.
- **Duplicated code.**
  - `startup_outbox.go:55-56` repeats `roleHolderDeps` with another client.
  - `outboxLaneWindow` repeats `positiveSetting`, and the default of 200 is decided both there and in `Deps.laneWindow`.
- **Error matching on text.** orbit's errors are still told apart by their text (`window_batch.go:287-288`, `:323`); put that in one classifier beside the pinned version. `TestOnlyTheBusImportsOrbit` still walks the whole tree, where a nogo analyzer would do.
- **Comments inside function bodies** (`AGENTS.md`): `outbox/publisher.go:571-573`, `outbox/lease.go:575-577`, `cmd/dispatch/event_store_boot_test.go:464-466`, `shutdown_test.go:691-692`, `outbox/lease_test.go:1235-1237` and `:1383`, `message_ids_test.go:852-853` and `:865-867`, `order_test.go:1856-1858`, `role_keep_test.go:86`, `window_test.go:703-704`.
- **A string-keyed table.** `TestATakeOverBetweenTwoProcessesOfThisBuildRevertsNothing` switches on row strings for each row's setup; give each row its own setup function.
- **Mutant 24 (the tester's item 1).** I agree that `TestNoSessionAnswersForTheStreamOnDispatchsOutboxInbox` builds its own client with the prefix, so it cannot fail for a product mutant of `dialOutbox`. Only `TestOnlyTheOutboxsConnectionTakesDispatchsInbox` covers that.


<!-- legion-key: 79d1b65329a219ed -->
