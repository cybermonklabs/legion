# Results of tester-7 for #20221 at 33b362e84d and d6c56eef3a
### 33b362e84d: ci and store_test
ci green (03:03Z). The implementer's cluster runs of all 30 parts of store_test at 33b362e84d passed: 29 parts gs://theorem-build-io/out/legion/20270102T024153Z-33b362e84df4-d5ca/run-record.json, part 23 gs://theorem-build-io/out/legion/20270102T024421Z-33b362e84df4-b54e/run-record.json.

### The running key fill (the architect's extra case, 02:52Z)
v91.0.0's own fill on v102.5.0's schema, before this change (run n102): "the key fill failed ... fill the keys of artifacts: the key fill would change more than keys: ... it would run a trigger that can change another column and that nobody has judged: zz_row_security_stamp_direct of comments, zz_row_security_stamp_unfilled_direct of comments". So it stops at step 6 of its own, without this change.
key_fill.go, key_fill_guard.go and key_fill_turn.go are the same bytes at v102.6.0, v102.3.0 and main a277747e97.
Proof A (rf/, runs rf1 and rf2): the released fill in its own tree, a row without keys in each table, the change's four files at each of its steps. Proof B (t/zz_tester_runningfill_test.go, run rl1...): real servers.
Proof A, static part (runs rf1 and rf2, scratch 8893a7d0a5; both Jobs end red because the position test's fixture call was wrong, not for a finding): in each released tree the test reads every text that the fill can send for a step (statement, batch, followers, lock list with every table it feeds, trigger judgments, counts of rows without a source): v102.6.0 168 steps and 801 texts, v102.3.0 168/801, main a277747e97 168/801, v91.0.0 164/792. No step but project_role_holder_marks names one of the seven tables. Control: that step is found, with its own table alone. No function of any of the four schemas names one of the seven tables.
rf1 gs://theorem-build-io/out/legion/20270102T031545Z-8893a7d0a541-75c0/run-record.json
gs://theorem-build-io/out/legion/20270102T031545Z-8893a7d0a541-d0b7/run-record.json

### 33b362e84d: six attacks beside v102.6.0 and v91.0.0 (run m15, scratch c21ecded4a)
gs://theorem-build-io/out/legion/20270102T031151Z-c21ecded4a82-27e8/run-record.json
PASSED on both earlier builds: conversation 34.1 s, fresh 34.2 s, killed 103.6 s, locks 44.9 s, read_token 22.6 s. (Bazel prints no log of a passing test; each asserts that no request is refused or takes over 3 s.)
keyfill: no result. The harness of main now pauses the fill of an earlier build where no step has begun (pauseKeyFillBeforeFirstStart, shutdown_test.go), so the fill never ran. Test repaired (ztBegun); repeated in rl2 and rl4.

### 33b362e84d: attacks beside production's v102.3.0 and v91.0.0 (run p15, scratch c21ecded4a)
gs://theorem-build-io/out/legion/20270102T031414Z-c21ecded4a82-6bf2/run-record.json
PASSED on both: conversation 38.8 s, killed 107.0 s, locks 47.8 s. keyfill: as in m15.
Correction from implementer-7 (03:49Z): the cluster run of store_test at 33b362e84d applies no limit of 60 s for one test. TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation took 131 s there, from two slow catalog queries that the change adds to the test. So that run does not show the head's times. The repair comes with the merge of main. To read at the new head: that test under 60 s, and TestALateParentsInsertReachesItsRowsAlone (48.9 s on the change) against main.

### 33b362e84d: no check run is posted twice (run e15, scratch c21ecded4a, w/window15.sh)
gs://theorem-build-io/out/legion/20270102T032734Z-c21ecded4a82-6091/pod.log
v102.6.0 PASS (686 passes of the serving build while the four migrations ran, slowest 24 ms), v102.3.0 (production) PASS (639, 25 ms), v91.0.0 PASS (579, 25 ms). In 17 steps with both builds on the same facts, each build writes only what the other has not written. Its own control ("the old rows are deleted in place of moved") FAILED as it must: the second build posts three more runs.

### 33b362e84d: control, the queue table deleted too (run q15, scratch 67ee9128b3)
gs://theorem-build-io/out/legion/20270102T033418Z-67ee9128b3d6-d343/run-record.json
locks FAILED as it must, beside the previous release and the floor: in each of Older, Newer and Return, "move a document to another project: ERROR: relation "public.doc_conditional_edit_queue" does not exist (SQLSTATE 42P01)". conversation PASSED 38.9 s: it moves no document between projects, so this control is the one of the locks test alone.

### 33b362e84d: production load (run l15, scratch c21ecded4a), beside v102.3.0 (production) and v91.0.0
gs://theorem-build-io/out/legion/20270102T033619Z-c21ecded4a82-64a1/run-record.json
9 of 10 cases pass. In them 17 767 requests, longest 1.50 s, none refused, none over 3 s (R2). Each step case holds both drops in their waits for projects, and the whole step ends 0.93 to 0.98 s after its first wait.
1 case gave NO RESULT: "a burst 500 ms into the waits" beside v102.3.0. The test gave up after one minute because it did not see 20270101142004 wait for projects. Supposed cause, not shown: a race of my test (the first drop ran into its 500 ms and was tried again behind the queued read, so the second needed no wait, or the second wait ended between two looks). It stopped before it printed its request times, so it says nothing of the change, good or bad. The same case passed beside v91.0.0. The test now takes either order and says which; the case is to be run again.
rf3 and rf4 (scratch 99a16114f6): the static part passes again in all four trees; the position part gave no result, because the store refuses the DO block of my fixture. Repaired (rf5, rf6).

### Rollback floor v102.0.0 (04:14Z, #21907, 328134a6d8)
New two-build runs at a head that holds that line use v102.0.0 and v102.3.0 (architect, comment 9c48e56b). A pass beside v91.0.0 stays good for its head and for a carry. The pod is replaced at about 15:45Z: t/save.sh at the end of each turn.
rf5 and rf6 (scratch 16e17753d8): no result of the position part. Two faults of my rig: comment_list_marks has a trigger that fires always and refuses to lose keys, and the function test had no raw connection. Repaired, sent with the launch of rf7 (argument overlay=).

### Running key fill, live servers: rl2 (v102.6.0) and rl3 (main a277747e97), scratch 7ce652643c
rl2 gs://theorem-build-io/out/legion/20270102T040447Z-7ce652643c61-6ed2/run-record.json ; rl3 run 20270102T040447Z-7ce652643c61-83a2
Both end red for faults of my test, not for a finding: (a) the servers of main delete embedding_issue_sources in the background, and my comparison read it; (b) main's build never walks one row of key_fills, and my baseline waited for it; (c) the head looks for the fill's lease each 5 minutes (keyFillRetry, unchanged here), so a roll case needs the test's 2 s. Repaired in rl5 to rl7.
What they show already: rl2, before, and after the step: the whole migrate step (9 migrations) ran beside a begun fill in 0.75 to 1.89 s, both marks were set, longest request 0.34 s, none refused. "Before the fill begins" passes beside v102.6.0 (9 migrations) and main (4): the row that the change writes does not make main's agreements migrations refuse.
Spec of INFRA-6722 v108 read (04:46Z, in review): only R3 (where the headroom must hold) and R14 (a second copy goes once its value stands in the record that stays, or in a tested archive; the owner's yes to the list is gone from the text). #20221 deletes the 43 rows of repo_projects with no copy. The child's spec names that as the owner's own choice (ask 6785c047 on INFRA-3532). So the work is current; the architect is told in the running-fill answer.

### Running key fill beside production's v102.3.0, live servers: rl5 (scratch 6df6395f29, head 33b362e84d)
gs://theorem-build-io/out/legion/20270102T045248Z-6df6395f2972-ab30/run-record.json
PASS, the change lands while the fill stands in the middle of project_role_holder_marks (block 64), both servers stay: whole migrate step 1.08 s (24 migrations), then the fill ends in 1.4 s, 0 steps open, no stop, no pause, the head counts it as done, 244 rows with the same keys as without the change, 0 without keys.
PASS, the change lands at step 70 of 168, before the marks, and the older server ends as in a roll with 80 steps open: the head ends them in 5.4 s, 0 open, no stop, 245 rows the same, 0 without.
PASS, "the fill runs while the tables go" with the marks' step begun (zz_tester_keyfill_test): its row stays started and ended, no line names a missing relation.
PASS, before the fill begins: the whole migrate step applies 24 migrations, and the agreements migrations of main do not refuse.
PASS, control without the row of 142001: the fill stops itself with 42P01 on project_role_holder_marks, 38 steps open, 60 rows without keys.
NO RESULT: "before, both stay", "after, roll" and the four states of the row in zz_tester_keyfill_test. The fill stopped on embedding_issue_sources, a table of main's older search upkeep. Servers of main delete it in the background and end its row; my test then opened that row again. Not the change: this stop also comes without it. Repaired (ztRetired), repeated in rl8.

### Running key fill beside v102.6.0, live servers: rl6 (scratch 6df6395f29, head 33b362e84d)
run 20270102T050141Z-6df6395f2972-4e83
PASS, in the middle of project_role_holder_marks (block 64), both stay: migrate step 0.59 s (9 migrations), the fill ends in 1.2 s, 0 open, no stop, the head counts it as done, 244 rows the same, 0 without keys.
PASS, after the marks, the older server ends as in a roll: migrate step 1.17 s, 0 open, no stop, 244 rows the same, 0 without.
PASS, "the fill runs while the tables go"; PASS, before the fill begins; PASS, control (stops on project_role_holder_marks, 38 open, 60 rows without keys).
NO RESULT: both "before" cases and the four row states, for the cause named at rl5. In rl5 and rl6 it hits exactly the cases whose first fill walked 166 steps and not 168, that is, where main had already deleted its two tables before my test opened their rows again.

### Running key fill, step by step: rf7 (scratch 16e17753d8 with its overlay), all four released trees
gs://theorem-build-io/out/legion/20270102T044028Z-16e17753d87b-d03e/run-record.json
The released fill runs in its own tree over 3916 rows that are owed keys (v91.0.0: 3909), in 125 tables. The change's four migrations run before the first batch of a step, and for the marks' own step before each of its 9 batches, twice with the runner's key kept 2.2 s longer. After each run: every step ended, no pause and no stop (a trigger on key_fill_control notes each), the release counts its fill as done, and the whole content of the 125 tables equals that of the fill without the change.
- v102.6.0: PASS, every 4th of 168 steps and all positions inside the marks' step.
- v91.0.0: PASS, every 4th of 164 steps and all positions inside it.
- v102.3.0 (production): 165 of 168 steps and all positions inside the marks' step hold. At 3 steps (legion_observations, messages_reply_previews, user_agent_pin) the second migration met a taken lock on project_role_holder_marks (55P03). The runner of a real migrate step tries again; my helper tried once. Repeated in rf8 with tries.
- main a277747e97: every 12th step; 1 of them (document_blocks) the same, repeated in rf8.
- Inside the marks' step the fill misses the table once, tries again a second later and passes over the step. Before and after it: no miss.
- CONTROL without the key_fills row: three misses, the fill stops and pauses.
- OBSERVED, the one window: a server that ends in the second between that one miss and its next try leaves the fill paused with a stop.

### Running key fill beside main a277747e97, live servers: rl7 (scratch 6df6395f29): no result
gs://theorem-build-io/out/legion/20270102T050525Z-6df6395f2972-b462/run-record.json
Every case but "before the fill begins" (PASS, 4 migrations) ends on embedding_issue_sources, the fault of my test named at rl5. Repeated in rl9 with the repaired test.

### Running key fill, step by step, the rest: rf8 (scratch 16e17753d8 with its overlay): PASS, exit 0
gs://theorem-build-io/out/legion/20270102T053442Z-16e17753d87b-076d/run-record.json
The 3 steps of production's v102.3.0 (115, 34 and 155 of 168) and the 1 of main (85 of 168) hold. So with rf7 the change is tried before each of production's 168 steps and before each batch of the marks' step.
WINDOW: a server that ends in the second after the one miss leaves the fill paused, with the stop "the key fill cannot run its step project_role_holder_marks: SQLSTATE 42P01 ...". REPAIRED: key-fill clear-stop and paused = false, then the fill ends, misses nothing, counts as done, and 0 of 125 tables differ from the fill without the change.

### Running key fill beside v102.3.0, live servers, and the production load: rl8 (scratch 55c8be4acf, head 33b362e84d): every case PASS
run 20270102T053102Z-55c8be4acf14-59b8 (gs://theorem-build-io/out/legion/20270102T053102Z-55c8be4acf14-59b8/)
The three targets read FAILED only for their last subtest, which fails on purpose so that Bazel prints the log.
Running fill, real servers. In each case: 0 steps open, no stop, no pause, the head counts the fill as done, every row with the keys of the fill without the change, 0 rows without keys.
- before the marks' step (70 of 168 done), both servers stay: migrate step 2.62 s, 24 migrations; 262 rows compared.
- in the middle of it (block 64), both stay: 1.14 s; 262 rows.
- before it, the older server ends as in a roll with 78 steps open, the head ends them in 5.4 s: 262 rows.
- after it, the older server ends with 12 open, the head ends them in 1.8 s: 244 rows.
- before the fill begins: 24 migrations, main's agreements migrations do not refuse.
- control without the row of 142001: the fill stops with 42P01 on project_role_holder_marks, 38 steps open, 60 rows without keys.
4967 requests beside the migrate step and the start of the head: longest 0.23 s, none refused.
The older build's own fill after the drop (zz_tester_keyfill_test): row none begun, begun and interrupted, missing, ended before, and the fill running while the tables go: PASS. Its control stops.
Production load (threewaits) beside v102.3.0 and v91.0.0: all 10 cases PASS, the one without a result in l15 too. 26398 requests, longest 1.33 s, none refused, none over 3 s. The whole step ends within 1.00 s of its first wait.
05:47Z: production runs v102.6.0 (750766b914) by its health route. rl10 runs the three targets beside it.

### 07:16Z: resumed after the suspension (05:59Z to 07:15Z)
The launchers of rl9 and rl10 ended with the suspension. rl10's log stands at gs://theorem-build-io/out/legion/20270102T055014Z-55c8be4acf14-cae8/pod.log.
New head of #20221: d6c56eef3aaf2b85935287fc4b08e96505b4cd03 (merge of main with #11493, over 7a4decab95).

### rl10: beside v102.6.0 (production's build) at 33b362e84d, scratch 55c8be4acf
gs://theorem-build-io/out/legion/20270102T055014Z-55c8be4acf14-cae8/pod.log
Running fill: all six live cases PASS, control included (241 to 242 rows the same, 0 without keys, 0 open). keyfill: PASS.
Load: 9 of 10 cases under 3 s. One is over: beside v91.0.0, "a burst as the step starts", create issue 3.08 s. It is a request of burst 0, sent 1.0 s into the case and answered at 4.08 s; the migrate step started after 6.5 s. So no migration of this change ran yet. On that machine the case with no step at all reached 1.91 s too. Requests sent at or after the step: longest 1.87 s. None refused.
### rl9: beside main a277747e97 at 33b362e84d: PASS, all six live cases, control included
gs://theorem-build-io/out/legion/20270102T054411Z-55c8be4acf14-bd96/pod.log

### Head d6c56eef3a: run-or-carry list for c-values-kept
Own diff against 33b362e84d: the four migrations and the product code are the same. Main brought: about 30 migrations (messages into comments, #11493), a split of mergewindow/window.go, ask_followers after asks, the rest after a batch, countUnsourcedRows over a table that is gone, the floor v102.0.0.
c-values-kept: RUN, whole, with its controls. Carried: nothing.
Builds: v102.6.0 (production, health route 07:17Z), floor v102.0.0, and the newest release v104.0.1.
Correction of the builds, 07:26Z: the newest release that the head holds is v106.0.1 (1fa43df4aac76f2b7f6b3053e8e7335e5fea6238), not v104.0.1. v106.1.0 is not in the head's history. Production's health route still gives 750766b914 (v102.6.0).
Planned runs at d6c56eef3a (t/launch20.sh): a20 seven tests beside v102.6.0; b20 five tests beside v106.0.1; e20 check runs (w/window16.sh); l20 the load beside v102.6.0, alone on its machine; n20 no-retire control; u20 queue-too control. v102.0.0 (the floor) is the third build in a20, b20, l20, n20 and u20.
The seven tables have no user in product code at d6c56eef3a but one line of store/row_security_migrations.go:343 (the class list that old migrations read).

### Code reading at d6c56eef3a, 07:30Z
- The change's product code equals that at 33b362e84d. Main split row_security_classes.go, so some lines stand in row_security_edges.go and row_security_table.go now; ci_merged_head_runs left the change, because main dropped that table itself.
- No migration of main above 20270101142001 names one of the seven tables or events_repo_project.
- v106.0.1's highest migration is 20270102052241, above the change's four numbers, so run b20 shows the four files applied out of order.
- v106.0.1 (1fa43df4aa) names the seven tables in its class list, its table_statements.txt and one test server (api/apitest), and in no statement of the product.
- ci passed at 7a4decab95, the head before (Envoy, 07:29Z).
Pushed: k16 617bee80ae, k16n (no-retire) 5c3057cd88, k16q (queue-too) 0c47ea221b.
- Implementer's store suite at d6c56eef3a (20270102T064444Z-d6c56eef3aaf-d2c6), read by me: 32 of 36 targets pass. Parts 9, 13, 15, 18 fail on the 60 s cap alone: TestOnePlanMadeOnATableNeverAnalyzedStaysGoodWhileItGrowsPart1 66 s, TestOnePlanMadeOnAFewAnalyzedRowsStaysGoodWhileTheTableGrowsPart1 67 s, TestCommentListMarkScopeBuffersIgnoreUnrelatedComments 77 s, TestTheFillRepairsTheDirectPostsFromBefore 64 s, TestTheReleaseBeforeWritesAfterEachFileOfTheStamps 110 s, TestTheFleetReadCountsEveryProcessBelowBlockSchema25InThePruneWindow 60.4 s. No assertion failed, and the change touches none of their files. ci at this head decides on the times.
- Verification document is at version 7 (approved); the words of c-values-kept are those of version 6.
- Implementer's run 20270102T063005Z-3ef1df583a0d-6c95 (7a4decab95), read by me: zz_floor_drops_test PASS beside v103.0.1 and v102.0.0. zz_key_fill_test FAILED in 4 of 4 cases before the migrations ran (the earlier build's own fill did not move within 4 minutes). A fault of its set-up; it shows nothing about the drop. Told implementer-7 at 07:33Z.
- Implementer's run 20270102T061043Z-7a4decab953c-8d0b: store_test_shard_1 PASS in 36.2 s.

### Runs at d6c56eef3a, placed
- a20: run 20270102T073014Z-617bee80aeaa-4d39
- b20: run 20270102T073135Z-617bee80aeaa-fa52
- e20: run 20270102T073219Z-617bee80aeaa-06a5
- l20: run 20270102T073325Z-617bee80aeaa-6fce
- n20: run 20270102T073417Z-5c3057cd88a9-2f53
- u20: run 20270102T073524Z-0c47ea221b20-4634

### d6c56eef3a: no check run is posted twice (e20, scratch 617bee80ae, w/window16.sh): PASS
gs://theorem-build-io/out/legion/20270102T073219Z-617bee80aeaa-06a5/pod.log
Beside v106.0.1 alone; v102.6.0 beside v106.0.1; v102.0.0 beside v106.0.1: PASS, 19 recorded steps, the writes to GitHub equal those without the change, one create for each verdict of each check. The four files took 312, 360 and 418 ms beside a serving older build, which did 352, 383 and 345 passes, the slowest 54 ms.
Control (the journal's rows deleted): FAILED as it must. Three verdicts were posted a second time.
- Implementer's run 20270102T072219Z-af46e0069b74-016b (d6c56eef3a with two tests more), read by me: zz_floor_drops_test and the repaired zz_key_fill_test PASS, 2 of 2, beside v103.0.1 and v102.0.0. They recorded c-values-kept from it alone.

### 07:43Z: where the work stands when the pod is replaced (round ends 07:56:33Z)
Head under test: d6c56eef3aaf2b85935287fc4b08e96505b4cd03. All six runs are placed; nothing else is to be launched. Logs stand at gs://theorem-build-io/out/legion/<run>/pod.log, also if the launcher is gone.
- a20 20270102T073014Z-617bee80aeaa-4d39: conversation, locks, killed, read_token, fresh, keyfill, runningfill beside v102.6.0 and v102.0.0. Not read yet.
- b20 20270102T073135Z-617bee80aeaa-fa52: conversation, locks, killed, keyfill, runningfill beside v106.0.1 and v102.0.0. Not read yet.
- e20 20270102T073219Z-617bee80aeaa-06a5: READ, PASS, its control failed as it must.
- l20 20270102T073325Z-617bee80aeaa-6fce: the load beside v102.6.0 and v102.0.0, alone on its machine. Not read yet.
- n20 20270102T073417Z-5c3057cd88a9-2f53: no-retire control; locks and killed must FAIL. Not read yet.
- u20 20270102T073524Z-0c47ea221b20-4634: queue-too control; locks must FAIL with 42P01 on doc_conditional_edit_queue. Not read yet.
Implementer's proof at the head: verified (result 25d4e071-7493-4315-8e49-9262cec0a25d; run 20270102T072219Z-af46e0069b74-016b read by me, 2 of 2 pass; store suite 32 of 36, four parts over 60 s by time alone).
Left: read the five logs; read ci of d6c56eef3a once (in progress at 07:30Z); fresh-reader cross-check; production's commit again; record c-values-kept (Verification document version 7); tell the architect; handoff_complete; delete my scratch branches.
Limits to state in the record: no copy and no trigger in this change, so three other controls; no supported build writes any of the seven tables; read-only token not tried while the migrate step runs; an older build can build events_repo_project again until a later start of the head; the row of project_role_holder_marks in production's key_fills must be read right before the merge; a server that ends within 1 s of the fill's one miss leaves the fill stopped (key-fill clear-stop, then paused = false).

### First round at d6c56eef3a: the rig was behind main. No fault of the change found, and no pass from a20, b20, l20, n20.
Two causes, both of main, both repaired in t/zz_tester_floor_drops_test.go at 07:48Z:
1. main's #22353 (INFRA-10506, 20270102034000) dropped ci_merged_head_runs. Each older build without that file (v102.0.0, v102.6.0) logs once per start that it cannot build ci_merged_head_runs_pull_request, 42P01. My log check took that for a fault, and my wait for the key fill (ztFillEnds) gave up on it after 0.2 s, with an EMPTY stop. ztOfMain now passes over exactly that index and table, and nothing else.
2. main's 20270101230812 removed events.published_at, which my seed wrote. The seed leaves the column out where it is gone.
What the logs do show already (read, not counted as a pass):
- l20: 10 of 10 cases under 1.1 s (longest 1.085 s), none refused, beside v102.6.0 and v102.0.0. Eight cases fail on the log line alone.
- b20: v106.0.1 and v102.0.0 read and write each other's files; the four files apply out of order in 0.41 and 0.52 s; the index goes after a killed drop. v106.0.1's key fill ends in each state with no stop; its control (no row) stops with 42P01 on project_role_holder_marks.
- u20 (queue-too control): FAILED for the right reason in both builds: `relation "public.doc_conditional_edit_queue" does not exist` when a document moves to another project.
TO DO (the pod was not replaced; 08:32Z): push k17 (plain) and k17n (no-retire) at d6c56eef3a, then t/launch21.sh: a21 = a20 again, b21 = b20 again, l21 = l20 again, n21 = n20 again (must fail on events_repo_project). e20 and u20 stand.
- ci passed at d6c56eef3aaf2b85935287fc4b08e96505b4cd03 (Envoy, 08:31Z).

### d6c56eef3a, first round, whole logs read at 08:35Z (a20 20270102T073014Z-617bee80aeaa-4d39, b20 20270102T073135Z-617bee80aeaa-fa52, n20 20270102T073417Z-5c3057cd88a9-2f53)
No missing name but ci_merged_head_runs (main), events.published_at (my seed) and project_role_holder_marks (the control).
COUNT as passes at this head:
- a20 read_token_test PASSED, beside v102.6.0 and v102.0.0.
- a20 runningfill beside v102.6.0: 5 of 5 live cases PASS and the control does as it must. The test's only failure is its last line, which fails on purpose so that Bazel prints the log.
To be repeated with the repaired tests (commit k17 5516ac9ebf): a21 conversation, locks, killed, fresh, keyfill beside v102.6.0 and v102.0.0; b21 conversation, locks, killed, keyfill, runningfill beside v106.0.1 and v102.0.0; l21 the load; n21 the no-retire control.
The load of l20 and l21 (zz_tester_threewaits_test.go), sent to the earlier build: five callers without a pause (a comment, the list of projects, one issue, a project's default repository, an edit with the document's token), and every 3 s a burst of 8 new issues at once. The bursts meet the start of the step, its first wait, 0.5 s and 1 s into the waits. First round (l20): 27,525 requests.

### 08:42Z: state for the pod change (architect asked for an empty pod by 08:47Z)
Commits pushed: k17 5516ac9ebf0df5ad22ce220f44d68d4d03ab366a (repaired tests on d6c56eef3a), k17n 969a7eb143893709031648d76d8b89ccbaeb640c (no-retire control).
t/launch21.sh starts a21, b21, l21, n21 in that order, each after the one before is placed. The run ids below say which were placed. Start the others on the new pod with the same script (remove the lines that ran).
t/gated.sh waits for 2 GB of free memory now (4.3 GB was for the source bundle, which is off).
Left after these runs: fresh-reader cross-check (files in w/xcheck are made again from Dispatch and git), record c-values-kept from observed-draft.md, tell the architect, handoff_complete, delete scratch branches.
- a21: run 20270102T084116Z-5516ac9ebf0d-ffef, placed 08:41Z
- b21: run 20270102T084244Z-5516ac9ebf0d-bc20, placed 08:43Z
- l21: run 20270102T084347Z-5516ac9ebf0d-e2aa placed
- n21 (no-retire control): run 20270102T084449Z-969a7eb14389-adab 
- n21 placed 08:45Z

### d6c56eef3a, repeat round, whole logs read at 09:55Z on the new pod: every live case PASS
Logs: gs://theorem-build-io/out/legion/<run>/pod.log. keyfill, runningfill and threewaits end with a subtest that fails on purpose so that Bazel prints the log; that subtest and its parents are the only FAIL lines of a21, b21 and l21.
- a21 20270102T084116Z-5516ac9ebf0d-ffef, beside v102.6.0 and v102.0.0: conversation, locks, killed, fresh PASSED; keyfill 7 of 7 cases PASS in each build.
- b21 20270102T084244Z-5516ac9ebf0d-bc20, beside v106.0.1 and v102.0.0: conversation, locks, killed PASSED; keyfill 7 of 7 in each build; runningfill beside v106.0.1: 5 of 5 live cases PASS and the control does as it must. The four files took 348 to 436 ms there; 4,031 requests during the step and the start of the head, longest 0.281 s. In each of the four cases with a running fill: 0 steps open, no stop, 262 or 263 rows with the same keys as without the change, 0 without keys. "After the step, as in a roll": the fill noted one wait for a migration and went on by itself.
- l21 20270102T084347Z-5516ac9ebf0d-e2aa, beside v102.6.0 and v102.0.0, alone on its machine: 10 of 10 cases PASS. 27,374 requests, none refused, longest 1.153 s (one of 8 new issues at once, as the first wait of the step began, beside v102.0.0). Without the step the longest was 0.537 s. Alone again, the earlier build read each issue, each comment and the document's last edit.
- Missing names in a21 and b21: public.project_role_holder_marks alone, and only in the control cases. l21 and n21: none. No other name.
- n21 20270102T084449Z-969a7eb14389-adab, the control without the index entry AND without the key_fills row: FAILED in both builds, as it must. killed: 3 min after the reader of events ended, events_repo_project is still "usable", and the background drop never comes. locks: after the return, "the key fill waits for 1 of the tables that went" (the open row of project_role_holder_marks).
- implementer-7, 09:53Z: no step of the key fill of v102.0.0, v102.6.0 or main reads any of the seven tables but the own step of project_role_holder_marks (dispatch://INFRA-10507/comment/8182a3e0-c701-469c-9378-a3a9509a8624).

### d6c56eef3a: fresh reader (RecordReader, 10:07Z) and what it changed
No run shows a lost value or a refused write, but the draft claimed more than the tests drove. Real gaps, closed by one more round (k18 e99b7aec99, control k18t ecb000685c, t/launch22.sh):
1. No test sent pull-request or CI events from GitHub through an older build after the drop: new test zz_tester_events_test.go.
2. No build read the other's comments: ztWrite and ztRead have a comment now.
3. Control 3 (queue-too) failed on SQL of my test, not on a request of a build: the control k18t runs the conversation test, which moves files through the builds' own requests, and also drops ci_workflow_jobs, which the CI intake writes.
4. The log check passed over database errors other than missing names: ztDatabaseErrors reports each SQLSTATE and each panic.
Only wording: the load (27,374 requests include 7,220 without the step and 14,462 reads; 15 ms between requests; longest of any run 1.269 s, an edit in the locks test of a20), the key-fill advice (read the row before the deploy, not only before the merge), the method of run.txt. The window of the key fill and its repair did run with released builds: rf8, 20270102T053442Z-16e17753d87b-076d.

### d6c56eef3a, ev22 and ct22 (read 10:30Z): the product held, my events test had two faults
- ev22 20270102T101215Z-e99b7aec99a9-c2b4, beside v106.0.1 and v102.0.0: conversation and locks PASS in every case, now with comments read by each build and the stricter log check. Their targets read FAILED for one reason of mine: my row in the time-limit file stood out of order. events: each build listed every pull request the other took (7 to 11), and each CI job was stored, also after the drop. It failed on one read of mine: GET /api/v2/ci-verification answers 404 already BEFORE the tables go; it reads a NATS bucket, which the test never fills.
- ct22 20270102T101407Z-ecb000685c33-6a09 (queue and ci_workflow_jobs dropped too): events failed on SQL of the test, so it proves nothing about the build. conversation PASSES without doc_conditional_edit_queue: no request of that test writes it. Only a database trigger writes it, when artifacts.project_key changes. So u20 shows that the locks test sees a write that misses a table, and that the write is the test's own SQL.
- Repaired: k19 (ev23: events, locks) and k19t (ct23: events). The CI job is judged by the older build's own log, and each line of severity ERROR is printed.

### Join with the train's group g0102-5: 80faaa3009f4eb334cb9d0c9aa3f63c326866f61 (parents d6c56eef3a and fd42363519), read 10:50Z
Way: dispatch://INFRA-10507/comment/90888498-3bc2-487d-bd6a-b6ad5e24059b. Our change touches the same 42 files there. The four migrations are the same blobs. Our own diff differs in three places alone: merge_window_code_owners is gone (the group removed it), project_role_holder_marks stands in a list whose two neighbours the group removed, and narrowIndexes of retired_indexes_test.go appends the group's unpublishedIndexes. retired_indexes.go gets the same entry.
So c-values-kept is a carry candidate there: still needed are implementer-7's vet and store suite at the join, and a fresh reader's answer on the carry.

### ev23 and ct23 wait for memory (10:45Z)
Pushed: k19 649623f6c702c0b3a061ce1b148c41ee03fa08de, k19t 20a36c7783dd3c46c3edca20c9d6b8f67c87345c. t/launch23.sh places both; order in the pod: tester-4, then tester-7, then implementer-4.

- 10:52Z: implementer-7 replaces the join by ecd2a7544e69436c0df4a445bed8cb45688363ab (80faaa3009 plus three commits: store/README.md, the changelog fragment, testdata/classof_sent.tsv.zst; no Go code, no migration, by their word; to be checked by git before the carry).
- 11:02Z: the final join is a93c09397a5e5925cebb0da17a89e54c2475651d (ecd2a7544e plus prose in store/README.md, by implementer-7; to be checked by git before the carry).
- 11:08Z: ev23 and ct23 were started twice, because my first launcher outlived a suspension that its notice said had ended it. Kept: ev23 = 20270102T105630Z-649623f6c702-3fbf (job kcl2n), ct23 = 20270102T110451Z-20a36c7783dd-e5ae (job dpjk8). Ended by me: jobs tl2kb (20270102T105912Z-649623f6c702-cff2) and b8gh7. They were asked for no other reason, and no result of the kept runs was known then.
- 11:20Z: the join is now 0253cce01d9766ac6becb8d45696e77e765e9508: endStepsOfLeavingTables (the group's function) also ends the rows of droppedTables, because the group's TestTheKeyFillEndsWhereverTheStepsOfItStand/a_restore_opened_every_row_again failed on the row of project_role_holder_marks. That function and that test are not at d6c56eef3a; the documented restart there names nine steps and not this table. So: a limit in the record here, and behaviour that is new at the join, which needs a run there (keyfill, runningfill) and no mere carry.
- ev23 (20270102T105630Z-649623f6c702-3fbf), read 11:08Z: events PASS beside v106.0.1 and v102.0.0 (pull requests 7 to 11 listed by each build, CI jobs 707 to 711 stored); locks PASSED. Error lines: search coverage not reported yet (its cause: no recount has ended; names no table), the fake GitHub's 404, and main's ci_merged_head_runs in v102.0.0. None names a table of the change.
- ct23 (20270102T110451Z-20a36c7783dd-e5ae), read 11:18Z: control FAILED as it must in both builds: "dispatch ci intake: a batch failed ... relation ci_workflow_jobs does not exist (SQLSTATE 42P01)" in the older build's own log; CI job 708 stored nowhere.
- Production runs v104.0.1 (4387d391b3) since this morning (health route, 11:13Z); it is in the head, and names the seven tables in the same places as v106.0.1.
- 11:30Z: c-values-kept recorded pass at d6c56eef3a, result 674d9f2f-dd5b-4a4b-972a-a0968c9f793b; handoff accepted with verdict pass. The second fresh reader asked for word changes alone; the corrected texts stand in evidence/record/. Longest request beside v106.0.1 in run c2b4 is 0.630 s (locks), beside v102.0.0 0.854 s (conversation).
### The join with g0102-5b (2 January, from 11:42Z)
- The architect asked (66df72d5): key-fill cases at the joined commit, a fresh reader on what carries, and whether each migration stops by itself where a value could be lost. Do not record on the scratch commit; record at the real head.
- Joined commit: 13344cc5d0, replaced at 11:55Z by 511b12b0c5e16fc6993e35654a41b481b5a7645b (only the place of droppedTables moved; 13344cc5d0 does not compile without testhooks). Same four migration blobs as d6c56eef3a. Floor at the join: v102.3.0 (42f3fd732f).
- Point 3: no migration looks at rows. psql on a scratch database: m6 with one parked event: exit 0, tables gone. With a guard (evidence/m6-guard.sql): refused, named both filled tables, kept five; empty: deleted. Last writers read at the tags: merge_bot_runner_* in mergebotstore/runner_events.go at v72.1.0; ci_loss_interior_scan in cievents/repair_loss.go at v78.1.0, none at v79.0.0. project_role_holder_marks: written at each accepted publication of role holders until #6519 (9bc7b53328), which also took away the only rule that read it.
- The architect's decision (d6c0f444, 11:56Z): no guard; say it openly in the result; both readings are theirs; README text stays; v102.0.0 may stay out; one case without testhooks.
- New test j/zz_tester_restore_test.go; control no-ends (key_fill.go without the loop over droppedTables). j/go.sh pushes n1 and nc and launches jn1 (v106.0.1 and v102.3.0: keyfill, runningfill, restore), jnc (control), jn2 (runningfill beside v102.3.0).
- JoinCarryReader (12:00Z): by the change's own diff only keyfill and runningfill must run again. The group brings new triggers on pull_request_heads, issues and projects, and locks on issues, projects and comments in the same step, so conversation, locks, killed, fresh, events, read_token and threewaits run again too (jn3). Check runs carry: no code of them names one of the seven tables, at either head.
- Correction for the next record: no build from v102.0.0 on makes events_repo_project again (no code names it outside the baseline at v102.0.0, v102.3.0, v106.0.1). The limit in result 674d9f2f says an older build can; drop it.
- 12:04Z: a notice said that my process had ended and its jobs with it. proc:// still listed bg_16 (j/go.sh: jn1, jnc, jn2) and bg_17 (j/go3.sh: jn3) as running, with the same parent. Nothing was started twice. If they are gone later: read jn1, jnc, jn2, jn3 .out for "placed the Job" and the run id, fetch each with t/fetch.sh <name> <run>, and launch only what has no placed line (n1 = 17d7bc186a7a30e906a6e2ea122ef8ec691549d4; nc in w/nc).
- 12:12Z: paused j/go.sh (2238), j/launch.sh (2427) and j/go3.sh (2450) with SIGSTOP at the architect's word (edf69b1a): no launch until implementer-4 (bc26c47231) and implementer-8 (3a6673358c) say that their Jobs exist. Ended at 12:13Z, since nothing had launched. Go on with: bash j/all.sh (async, timeout 3600)
- 12:15Z: the join is now ed1379684a4c20c3f5e916f4dc684222f7fc1c73 (on top of 511b12b0c5): docs, changelog fragment and the lock-form list in testdata alone; no Go file, no migration. The runs at 511b12b0c5 stand for it.
- CORRECTION (12:17Z, sent to the architect and reviewer-7): my result 674d9f2f says that only a hand-written reset opens the marks' row. False: running-dispatch.md's data-only restore resets every row, already at d6c56eef3a (line 2470). At that head the fill then never counts as done. Read in code, not run there. The join repairs it. My handoff's "no defect" at d6c56eef3a was wrong in that point.
- 12:39Z: jn1 is on the cluster: Job builds/legion-rt-f9w97, worker theorem-us-central1, run 20270102T123529Z-17d7bc186a7a-1971. The lock is over (architect, eecdca06): j/launch.sh (pid 3200, parent of jn1's follower) stands stopped with SIGSTOP; end it with SIGKILL after jn1 has ended, never SIGCONT. jnc, jn2, jn3 go by j/all.sh -> j/launch.nolock.sh.
- 12:41Z: the SIGSTOP of j/launch.sh made the kernel hang up its process group, so the follower of jn1 died; the Job legion-rt-f9w97 itself runs on (active on theorem-us-central1). Watch: j/jobwatch.sh legion-rt-f9w97 jn1; read it with t/fetch.sh jn1 20270102T123529Z-17d7bc186a7a-1971.
- jnc: ob builds/legion-rt-hhctp: bazel at ad6c5d1941ee on build-nosandbox-spot (native), test container 16 CPU 60075Mi; run 20270102T124340Z-ad6c5d1941ee-ea65
- jn2: ob builds/legion-rt-nq4lr: bazel at 17d7bc186a7a on build-nosandbox-spot (native), test container 16 CPU 60075Mi; run 20270102T124524Z-17d7bc186a7a-28d0
- 12:45Z: the pod's memory guard killed a credentials helper of jnc's local follower (notice 8f56126f); the Jobs on the cluster are not touched. Read by run id with t/fetch.sh if a follower dies.
- jn3: b builds/legion-rt-kcc2s: bazel at 17d7bc186a7a on build-nosandbox-spot (native), test container 16 CPU 68267Mi; run 20270102T124750Z-17d7bc186a7a-c410
- 12:50Z: ended the local followers of jnc, jn2, jn3 with SIGTERM (an admitted Job stays; checked), because their sign-in retries started 85 MB Python processes that the memory guard killed (3 notices, 12:45 to 12:48Z). Watch: j/logwatch.sh jn1 jnc jn2 jn3 (curl on pod.log). Read each with t/fetch.sh <name> <run>.
- 13:01Z **jn2 PASS** (run 20270102T124524Z-17d7bc186a7a-28d0, 511b12b0c5 beside v102.3.0 = 42f3fd732f, 121 migrations to apply): frozen before, in the middle of (block 64) and after the marks' step, both builds staying or the older one ending as in a roll: each fill ends in 1.0 to 5.9 s with 0 steps open, no stop or pause, 0 rows without keys, 0 with other keys; not begun: the whole migrate step is taken. Control (the drops without the row of key_fills): 38 steps open, 68 rows without keys, paused, "cannot run its step project_role_holder_marks". The one FAIL is the subtest that fails on purpose.
- 13:06Z **jn3 PASS** (run 20270102T124750Z-17d7bc186a7a-c410, 511b12b0c5 beside v106.0.1 and v102.3.0): conversation, fresh, killed, locks, read_token PASSED; events and threewaits FAILED by their subtest "fails on purpose" alone, all other subtests pass. threewaits beside v102.3.0: two waits, step over 0.94 to 1.02 s after the first wait began, longest request 1.273 s. ERROR lines of the older build name ci_merged_head_runs (42P01), which main dropped (as in a20, ct23, ev23, u20), none of the seven tables. fetch.sh shows 70 lines at most: use t/v4.py (400) for long runs.
- 13:07Z jn1, live log: keyfill PASS beside v106.0.1 and v102.3.0 (each with its control, 42P01 on project_role_holder_marks); runningfill beside v106.0.1 so far PASS. The restore case still runs, over 23 min in jn1 (expected: seconds per state when the repair works; its own limits allow about 26 min). OPEN: does the fill of the head count as done after a restore on a database that an older release made? implementer-7's run starts from the head's own schema.
- 13:10Z **jn1** (run 20270102T123529Z-17d7bc186a7a-1971, 511b12b0c5): keyfill PASS beside v106.0.1 and v102.3.0 with controls; runningfill PASS beside v106.0.1 with control (39 steps open, 66 rows without keys). **restore FAILED by my test**: (a) no `migrate` between reset and start, so moved_post_writers (closed by the release pass in each migrate, release_passes.go) stayed open; (b) migrated with one build and started another: receipts are per build, so not ready. In all three states where the head ran (one shipped) the marks' row ended.
- **Fault on main (not of #20221), same kind:** a serving server drops embedding_issue_sources (store/retired_upkeep.go; endKeyFillStep ends its row). The documented reset on that same database opens the row, and the fill of the head and of v102.3.0 stops: 42P01, 80 steps open. In v102.3.0, v104.0.1, v106.0.1, d6c56eef3a, eb50b83d06 the same code. Asked the architect whether #20221 repairs it (endStepsOfLeavingTables). Sent 13:16Z, also to implementer-7.
- 13:15Z the architect (b6fb22f2): embedding_issue_sources is NOT repaired in #20221, it goes into `second-wave` of this issue. Production at 13:16Z: the table is gone, its key_fills row done. Way out until then: after the reset set started_at and done_at of that one row. For second-wave: test a backup WITHOUT the table, then the reset. If the pod stops a launch: INFRA-7486's reviewer-6 (01a29157-de1f-7dc9-a749-aba479c3a4a5) starts runs.
- 13:17Z corrected restore case at ed1379684a: n3 c0eb3056c65bc98fdce85b09ad6d5a39601b4d8b (run name jr), control nc3 6a321fdff5c5dd07b068bdf4b9c8f857318d517f (jrc; key_fill.go without the loop over droppedTables). By j/launch.once.sh (--submit-once: no sign-in to the worker). Each state has a database of its own, one build for migrate and start, reset -> migrate -> start; in the first state a second restore on the database that lost embedding_issue_sources, with the architect's way out.
- 13:18Z **jnc, the control of the first restore case** (run 20270102T124340Z-ad6c5d1941ee-ea65, without the loop over droppedTables): in the same three states the row of project_role_holder_marks stays open. In two of them (the shipped server beside v106.0.1; start kept beside v102.3.0) the head leaves moved_post_writers and the marks, and the older build that comes back stops: "cannot run its step project_role_holder_marks: 42P01". So without the repair a documented restore also stops an older release's fill, not only "never counts as done". In the third the fill stops on embedding_issue_sources first.
- jr and jrc (corrected case and control, ed1379684a) have their Jobs since 13:17:33Z and 13:18:01Z.
