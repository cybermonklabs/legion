**Outcome:** Dispatch's database no longer holds the old design step `decisions` or the document role `decisions`, and Dispatch's readers no longer filter them out.

**Why:** INFRA-10507. Since December no build of Dispatch that can serve stores this step: each write drops it. But the database still admitted it, and a dozen readers filtered it out. Each filter was one more old form to keep in mind.

**Change:**

- **Five migrations** clear the stored values and narrow the checks of `projects.gated_steps`, `design_gates.step` and `artifacts.role`. From then on, an insert of the old value fails. The two that lock a table which each save needs give up after half a second and try again, so no write waits long behind them.
- **A document that had the role `decisions`** at the slug `decisions-md` loses only the role. If a document has that role at another slug, the migration stops before the check narrows, and its error lists the ids. The older release keeps serving and can still change that document.
- **The daemon's API** no longer lists `decisions` among the values of `gatedSteps[].step`. No daemon that may still run sends it.
- **What stays as it was:** Dispatch still takes `decisions` in a write of a project's gated steps or of an issue's design gates, and drops it. A read with `as_of` still answers the old role for a document that was retired after that time. For any other document it no longer answers that role.

**Proven by:** the store tests of the migrations, and a run of an older and a newer Dispatch on one database, both under "Verification".

**Not proven:** the head below differs from the last tested commit, `06531145`, by a merge of `main` at `7d3247d7`; of the suites below, none has run again after that merge. This change also does not show that the daemon's own database is free of the step: the daemon keeps its filters, and its rows leave in a pull request of their own (plan task `daemon-step`).

## What stays, and why

- **`design-gate-rows`**, for the daemon alone: its rows of the old step, and the filters that pass over them.
- **`steps-write-admits`**: the two writes that take the step and drop it. A later pull request removes them.
- **`decisions_documents()` and `refs.DecisionsDocumentShape`** still accept the role beside the slug. They go together in the form `decisions-documents-fn`, because an older build still calls the function.

Three marks go with their lines in `root-deletes.txt`: `check-narrowings`, `contract-read-side` and `file-search-roll-repair`. The repair of `file-search-roll-repair` stays; only its mark goes. `design-gate-rows` no longer names Dispatch.

## Contract change census

- **Values in Dispatch's database** (`projects.gated_steps`, `design_gates.step`, `artifacts.role`). Writers: `PUT /api/v1/projects/{key}/gated-steps`, `PATCH /api/v2/projects/{key}`, `PUT /api/v1/issues/{key}/design-gates`, `PATCH /api/v2/issues/{key}` and the upload or rename of a document. Each writer of every build from v65.6.0 on, which is older than the rollback floor, drops the step before it stores, and gives no document the role. Readers: each filter of the old value is gone, in `api/access`, `api/core`, `api/documents`, `inbox/inboxsql`, `issuetree`, `workflowstore` and `reviewer`.
- **Daemon API:** `gatedSteps[].step` no longer lists `decisions` among its recorded values, on `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record`. The contract entry is `20270101051426_decisions-step-value-gone`. Each daemon that holds the entry `20261202213731_decisions-step-gone` never sends the value.
- **`packages/contracts`:** the export `GATED_STEPS` goes. Its three readers were in `packages/contracts/src` and now use `DESIGN_GATE_STEPS`. `DocumentRoleSchema` admits `verification` and `plan`. The field `role` of a document stays a string, because a read of a past time can still answer `decisions`. Search: `git grep -n "\bGATED_STEPS\b\|DocumentRoleSchema\b" -- packages plugins scripts skills docs tools`.
- **theorem-labs/agent-infra:** its export list names the tables and no value of the step. Search: `git grep -n "gated_steps\|design_gates\|GATED_STEPS\|'decisions'"` at `290de1e7`.
- **Rollout:** any order. The migrations run before a new process serves. An older process beside it keeps writing, since it stores no value that the narrow checks refuse. A daemon that still filters the step reads and writes Dispatch as before. A return to an older release needs no step.

## Verification

Each run names its commit. After `5065e48e`, this change lost the daemon's part, and `20270101052003` got its stop. Of the migrations, only the comment of `20270101052005` changed besides. The five migrations are the same at `0d9e3904` and at the head below.

- **The store tests, and those of `cmd/dispatch`, `inbox` and `asof`,** at `06531145`, Job `legion-rt-h52b5`: 251 of 252 targets pass, among them all 61 of the store. This run has the migrations that `main` had at `d9b6809d`. One test fails: `TestShutdownAtADeploymentsGraceWaitsForAWriteReleasedAfterTheExitDeadline`, with "no lock statement of the held write was read". It was red on `main` since #22056, and #22318, which the head below holds, repaired it.

- **Store tests,** at `0d9e3904`, Job `legion-rt-j5pkv`: 90 of 90 targets pass. They are all parts of `store_test`, the smaller store parts, `refs`, `reviewer`, `workflowstore`, `asof`, `issuetree` and `inbox`, the two checks of migration files, `gazelle_test`, `changelog_fragments_test`, the daemon's API tests and `migration-rollback-check_test`.
- **Part of the API tests,** at `0d9e3904`, Job `legion-rt-n8mk7`: all 74 targets of `documents`, `plain`, `artifacts`, `sight`, `requests`, `graph` and `access` under `api/tests` pass.
- **The other API tests and those of `cmd/dispatch`,** at `f4ae16b6`, Job `legion-rt-ptcb9`, with `changelog_fragments_test` and the daemon's `api_test`: 262 of 264 targets pass. Two tests fail:
  - `TestASyncThatADeposedDaemonStartedAnswersNoOtherCaller`, in `legion_test`, with "the refused run changed table architecture_sources". It fails the same way on `main` since #15120. #22215 repairs it.
  - `TestAgreementsOfTwoBuildsStandBesideEachOther`, in `dispatch_twobuild_previous_test`. All its checks passed, but it took 66.7 seconds and its limit is 60. It came to `main` with #20481. This change does not slow it: with the target alone, the slowest part took 56.9 seconds on `main` at `25088415` (Job `legion-rt-cbkf6`) and 51.9 seconds at `f4ae16b6` (Job `legion-rt-hhvt8`), and both runs pass.
- **The web app's `issue-tree.test.ts` and `useIssueTree.test.tsx`,** at `0d9e3904`, Job `legion-rt-k4n7w`: 120 of 120 tests pass.

- **Two builds on one database,** at `dfbbfdfd`. Both older builds drop the step from a write, so the test puts it into the database by SQL. The new build's `migrate` runs while the older build serves, then both serve.
  - Each list of gated steps, each set of gates and each document that one build wrote reads alike in the other.
  - Under load, all 6,102 writes beside v65.6.0 and all 6,216 beside v86.0.0 were answered 200 or 201. The slowest took 282 ms.
  - Control: with a check on `projects.gated_steps` that also refuses `criteria`, writes of both builds are answered 500.
- **Writes while a read holds the tables,** at `707e612f` beside v83.2.1. A transaction that had read `projects`, `design_gates` and `artifacts` stayed open for 5 seconds while the migrations ran. The slowest write took 605 ms. With the earlier limit of 3 seconds it took 3,082 ms.
- **A document that had the role `decisions`.** `TestTheMigrationsTakeEachStoredDecisionsValueOutAndRefuseANewOne` and `TestTheMigrationsStopAtADecisionsDocumentThatItsSlugDoesNotName`, in `store_test`. The second stops the migration, renames the document as the older release does, and then migrates it as the migration's text says.
- **Production** held no row of the step in the three columns at 06:12Z on 1 January.
- **Dispatch's suites before the cut.** At `1a00e1d3`, 300 of the 303 targets that this change reaches pass. Four tests in the other three failed:
  - `TestABatchTimesAnIntentToItsAnswerAndNotToItsSettlement`, `TestALaneBatchRecordedAfterItsHoldWasLostIsTimedWhenItsEventsAreSentAgain` and `TestCommentQueriesAvoidSequentialCommentsScan` failed on `main` at `467cebc2` too. #21216 and #21253 have repaired them.
  - `TestSeedThatFailsInItsVectorsLeavesThePerRowCopyEnabled` ran out of the time of its part. Alone at `bc70c5a6` it passes in 8 seconds.
- **CI** does not run most parts of the split suites on a push, so its result does not show the suites above.

Checks: `dispatch results --issue INFRA-10507`, 84b6fc4112afe8742fc174e6369f217b77972009
