I approve this pull request at `0348c1079073aba9e33774388307698659f560b0`. I read the whole diff on #22160, `eabfd42f4ccea0e2cbcca61898fae0f0a1e93434..0348c1079073aba9e33774388307698659f560b0`, and this round's part of it from `3be9fabee5933a240be2d45e9db29861e3a8c3cf` on. Two agents audited the new part, one for correctness and security and one for structure.

**What changed since my last review**
- `835539009b` is the change I asked for. Where `key_fill_control` is missing, the cleanup now answers `ErrKeyFillsGone`, so the fill stops and does not try again. @@SEARCH@@
- The same statement now keeps the line `a migration` and every other line, and takes out only the rows of tables that left. The test writes its lines through `waitForRow` and has each case with a migration and without.
- `0348c10790` joins #22160's head `eabfd42f4c`. That head only gives its own migration the number `20270102034217`, and nothing had to be resolved.
- The README's new sentences match the code: a table that is dropped must leave `contentRelations` and `onePlanFunctions`, and three merged files name `comment_thread_follows` in a list.

**The repository's four terms for an approval**
1. The change is read and no finding that blocks is open. The structure audit found nothing that blocks. The correctness audit asked for one change, and I do not ask for it:
   - It says that a line of a left table can stay in `waits_for` where a server of release 1 holds the lease and ends every step itself. That is true, and my last review named it as a smaller point.
   - The line then does no harm. No code of the server decides anything from `waits_for`; an operator reads it to see what holds the fill. In this case the fill has ended, and the next server start that gets the lease takes the line out.
2. It has no conflict with `main` at `05d81a8b1ce1220d7fdedc67efd3f5ff7c5bbedc`, and the merged tree holds no migration number twice. No migration that `main` added writes `artifacts_row_security_propagate` or names `decision_keeps`.
3. It compiles together with `main`. @@VET@@
4. The tests of the changed packages. @@SUITE@@

**What I checked before, and it still holds:** the function differs from the one in force only by the table that leaves, a fill of release 1 that meets the migration ends every step, older releases agree and take back beside this build, and nobody can read more than before. I read the records of those runs, and they say what the body says. @@TWO@@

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
