**Outcome:** A write of the issue graph no longer waits for a write on an unrelated tree of another project. A move of a large tree holds up none of the other projects' creates, closes and plan writes.

**Why:** Each write of what an issue waits for or inherits held two locks that all such writes shared. One existed only for builds that locked no issue trees. The other let one commit at a time compute the priorities, repository and components that issues inherit. ([INFRA-10576](https://dispatch.theorem.dev/INFRA-10576))

**Change:**

- No write takes the advisory key `dispatch-issue-dependencies-deployment`. It is gone from `treelocks`, from the lock registry and from the five database functions that took it.
- A write that holds the locks of its issue trees takes the key of `priority_members` and `issue_resolved` shared. The database does not trust it: `dependency_trees_hold` tries each tree lock that the computation needs, and the rows of the issues that it computes. A write that lacks one ends with SQLSTATE 40001 and runs again, up to three times, then answers `503 WRITE_CONFLICT`.
- Every other transaction that computes those rows (an earlier build, a seed, SQL by hand) still takes that key alone and waits for each marked write.
- The registry of server processes refuses a process below block schema 25 also while no plan needs work of another issue, and also when it changes its stored version.
- A reversal of a `/going` run that ends with `503 DOC_SERVICE_UNAVAILABLE` names the issues that it reversed before.

**Two facts that removing the key rests on**, read again just before the merge:

1. Every live process holds #17076, the first release that locks issue trees (`9ece91b1d39782a77a81df14d281953db518ac14`). `dispatch api --path /api/v2/server-processes` at 07:31Z on 2 January 2027: all four run `750766b914174612a2bb9614979a54d2dca9f76d`, which holds it.
2. The rollback floor holds it too. `rollbackFloorRelease` (`packages/envoy/cmd/dispatch/twobuild_step_test.go:24`) is `328134a6d8647e883f0ed6560cbe0c73fed35528`, and `git merge-base --is-ancestor 9ece91b1d3 328134a6d8` exits 0.

**Proven by:** the four tests of the issue's check and three tests of the races beside them, run on the deployment's runner at this head (`## Verification`), and the route tour, in which the database refuses each graph write that does not hold its trees.

**Not proven:**

- That two writes of one project never wait for each other. A move and a status change still do: each takes the owner lock of its project, because each can change the project's delivery order.
- How often a write under load answers `503 WRITE_CONFLICT`. A marked write never waits for a row that it computes, so a move of a large tree whose issues are written all the time can meet one in each of its three runs. Production's `envoy_dispatch_write_conflicts_total` will show it.
- The live test of the daemon that serves Dispatch of block schema 23 (`TestQualifiedReferencesAcrossTwoDispatchBuilds`) compiles and did not run. It needs that earlier build.

## Contract change census

Searches: `rg` over this repository, and GitHub code search over the owners `cybermonklabs`, `theorem-labs` and `sjawhar`, for `deployment-issue-dependencies`, `dispatch-issue-dependencies-deployment`, `tree_lock_conflicts_total` and `qualified-need floor`. Only files of this repository match.

- **The advisory key `dispatch-issue-dependencies-deployment`.** Takers until now: `treelocks.Lock` and five functions of the database. None is left (`TestNoWriteWaitsForTheOldDependencyLock`). The release before still takes it shared, which nothing meets any more.
- **The advisory key `dispatch-priority-members`.** `priority_members_lock`, `priority_members_lock_shared`, `priority_members_trigger_lock` and the new `dependency_trees_hold` take it. Every writer that does not set `dispatch.dependency_locks` keeps its mode.
- **The series `envoy_dispatch_advisory_lock_*{lock="deployment-issue-dependencies"}`** end. No dashboard, alert or program in the searches reads them.
- **`envoy_dispatch_tree_lock_conflicts_total`** keeps its name and labels. Its help text says what it counts now.
- **The reader floor of `server_processes`.** Its writers are `processes.admit` and `processes.RefreshSchema`, which pass the block schema of their build, and test fixtures. Each fixture names version 25 now, or goes past the floor's trigger because the test is about a process or a block schema from before it. The words of the refusal change; only tests read them.
- **`503 WRITE_CONFLICT`** can now come from the commit of a graph write. Each route that commits one already declares it and answers it with `Retry-After: 1`.
- **Rollout:** any order. The migrations run before the new build serves, and the build before keeps working on them (the two-build tests).

## Verification

The check's two commands at `d2afd0d4dc5756fb35f870752ae69576495fecb7`, all seven tests:

```
--- PASS: TestACreateUnderAParentCommitsWhileAReparentInAnotherTreeIsHeldInItsRecompute (1.66s)
--- PASS: TestAMarkedRecomputeRefusesAStatusOrEventWriterBeforeCopyingItsFields (2.11s), 4 cases
--- PASS: TestAMarkedRecomputeStoresNoRowOfATreeItDoesNotHold (1.20s), 7 cases
--- PASS: TestNoWriteWaitsForTheOldDependencyLock (4.01s), 57 cases
--- PASS: TestTwoBuildsCommitOneOfAPlanWriteAndALinkThatCloseARing (33.73s), 4 cases
--- PASS: TestTwoBuildsCommitOneOfTwoWritesThatCloseARing (23.36s), 6 cases
--- PASS: TestTwoBuildsThatWriteAtOnceKeepTheStoredRowsEqualToTheWalk (22.99s), 16 cases
```

Each control is command 1 on a commit that leaves out one part:

- **The code of `main`, with the new tests** (`4269efe134`). `TestACreateUnderAParentCommitsWhileAReparentInAnotherTreeIsHeldInItsRecompute` fails: "the reparent holds the key of priority_members as [ExclusiveLock], want it shared", then the create gives up waiting. Run alone, `TestNoWriteWaitsForTheOldDependencyLock` fails in every kind of write.
- **The key taken alone again** (`fcef93a4f1`). The same create gives up waiting.
- **No check of the trees** (`8bf39786f3`). All seven cases of `TestAMarkedRecomputeStoresNoRowOfATreeItDoesNotHold` fail.
- **No lock of the rows** (`e3b8d23446`). All four cases of `TestAMarkedRecomputeRefusesAStatusOrEventWriterBeforeCopyingItsFields` fail. The move answers 200 and `priority_members` keeps the old values: `fields_differ priority=p-01 issue=BELOW1-2 stored=(… status=todo … last_seq=0 …) issue=(… status=in_progress … last_seq=1 …)`.

Before the change, on `main` at `5fbfd6df6b`: `unrelated_trees_test.go:96: 2 backends hold or want the deployment's dependency lock while both writes are open, want none`.

On PostgreSQL 17.12, `dependency_trees_hold` passes while another write waits for the tree that its caller holds, and refuses a caller that holds no tree: "a write does not hold the tree of R, which another write holds".

Wider runs on the deployment's runner:

- **All 17 `cmd/dispatch` targets that had hit a time limit**, on `ef06b0a9a6` and on `main` at `cb627055fe`, started together. This change: 16 pass (run `20270102T064952Z-ef06b0a9a673-fa29`). `main`: 13 pass (run `20270102T064951Z-cb627055feb4-3788`). `dispatch_issue_list_test` fails on both with the same time limit.
- **These failures follow the speed of the runner.** Rendering one API document, which uses no database, took a median of 637 ms in the first run and 1842 ms in the second. An earlier pair had the slow runner on this side, and then this side had the failures (`20270102T063356Z-a38c26cd0177-2b35`, against `20270102T062500Z-c397c9d72e4e-a7b7`).
- **A close costs the same.** `TestManagingParentResumeRefusals`, three times on each tree in turn on one machine: 16.36, 15.89 and 17.22 s on `main`, 16.50, 16.49 and 16.83 s here.
- **The rest of what this change reaches**: every package of the store and the order of the locks (`20270102T064130Z-b95bc4ac1a22-b76f`), the tests of two builds (`20270102T065337Z-a38c26cd0177-bb01`), and the API tests without search (`20270102T064952Z-ef06b0a9a673-c777`, `-2a63`, `-df6d`). They ran on earlier commits of this branch; what came after them is the merge of `main` and two lines of tests. Two targets failed only on the cap of 60 s for one test, and no test in them failed. Two tests had a wrong fixture, and the last commit repairs both. One of them, `TestMilestoneTasksAreExclusiveAndMustBeInThePlan`, is red on `main` too.
- **Eight shards that failed in CI's "Larger package tests" at `ef06b0a9a6`**, most of them on a time limit, ran on both trees (`20270102T071413Z-ef06b0a9a673-036e`, `20270102T071415Z-cb627055feb4-0a81`). They end the same: that milestone test alone fails.

Checks: `dispatch results --issue INFRA-10576`, at `d2afd0d4dc5756fb35f870752ae69576495fecb7`.
