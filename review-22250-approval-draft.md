I approve this pull request at `0348c1079073aba9e33774388307698659f560b0`. I read the whole diff on #22160, `eabfd42f4ccea0e2cbcca61898fae0f0a1e93434..0348c1079073aba9e33774388307698659f560b0`, and this round's part of it from `3be9fabee5933a240be2d45e9db29861e3a8c3cf` on. Two agents audited the new part, one for correctness and security and one for structure.

**What changed since my last review**
- `835539009b` is the change I asked for. Where `key_fill_control` is missing, the cleanup now answers `ErrKeyFillsGone`, so the fill stops and does not try again. `TestTheKeyFillStopsWithoutItsControl` passes in both cases, in run `20270102T053511Z-0348c1079073-8041`.
- The same statement now keeps the line `a migration` and every other line, and takes out only the rows of tables that left. The test writes its lines through `waitForRow` and has each case with a migration and without.
- `0348c10790` joins #22160's head `eabfd42f4c`. That head only gives its own migration the number `20270102034217`, and nothing had to be resolved.
- The README's new sentences match the code: a table that is dropped must leave `contentRelations` and `onePlanFunctions`, and three merged files name `comment_thread_follows` in a list.

**The repository's four terms for an approval**
1. The change is read and no finding that blocks is open. The structure audit found nothing that blocks. The correctness audit asked for one change, and I do not ask for it:
   - It says that a line of a left table can stay in `waits_for` where a server of release 1 holds the lease and ends every step itself. That is true, and my last review named it as a smaller point.
   - The line then does no harm. No code of the server decides anything from `waits_for`; an operator reads it to see what holds the fill. In this case the fill has ended, and the next server start that gets the lease takes the line out.
2. It has no conflict with `main` at `6bb4c456f14fcc175a6d5f688ca4c91f2b238e09`, and the merged tree holds no migration number twice. No migration that `main` added writes `artifacts_row_security_propagate` or names `decision_keeps`.
@@VET: run the vets again on a merge with a main that holds #11493. Runs 0a02 (vets) and 8ed6 (generator tests) on 9a5314b5bc are from before it.@@
4. The tests of the changed packages. The whole store suite and the two-build target ran at this head beside 102.6.0, run `20270102T053511Z-0348c1079073-6cb1`: 51 of 53 targets pass. Each red test, there and elsewhere:
   - `store_generated_sql_test` gave up waiting for a pool to close. Alone at this head it passes, run `20270102T060202Z-0348c1079073-6d90`.
   - `TestAgreementsOfTwoBuildsStandBesideEachOther/rollback-floor` reached its time limit in the middle of an agreement through the old build. Alone at this head it passes: once in run `20270102T061220Z-0348c1079073-4539`, and four times of four in my run `20270102T061336Z-0348c1079073-d2a2`, each time beside the rollback floor `328134a6d864` and beside 102.6.0, with no skip. The log of the red run does not show whether that write was slow or waited for a lock, since the server does not log lock waits there. So five passes show no sign of a hang, and they do not exclude one.
   - `dispatch_issue_list_test`, in `Larger package tests / ci`, is red on `main` alone too. At `c1b433b4d598`, the commit of `main` that this branch holds, the same cases fail, run `20270102T060453Z-c1b433b4d598-8dc1`. #22141 caused it, and #22479 repairs it.
   - `dispatch_test_shard_17`, in the same job, was broken by `main` and repaired there by #22318, after this branch's merge base.
   - `store_test_shard_28`, in the same job, has no failed test. One test took 62.8 s against a cap of 60 s, and #22585 has repaired it on `main` since.
   - Three search targets were red in run `-8041`. All three pass at this head in run `20270102T060351Z-0348c1079073-a312`.
   - The required `ci` is green at this head.

**What I checked before, and it still holds:** the function differs from the one in force only by the table that leaves, a fill of release 1 that meets the migration ends every step, older releases agree and take back beside this build, and nobody can read more than before. I read the records of those runs, and they say what the body says. The text of the migration has not changed since those runs.

**Smaller points, for the issue's next change**
- `README.md:409`: the steps for the release that drops a table are still not complete. I read each of these in the source, and each one fails loudly in a test of that release.
  - For `decision_keeps`, the `init` function in `row_security_content.go:141` writes an entry for the table again, so the name has to leave that list too.
  - `generatedStatements` leaves out the stamp of `answer_agreements` alone, so a dropped content table would get a trigger on a table that is gone.
  - For `comment_thread_follows`, the name also stands in `tablesOfOneComment` (`row_security_direct_posts.go:18`).
- `key_fill_leaves_kept_decisions_test.go:139`: the test does not look at what `note` stored. `waitForRow` writes nothing for a row that does not start with `(`, and then every case would pass. A check that each table stands in the stored text closes that.
- `withLeftTables` gets `droppedTables` from all three callers now, and no entry there has `Leaving` yet. So its second parameter is not needed, and no test reaches that branch until the next release.
- `key_fill.go:461`: the text that splits and joins `waits_for` stands there a second time. If the shared constant in `key_fill_turn.go` ended before its condition, both files could use it.

This lands after #22160. Compare the migration number with `main` once more right before the landing.

Applied from the base at eabfd42f4ccea0e2cbcca61898fae0f0a1e93434: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/internal/dispatch/store/README.md, .legion/roles/reviewer.md
