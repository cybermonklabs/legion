# Lock order model

The transactions of the Legion daemon take many kinds of Postgres lock: on a project, on a tree of issues, on admission, on single checks and on rows.
This model states one order in which they take them, for the trees and the projects of one database.
It checks that transactions in this order never wait for each other in a circle, that no row of an issue is written outside the locks of its tree, that a move holds the locks of both of its trees, and that transactions of different trees and projects stay apart.

The order is the one that the daemon is moving to.
[What main does today](#what-main-does-today) lists where the code differs from it.

## Files

| File | What it holds |
| --- | --- |
| `lock_order.qnt` | The model. `LOCK_ORDER` is the order, and `WORKS` holds the transactions. |
| `lock_order_checks.qnt` | The instances that the checks run. |
| `faults/` | The planted faults, each a patch of `lock_order.qnt` that breaks the property that the manifest names. |

## The order

A transaction asks for the first lock that it still lacks.
Inside one class it asks in the order of the keys.
Paths are below `packages/daemon/internal/`.

| Class | Key | Mode | Go or SQL that takes it |
| --- | --- | --- | --- |
| `leader` | Project | Shared. A boot takes it exclusive. | `platform/pg/opening.go`, `Pool.TakeEpoch` in `platform/pg/gate.go` |
| `engine` | A key of a task | Exclusive | `LockEngineKeys`, `platform/pg/statement.go` |
| `barrier` | Project | Shared with tree keys, or exclusive without them | `legion_take_trees`, `legion_take_exclusive` (`store/migrations/20261212082621_tree_locks.up.sql`) |
| `tree` | Tree | Exclusive | `legion_take_trees` |
| `admission` | One for the database | Exclusive | `LockAdmission`, `store/scoped.go` |
| `pull_request` to `session_evidence_table` | One check | Exclusive | `platform/pg/locks.go`. For `pull_request`, `legion_take_pull_request_keys` in the migrations, which no Go code calls yet |
| `worker.order` | Issue | Shared by writes of ends. A task start takes it exclusive, in a transaction of its own that asks for no other lock. | `TakeWorkerOrderShared`, `platform/pg/locks.go`; `NumberTaskStart`, `store/claims.go` |
| `outbox row` | Row | Exclusive | `ClaimRow`, `record/store_outbox_leases.go`; `DropCatchUps`, `record/store_outbox_catchups.go` |
| `selected_claims.owner` | Project token | Exclusive | `LockSelectedClaimTokens`, `record/selected_claims.go` |

Two places need a reason:

- **The rows of an issue have no place.**
  Handlers write them at any time once the transaction holds its barriers and its tree keys.
  The model lets them, and the checks show that this is safe.

- **`selected_claims.owner` is last, after the rows.**
  The write that takes it runs at the end of each transaction, before its commit (`selectedClaimPublication.finalize`, `daemon/selected_claim_states.go`).

`NEVER_WAITED_FOR` names the other four classes.
Three are only tried, so nothing waits for them.
The `migrate` lock is taken before the daemon serves.

`TestEveryAdvisoryLockClassHasAPlaceInTheLockOrderModel` in `platform/pg/lockorder` reads the two lists.
It fails when the daemon's code has an advisory lock class that they do not name.
The three facts that take every class that guards one check take a new class of `LOCK_ORDER` too, unless `WIDE` or `ROWS` names it.

## What the model states

Two projects share a database.
P has the trees P1 and P2, and Q has the tree Q1.
The issues i1, i2 and j1 begin in these trees.

| Model action | What it states |
| --- | --- |
| `asks` | A transaction asks for its next lock. It gets the lock, or it waits behind each transaction that holds it in a conflicting mode or asked for it earlier in such a mode. |
| `reads` | Once it holds its barriers, it reads the trees of its issues (`legion_tree_scope`). To them it adds each tree that it moves an issue to. |
| `runsAgain` | It finds that it needs more than it holds: every row of the project, or a tree of another project. It writes nothing, lets every lock go and runs again with the wider scope (`treelock.Take`, `treelock.Next`, `store.TransactScoped`). |
| `commits` | It lets every lock go. A move gives its issue another tree. |

`WORKS` has 21 transactions:

| Transactions | Scope |
| --- | --- |
| Facts of one tree and of two trees, and facts that drop catch-ups | Tree keys |
| A fact of P that also writes an issue of Q | Tree keys of both projects, after a first run that finds the second |
| Facts that find that they need the whole project | Tree keys, then the exclusive barrier |
| A fact of each tree that takes every class that guards one check | Tree keys |
| A fact that takes a slot, and an admission pass of each project | The exclusive barrier, then `admission` |
| Moves of an issue to another tree, in one project and between two | The exclusive barrier of each project |
| The lease of an outbox row that holds a catch-up | No barrier |
| Two sweeps, each of which tells the architects of two issues about messages that a consumer moved past | No barrier |
| A boot that takes the leader epoch | No barrier |

## Properties

| Property | Kind | Claim |
| --- | --- | --- |
| `noWaitCycle` | hold | No transaction waits for itself through others. |
| `rowsWrittenUnderTheirTree` | hold | A transaction that holds a row of an issue also holds the barrier of that issue's project: exclusive, or shared with the key of the tree that the issue is in now. |
| `movesHoldBothTrees` | hold | A transaction that is about to commit a move holds the locks of the tree that the issue leaves and of the tree that it enters. |
| `treesShareNoRow` | hold | Two transactions under the keys of different trees never wait for each other at a row. |
| `projectsShareOnlyAdmission` | hold | Two transactions of different projects wait for each other only at the lock of admission or at the lock of one check. |
| `twoTreesAtOnce` | witness | Two facts of different trees of one project hold all that they need at the same time. |
| `everyTransactionEnds` | hold, temporal | Each transaction commits at last, if each keeps taking the steps that it can take. |

## Planted faults

Each fault breaks the property that its row names.
The steps are those of the shortest counterexample to that property.
`pass-takes-no-barrier` also breaks `rowsWrittenUnderTheirTree`, in 3 steps.

| Fault | What is wrong | Breaks | Steps |
| --- | --- | --- | --- |
| `pass-takes-no-barrier` | An admission pass takes the lock of admission and no barrier, and then the rows of several trees. A fact holds one of these rows and asks for admission. | `noWaitCycle` | 8 |
| `exclusive-takes-a-global-lock` | The exclusive barrier of each project also takes one lock that all projects share. | `projectsShareOnlyAdmission` | 8 |
| `facts-write-the-stream-position` | Each fact also writes one row that all facts share, the position of its stream. | `treesShareNoRow` | 10 |
| `facts-run-exclusive` | Each fact takes the exclusive barrier and no tree key. | `twoTreesAtOnce` | None: no state reaches it |
| `tree-keys-unsorted` | A fact of two trees takes their keys in any order. | `noWaitCycle` | 10 |
| `tree-keys-before-the-barrier` | A fact reads its tree and takes the key before its barrier. A move gives the issue another tree in between. | `rowsWrittenUnderTheirTree` | 11 |
| `barrier-raised-in-place` | A fact that needs the whole project asks for the exclusive barrier and keeps its shared one. | `noWaitCycle` | 8 |
| `second-barrier-in-place` | A transaction that finds a tree of another project asks for that barrier and keeps its first one. | `noWaitCycle` | 10 |
| `row-dropped-before-its-lock` | A fact deletes a queued catch-up before it takes the lock of the catch-ups. The lease of that row takes the two in the other order. | `noWaitCycle` | 9 |
| `move-forgets-its-destination` | A move reads the trees that its issues are in, and not the tree that it moves one to. So it can commit without the barrier of that tree's project. | `movesHoldBothTrees` | 16 |
| `sweep-tells-one-issue-at-a-time` | A sweep takes the lock of the notice and then the outbox row of one issue, and only then those of the next issue. Two sweeps take the issues in different orders. | `noWaitCycle` | 8 |
| `second-run-stays-narrow` | A fact that found its keys too narrow runs again with the same keys. | `everyTransactionEnds` | 5, which repeat for ever |

## What main does today

Five faults state what main does today.
Each goes when the daemon takes its locks in the order above.

| Fault | Today |
| --- | --- |
| `pass-takes-no-barrier` | `store.TransactAdmission` takes the lock of admission and no barrier. A pass avoids most of the circles: it skips an issue that another transaction has locked (`LockCurrentIssue`), and most facts that need admission take its lock before they write (`admissionFirst`, `admit/handlers.go`). No two transactions that the daemon runs today are known to close such a circle. |
| `exclusive-takes-a-global-lock` | `legion_take_exclusive` takes `legion.apply_fact` after the barrier. |
| `facts-write-the-stream-position` | A fact from a stream writes the position of its consumer (`RecordStreamPosition`, `record/intake_sql.go`). |
| `facts-run-exclusive` | `applyFact` in `intake/facts.go` runs each fact under the exclusive barrier. |
| `sweep-tells-one-issue-at-a-time` | One transaction gives up all the messages that a consumer moved past (`giveUpPassed` in `intake/giveup.go`, `SweepPassedFailures` in `record/intake_failures.go`). For each message of an issue, `tellGiveUp` takes `intake_give_up_notice` and then writes an outbox row. So from the second issue on, it takes an advisory lock after a row. It goes in the order of the stream, not of the keys. Two such sweeps at once could wait for each other. A daemon sweeps the consumers of its issue events one after another (`failureSweep.pass`), so this does not happen today. |

Main also has no transaction that takes the barriers of two projects.

## Bounds

At `ci`, any two of the 21 transactions run beside each other, each once.
At `deep`, any three do.

A wait that needs more transactions than that is not checked.
Such a circle would still need a transaction that asks for a lock out of order.

## Assumptions

- **Waiting is first come, first served.**
  A request waits behind every earlier conflicting request, also behind one that Postgres could pass over.
  To break a circle, Postgres can move a waiter forward in the line.
  The model does not, so it is stricter.

- **A transaction asks once for each lock.**
  Postgres puts a holder that asks for a stronger mode at the front of the line.
  Only the fault `barrier-raised-in-place` has such a holder.
  Its shortest counterexample pairs that holder with an admission pass that only waits, and Postgres would let the holder go first.
  With a fact of the same issue, it waits in a circle under either rule, in 10 steps: each holds a lock that the other waits for.

- **Keys have one order.**
  The SQL sorts keys by hash, so two keys with the same hash are one lock.
  The model gives each key its own place.

## What the model leaves out

- The tree fence, the trigger that refuses a row of a tree whose key the transaction does not hold.
  `rowsWrittenUnderTheirTree` shows what the order gives without it.
  The fence does not check a transaction under the exclusive barrier or one with no barrier.

- The lease of an outbox row as a write of its tree.
  The lease takes no barrier and no tree key, and only the classes `outbox.lifecycle` and `outbox.catch-up` guard it.

- Writes of ends that ask for `worker.order` at another place than the table's.
  A transaction asks for it at each end that it writes, so it can ask after a row and for several issues in any order.
  Only a task start takes the lock exclusive, and it holds no other lock and asks for none, so no circle runs through it.
  `TestEndsOfSeveralIssuesNeverBlockEachOther` in `record/end_order_test.go` shows that against Postgres.

- Other writers on main that take no barrier.
  `store.Transact` takes none, and many writes run through it, such as `FinishPodReplacement` in `store/pod_replacement.go`.

- The locks inside one daemon process: the engine's queues and the fact gate.

- Locks on rows that belong to no issue, such as the counters of `state_publication`, and locks on tables and indexes.

- Deadlock errors, timeouts and lost connections.

- The comparison with the Go.
  The test in `platform/pg/lockorder` compares the names of the classes.
  No test compares the order in which the code asks for them.

## Run it

```sh
bazel test //tests/models:formal_model_lock_order
bazel test //packages/daemon/internal/platform/pg/lockorder:lockorder_test
```

The first target runs the `ci` depth.
TLC goes through every state of the pairs: 26,001 states.
The simulation draws seeded behaviours.
The `stage` of each fault in `manifest.json` names which of the two looks for it.
TLC looks for the faults that the simulation can miss in 2,000 samples.
`models run lock-order --depth deep` also checks `everyTransactionEnds`, with the tools that [Tools](../README.md#tools) names.
