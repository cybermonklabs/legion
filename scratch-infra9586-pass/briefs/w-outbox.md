# W-Outbox: one settlement rule for every send of a pass (plan step 3, the `internal/dispatch/outbox` side)

Read `/legion/scratch/tmp/infra9586/briefs/worker-rules.md` first; it binds you.

## Workspace

`/legion/scratch/tmp/infra9586-outbox` (a jj workspace whose parent commit holds W0's contract: the new `bus.Sender` with `Stop`, `BatchSends`, `BatchRefusals`' window result, `ErrWindowStopped`, `ErrReplyPathShut`, `ErrBatchSubjectTooLong`, `bustest.FanOutBatch`, the relays passing `Answers` through, and today's settlement). Read W0's brief `/legion/scratch/tmp/infra9586/briefs/w0-contract.md` for that commit, and `jj -R /legion/scratch/tmp/infra9586-outbox diff -r @- --summary` for its files. Paths below are relative to `packages/envoy`.

Another worker is giving the bus window its new behaviour in another workspace now: the answer book (a window send's answer that reaches its slot after `Stop` is dropped and the slot answers `ErrWindowStopped`), batch items answered nil as their acknowledgement is read, `Stop` waiting for running batches, `BatchRefusals`' `ErrBatchSubjectTooLong`. In your workspace the window does not have it yet: W0's `Stop` refuses only later sends. Code `sendChains` against the contract's documented behaviour, test the settlement with `lane_batch_state_test.go`'s fake sender (which keeps the bus's `Stop` contract), and write the two real-window cases below; they may fail in your workspace for want of the bus's side, and the integrator runs them after the merge. Say which.


## What your base commit holds (read before you start)

Your workspace's parent is the top of a stack on `ef808e8f`: W0's contract (`refactor(bus): the window's Sender contract with Stop, the fence and the pin loop, with today's behaviour`), the reply path (`feat(bus): the outbox's reply path as one type of internal/bus, ...`: `internal/bus/reply_path.go` and its tests, the observer in `nats.go`, the core-subscription code back to main's), the take helper and the take-over test split (`internal/dispatch/duty/dutytest/hold.go`, `outbox/message_ids_takeover_test.go`), and the docs. List them with `jj log --no-pager -r 'ef808e8f..@-' --no-graph -T 'description.first_line() ++ "\n"'` from your workspace.

- `cmd/dispatch` does not compile at this base (`outbox_connection.go` calls the removed `CoreSubRefused`); another worker rewrites it. Run nothing of `cmd/dispatch` unless your brief owns it.
- W0's window `Stop` refuses later sends only; `BatchRefusals` answers only a passed deadline and a failed pin as the window's refusal (the stop and the fence are not yet among them); `ErrBatchSubjectTooLong` is declared and returned by nothing; the window and `bustest.FanOutBatch` give every item's answer before the outcome, and an outcome already in at once.
- These seven `internal/bus` tests fail at `ef808e8f` too, unchanged (W0 ran the whole package at both): `TestAGateRefusesAStampedServerReadWithoutItsCommit` (needs Bazel's x_defs), `TestAPublishsBoundRunsOnItsClientsClock/PublishReportingDuplicate`, `TestAPublishThatFailedWhileReconnectingIsNeverSent`, `TestPublishBoundsReconnectWhenNATSUnavailable/core` and `/jetstream`, `TestABucketLookupTheServerNeverAnswersEndsAtTheHangGuard`, `TestARefusalOfAnotherSubjectDoesNotAnswerAnUnansweredLookup`. Report them as pre-existing, not as yours.
- `go vet -tags odatrace` fails at the base in `internal/testnats` (it needs Bazel's patched nats-server); run the other tags.
- `-race` needs `CGO_ENABLED=1` in this pod.
- The `internal/bus/reply_path*` files, `recovery.go` and `core_permission_test.go` are finished; change none of them.

## Your slice

Plan step 3's outbox side (`plan-v34.md` lines 641-708, from "**`sendChains`, one rule.**" on, with the table and "The loop's other changes", and "The change from the base is documented"):

- An answer counts only if it reached its send before the pass stopped. When the loop reads ctx's end, it (1) reads without waiting the answer of each relay launched ahead and of each chain whose current send is a relay, (2) calls `sender.Stop()`, (3) reads each window send's answer without waiting, taking an empty one as `ErrWindowStopped`. Each send settles by the plan's table.
- `settle` gains the `ErrWindowStopped` case first; `ErrReplyPathShut` takes the connection's path (`send.connection`), not the hold's `fenced` one (`batch.go:774`), and counts no publish failure; the stop branch waits for each relay launched ahead to end and drops its answer; `issue` takes a later send of a run as in flight with its own answer channel (from `BatchSends.Answers`), and `batchRun`, `launchRun`, the `runs` slice and the end's `<-run.done` loop are deleted; `sendChains` calls `sender.Stop()` before it returns, so no batch outlives its pass; `issueRun` settles a window refusal from `BatchRefusals` as c's next send's answer (`failedAnswer(err)`) and starts no single send after it (this deletes the failed-pin fallback, `lane_batch.go:80-108`, `batch.go:692-730`); an item answered `ErrBatchSubjectTooLong` cuts the run before it, and the item goes alone, unchanged, with no stand-in; `settle`'s `lostToContextEnd` case (`batch.go:825`) goes, and the function stays for its other callers. The fallback-copy pass (`mentions.go:1417`) and the expiry pass (`role_expiry.go:260`) call no `Stop` and keep the base's rule.
- The docs this makes false change with it: `outbox/THROUGHPUT.md` ("Order and crash safety") and `lease.go`'s doc on the stop state the new rule; plan step 7's `outbox/publisher.go:79-81` (`Connected` is the fence: confirmed in the current life), `:106` and `:113` (the role holders' buckets and `KeptLanes` read on the shared client, not on the connection the outbox publishes through), and `role.go:1025`'s log line ("the handover's NATS connection").
- Tests, each failing first:
  - step 1's `TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop` in `lane_batch_state_test.go` (extend its fake sender, which keeps the bus's `Stop` contract), every row the plan lists (a run's covered send, a run's uncovered send, a single publish, a role forward, a relay launched ahead, each before and after the stop; rows B5, B5b, C3, B7, a failed pin, a refusal before the stop), and the changed expectation of `TestAStoppedPassRecordsEveryAnswerItsLaneBatchGives`'s row "the answer comes after the pass woke to the stop" (`lane_batch_state_test.go:108-150`, `:173-180`): its sends 0 and 1 are lost and released unless the bus read their acknowledgement before the stop. Record that changed test's name and reason (spec v27's stop rule) in your report for the pull request's body.
  - step 6's `TestASinglePublishTimingOutAfterTheStopIsReleasedNotBackedOff` in `lane_window_test.go` (C3), exactly as the plan's paragraph describes it (the clock through `bus.WithPublishAcknowledgementClock`, `laneRecordingSender` overriding `Stop` and closing a channel once where the case set one, `clocktest.Fake.AwaitArmed`, the proxy's `Withhold` by marker on `laneSubjects()[1]`, both holds dropped before the next scan). Its mutant 33 spans the bus's answer book; the integrator runs it.
  - step 6's `TestARunCutsBeforeASubjectOnlyASinglePublishTakes` in `lane_window_test.go`.

## Writable paths

Every file of `internal/dispatch/outbox` (`.go` and `THROUGHPUT.md`) except `message_ids_test.go` and `message_ids_takeover_test.go`, which another worker is splitting now. Nothing outside `internal/dispatch/outbox`; if the compiler names a file outside it, report it.

## Acceptance

- Under the lock, from `packages/envoy`, with Postgres as the rules say: `go test -count=1 -race -run '^(TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop|TestAStoppedPassDrainsItsLaneBatchBeforeReturning|TestAStoppedPassRecordsEveryAnswerItsLaneBatchGives|TestALaneBatchSettlesItsOwnerWithoutWaitingForAnotherOwner)$' ./internal/dispatch/outbox/` passes; every test of `lane_window_test.go`, `order_test.go`, `window_test.go`, `lane_batch_state_test.go`, `core_denied_test.go`, `lease_test.go` and `throughput_test.go` by name, with `database_skips=0`, with each failure reported and classed: wants the bus's side (name the behaviour), or yours.
- `go vet ./internal/dispatch/outbox/` with no tag and `-tags natslive`; `gofmt -l` clean.
