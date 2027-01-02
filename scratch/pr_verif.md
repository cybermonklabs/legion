
## Verification

The check's two commands at `@HEAD@`, all seven tests:

```
@CHECK@
```

Each control is command 1 on a commit that leaves out one part:

- **The code of `main`, with the new tests** (`4269efe134`). `TestACreateUnderAParentCommitsWhileAReparentInAnotherTreeIsHeldInItsRecompute` fails: "the reparent holds the key of priority_members as [ExclusiveLock], want it shared", then the create gives up waiting. Run alone, `TestNoWriteWaitsForTheOldDependencyLock` fails in every kind of write.
- **The key taken alone again** (`fcef93a4f1`). The same create gives up waiting.
- **No check of the trees** (`8bf39786f3`). All seven cases of `TestAMarkedRecomputeStoresNoRowOfATreeItDoesNotHold` fail.
- **No lock of the rows** (`@ROWSHEAD@`). All four cases of `TestAMarkedRecomputeRefusesAStatusOrEventWriterBeforeCopyingItsFields` fail. The move answers 200 and `priority_members` keeps the old values: `fields_differ priority=p-01 issue=BELOW1-2 stored=(… status=todo … last_seq=0 …) issue=(… status=in_progress … last_seq=1 …)`.

Before the change, on `main` at `5fbfd6df6b`: `unrelated_trees_test.go:96: 2 backends hold or want the deployment's dependency lock while both writes are open, want none`.

On PostgreSQL 17.12, `dependency_trees_hold` passes while another write waits for the tree that its caller holds, and refuses a caller that holds no tree: "a write does not hold the tree of R, which another write holds".

Wider runs on the deployment's runner: @WIDER@

Checks: `dispatch results --issue INFRA-10576`, at `@HEAD@`.
