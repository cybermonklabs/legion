# Part C: the owner-lock step and the turn queue

Read `local://c1-part-common.md` first; it applies here.

**Worktree and branch:** `/legion/scratch/tmp/c1-turn`, branch `legion/INFRA-7303-c1-turn`, scratch branch `legion/INFRA-7303-c1-turn-scratch`.

**Paths (under `packages/envoy/internal/dispatch/` unless named whole):**
- `store/turn.go`, `store/ownerlock.go`, `store/writebatch.go`, `store/lock_sql.go`;
- their tests in C1: `store/turn_owner_keys_test.go`, `store/owner_keys_test.go`, `store/owner_lock_gate_contract_concurrency_test.go`, `store/writebatch_test.go`, `store/lock_sql_test.go`, `store/lock_sql_resolution_test.go`, `store/classof_test.go`, `store/key_statement_test.go`;
- the removal of `events/owner_rows.go`, with `events/broker.go`, `events/broker_test.go` and `events/BUILD.bazel`;
- `packages/envoy/internal/textcheck/turn_tries_test.go` and its `BUILD.bazel`;
- `docs/block_index_timed_test.go` (its owner-lock statement becomes the try);
- in `store/statement_timeout.go`, only the hunk of the doc comment above the lift that names the registry's wait over owner keys (`mayDependOnRelation`). The removal of `ExecSessionLockWait` there is not yours, and neither is the removal of `LockBatch.QueueReadAsOwner`.

**Registry names your callers need that part A left out** (start from these): `OwnersTryLock`, `AdvisoryLine`, `Tries`, and the owner-lock texts of decision (A) below. `#21617` put the statements over several keys (`TryKeys`, `WaitKeys`, `QueueKeys`, `KeyStatement`, `KeyAnswer`, `OwnerLocks`) under `//go:build testhooks`, with `_nohooks` twins. Your part gives them a production caller: take the build tag off each file whose names production code now calls, and delete its `_nohooks` twin.

**What C1 already does in these files, which stays:**
- The owner-lock step goes through `LockBatch.QueueKeys`, `TryKeys` and `WaitKeys`, with a try on every key a turn's opening takes, one test over every such key (`TestEveryKeyATurnOpeningTakesHasItsRowsTry`), and `WaitKeys`' text in `reviewedLockTemplates`.
- Decision (A): `QueueLockOwners` goes onto the registry's key wait; `OwnerLockStatement` and `OwnersLockShared` are the key-wait texts. The keys are taken in `owner_lock`'s order (its distinct `hashtext` ascending), with the cross-path test that shows no 40P01 and its failing control; `public.owner_lock` stays for the previous release, and an old build's waiter sites keep its text; the lift with no extra round trip on the `WriteBatch` path.
- INFRA-7423's rules 7 to 13 for the step, in `/legion/scratch/tmp/infra7423-rules-b80e7e75.md`: each has its code and its test in C1. Among them: a wait without the queue's own limit still lifts the default `statement_timeout`; the busy lock of a wait over several keys is `Listed()[len(Granted())]`, with a guard for an empty `Listed()`; `tryAndRead`'s order of reads; `ErrNotRead` is a failure, never busy; `lockOwnersAt` keeps `level.failed`; one call can mix issues, documents and projects, and stays one statement; no more round trips than today.
- The `standFor` rule: where the context ended and the batch answered 57014, the error wraps both (`fmt.Errorf("wait in line for %s: %w: %w", name, ctx.Err(), err)`); where the queue's limit is set, the context is alive and `Close` answers 57014 beside `ErrNotRun`, the owner is busy. `TestAWriterInLineEndsWithItsClientAndTheNextGoes` stays green.

**Main changed these files after `da4da259`:** #20941 (the queue's release after 10 s), #21096 (`sharedAt` and `yields` gone, `stopsOthersAs` and `yieldsAt` new, in `turn.go`, `turn_order.go` and `turn_queue.go`), #21768 (a create and a board move take the owner locks first and then only try `boardrank.Lock`; `KnownCycles` and `boardrank.LockLast`, `TryRankKeys` and `WaitKey` gone), and any later change. Keep main's forms and put C1's owner waits on top, as C1's own merge of `da4da259` did.

**Checks of your own, at your head on the build cluster:** every store test whose name starts with `TestTurn`, `TestAWriter`, `TestTheQueue`, `TestOwner`, `TestAnOwner`, `TestEveryKeyATurn`, `TestTheWriteBatch` or `TestALockSQL`, and every test in `turn_*_test.go`, `ownerlock*_test.go`, `owner_*_test.go` and `writebatch_test.go` (find the names; run them with one `store_test_shard_1 --test-arg '-test.run=^(...)$'`, since the filter overrides the split); the events, textcheck and docs test targets you touch; and the api keyed-write guard. Then the fault that matters: break one of rules 8 to 10 in a local copy, run its test, and show that it fails; send me the run ids.

**Body:** **Change** names the owner-lock step, decision (A), and the rules. **Not proven** names what no test here reaches, such as INFRA-7423's queue cases and random plans, which its tester runs on this head.
