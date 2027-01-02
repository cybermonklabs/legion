**Outcome:** A write of the issue graph no longer waits for a write on an unrelated tree of another project. A move of a large tree holds up none of the other projects' creates, closes and plan writes.

**Why:** Each write of what an issue waits for or inherits held two locks that all such writes shared. One existed only for builds that locked no issue trees. The other let one commit at a time compute the priorities, repository and components that issues inherit. ([INFRA-10576](https://dispatch.theorem.dev/INFRA-10576))

**Change:**

- No write takes the advisory key `dispatch-issue-dependencies-deployment`. It is gone from `treelocks`, from the lock registry and from the five database functions that took it.
- A write that holds the locks of its issue trees takes the key of `priority_members` and `issue_resolved` shared. The database does not trust it: `dependency_trees_hold` tries each tree lock that the computation needs, and the rows of the issues that it computes. A write that lacks one ends with SQLSTATE 40001 and runs again, up to three times, then answers `503 WRITE_CONFLICT`.
- Every other transaction that computes those rows (an earlier build, a seed, SQL by hand) still takes that key alone and waits for each marked write.
- The registry of server processes refuses a process below block schema 25 also while no plan needs work of another issue, and also when it changes its stored version.
- A reversal of a `/going` run that ends with `503 DOC_SERVICE_UNAVAILABLE` names the issues that it reversed before.

**Two facts that removing the key rests on**, read again just before the merge:

1. Every live process holds #17076, the first release that locks issue trees (`9ece91b1d39782a77a81df14d281953db518ac14`). `dispatch api --path /api/v2/server-processes` at @FACTTIME@: all four run `750766b914174612a2bb9614979a54d2dca9f76d`, which holds it.
2. The rollback floor holds it too. `rollbackFloorRelease` (`packages/envoy/cmd/dispatch/twobuild_step_test.go:24`) is `328134a6d8647e883f0ed6560cbe0c73fed35528`, and `git merge-base --is-ancestor 9ece91b1d3 328134a6d8` exits 0.
