@@VERDICT@@ I read the whole own diff of this pull request, `@@BASE@@..@@HEAD@@`, which stands on #22160. Two agents audited the same range, one for correctness and security and one for structure. Neither found anything that blocks.

**What I checked**
- **The function.** The new `artifacts_row_security_propagate` is the one that `20270101183001_agreements_documents` wrote, without its two updates of `decision_keeps` and without the table's name in the list of begun steps. Both updates of `agreements` stay.
- **A fill of release 1 that meets the migration.** Before the step, `prepareKeyFill` sees both times and passes on. Between two batches, the next one reads the row again and returns. In a batch, the migration waits for the row that the batch holds. After the step, both times stay as they are. A later step finds no keys to pass on to the table and reports none, so the fill does not stop itself.
- **Who can read a row that keeps the key of a former project.** Nobody who could not before. Release 1 and this build read `agreements`. Production's build `a9f26de29089` reads `decision_keeps` only through the document (`decisionread/decisions.go:178`), and the row policies hide the document itself from somebody who sees only its former project.
- **Two migrations of this kind.** The later one leaves out the tables of both. The earlier one renders the same once its table is in `droppedTables`.

**Results**
- The fill of a server of release 1 beside the migration: @@RUN1@@
- Production's build beside the migration, and the store suite: @@RUN2@@
- Vets: @@VET@@
- Conflict with `main`: @@MERGE@@

**Smaller points, for the issue's next change:**
- `README.md:406`: the instruction for the release that drops the table is not complete for `comment_thread_follows`. `standingContentTables` (`row_security_direct_posts_migrations.go:206`) leaves out every table in `droppedTables`, also one that only a later file drops. Once the table's entry moves there, `20270101140000_direct_post_columns_other`, `20270101140020_direct_post_stamps` and `20270101140030_direct_post_policy_other` would lose its lines. The comparison test fails then, so nobody misses it, but the README's command with `-update-content-row-security` would write those merged files. Leaving out only the entries without `Leaving` mends the first step. I found no such case for `decision_keeps`.
- `row_security_one_plan.go:200` and `:211`: nothing reaches the two new `found` branches, and they hide a stale name that a class test reports today.
- `row_security_leaving_test.go:55`: the last assertion removes an entry and has `withLeftTables` put the same one back, so it compares a text with itself. It cannot fail for what its message says.
- `leaveBehindABatch` and `releaseBeforeKeptDecisionsLeft` repeat code of `key_fill_leaves_thread_follows_test.go`. One helper that takes the version and the table would do for both.

Applied from the base at @@BASE@@: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/internal/dispatch/store/README.md, .legion/roles/reviewer.md
