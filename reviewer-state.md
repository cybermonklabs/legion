# INFRA-10507, reviewer: state at 2027-01-02 08:48Z

Side pull requests: `submit_review` with `pull_request` and the full `head`, and no `handoff_complete`. Only #20148 gets `handoff_complete`.
Where `submit_review` answers REVIEW_HEAD_MOVED with an older head, the daemon's record is behind: ask the architect for `assign_review` at GitHub's head.
The pod is replaced on 2 January; a pause can begin at 09:30Z. Push by 08:45Z.

## #22176, the lock rule (implementer-7)
- Merged as ee2d660d2869a0db98708004ea91bf9b11ad43c1 (06:16Z).

## #22521, the test that events_write_id turned red
- Merged.

## #22573, the follow-up of #22176 (implementer-7)
- Changes requested at e52c84b20ac3eebefd44387c7fbefbbf0f35228f, review 6588499740. Both audits ran (LockListDeep, LockListShape).
- Blocking: `dropsWhatPointsTo` must use the tables whose OID is gone, not those whose name is gone; the name lookup of `droppedRelations` needs the current schema.
- Smaller: README.md:302 on a replaced table; `fs.Glob` hides a directory that cannot be read; the refusal of a migration in both places is not needed.
- APPROVED at 773ba731a868f3d936465c6276dc8173bde5f702, review 6588718078. Both points are fixed. The merge needs its green `ci`.

## #22156, the unique index events_write_id
- Merged as 83305f0b489ea24d596f65600379a6d60cab9d6b.
- For the later task unused-writes: two texts still name only event_write_ids (api/apicode/issues_codes.go:132, and the description of the status-writes route with its schema).

## #20148, small-rows (implementer, tester)
- Read whole up to cae0c656911d483aacd556a38861aecfa2372387 (main 01034ae73e3ad5cb141fc5a1bb89f2deca147c74). No finding. Not approved.
- Since 4407fe542fb3: our closing migration 20270101124600 is gone, because #22407 on main closes search_term_queue (20270102040756). The new test of #22407 in upkeep/request_writer_test.go adds its own row.
- `l-c5a.txt` holds our lines at c5aef536659d, one per line; compare the next head with it (`lines.sh`, or `api_lines.py` on the JSON of GitHub's compare when the pod is short of memory).
- Red at 4407fe542fb3 and not ours: dispatch_issue_rls_previous_test (repaired by #22390), round_trips_test and round_trips_threads_test (#22344), TestARouteOnTheRequestPoolAsksAsItsCaller (#22560, open).
- I told the tester that I accept no carry of c-values-kept from 4407fe542fb3 to this head: run it beside v102.0.0 (the floor since #21907) and v102.3.0.
- `ci` at cae0c656911d (run 53257587288, main 82bd605b212e): 1253 pass, go_vet_linux and go_vet_darwin among them; 5 red, all of main and repaired there since: typecheck_app (Timeline.tsx, "compact"), four dispatch_upkeep_removal_* (#22353 dropped ci_merged_head_runs, repaired by #22602, 3af7e707cfc1).
- Implementer's runs at 4407fe542fb3 ended: 42ab 119 of 122 pass (versions_test, all 24 cmd/dispatch shards, gcp_test, routes, search), the 3 red ones are of main (#22344, #22560); 2cb3 all pass (docs, delivery, upkeep, dispatch-seed, dispatch_upkeep_removal_*, refs_test).
- 06:41Z: new head c5aef536659d7a862a3efa63a71304c3c7b5da0d, with main be922da588722cc1b4b8533f7a65957045383d3a (#11493, every message becomes a comment; #22602, #22584, #22560). Our lines read against l-cae.txt (now l-c5a.txt), and each hand-merged file: no finding.
- Repaired there: docs/moved_window_marks.go asked embedding_window_states, which we stop writing; it asks embeddings and embedding_queue (indexes embeddings_window_owner, embedding_queue_owner), with a new test. Its delete test plants the row of the older release. Calls of our removed helpers are gone.
- For the drop wave: 20261230200104_message_bridge and the functions of the project keys still write to embedding_window_states.
- At this head the implementer runs the same two test lists again, and the tester runs c-values-kept (v102.0.0, v102.3.0) and store_test and carries nothing. `ci` is its first build.
- `ci` at c5aef536659d (run 53261559503, main 378f70814524): 1314 pass with both vets; 4 red, none of ours: release_paths_test (repaired by #22683), one_list_settings_test (#22697), dispatch_settings_readers_test (no space left on the machine), TestTheBaseAnswersNoRouteAtEachNewPath (timing: a fenced lease writes duty_lease_generations; no repair found; told the implementer).
- 07:16Z runs at c5aef536659d (ci 53265037308, larger 53265037265) tested the old main 378f70814524 again: draft and back did not refresh GitHub's test merge. ci: release_paths_test and one_list_settings_test again. Larger: one failure of ours, store_test_shard_28, TestAWriteQueuesNoSearchTermChangeOnceTheQueueIsOff (since #11493 a message is a comment too; the fault is in the test).
- #20148 was closed at 07:41Z by a deletion of its branch (the implementer's App) and reopened at 07:42Z at the same head. Asked the implementer why; no answer yet.
- It conflicts with main (test files, two BUILD files, bazel/test-case-exceptions.tsv). The next head must merge main and repair that one test. main to a81f3478b34d adds no migration and uses nothing that we removed.
- Told the tester: I accept a carry of c-values-kept from c5aef536659d to a head that changes only that test; the repaired test must run there. With a merge of main, judge the carry by what the merge brings.
- Implementer's run of both lists at c5aef536659d: 20270102T064551Z-c5aef536659d-1193, not ended at 07:17Z.
- Approve only after the tester's handoff. Then `submit_review` and `handoff_complete`.
- No defect, or smaller, to name in the review: the new seed fills no search_term_stats; leftover names wait for the wave that drops the tables (kept-edits.ts, issue_close_passes_test.go:654, object_node_address.go:26, sidebyside/comparison/fields.go:140, clock_test.go); the later drop of embedding_window_states is planned for second-wave.
- Agreed departure: no column mergeable_read_since.

## #22239
Closed: #22171 had landed the same file on main.

## #22835, the lease tables of TestTheBaseAnswersNoRouteAtEachNewPath (implementer; repair of main)
- Read at a7067b18516ef9d831c0b650cfe0ab62d5341fe6 (only two comment lines fewer than 2982c30df6ed). No finding. Not approved yet.
- Approve once its `ci` (run 53266615897) shows both vets and that test green. Told the implementer and the architect so. The red larger run at 2982c30df6ed is a slow test (dispatch_twobuild_same_test) and not of this change.

## 08:10Z
- #22835: approved at a7067b18516e (review 6588893600), ci and merge-window green, not merged yet.
- #22573: approved at 773ba731a868, ci green since 07:12Z, no merge-window check was ever posted there. Told the architect.
- #20148: read d25a01fdebef530c27c7fb7cc3e1ff30ba396e5d (= 2accf80c811e + main a81f3478b34d). No finding. ci green (run 53267753465, 1318 tests, both vets). l-d25.txt holds our lines there; l-c5a.txt is gone.
  - Against c5aef536659d our part changed in search_term_queue_off_migration_test.go alone. main adds no migration and no Go or SQL file in store, docs, search, upkeep.
  - Accepted: a carry of c-values-kept from c5aef536659d, if TestAWriteQueuesNoSearchTermChangeOnceTheQueueIsOff (label store_test) passes at d25a01fdebef.
  - Open before the verdict: that test; the tester's record and handoff; the implementer's rerun of five red targets of run 20270102T064551Z-c5aef536659d-1193 (access shard 2, issues shard 2, cmd/dispatch shard 11, plain:norace_test, delivery shard 5); the description (merges main up to #22652, a row for that run).

## 08:32Z
- #22573: new head 5311d24188b4d044b61e8f8b52f19349d6d19e49 (readLockFormMigrations moves between two test files, by the architect). Read, my approval holds; told the architect. Its ci was queued at 08:17Z.
- #20148 at d25a01fdebef: the implementer's rerun of the red targets passes (run 20270102T081039Z-d25a01fdebef-cc5c, 8 of 8, log read). The description is right now.
- I run api/tests/search:search_test at d25a01fdebef myself (started 08:27Z): the merge solved related_terms_test.go by hand.
- The tester runs store_test and all of c-values-kept at d25a01fdebef beside v102.6.0 (production now) and v102.7.1, and carries the runs beside v102.0.0 and v102.3.0 from c5aef536659d. store_test at c5aef536659d had eight red parts: one ours (shard 28), seven from a slow machine.
- review-20148.md is the draft of the review. Fill the places TESTER and SEARCH, then submit_review with the full head, then handoff_complete.

## 08:48Z
- search_test at d25a01fdebef: run 20270102T082600Z-d25a01fdebef-2814, exit 0, 83 of 83 targets passed, the whole of api/tests/search. The draft review holds it; its places TESTER are left, and its head must change.
- #22573 at 5311d24188b4: ci and merge-window green, GitHub counts my approval. My process reads that head now (LEGION_REVIEW_HEAD); give #20148's pull_request and full head by hand.
- #22573 and #22835 were not merged at 08:38Z; the architect handles the merge train.
- Nobody has approved #20148. At 08:38Z c-values-kept had no result there.
- Second update round of the pod: ends 09:00:34Z.
- 08:47Z: merge-window holds #20148 until #15987 merges. Both change cmd/dispatch/startup_store_loops.go: #15987 gives RunSchemaAdmission a second argument, we delete the job jobTermStatisticsRefresh below it. Both change multiprocess_test.go too. So a next head comes: a merge of main after #15987. Told implementer, tester, architect.
- At that head: compare our lines with l-d25.txt, read the solved place, the 24 shards of cmd/dispatch run again (implementer), and judge the carry of c-values-kept and store_test from d25a01fdebef.

## 2 January, 10:52Z: #20148 at d25a01fdebef gets no approval
- Architect's order (message 2fcdb5e9, comment 81e82a0d): one verdict, at the joined commit after train group g0102-5. Both audits at d25a01fdebef (DeepReviewAtD25, StructureAuditAtD25) still run; keep what they find.
- Confirmed in the code, missed by this role: store/advisorystore still holds the lock legion-fence-activation. rows.go:159,174, families.go:249-257, statements.go:33-34, take.go:523-527, order.go:82-85 (text) and :186, README.md:160, keys_test.go:347, testdata/keys_at_base.sql:808,815, keys_at_base.txt:181,183.
- TestSQLFunctionsNamesEveryFunctionThatTakesAnAdvisoryLock (store_migrations_hooks_test.go:17) must fail there by reading: its second loop refuses a listed function whose live definition takes no lock. Not run.
- Cause of the miss: removed-names.txt (113 names) had no FenceActivation name. The full list is cand-854.txt (854 names that leave our hunks). Searched in the whole head at 10:47Z: no other leftover of this kind outside store/advisorystore.
- Confirmed: no code from v102.0.0 to v102.7.1 writes server_process_mergeable_barriers, only tests do; processes.go:796,842 delete from it. The header of 20270101033000 and packages/dispatch/e2e/reset.ts:466-470 say that an older build writes it.
- Lock lines that our change removes in program code: the fence's activation lock is the only advisory lock among them, so the lock register has no second leftover. "No caller in Go" proves nothing there: 18 take functions have none, the live fence gate among them.
- ci at d25a01fdebef (artifact bazel-bep, 1,318 targets, all PASSED): WRONG COUNT CORRECTED: format checks were counted as tests. ci ran no processes_test, refs_test, textversions_test, versions_test, boardrank_test, identity_test, storetest_test, fencemodel_test or embedqueue_test; the implementer's runs at 4407fe542fb3 and c5aef536659d had passed the larger ones. No test at all ran of these unchanged packages, which read the migrations, an old table or a register: store/advisorystore, architecture, delivery, sidebyside, sidebyside/comparison, api/tests/closes, mergebot/mergebotstore, duty, texttreefill, startup.
- Deep review at d25a01fdebef (DeepReviewAtD25, ended before 10:57Z): one blocking finding, the lock register. It names a second failing test part: keys_test.go:534-536,627-634 inserts a process and compares its locks with keys_at_base.txt:183. No other finding; the 3 s write bound stays unmeasured.
- Expected result of the merge with g0102-5 (fd4236351981), from reading main's side:
  - docs/moved_window_marks.go: main's file unchanged. It no longer reads embedding_window_states, and movedWindowsOwed has no window check any more.
  - processes/processes.go: both removals. Insert $1 to $9, going_run_shape nullif($10), session_recording $11; no LegionStateIntake, no fact tables.
  - store/pool_leases.go: 32 names, 15 timer loops under 16 names, 18 with the woken loops, LeasePoolSize 50, at most 140 connections, no search-term-stats line, main's moved-posts and rewrite-links lines.
  - refs/blocks.go: split by main into block_indexing.go, embedding_window_rows.go, owed_blocks.go and more; our change follows its functions there.
  - store/advisorystore: main adds TestTheOrderPlacesEachRowOnce and deletes order_note_test.go.
- Checked against g0102-5 (fd4236351981) at 10:58Z: no migration of the group, and none on main after ours, defines one of our seven functions. Group tests cmd/dispatch/boot_repairs_test.go and api/tests/issues/unusual_link_test.go import processes/processestest (AgeHeartbeat), which our change deletes. processes/excerpt_registration_test.go, textversions/textversionstest/fleet.go and upkeep/gate_test.go of the group name constants that we remove. Window code is in refs/embedding_window_rows.go (blockState, windowsStatement, documentBlockState) and refs/item_blocks.go:977.

## Joined commit, read 2 January about 11:05Z
- Branch scratch/INFRA-10507-small-rows-train: 81a671a747dba9f7142b5fdbc5d248f20a5f430e = d25a01fdebef + g0102-5 (fd4236351981); 93f05e817b43d170d7a1539fc903a2670629a296 on top = the findings. Not compiled when read.
- Our change compared line by line before and after (ours.py: a81f3478..d25a01fdebef against fd423635..93f05e81): every difference explained.
- Sent to the implementer, must change before the push: docs/moved_window_marks_test.go TestTheMarkOfOldPostsPassesOverAPostThatHoldsItsWindows (guards a condition that is gone, does not compile), store/advisorystore/order.go:82-85 (text of the gone lock).
- Sent as smaller: fact_tables_test.go copies v69.0.0 and its barrier write; document_windows_owed_test.go:261 compares with its own fixture; processes_test.go comment on insertEarlierBuildProcess; contracts change notes on FENCE_NOT_CHECKED_CODE.
- Structure audit at d25a01fdebef: the same one blocking finding (the lock), the smaller ones above, boundaries sound.
- Next: read the diff from 93f05e81 to the next scratch commit, then the pushed head, its ci, the named test runs and the tester's new record. Nothing of #15987 is in it yet.

## Reader search of the train's group (11:25Z), asked by the architect (dbcc48919ba5c6677444b432258b4b03), answered
- `python3 -I readers.py <base> <group> <join>`; result for g0102-5 in `readers-5.txt` (a81f3478b34d, fd4236351981, 93f05e817b43).
- Whole join searched: no program code reads the ten tables. Code hits: row security lists, generated function list, one text in sidebyside/comparison/fields.go:140.
- Names built from parts: none under packages, dispatch, scripts (migrations left out).
- 220 removed names, 197,003 added lines of the group: 7 hits; 6 in Go files, none left at the join; 1 in the move map tools/moves/registry/20270102040000-dispatch-block-index-split/table.
- Migrations 20270102034217 and 20270102034500 only update project_key on existing rows of embedding_window_states.
- OPEN: run it again on the join with g0102-5b (no final ref at 11:23Z). The verdict must say that the search covers the group's files and name the join.

## 12:17Z to 12:40Z: the second join, read, no open finding
- Implementer's scratch `97387af8ef5c` (branch small-rows-train-2) = d25a01fdebef + group draft `eb50b83d0658` + repairs. Read whole against 93f05e81 (ours.py): all explained. Six points answered (message c586deb64c37ce4f0fd56b593f2f32ec). The docs test of moved posts STAYS: #22385 left the group.
- NOT on main: eb50b83d0658 (main 608de48389e at 12:19Z); final ref g0102-5b is 22525e23fb32, six e2e/testdata files apart. I asked them to push the merge with the commit that lands on main.
- Reader search on that join: readers-5b.txt. No program code reads the ten tables. New hits are harmless (excerpts.go lookup; a common BUILD file name).
- v91.0.0 (9e081569) writes server_process_mergeable_barriers, v92.0.0 (0d59cc50) only deletes.
- Pair for the train: `8dd2ab4c9200` = #21499 + #20148 (3a6673358ca7) + #22458 (2ebd10035280). The 13 files are right. TWO TESTS WILL FAIL there (Register without SchemaVersion, refused by #22458's trigger, schema < 25): cmd/dispatch/boot_repairs_test.go:76 and api/tests/issues/unusual_link_test.go:140. They come from the group. Told implementer-8 (b02d17b94abfffc565eee1db4c8f9ac9).
- Reader search on the pair: readers-22458.txt and readers-21499.txt.
- #22573: I approved it and missed a gap: droppedRelations (migration_lock_forms_test.go:88) knows only kinds r, p, v, in current_schema(). Architect's decision (ee118832b9ae5e08b453e70146e0e5c4): the pull request stays, the fix (reviewer-11's 14cedbf0a922 and 2f3f6e70e417) goes into second-wave, and I read it there.
- Result of the pair's search: no reader, 0 removed names in #22458 and in #21499. Architect told at about 12:36Z.

## 13:08Z: the chain 6bb2e825fbbc (architect's request f2a3f3067ea1), done, no further fault
- Scripts: save/sqlcross.py <tree> (functions, triggers, tables against the whole tree), save/twice.py <tree> (objects that two parts change), save/pairs.py (a part's added lines against the other parts' objects), save/removed_added.py (names one part removes and another adds), save/cases.py (listed test cases against the tests). Each needs the tree unpacked; run them one at a time, the memory guard kills two at once.
- #20257 in the chain is 2e093c677b26's form, without the check-run-journal lock, though the merge's parent is 4c1ec4f8028b.
- refusalfaults files of the removed spec-sources routes are allowed by the test's comment (refusal_cases_test.go).
- Eight rows of bazel/test-case-exceptions.tsv name no test, already in the group: not ours.
- main ee3381f43097 (12:58Z) does not hold g0102-5b (22525e23fb32). merge base 0e626e1a1f20. Files changed on both sides: chain-files.txt and main-files.txt (not pushed).
- GitHub reports conflicts with main on #20148 (d25a01fdebef) and #22573 (5311d24188b4), 13:01Z.
- Architect 13:08Z (4d02f51b7eed): #20148 pushes as soon as g0102-5b is on main; verdict at that head. implementer-7 merges main into #22573: read store/migration_locks_test.go and store/README.md there (the mark nowait, and the reading of lock_form_migrations.d/).
- At the pushed head of #20148: main now also brings #17319 (kept_text, document_block_text_store) and #22250 (key fill); run readers.py on main's range too.

## 13:14Z: #22573, merge of main read before its push
- ba237d5c2e72 (scratch/INFRA-10507-lock-form-directory; parents 5311d24188b4 and main 133bd5829f4): read whole, no finding. Told implementer-7 (01a2cf7b-d505-7337-86ce-ffa575002d03): the WHOLE store_test and both vets on this tree, since key_columns_reader_test.go uses readLockFormMigrations. At the pushed head: compare the tree with ba237d5c2e72, check the runs, submit_review approve with pull_request 22573 and the full head. No handoff for it.

## 13:45Z, 2 January: #22573 is done for me; the whole of #21499 is read

- #22573: whole `store_test` green at `ba237d5c2e72` (30 of 30, run 20270102T131505Z-ba237d5c2e72-cdd8). The architect gave it `READY` on the approval of 07:01Z (message 12ddc9008a47bbe40e99b2a12e502cd4): submit nothing more.
- #21499 at `53c2def9cbb6a135dbfb6295179fbd6d2c75a57c`, base `c3816b2fe3f4`: all ten migrations, all non-test Go and every changed test are read. No blocking finding. Nothing was run here, no structure audit.
  - Smaller (a): `store/table_statements.txt:381` does not name the `scope` rows of `refs_forms_owed`.
  - Smaller (b): the log line `dispatch: block index reads a document's whole scope` (`docs/scope.go`) now comes from the forms duty.
  - Smaller (c): `refs.ForgetDocument` no longer deletes the removed document's `scope` row in `refs_grammar_owed`, though the new triggers still write it, and `assertNoRowNamesTheDocument` no longer looks there. The id of a removed document stays until second-wave drops the table. No reader in this build; the older build passes over it.
  - Checked and sound: `questionMap` and `ScopeChange.Keep` for a document that is gone; no `*-ref-repair` mark outside migrations; the deleted tests `TestAWriteLeavesNothingOwed` and `TestADocumentVersionLeavesItsScopeOwed` are covered by `TestAWriteLeavesNothingOwedInTheFormsQueue`.
  - Deep review: subagent DeepReview21499, started 13:38Z.
- #20148: long run 20270102T124134Z-97387af8ef5c-b054 (on g0102-5b): 18 of 556 targets red. What I need at the real head went to the implementer at 13:43Z (d30a925bb32d2b6d681e69fd51cf9e49): the two open causes (`closes_test` shard 1, `dispatch_test` shard 15), the nine time limits and the seven others green at the head, or red on `main` too. One line on top of what I read: `legion_fence_activation` leaves `store/storetest/trigger_function_indexes_test.go`, because of migration 20270101033000.

## 14:02Z: the record of #21499 is published

- Record: dispatch://INFRA-10507/comment/5b66b151-3e39-4e9c-af2f-9c5a50604544 (text in `save/record-21499.md`). Sent to reviewer-8 (role topic; verdict is theirs), the architect and implementer-8. Small point (c) above is by plan ("this build leaves the rows in the old queue alone"), so it is not in the record.
- Open with the architect: accept that an older `rebuild-refs` deletes `scope` rows.
- To do when DeepReview21499 reports: check each finding at the source, `dispatch edit-comment` the record, tell reviewer-8, the architect and implementer-8.
- `main` at aeb5d83dd172 (13:45Z): 35 members of g0102-5b are on it as squashes (trailer `Train-Landing: group g0102-5b`). #22573 merged as cbb0570cc660. #21499 conflicts there in four files.
- #20148's real head comes after the members of g0102-6 are on `main` (implementer, 13:41Z).

## 14:20Z: #21499 is finished for this session

- DeepReview21499 ended with CHANGES. Seven points, each compared with the source; none blocks in my view. The record 5b66b151 is corrected and complete; reviewer-8, the architect and implementer-8 have it. My earlier sentence "two builds can settle one scope at the same time: safe" holds only while no ask leaves a document without a new version; no update of `asks` sets `block_artifact_id` (head and v102.0.0).
- Open with the architect: `second-wave` copies the waiting rows once more before it deletes the old queues; accept the limit of an older `rebuild-refs`.
- Next: #20148's real head, which comes first.

## 14:45Z: #20148, heads b1a3bf344dc9 and 0fb5c20a195c

- 11e2d42bfe51 merges main c14e387108f1; b1a3bf344dc9 repairs the lock register in part (does not compile); 0fb5c20a195c (14:33Z) completes it.
- 0fb5c20a195c read whole against 97387af8ef5c (ours.py) and each hand-made merge (remerge-11e2.diff): no finding. Differences: 51 and 141 instead of 50 and 140 (#17319 on main), refs/blocks.go instead of refs/embedding_window_rows.go, alignment in statements.go, three descriptions in store/table_statements.txt without the review's fix.
- It conflicts with main (1f7ff10a4fd4) in store/table_statements.txt ALONE. GitHub starts no ci. The architect (9b40b68e7b388c397d6099bc3b4fb117) says: one more merge follows, verdict at that head.
- Told the implementer (de0bb5a0257a71adf83f64fdf0646c4e): description still describes d25a01fd, the embedding_window_states sentence is false from v106.0.1 on, the three descriptions go back in the same push.
- Audits of this round at 0fb5c20a195c: DeepReview20148, StructureAudit20148 (started about 14:40Z).
- Next head: ours.py c14e387108f1 0fb5c20a195c <new main> <new head>; remerge diff of the new merge; readers.py on main from c3816b2fe3f4 to the new main with the new head as join.

## 14:55Z: #20148, head 4bacaad3b8531579a8109469f55e119640fb691a (base f5ae7c774ba3)

- Over 0fb5c20a195c: one merge of main; of our lines only the three descriptions in store/table_statements.txt differ (reviewed words are back). Read, no finding. Description read, right. No threads.
- Reader search on this head: readers-4bac.txt, no reader. main's range c3816b2fe3f4..f5ae7c774ba3 covered.
- Told architect (83db59d87d5ff750b424ca845d4802f5) and tester (449982d857b284b7d6476c1705bde255: c-values-kept here beside v102.0.0 and v106.1.0 (CORRECTED 14:55Z: the floor at this head is v102.3.0, 42f3fd732fbc; the tester runs v102.3.0, v108.0.1, main f5ae7c774b, and old posts beside v106.1.0), with one old post's windows).
- main's guides changed (CONTRIBUTING.md, envoy/ARCHITECTURE.md, store/README.md): nothing new binds this change. #22573's lock form rule is about ACCESS EXCLUSIVE; 20270101033000 takes SHARE ROW EXCLUSIVE with lock_timeout 500ms. store_test at this head must confirm it, since the long run at 97387af8ef was before #22573.
- Open: audits DeepReview20148 and StructureAudit20148 (on 0fb5c20a195c), ci run 53312337148, implementer's runs, tester's record. If #22332 lands first: one more merge, read only that.
- The test TestASecondDispatch...: guards lease merge-window-reconcile, which this change does not touch. Green at the head is enough.

