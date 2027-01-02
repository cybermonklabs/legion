# State of ref-queues (INFRA-10507, #21499) and of the refs part of second-wave

- #21499: head dff8d3c7a5a4128edc1dac19f7ed8fc91e84291f, which is my a8829b30f8 with the repaired main merged by the architect through GitHub. Push nothing there unless tester-8 or ci finds something.
- The floor is legion-envoy-v102.0.0 since #21907; the pinned release is v102.3.0. v91.0.0 cannot run on main's schema.
- Run V5 (runs.sh): the three tests of c-values-kept beside v102.0.0. When it ends: send tester-8 the Job name and the whole log; tester-8 records the check.
- Full CI at e62e1f8b8c: both two-build targets, store, refs, asks, seed and search pass.
- dispatch_issue_list_test fails on main too, through #22141; #22479 repairs it.
- V5: run 20270102T051608Z-a8829b30f8d1-bea8, Job builds/legion-rt-ps5gz on theorem-us-central1. tester-8 has the names. It ended with exit 0 and all three tests passed; tester-8 has the result and records it. v5logs/ holds the logs of shards 13, 14 and 16. The old counts '3 rows in the real case, 2 in the control' are wrong: the real case copied 2 and the control none.
- Do not merge main before #22486 has landed: two migrations share a number. The architect merges it through GitHub.
- second-wave: branch scratch/INFRA-10507-w2-refs at b5f37f7a02 (547640b258, which stands on a8829b30f8, plus two test changes). Not tested there. y.sh Y2, then y.sh Y3, run its tests, one after the other; reply.md is the answer for the thread 3750fafb of INFRA-10507.
- One launcher call at a time: two at once make the pod's memory guard kill git.
- #22521 (branch INFRA-10507/recorded-write-ids, the architect's commit, opened by me): repairs sight_test on main. It waits for #22486, a review and the architect's test result.
- Y2 at b5f37f7a02: the first try died at the sign-in (memory guard). yr.sh tries again while no Job exists. Y3 comes after it.
- second-wave still stands on a8829b30f8. After Y2 and Y3, merge dff8d3c7a5 into scratch/INFRA-10507-w2-refs through GitHub (POST repos/../merges), then look at sqlfunctions_generated.go.
- legion/INFRA-10507.ref-queues-scratch-2 is deleted; #21499 holds all of its commits.

## 2 January, 07:00Z: main with #11493 merged into #21499

- Merge commit `e7b56e959cbaafe002adb700f80734ae507cc41e` (parents `dff8d3c7a5` and main `ed1e51c4eb`), made without a checkout. `m18/solve.py` holds each solution, `m18/mktree.sh` builds the tree from `m18/s/`, `m18/msg` is the message, `m18/final.sh` makes the commit. If the commit was pushed, origin has it; else make it again from these.
- main made every message a comment with the same id. The lists and the count of `refs_forms_owed` leave out the kind `message`; so do the harness and load scripts that wait for an empty queue.
- The commit is pushed to `scratch/INFRA-10507-ref-queues-merge`, not to #21499. VET19 passed there (every vet, generated files). Then T19a (`BR=scratch/INFRA-10507-ref-queues-merge bash runs.sh T19a`, log T19a.log) runs every target with a changed test. Push that commit to #21499 once T19a passes: draft, push, ready, `gh pr edit --body-file body.out.md`; then write to tester-8 and the architect. One cluster call at a time; no compile in the pod.
- `20270101050002` owes the comment of a moved post too where the seed did not finish the messages. Tested by `TestTheFormsQueueTakesEachTextOfAKindTheSeedDidNotFinish` (twin and direct twin).
- `expertPressSendName` 33 in `expert_press_trace_test.go` is a guess (main 34 less one statement).
- Second wave: merged as 0d112d0e9b on scratch/INFRA-10507-w2-refs, not vetted and not tested. Next there: vet.sh with REF = that head, then y.sh Y2, then Y3, then reply.md. `m19/solve.py` holds the solutions of the merge of this head and the repairs of Y2's failures. `scratch/INFRA-10507-w2-refs` must take this head, then keep the guard `dispatch.mirroring` in each function that it writes again, and write `message_comments_make` again with `rule` and without the old queues.

## The pod change of 2 January, 07:56Z: how to go on

1. T19a is run `20270102T073357Z-e7b56e959cba-7f68`, Job `builds/legion-rt-5d8bc` (manager theorem-multikueue, worker theorem-us-central1), at e7b56e959c. It started at 07:35Z, may run 7200 s, and outlives the pod. Its log is `out/legion/<run>/pod.log` in the build I/O bucket, beside the run's artifacts. Read it there; do not start the run again. Delete the Job on the manager after it ended (`kubectl --context theorem-multikueue -n builds delete job legion-rt-5d8bc`): I stopped its local runner, so nothing else does.
2. T19a green: push e7b56e959c to legion/INFRA-10507.ref-queues (draft, push, ready), correct notproven.md and verification.md (they say that no test had run), fill the body with `fill.py <head> <main>`, `gh pr edit 21499 --body-file`. Write to tester-8 and the architect. tester-8 does the two-build checks; T19a has none of them and not dispatch_memory_test.
3. T19a red: fix in the files of m18/solve.py, a new commit, vet.sh, then the failed targets alone.
4. Then the second wave: 0d112d0e9b on scratch/INFRA-10507-w2-refs: vet.sh, Y2, Y3, reply.md.
5. The scripts name /legion/scratch/tmp and /legion/repos: on a new disk, put the files of this branch back under /legion/scratch/tmp/{rq,w2,m18,m19} first.

## 2 January, 08:45Z

- The candidate for #21499 is now e82ed1fcc336 on scratch/INFRA-10507-ref-queues-merge: e7b56e959c plus one test fix (`m20/t.go`): the late-question test asks the previous build for a post of the new build at /comment/<id>, because that build answers 404 at /message/<id>.
- T19a (at e7b56e959c) at 08:32Z: 382 of 585 done, 21 failed. That test is the one real failure read so far. The other ones are time limits on the loaded pod: store_down_files_2, 4, 5, 10; dispatch-seed shard 14; docs shard 5 (TestNewTextGoesBeforeTheOldPostsWindows 69.7 s of 60); dispatch_test shard 11; dispatch_one_answer; head_successor_previous_order; full_margin_memory_empty_quotes; seven dispatch_twobuild_release_one_*; requests longer_logs; rest release_one_acceptances_and_answer_routes; loadtest cluster_test shards 5 and 7 (deadlines).
- Next: T19b = those targets alone and dispatch_twobuild_previous_test with the three tests of c-values-kept, at the candidate. Then push to #21499.
- tester-8 knows the candidate. The second wave must take the candidate too (scratch/INFRA-10507-w2-refs stands on e7b56e959c).

## 2 January, 08:45Z: stopped for the pod change. Go on here

- **The candidate for #21499 is ccb40e6b5f84** on scratch/INFRA-10507-ref-queues-merge. Three commits above dff8d3c7a5: the merge e7b56e959c (main ed1e51c4eb with #11493), the late-question test e82ed1fcc3, and ccb40e6b5f: 20270101050002 also owes the comment of a waiting row of the kind message (tester-8 found it). No conflict is open. It is not pushed to #21499.
- The last two commits are not vetted or tested on the cluster. The copy of 20270101050002 was tried in psql on small tables: the old one leaves comment:c2 out, the new one owes it (`m21/try.sh`).
- T19a (Job builds/legion-rt-5d8bc, run 20270102T073357Z-e7b56e959cba-7f68) at 08:41Z: 474 of 585 done, 37 failed. Nearly all name a 60 s cap or a deadline: too many heavy suites on one pod. Read the summary at the end of its pod.log for what passed, above all expert_press_trace_test.go (the count 33 is a guess). Do not repeat such a large call: CI runs those suites on machines of their own.
- Next, in this order: (1) vet.sh at the candidate; (2) T19b, a small call with `--test-arg -test.run=...` for the tests that the merge and the two fixes changed (`m21/names.py <candidate> <main>` lists them): store, refs, docs, search, documents, rest, dispatch_test and dispatch_twobuild_previous_test; (3) push to #21499: draft, push, ready, body; CI runs the rest; (4) write to tester-8 and the architect. tester-8 waits for the head of #21499, and wants to hear that I took its case, with a test.
- Body: notproven.md and verification.md must name the candidate and these runs; add the comment of a waiting message to the copy's bullet in body.md.
- The second wave (0d112d0e9b) stands on e7b56e959c: merge the candidate into it, then vet.sh, Y2, Y3.

## 2 January, 09:55Z, on the new pod (7a15f143)

- VET20 passed at the candidate ccb40e6b5f84 (run 20270102T093340Z-ccb40e6b5f84-9b30). T19a ended with 540 of 585: one real failure (the late-question test, repaired in the candidate), the others name time limits, one_list_main_issues names no cause. The count 33 in expert_press_trace_test.go is right.
- T19b runs at the candidate with guaranteed CPUs: run 20270102T095140Z-ccb40e6b5f84-0f1f, job builds/legion-rt-8k67w. labels.b holds its labels: the failed targets, the store shards of 20270101050002, and the light checks. Start: `bash labelrun.sh T19b labels.b` (LEGION_REMOTE_TEST_SRC_BUNDLE=off saves eight minutes and memory).
- tester-8 tests at ccb40e6b5f84 since 09:50Z: tell it directly of each later change to a migration or the queue code.
- T19b green: fill @@T19BRUN@@ and @@T19B@@ in verification.md, push the candidate to #21499 (draft, push, ready), body, one line to the architect and to tester-8. Then merge it into scratch/INFRA-10507-w2-refs (clean: git merge-tree says so), vet.sh, Y2, Y3, reply.md.

## 2 January, 10:50Z

- **#21499 stands at ccb40e6b5f84**, ready for review, with its new text. T19b: 40 of 57 pass, 17 ran out of time; T19c (those 17 alone, 32 CPUs): all pass. The architect and tester-8 know. `publish.sh` pushes rq/head and sets the text.
- Use `--request-limits --cpus 32` for crowded runs of Dispatch's tests: with 16 CPUs they only run into their time limits.
- Second wave: 1a1ec3f69af7 on scratch/INFRA-10507-w2-refs holds #21499's head. `w2/chain.sh` runs the vet, Y2 and Y3 there, one after the other (logs rq/VETW2.log, Y2.log, Y3.log). Then fill @@W2@@ and @@RESULT@@ in w2/reply.md and post it on the thread 3750fafb.
- When #21499 merges: one line to notifications.role.legion-infra-infra-9373-architect.

## 2 January, 10:59Z: the join with the train's group g0102-5 (the current task)

- The architect's way: comment 90888498 on INFRA-10507. The join stands on `scratch/INFRA-10507-ref-queues-train` alone. A ref of the train never goes into the pull request.
- Join: `146326ba30` (parents `ccb40e6b5f` and the group `fd42363519`), then `a1d7fbf432` (seven empty files in `store/testdata/lock_form_migrations.d/`, and the group's own list). `m23/join.sh` with `join.py` and `msg` makes the first, `m23/locks.sh` with `msg2` the second. `m23/head` holds the newest.
- Next: `bash m23/chain.sh` (vet VETJ, then the tests TJ of `m23/labels.join`), one Job at a time, after implementer-9's line that their Job runs. Then tell tester-8 (who has 146326ba30) and the architect the results.
- When the group is on main: merge main into #21499 with the same solutions and the same files as `a1d7fbf432`, in one merge commit; compare the trees; `publish.sh` without its Python step that edits `proven.md`; "nineteen" becomes "twenty" in `verification.md`. If the group is not on main by 13:30Z, the architect writes again.
- The second wave waits for the join. Its chain (`w2/chain.sh` at `1a1ec3f69a`) was stopped before it made a Job.

## 2 January, 11:20Z: g0102-5b replaces g0102-5

- g0102-5 does not compile and never lands. Nothing more runs on `fd4236351981`. The join `a1d7fbf432` is carried onto `refs/train/check/g0102-5b` with `bash m23/carry.sh g0102-5b commit` (tried on -wip2: two conflicts, solved by `m23/carry.py`; commit in `m23/head5b`). Then push it to `scratch/INFRA-10507-ref-queues-train` as a new branch state, put its id in `m23/head`, and run `m23/chain.sh`.
- Launch order: implementer-4, implementer-9, then me. implementer-9 sends a line.
- The seed is done in production for all four kinds (architect, 2 January). `m23/plan.sql` and `plan2.sql` show the plans. The sentence for operators is in `body.md`; it goes out with the next push.
- CI at ccb40e6b5f: Larger package tests red, 5 of 443. Cause: time limits on slow runners, as told to the architect. Open: the browser tests in `labels.e2e` (approval.e2e.ts:706, table-controls.e2e.ts:5187). Run them at ccb40e6b5f: `BR=legion/INFRA-10507.ref-queues bash labelrun.sh E1 labels.e2e`.

## 2 January, 12:06Z: the repair, the pair and the launch lock

- **The train gets the pair alone, as TEST-ONLY:** `3a6673358c` (`m23/headpair`) on `scratch/INFRA-10507-ref-queues-with-small-rows-2`, parents `8c16a56fc8` and #20148's join `97387af8ef`. The older pairs `80f1a86acd` and `fb3cbaea20` are void. A newer join of #20148 comes in with `bash m23/repair_pair.sh <sha>`, when it touches none of the four solved files.
- **#21499's own join is `8c16a56fc8`** (`m23/headfix`) on `scratch/INFRA-10507-ref-queues-g5b`, on the group's final `eb50b83d06`. It holds the repair of `20270101050002` (the unfinished kinds are read before the copy) and the new number `20270101045900`. Its parent `4736e69dc1` passed both vets (run `20270102T114134Z-4736e69dc177-ea84`).
- **The launch lock ended at 12:38Z:** each role launches one at a time, without the source bundle. `m23/lock.ended` switches it off in `m23/lock.sh`.
- **Order of landing:** #20148, then #21499. The architect says when. Then merge `main` into #21499 once, with the files of `8c16a56fc8`.
- **The revert:** `bash m23/revert.sh <landed commit> <commit before>`; its commit in `m23/headrevert`. Migrations stay, emptied, with their `-- replaces:` line.
- `body.md` has the warning about `rebuild-refs` of an older build, and the slot `@@REVERT@@`.

## 2 January, 12:28Z: the join with #22458

- **Green:** `3a6673358c` (pair) and `8c16a56fc8`, each tag set of `go vet` under Linux and the generated files: run `20270102T120921Z-3a6673358ca7-b593`.
- **The train now wants the pair with #22458:** `8dd2ab4c92` (`m24/head`) on `scratch/INFRA-10507-pair-with-22458`, parents the pair and `2ebd100352`. Solved by `m24/solve.sh` and `m24/commit.sh`. #22458 refuses a server process below block schema 25, so three fixtures of #20148 register at 25. Vet: `rq/VETQ.log`, started at 12:26Z without the lock, as the architect allowed. The architect needs the result by 12:52Z and carries the commit onto the group's final commit.
- **#21499 alone merges with #22458 without a conflict** (`git merge-tree` of `8c16a56fc8` with `2ebd100352`). The 13 files clash with #20148.
- **Then, in this order at the lock, after tester-4's launches:** `bash m23/tests.sh T5 headfix scratch/INFRA-10507-ref-queues-g5b labels.own`, `bash m23/revert_run.sh RV1` (checks the revert `8dba0207b2` on `scratch/INFRA-10507-ref-queues-revert`), `bash m23/vetbazel.sh VBO headfix scratch/INFRA-10507-ref-queues-g5b` (CI's two vets; the macOS one never ran for #21499's join).
- **PR text:** `body.md` and `verification.md` have slots; `slots.txt` holds the values, and `fill.py` refuses an open one. `publish.sh` no longer edits `proven.md`.
- `w2/header.py <dir>` writes what a remaining row means into the second wave's eight drop files.

## 2 January, 12:41Z: the chain of all joins

- **`8dd2ab4c92` is green** (run `20270102T122924Z-8dd2ab4c9200-aca0`).
- **The train gets `6a9866f876`** (`m26/head`, on `scratch/INFRA-10507-chain`): the architect's chain `6bb2e825fb` of all joins, plus `SchemaVersion: 25` in `boot_repairs_test.go:76` and `unusual_link_test.go:140`. Its vet is green: run `20270102T123620Z-6a9866f876c4-a390`; the architect knows since 12:46Z.
- implementer-4 passed the two tests on to #22458's implementer (session 01a2d499-b1c2-7743-8c48-4df33639c853, INFRA-10576).
- My tests (`T5`, `RV1`, `VBO`, see 12:28Z) wait for tester-4's line that its last launch is created.
- Second wave: `m25/solve.sh` merges `w2/head` with `8c16a56fc8` into `m25/tree` (six conflicts, the headers of the drop files included). Commit it only when #21499's final head is known, or for a test of the second wave alone.

## 2 January, 12:54Z

- The chain `6a9866f876` is green and reported. No test and no macOS vet ran on it.
- `RV1` ended at 12:51Z **without a Job**: the process that gets the cluster credentials was killed (exit 137, pod memory). It says nothing about the revert. Launch it again once `T5`'s Job exists: `bash m23/revert_run.sh RV1`.
- `T5` launches since 12:52Z at `8c16a56fc8`, with `go_vet_linux` and `go_vet_darwin` in `labels.own` (23 labels), so `VBO` is no longer a launch of its own. tester-8 gets the run name and the result.
- Never list all Jobs of the cluster with `-o json` in the pod: the memory guard kills it.

## 2 January, 12:58Z: launches fail on the pod's memory

- `T5` ended at 12:55Z without a Job, for the same reason as `RV1`. The guard killed the sign-in process at 11.0 to 11.3 GiB of anonymous memory. The architect knows, and was asked for fewer running roles.
- `m23/whenroom.sh <name> <command…>` waits up to 15 minutes until the pod is under 10.8 GiB, then launches. Exit 75 means it never was: no Job. `T5` waits in it since 12:57Z; `RV1` follows the same way.
- After one good sign-in the launcher keeps it until the token ends, so start `RV1` soon after `T5`'s Job exists.
- `main` at `b317e90be3f` (12:55Z) holds neither `eb50b83d06` nor `8c16a56fc8`.
- `CILARGER` waits for `T5`.

## 2 January, 13:00Z: no more long suites from here (architect, 12:58Z)

- **`T5` is cancelled; it never had a Job.** The train's group `g0102-6` holds the chain with #20148 and #21499 and tests every target it reaches, until about 14:00Z. The architect sends its run id and result. Slots `T5` and `T5RUN` (and the commit in that row of `verification.md`) then name the train's run.
- In that run look for: `//packages/envoy:go_vet_darwin`, `approval.e2e.ts:706`, `table-controls.e2e.ts:5187`, `TestADeleteStoppedInTheCloseBeforeItsCommitAnswersTransactionTimeout`. Run alone what it leaves out.
- **Only `RV1` still launches from here,** through `m23/whenroom.sh` until about 13:49Z.
- tester-8 knows. Their two runs were started by INFRA-7486's reviewer-6.
- If the real head's tree differs from the chain by more than `main`'s later commits, look at that difference with the architect.

## 2 January, 13:03Z

- **`RV1` has a Job:** `legion-rt-649tl`, run `20270102T130013Z-8dba0207b211-fe6a`, the revert `8dba0207b2` against `8c16a56fc8`. Success needs `== all=0`. The guard killed the process that follows its log (13:02Z); the launcher tries again. If the launcher dies, read `gs://BUCKET/out/legion/20270102T130013Z-8dba0207b211-fe6a/pod.log`.
- The architect gets its result before #21499 is released.

## 2 January, 13:11Z: push #21499 as soon as g0102-5b is on `main` (architect, 13:04Z)

- **Do not wait for #20148.** `bash m27/land.sh` merges `main` into `ccb40e6b5f` with the solution of `8c16a56fc8` and writes the commit to `m27/head`; `land.sh try <commit>` rehearses. It stops when the group (`eb50b83d06`) is not in `main`, when the PR moved, or at any conflict but the two known ones. Then copy `m27/head` to `rq/head`, fill the slots, run `publish.sh`.
- If #20148 lands first: merge `main` again with the solution of `8dd2ab4c92`.
- **INFRA-7288 (`ee3381f430`) landed at 12:58Z and conflicts in two files:** `cmd/dispatch-seed/main.go` (comment: main's side; `withRuleColumn` stays, its test is `TestSeedOnTheSchemaBeforeTheEndsOfVersions`) and `scripts/card_questions.py` (both). `m27/resolve.py` solves them. Tell the reviewer that the seed on `main` now asks for its own build's schema, so the helper only serves a schema between INFRA-7288 and this change.
- The group's final commit is `22525e23fb`; with `main` `133bd5829f` it has 32 conflicts, which are the train's.
- **Second wave:** INFRA-7288's `TestLoadCardCorpusExplainsTheGeneratedDocumentPlan` names `refs_one_source_owed`, `refs_one_source_seed_owed` and `refs_one_source_seed_cursor`. They must go there when the tables do.
- **`RV1`'s Job ended Complete, log not read yet.** `m23/whenroom.sh RV1LOG` copies it to `rq/RV1.pod.log`.
- No loops of `git grep` over a tree in the pod: the guard kills `git`, and the answer is then wrong. The working copy `infra-10507.ref-queues` no longer exists; take files with `git show`.

## 2 January, 13:13Z

- **`RV1` passes, read from the full log** (`rq/RV1.pod.log`, `== all=0`): files accepted (10 edited, 0 refused), control refused, the revert migrates a database with the change and an empty one. Slots `RV` and `RVRUN` are filled; the architect knows. No server ran on those databases.
- Open slots: `SAMETREE`, `T5`, `T5RUN`, `CILARGER` (the train's run of `g0102-6`).
- At 13:12Z `main` (`3dcf7b9112`) did not hold the group. The pod was at 9.6 GiB.
- `rq/slots.pending` fills `T5`, `T5RUN` and `CILARGER` until `slots.txt` names them, so the push does not wait for the train. Only `SAMETREE` is needed at the landing. Replace the pending ones once the run ended.

## 2 January, 13:25Z: the landing in two commits, on today's `main`

- g0102-5b lands member by member until about 15:00Z; `eb50b83d06` itself never gets to `main`. The architect writes when my early members are there (list in point 6 of the comment 90888498).
- **Only #16892 #21327 #22435 #22750 #22935 clash** (each merged alone, text only). #22573 (lock-form directory) is a hidden one: without it `main` reads only `lock_form_migrations.txt`.
- `m27/land.sh` (new form): commit 1 = my own later changes alone (six files, `m27/K`), commit 2 = merge of `main`. It solves conflicts by the tested change on main's file, takes the lock list's form that `main` has, and `same.py` compares every file with the tested join. `land.sh try <commit>` rehearses into `m27/try`, without `try` it writes `m27/head`.
- **Rehearsed on `c3816b2fe3`: `53c2def9cb`.** No line of server code or SQL differs from the tested join. Branch `scratch/INFRA-10507-ref-queues-on-main`; its vet is `VETM` (first run with INFRA-7288).
- **Asked the architect at 13:22Z: push now instead of waiting for the five?** Push nothing before the answer or the line that the members are there.

## 2 January, 13:27Z: #21499 goes to `53c2def9cb`

- The architect said at 13:24Z: push now, do not wait for the five; **#21499 lands only after them**, and then I merge `main` once more.
- **Only #16892 and #22435 clash in truth:** #21327, #22750 and #22935 contain #22435, and their conflict in `store/pool_leases.go` is their own with `main`. #22573 (`ba237d5c2e`) lands very likely before us: then the seven names go into `lock_form_migrations.d/`.
- The late ones would clash in: #17696 `sqlfunctions_generated.go`, `storetest/request_rows.go`; #22757 `ARCHITECTURE.md`, `refs/BUILD.bazel`, `refs/blocks.go`.
- For the second merge, `land.sh` needs the new head as `P` and an empty own commit: P is `53c2def9cb` then, and K is P itself.
- `slots.txt` holds `SAMETREE` for this head; write it again at the second merge.

## 2 January, 13:31Z

- **#21499 is pushed at `53c2def9cb`**, ready, mergeable. The reviewer read both new commits: no finding. Not the review of the whole change; they asked the architect who reviews #21499.
- **What `ff103d92f6` changes in `20270101050002`:** the unfinished kinds are read before the copy (`v_unfinished`). The comment of a waiting message row was already owed at `ccb40e6b5f`. The commit's message says it wrongly; the PR text is right, and the squash takes the PR title alone. tester-8 has the correction.
- `withRuleColumn` stays: `--stored-questions` uses it too (the reviewer). `second-wave` changes it with the key.
- `m27/land.sh` is ready for the second merge (`m27/pushed` holds the head); rehearsed with #22435, #16892 and #22573 landed: nothing by hand, only the two files of INFRA-7288 differ from the tested join.

## 2 January, 13:31Z: tests at `53c2def9cb`

- The train's big run is paused and our chain is missing in its tree (architect, 13:28Z), so evidence comes from this head, not from `g0102-6`. Correct `slots.pending` (`T5COMMIT`, `T5RUN`, `T5`, `CILARGER`) at the next text.
- **CI's `Larger package tests / ci` runs the long suites itself after each ready-for-review** (run 53303669176, job 165074942667; 443 targets at the last head, 18 minutes). Read it with `m27/bep.py <zip of the artifact bazel-bep-larger> <labels file>`.
- **From here only `E2`:** `e2e_full_shard_1026` and `2156` (`m23/labels.browser`), red in CI at `ccb40e6b5f`.
- A Go suite that CI fails on a time limit is launched alone with `m23/tests.sh <name> headpr legion/INFRA-10507.ref-queues <labels>`.
- **`c-values-kept` at `53c2def9cb`:** tester-8 runs all cases beside v107.3.1 and v102.3.0. My newest result is at `88b19d794bef`. Once CI's two-build targets end at this head, send tester-8 the run and each `TestTextsThat…` case, and record my own result **only after theirs stands**, since an implementer's pass alone decides the check. A red `dispatch_twobuild_previous_test` by time limit: run it alone from here.
- **`VETM` is green at `53c2def9cb`** (run `20270102T132457Z-53c2def9cbb6-e02f`): all tag sets under Linux, generated files, scripts. The slot and the row in `verification.md` name it; not in the PR text yet.
- **#20148's content changes by one line (implementer, 13:41Z):** the line of `legion_fence_activation` in `store/storetest/trigger_function_indexes_test.go` goes, beyond `97387af8ef`. Its real head comes after the members are on `main`; they send it. If #20148 lands before #21499, take the solution of `8dd2ab4c92` **without** that line. First chain on g0102-6: `8e4965ca0c` (`scratch/INFRA-10507-chain-g6`).
- **`E2`: both browser targets pass at `53c2def9cb`** (run `20270102T133157Z-53c2def9cbb6-c85d`).
- Both named browser tests are in `E2`s result files with a pass (`m27/e2/a.tar.gz`). `slots.pending` names CI at this head instead of the train; `T5` waits for that job.

## 2 January, 13:46Z: the second merge is ready and waits

- **`fb7315d3c5` (`m27/head`)** merges `main` `cbb0570cc6` into `53c2def9cb`. #16892, #22435 and #22573 are in it. Nothing by hand; only the two files of INFRA-7288 differ from the tested join. Its vet runs as `VETM` (second log; the first is `VETM.first.log`).
- **Push it only when both are through (architect, 13:43Z):** CI's `Larger package tests` at `53c2def9cb` (job 165074942667; a push cancels it) and tester-8's run at `53c2def9cb`. A real fault goes into the same push.
- **Steps then:** run `m27/land.sh` again if `main` moved in files of the change; `cp m27/head rq/head`; set `refs/impl8/main`; write `SAMETREE`, `T5` and the commit of `main` in `verification.md`; `publish.sh`; `cp m27/head m27/pushed`; tell tester-8, the reviewer and the architect the head and the files that differ.
- After the landing: `m23/revert.sh` again.

## 2 January, 13:55Z: CI at `53c2def9cb` ended; the second push

- **`Larger package tests` (job 165074942667): 440 of 443 pass.** All Go suites are green: store 30, docs 41, dispatch_test 24, rest 4, refs, asks 4, both two-build targets. The cases `TestTextsThat…` pass by name in both, the control row too; tester-8 has that.
- **Three browser tests red:** `reset.e2e.ts:235` (shard 1034), `panel-first-opening.e2e.ts:369` firefox (1037, `page.goBack` ran into the 60 s limit), `doc.e2e.ts:690` (1050, 2 sockets where 1 is expected). Also slow: docs `TestGeneratedRowInsertsReadBackAsTheLiveDocument` 73.1 s of 60.
- **`reset.e2e.ts` is a fault of `main` since INFRA-7288:** `document_block_text_compaction` is in no list of `e2e/reset.ts`. INFRA-7288's implementer (session 01a2bee9-1091-7e92-a021-8db1de3d4be1) repairs it in **#23675** (head `8f4b817394`). My copy (`m27/K2`, between `53c2def9cb` and the merge) must have exactly their text, or go.
- The other two are not explained. Run 1034, 1037 and 1050 at the new candidate.
- **Candidate: `m27/head`,** built by `m27/land.sh` on `m27/K2`. Push only after tester-8's run at `53c2def9cb` has ended.

## 2 January, 14:09Z: both testers' conditions, the final second merge

- **tester-8 passed at `53c2def9cb`** (result c4b24a59). **My own result stands** (73aa9434, check `dispatch://INFRA-10507/artifact/verification-md#b-c-values-kept`). `reviewer` read the whole change: nothing blocks (comment 5b66b151). reviewer-8 gives the verdict.
- **The second merge, vetted build: `80facb78e6`** on `main` `95695611e6` (in `m27/head.vetted`; vet `VETM3`, browser shards `E3` run on it). **The final one** is the same plus one line of `store/table_statements.txt` (`m27/K2` = `88d018330f`, on the reset commit `m27/K2.reset`), built with `m27/land.sh try 95695611e6…`, in `m27/try`.
- The log line in `docs/scope.go` stays (agreed with the architect: it would change the program).
- Push when `E3` has its result. If `doc.e2e.ts:690` counts two connections again: compare with `main` before the push (architect, 13:57Z).
- **For the push:** `cp m27/try rq/head`; `refs/impl8/main` = `95695611e6`; `cp rq/verification.next.md rq/verification.md`; `slots.next` replaces `SAMETREE`, `T5*`; still to fill: `HEADSHORT`, `VETRUN`, `VET`, `E3`, `E3RUN`. Then `rq/publish.sh`.
- Against `53c2def9cb` the change differs in `e2e/reset.ts`, the form of the lock list, three deleted files of `refs`, and that text line. tester-8 carries its result if that is all.

## 2 January, 14:12Z: the second merge is pushed

- **#21499 at `cdb8096a7d1fd3a4c7d22b253be2edc391ac839f`,** ready, mergeable, on `main` `95695611e6`. Vet and the three browser targets pass at `80facb78e6` (the same without one text line). `m27/pushed` holds it.
- Open: tester-8 carries its `c-values-kept` to it; then I carry mine (`--carried-from 53c2def9cb…`). reviewer-8's verdict. CI at the head.
- **From the deep review:** bring back the case of the deleted `TestThisBuildsDocumentWriteRestoresTheResultBlockEdge` without the old queue (beside `refs_forms_owed_test.go:300`). With a later push if one is needed, else in `second-wave`.
- **The restored case:** `TestTheNextVersionRestoresALostEdgeOfABlockItKeeps`, commit in `m27/edge`, branch `scratch/INFRA-10507-lost-edge` (parent `cdb8096a7d`). Run `EDGE` (rq/EDGE.log): once as it is, once with a fault in `planBlockRefs` that must make it red.
- **For `second-wave`, from the deep review:** a write that entered the old trigger function before `20270101050002` took its lock can put a row into `refs_grammar_owed` after the copy. The older server drains it. So `second-wave` copies the rows of the old queues once more before it deletes them. Reviewer's comment 5b66b151, and the architect was asked.
