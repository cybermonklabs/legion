I ask for one change. Everything else in this pull request is right. I read `28a9312b9199bdcdb369ad41c9798e99be1a3996..3be9fabee5933a240be2d45e9db29861e3a8c3cf`, which is this pull request's own diff on #22160. Two agents audited the same range, one for correctness and security and one for structure.

**What blocks: a key fill without its control no longer stops.**
- `endStepsOfLeavingTables` (`key_fill.go:462`) runs before every other read of `key_fill_control`. Its new statement returns a plain error where that table is missing. `ErrKeyFillsGone` says that such a fault is one "which no later try mends", and each other read that can meet it first goes through `ProgressRowGone`, as the statement just above does.
- So `TryLeasedFill` does not see that the control is gone. The fill logs an error and tries again about every five minutes, without end.
- `TestTheKeyFillStopsWithoutItsControl` (`api/tests/search/key_fill_integration_test.go:408`) drops that table and wants the fill to return, so it should be red at this head. I read this in the source and did not run the test.
- The fix is to wrap the error as line 459 does. Please run that test at the new head and name the run in the body. The pull request's own `ci` does not have to select it.

**What must happen before this lands, outside this diff:** #22160 gets a new migration number, because `main` took `20270102034000` at 05:15Z (#22353). `main` itself holds `20270102020000` twice (#22247 and #22036), and the author of #22036 repairs that. Compare the numbers with `main` once more right before the landing.

**What I checked, and it holds**
- **The function.** The new `artifacts_row_security_propagate` is the one of `20270101183001_agreements_documents` without its two updates of `decision_keeps` and without the table's name in the list of begun steps. No migration that `main` added since writes that function.
- **A fill of release 1 that meets the migration.** I read run `20270102T044039Z-a711461c8146-7a62`. Release 1 was the only server, logged its own steps, and ended every one in all four cases. The fill did not stop itself, and each agreement and take-back showed as made.
- **Older releases beside the migration.** `TestAgreementsOfTwoBuildsStandBesideEachOther` passed beside `a9f26de29089` (run `20270102T040058Z-0264c1ef7a72-e4c9`), beside production's `42f3fd732fbc`, and beside the rollback floor (run `20270102T044039Z-8cb22c221598-604f`).
- **The store suite.** In that last run 52 of 53 targets passed. The red one is the test that `3be9fabee5` repairs, for the reason that the body gives. Its run at this head is not there yet.
- **The failing control.** Without the migration the test fails in each target that has a database. In two targets without one it skips.
- **Who can read a row that keeps the key of a former project.** Nobody who could not before. Release 1 and this build read `agreements`. An older release reads `decision_keeps` only through the document, and the row policies hide the document itself.

**Smaller points, for the same push or the issue's next change:**
- `key_fill.go:462`: `linesOfWaitsFor` also leaves out the line `a migration`, so that line goes too when a row of a left table stands beside it. `awaitTurn` writes it again a second later, so the harm is small. No case of the new test has both lines.
- The cleanup runs only where this server gets the lease of the fill. If a server of release 1 still holds the lease and ends every step itself, no step is owed after that, and a line that it left stays until the next start that gets the lease (`leased_fill.go:35`). I told you that the cleanup comes once at each server start; that is wrong in this case. The line does no harm beyond what it says, so I would add nothing for it.
- The form of a line, "a row of `<table>`, (", now stands in three statements, two of them in `key_fill_turn.go`. One helper there would keep them together. The new test types the lines by hand; through `waitForRow` it would notice a change of the form.
- `README.md:406`: the instruction for the release that drops a table that left is not complete for `comment_thread_follows`. `standingContentTables` (`row_security_direct_posts_migrations.go:206`) leaves the table out of three merged files, and the new guard in `contentInstalledRegistry` (`row_security_migrations.go:351`) leaves it out of the older registry, while `contentSQLTables` still names it. Both fail loudly then, and I found no such case for `decision_keeps`.
- `row_security_one_plan.go:200` and `:211`: nothing reaches the two `found` branches, and they hide a stale name that a class test reports today.
- `row_security_leaving_test.go:55`: the last assertion removes an entry and has `withLeftTables` put the same one back, so it compares a text with itself.
- `leavingMigrations` gets `RowSecurityClasses` from both callers, which repeat the same loop.

Applied from the base at 28a9312b9199bdcdb369ad41c9798e99be1a3996: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/internal/dispatch/store/README.md, .legion/roles/reviewer.md
