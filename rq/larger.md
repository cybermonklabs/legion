**The larger package tests of CI** ran three times before this head. Each failure that came from this change is repaired.

At `e62e1f8b8c73` ([job 164898628586](https://github.com/cybermonklabs/legion/actions/runs/53248048592/job/164898628586)), 447 of 452 passed, both two-build targets among them. I compared the five with 29 failed runs of the same hour from other pull requests:

- `dispatch_issue_list_test`: two tests wait until their time limit for a page of `GET /api/v2/issues?changed_after=…` that does not come. Six other pull requests have the same failure, so it comes from `main`: #22141 caused it. #22479 repaired it, and this head holds that.
- `dispatch_test_shard_17`: `TestShutdownAtADeploymentsGraceWaitsForAWriteReleasedAfterTheExitDeadline` read a lock statement that #22056 had changed. #22318 repaired it, and this head holds that. Four other pull requests have it.
- `composed_workflows_test`: an older server had begun a fill of keys that migration `20270101135900` of #20481 refuses. #22244 repaired it, and this head holds that. Four other pull requests have a failure of this target.
- `textarea-undo.e2e.ts:679`: the typed keys came more than 500 ms apart. Its target failed in four other pull requests.
- `TestARestoreWhoseMarksAreAboveItsTransactionCounterAppliesThem` passed, in 64.3 s of its 60 s. 55 s went into its case `contraction/before`, which builds a database from all migrations but one, beside another test that does the same. No other run of the 29 shows it. The ten migrations of this change took 0.15 s together in another test of the same run.

`ci` at the same commit ([job 164898635092](https://github.com/cybermonklabs/legion/actions/runs/53248048585/job/164898635092)) passed 1,206 of 1,207. `contracts_test` of `api/tests/asks` failed, because #22032 added `labels` to an answer and not to its recorded example. #22344 repaired it, and this head holds that.

At `88b19d794bef` ([job 164861978137](https://github.com/cybermonklabs/legion/actions/runs/53236607512/job/164861978137)), 447 of 452 passed:

- `dispatch_twobuild_previous_test` failed because of this change: four tests of `twobuild_tuple_stores_test.go`, which #21158 added on `main`. They run the older release alone on the new schema. It reads a document's `scope` row in `refs_grammar_owed` and leaves the one in `refs_forms_owed`, and the tests waited for that one to go. Now they wait until either queue has lost it. No link was wrong.
- `steps.e2e.ts:911` failed in 14 other runs of the same three hours, `composed_workflows_test` in 4, and `textarea-undo.e2e.ts:679` in 6.
- `TestAwarenessClientsThatLeaveFreeTheRoomsBoundAtOnce` in `docs` lost a test connection. It failed once on `refactor/infra-4896-replica-writes` too.

At `a46f126b372e` ([job 164751191128](https://github.com/cybermonklabs/legion/actions/runs/53202040160/job/164751191128)), 457 of 462 passed:

- `dispatch_twobuild_same_test` failed because of this change: a wait for the links of a late question ran out of time. The test's wake signal did not reach the pass that drains `refs_forms_owed`. It reaches both passes now. That pass idles at most 30 s, as the block-index pass does on `main`, so the wait in production is the same.
- Four browser tests failed there, and their targets passed in the later run: `conversation-tree-first-paint.e2e.ts:206`, `issue-page-dashboard.e2e.ts:1046`, `ask-card-rewrite-place.e2e.ts:2619` and `decision-records.e2e.ts:174`.
