I approve this pull request at `ec4ef1a3907c6eef423ca3d8f0ab50606622fbce`. I read the whole diff on #22160, `eeb2a6b3253bda5bd6acd4dc29468203dc39f3d7..ec4ef1a3907c6eef423ca3d8f0ab50606622fbce`. My last full read ended at `0348c1079073aba9e33774388307698659f560b0`; since then I read the join with `git show --remerge-diff` and compared the pull request's own diff before and after it. Two agents audited the part from `3be9fabee5933a240be2d45e9db29861e3a8c3cf` to `0348c1079073`, one for correctness and security and one for structure.

**The join of #22160, which holds #11493 now**
- The pull request's own diff is the same as before, but for three lines: two calls of `contentLeftThrough` take their list as an argument, and the comment act tables have their row in the test of the generated files.
- `comments_row_security_propagate` is written by `20270102034217` last, and it names the three comment act tables. `20270102034500` writes only `artifacts_row_security_propagate`, and no later file does. Its text is the same file as at `0348c1079073`. `20270102002800` is `main`'s file, unchanged.

**What changed since my review of `3be9fabee5`**
- `835539009b` is the change I asked for. Where `key_fill_control` is missing, the cleanup now answers `ErrKeyFillsGone`, so the fill stops and does not try again. `TestTheKeyFillStopsWithoutItsControl` passes in both cases, in run `20270102T053511Z-0348c1079073-8041`.
- The same statement now keeps the line `a migration` and every other line, and takes out only the rows of tables that left. The test writes its lines through `waitForRow` and has each case with a migration and without.
- `0348c10790` joined #22160's head `eabfd42f4c`. That head only gave its own migration the number `20270102034217`, and nothing had to be resolved.
- The README's new sentences match the code: a table that is dropped must leave `contentRelations` and `onePlanFunctions`, and three merged files name `comment_thread_follows` in a list.

**The repository's four terms for an approval**
1. The change is read and no finding that blocks is open. Both audits of the join have no finding. Of the round before, the correctness audit asked for one change, and I do not ask for it:
   - It says that a line of a left table can stay in `waits_for` where a server of release 1 holds the lease and ends every step itself. That is true, and my last review named it as a smaller point.
   - The line then does no harm. No code of the server decides anything from `waits_for`; an operator reads it to see what holds the fill. In this case the fill has ended, and the next server start that gets the lease takes the line out.
2. It has no conflict with `main` at `722e451c33f312967750a1812c739a48dbc01a57`, and no migration number stands twice in that merge.
3. `//packages/envoy:go_vet_linux` and `:go_vet_darwin` pass on the merge with `main` at `ed1e51c4ebf4`, run `20270102T070405Z-8e82928d23a4-f38b` on `8e82928d23a4`.
4. The tests of the changed packages:
   - On the same merge, `store_generated_sql_test`, `store_migration_files_test` and `store_table_classes_test` pass, same run. They render each generated file again and compare it.
   - At this head, the two-build target passes, all 23 parts, run `20270102T065932Z-ec4ef1a3907c-d786`. All six tests of agreements of two builds ran there, three beside the rollback floor `328134a6d864` and three beside 102.6.0.
   - At this head, 49 of 52 targets of the store suite pass, run `20270102T065932Z-ec4ef1a3907c-606b`. The other three ran into time limits while the whole suite shared one machine, and no comparison failed in them. Each passes alone:
     - `store_generated_sql_test`: run `20270102T071751Z-ec4ef1a3907c-f115`, and on the merge with `main` in the run of point 3.
     - `store_down_files_9_test`: run `20270102T071830Z-ec4ef1a3907c-77c3`.
     - `store_bm25_ranker_test`: run `20270102T072039Z-ec4ef1a3907c-56cc`.
   - The required `ci` is green at this head.
   - The round before, at `0348c1079073`, 51 of 53 targets passed (run `20270102T053511Z-0348c1079073-6cb1`), and both red ones passed alone: `store_generated_sql_test` in run `20270102T060202Z-0348c1079073-6d90`, and `TestAgreementsOfTwoBuildsStandBesideEachOther/rollback-floor` once in `20270102T061220Z-0348c1079073-4539` and four times of four in `20270102T061336Z-0348c1079073-d2a2`. The second one had reached its time limit in the middle of an agreement through the old build, and its log does not show whether that write was slow or waited for a lock. So five passes show no sign of a hang, and they do not exclude one.

**What I checked before, and it still holds:** the function differs from the one in force only by the table that leaves, a fill of release 1 that meets the migration ends every step, older releases agree and take back beside this build, and nobody can read more than before. I read the records of those runs, and they say what the body says. The text of the migration has not changed since those runs.

**Smaller points, for the issue's next change**
- `README.md:423`: the steps for the release that drops a table are still not complete. I read each of these in the source, and each one fails loudly in a test of that release.
  - For `decision_keeps`, the `init` function in `row_security_content.go:146` writes an entry for the table again, so the name has to leave that list too.
  - `generatedStatements` leaves out the stamp of `answer_agreements` alone, so a dropped content table would get a trigger on a table that is gone.
  - For `comment_thread_follows`, the name also stands in `tablesOfOneComment` (`row_security_direct_posts.go:18`).
- `key_fill_leaves_kept_decisions_test.go:138`: the test does not look at what `note` stored. `waitForRow` writes nothing for a row that does not start with `(`, and then every case would pass. A check that each table stands in the stored text closes that.
- `withLeftTables` gets `droppedTables` from all three callers now, and no entry there has `Leaving` yet. So its second parameter is not needed, and no test reaches that branch until the next release.
- `row_security_comment_acts_migrations.go:32`: `contentBeforeCommentActs` writes out the chain that `contentLeftThrough` holds. `contentLeftThrough(beforeCommentActs(RowSecurityClasses), "")` should give the same, by reading; render it to be sure.
- `releaseBeforeKeptDecisionsLeft` (`key_fill_leaves_kept_decisions_test.go:21`) does what `leavingBy` in `row_security_leaving_test.go:15` does. One of the two is enough.
- `key_fill.go:462`: the text that splits and joins `waits_for` stands there a second time. If the shared constant in `key_fill_turn.go` ended before its condition, both files could use it.

This lands after #22160. Compare the migration number with `main` once more right before the landing.

Applied from the base at eeb2a6b3253bda5bd6acd4dc29468203dc39f3d7: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/internal/dispatch/store/README.md, .legion/roles/reviewer.md
