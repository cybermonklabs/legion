DRAFT, NOT POSTED. For the pushed joined head only. d25a01fdebef has a confirmed fault (the lock legion-fence-activation left in store/advisorystore) and gets no approval. Each `<...>` is open.

**Verdict: <approve>.** <I have no open finding.>

I read the whole change, `<main commit>...<HEAD>`, in steps as it grew. Up to `d25a01fdebef` I compared each of its added and removed lines with the head that I had read before, and read the merge of `main` with its one conflict. I ran `search_test` at this head. Every other result below is from a log or a record that I read.

Applied from the base at a81f3478b34d4d3633df8fcad93d7294aec41c52: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, packages/envoy/infra/AGENTS.md, packages/contracts/AGENTS.md, packages/envoy/internal/dispatch/api/AGENTS.md, packages/envoy/internal/dispatch/store/README.md

## The requirements due here

- **Each stored value stays, and each build that may run still works:** met, by the code and by `c-values-kept`. Beside v102.0.0, v102.3.0, v102.6.0 and v102.7.1 no comment, paragraph or new issue of the load is missing, and each older build starts again alone. No release from v103.0.0 to v106.1.0 ran beside this head. I compared their code instead: up to v105.0.0 they use the ten tables as v102.7.1 does. v106.1.0 adds one reader of `embedding_window_states`, the job that marks old posts. Beside this head it can mark a post that already holds its windows, and the same windows are then written again. <The tester's run of v106.1.0 beside this head.>
- **A read-only token stays read-only:** met. Each lookup, the page's change of a token and the grant of a going run take a row with the scope `read` as read-only, in both tables. Ten kinds of write through the new build answer 403. No run tried such a token on the older build alone.
- **No write is refused or waits over 3 s:** met in the tester's runs. Each write answered 200 or 201, the slowest in 802 ms, and in 412 ms during the migration.
- **The four parts of the task:** the word counts, the server process facts with the fence, the windows and the personal tokens are all done as the plan says, but for the departure below.
- **Documents:** the operator pages, the store's notes, the connection numbers (50 lease callers, 140 connections) and the changelog entries agree with the code. I found no page that still names `FENCE_NOT_CHECKED` or the old numbers.

## Results of the checks

- **`c-values-kept` at this head:** <new record>. OLD, at d25a01fdebef: pass by the tester, result 636db741-8dc5-4abb-b826-e8d3b932822a, each control red for its own reason. The runs beside v102.0.0 and v102.3.0 are carried from `c5aef536659d`, and I accept that: since then our part changed in one test alone. I read the logs of the four runs at this head, and they show what the record says. The record also says what no run drove: the word counts themselves, and the second run of a check, whose code this change does not touch.
- **`ci` at this head:** <run, both vets>. Do not say that ci ran every changed package: at d25a01fdebef it ran no processes_test, refs_test, textversions_test, versions_test, boardrank_test, identity_test, storetest_test, fencemodel_test or embedqueue_test.
- **No new reader in the train's group:** I searched the whole joined tree `<HEAD>` for the ten tables that we stop writing and for the 220 names that our change removes, so each file of the group is covered. No program code reads the tables. <Say which join was searched last.>
- **Tests of the changed packages:** <runs at this head: processes, docs, refs, upkeep, textversions, cmd/dispatch, api/tests/legion, api/tests/routes, api/tests/issues, api/tests/projects, store, store/advisorystore, delivery, sidebyside/comparison, api/tests/closes>. OLD, at d25a01fdebef: `store_test` passes, 52 of 52 (run `20270102T081005Z-d25a01fdebef-8b45`). `api/tests/search`, where the merge solved a test file by hand: all 83 targets pass at `d25a01fdebef`, the six shards of `search_test` among them (run `20270102T082600Z-d25a01fdebef-2814`, which I started). The eight targets that were red or moved at `c5aef536659d` pass here (run `20270102T081039Z-d25a01fdebef-cc5c`). The other 221 passed at `c5aef536659d`. After it come only one repaired test of this change and `main`, which touches no Go or SQL file of `store`, `docs`, `search` or `upkeep`.
- **Departure:** there is no column `mergeable_read_since`, because `main` ended that cutoff itself. Both architects agreed: dispatch://INFRA-10507/comment/efc72aba-deb8-4fdc-8c31-3b7471e2e0b9 and dispatch://INFRA-10507/comment/13662d13-162e-4ca9-99b5-ae72ecd97018.
- **Threads:** none.

## The audits

- **Deep review**, at `b3c1ea3d`, `3798c889` and `d89f558c`: no blocking finding. Three smaller ones are fixed in `980b765f`.
- **Structure audit**, at `b3c1ea3d` and `3798c889`: one blocking finding, which is fixed.
- **Both audits again at `d25a01fdebef`:** each has one blocking finding, the same one: the lock register still listed `legion-fence-activation`, which this change removes. Fixed in `97387af8ef` (scratch), <pushed as>.
- **The join after that:** I read its hand-made merges and the repairs myself.

## Smaller, for the next change of this issue

Nothing here needs a push now.

- A few names of the old tables are left in tests and tools: `issue_close_passes_test.go`, `sidebyside/comparison/fields.go` and `clock_test.go`. They go with the tables.
- `20261230200104_message_bridge` and the functions of the project keys still write to `embedding_window_states`. The task `second-wave` has to end that before it drops the table (dispatch://INFRA-10507/comment/a693ace1-cd6d-4eec-bff2-03de36bf353a).
- The new seed fills no `search_term_stats`, so an older build's timing tests find no words in a database that it made.
