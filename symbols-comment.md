**The #6859 symbols that #6846's diff uses**, read from #6846's merge onto H12: `legion/INFRA-7303.trial-6859m9` `7c1b98c6`, where H12 `675caeb3` is #6859 merged with main `27881922`.

Each one the partition lists is in part A. #6846's diff names nothing that part B, C or D defines.

| Symbol | Defined in, at H12 | Part | #6846 files that use it |
|---|---|---|---|
| `store.ExecLockWait` | `store/statement_timeout.go` | A | `store/meaning_vectors_partitions.go`, `store/text_tree_partitions.go`, `store/lock_waits_test.go` |
| `store.ExecLockWaitTag`, `store.LockWaiter`, `store.WriteBatch.QueueLockWait` | `store/statement_timeout.go` | A | `store/lock_waits_test.go` |
| `store.LiftDefaultStatementTimeout`, `store.SaveStatementTimeout`, `store.RestoreStatementTimeout` | `store/statement_timeout.go` | A | `docs/load_fold_test.go` |
| `storetest.LockWaitRoleDefault`, `storetest.LockWaitPastTheDefault`, `storetest.SetRoleDefault`, `storetest.HoldPastTheDefault` | `store/storetest/lockwait.go` | A | `embedqueue/lock_waits_test.go`, `access/lock_waits_test.go` |
| `testdb.WithRoleStatementTimeout` | `testpg/testdb/testdb.go` | A | `store/advisorystore/lockwait_test.go`, `store/lock_waits_test.go` |
| `cievents.lockReceiptObject` | `cievents/repair_receipts.go` | none yet: H12's conversion of the lock main's #12616 added, which came after the partition; it is a converted call site, as A's are | `cievents/repair_receipts.go` |
| the `lockwaits` analyzer's unexported names (`reason`, `site`, `located`, `reader`, `takesALockThatWaits`, `rowLockWaits`, `normalSQL`, `calleeObject`, `foldedLocals` and others) and the constants of `store/lock_waits_test.go` | `lint/lockwaits/*.go`, `store/lock_waits_test.go` | A | the same files, which #6846 edits |

**#6846 needs A's code, not only these names.** Its diff edits 111 of the 412 files #6859 changes, 27 of them files #6859 adds, and 90 of the 111 are in A alone.
The dependency runs from #6846 to A: #6846 rewrites A's lock-wait helpers to send their statements through the registry (`advisorystore.QueueLift`), and turns A's advisory-lock call sites into registry takes. `advisorystore`'s own non-test code names no #6859 symbol.
- `store/statement_timeout.go` (A+D): #6846's 11 hunks change only A's declarations. `LiftDefaultStatementTimeout`, `SaveStatementTimeout` and `RestoreStatementTimeout` become `advisorystore`'s, `QueueLiftDefaultStatementTimeout` and `WriteBatch.QueueLockWait` go through `advisorystore.QueueLift`, and the bare `QueueLockWait` is deleted. D's `StatementTimeoutConfig`, `ReadOnlyConfig`, `QueueBoundedRead` and `QueueStatementTimeout` appear only as context.
- `processes/processes.go` (A+B) and `store/pool.go` (B+A): the hunks change only A's converted call sites, `LockRegistry` and `Pool.TakeGraphQLSlot`.

**Part D: two test files must carry #6846's changes if D lands after #6846.** #6846 edits D's own test code in two files so that it accepts the statements the registry sends:
- `docs/load_fold_test.go`: `waitBounds.earlyEnd` counts the lift, save and restore statements (`liftAround`) as no early session timeout.
- `api/expert_press_trace_test.go`: each statement count adds `registryClockStatements`, the one `select clock_timestamp()` in each batch that holds a registry take.

If D lands after #6846, D needs these two changes, or its tests fail against the registry. If D lands first, #6846's merge carries them.
The other D files #6846 edits change no line #6859 changed: `graphcensus/projects_backfill.go`, `store/text_tree_partitions.go`, `store/text_tree_partition_repair_test.go`, `store/storetest/storetest.go` and `store/README.md`.
No #6846 test relies on D's role-default migration: each test sets the role default in its own database (`storetest.SetRoleDefault`, `testdb.WithRoleStatementTimeout`).

**Parts B and C:** no symbol. `processes.md` and the `BUILD.bazel` files change no #6859 line, except that #6846's line in `storetest/BUILD.bazel`'s `srcs` sits beside #6859's line there, a file Gazelle writes.

**How the list was made.** A throwaway Go program type-checked the 44 packages, tests included, that #6846's diff touches at `7c1b98c6`. It recorded each envoy package-level symbol, method and struct field that an identifier in #6846's 13,171 added lines refers to: 1,508 symbols. A symbol counts as #6859's when it is declared at H12 and not at main `27881922` (45 symbols), or declared at both with a different signature or value (none).
Not covered: SQL text inside strings, and names in Bazel or Markdown files.
