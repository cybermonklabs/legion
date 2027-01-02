# State at 06:15Z, 2 January 2027
- Scratch head legion/INFRA-10576-round2 = round3_commit.txt (or newer). Nothing of it is on #22458 yet.
- Fixed on it: test (3)'s fixture (the issue below is in another project, since a status write and a reparent of one project wait for project:<KEY>'s owner lock, api/issues/issuekit/rank_order.go LockRankProjects), and the floor is dropped in the four tests about block schemas below 25 (cmd/dispatch/schema_healthz_test.go dropReaderFloor).
- Running: run_ids.txt. again-* compares the targets that failed at e1a123cc (time limits under load) on main 1221ad46 and on 8763bd9c.
- neg_rows2: the rows control on the fixed tree.
- Controls done: main 4269efe1 (test 2 fails; test 1 alone fails in nearly each case, run ...-ec1b), key fcef93a4, trees 8bf39786.

## 06:20Z
- Merge of main c397c9d7 saved: round2 = b5347bee3913b4d6b252071cb9e596709e158292 (storetest/parallel_functions_test.go resolved; test (3) has a new case "an event beside a reparent" in the same project, asked by the architect: must answer 503 WRITE_CONFLICT; tell the architect if it hangs).
- verification v4 is approved. Push to #22458 once the seven tests and the rows control are in. Send the architect the side-by-side list, also if every target fails on main too.

## 06:25Z
- round2 = 71e73c354e2f6f586e761a756ed6d154da67246c: test (3) has the same-project comment case (passes in the pod, 503) and compares the stored rows BEFORE the answer, so the rows control shows the old status. TestTwoWritesOfOneTree... now uses startSettled (the wait is in the server's turn queue, not in Postgres); it FAILED at e1a123cc (dependencies_test_shard_1) and needs a passing run.
- rows control = 595cb697536748fdbbd47ba9ea37e1e39781fe73 (check1, neg-rows3.txt). The earlier one (2fd351fe, run 20270102T061208Z-2fd351fe1ebe-a859) fails all three cases with status=200.
- check1 and check2 pass at 698f1bdd. run-multi passes, but shows no test names: confirm with the whole dispatch_multiprocess_test in the cmd group.
- 37 targets: main and mine the same (delivery_test_shard_14 fails on both). Two-build on main passes; mine (bg_108) was still running.
- Runs at a38c26cd (bg_126): deps, then cmd, then twobuild.
- The architect was told all this at 06:25Z.

## 06:29Z
- FINAL COMMIT CANDIDATE = 71e73c354e2f6f586e761a756ed6d154da67246c (round2 head; message and trailers are in it; merges main c397c9d7; still merges with f99d04db). When check1 + check2 + deps + the rows control are in: set the bookmark legion/INFRA-10576 to it and push that same hash to #22458 (jj bookmark set legion/INFRA-10576 -r 71e73c35; jj git push --remote origin --bookmark legion/INFRA-10576). Then no new check run is needed: the check ran at this hash.
- Order graph: passes (903 recorded lines, no cycle, every edge in the published order). Whole diff read: nothing to change.
- Running: bg_127 (check1 at 71e73c35 -> run-check1.txt; rows control 595cb697 -> neg-rows3.txt), bg_132 (check2 at 71e73c35), bg_126 (deps, the 17 failed cmd targets, twobuild at a38c26cd), bg_130 (the same 17 on main c397c9d7 -> main-cmd.txt), bg_133 (vets).
- verification v4 is approved and in force.

## 06:35Z
- check1 and check2 pass at 71e73c35 (runs 20270102T062412Z-71e73c354e2f-d54e and run-check2). deps group: 11 of 11 pass at a38c26cd.
- BUT the rows control at 595cb697 did not show an old status: test (3) stopped the field's writer before its deferred triggers ran, and then the writer's own trigger repairs the row. Changed: the writer is now stopped at the END of its commit (stopCommits/holdCommit in priority_members_race_test.go; a second-round deferred trigger). Needs: a passing run, then the rows control (rows.patch on the new commit) that shows stored=(...todo) issue=(...in_progress), then a new final commit.

## 06:43Z
- PUSHED to #22458: 3b79862c (the check's seven tests pass at 71e73c35 + test (3) stops the writer at the END of its commit). main then conflicted in store/sqlfunctions_generated.go (#11493, all posts are comments).
- NEXT FINAL = b95bc4ac1a224b4177c3d6b3c982c48ce3f1abdc (round2; merge of main cb627055, file regenerated). Runs at it: bg_142 check1, check2, store. Vet of all changed packages: bg_140 (vet_all.txt). When vet is clean: set the bookmark legion/INFRA-10576 to it and push (jj bookmark set legion/INFRA-10576 -r b95bc4ac; jj git push --remote origin --bookmark legion/INFRA-10576).
- Rows control shown in the pod: without the row locks priority_members stores for BELOW1-2 status=todo, last_seq=0 while the issue has status=in_progress, last_seq=1. Runner control: neg_rows4.txt (commit), runs_rows.sh -> neg-rows4.txt.
- cmd targets on main c397c9d7 (run 20270102T062500Z-c397c9d72e4e-a7b7): 12 pass; fail: dispatch_issue_list_test, dispatch_upkeep_removal_{comment_window,document_window,earlier_model,issue}_test. Mine at a38c26cd: run-cmd.txt, running.
- Never push @ to the scratch branch before it has a description: jj then seals it.

## 06:50Z
- #22458 HEAD = ef06b0a9a673c1bf63628eaffb766a122a6bbfa9 (merge of main cb627055; generated list; the close test counts by argument). Marked ready. Everything below runs at it: fin-check1, fin-check2, fin-api1..3, fin-cmd (17 targets) and main-cmd (the same 17 at main cb627055). run-store at b95bc4ac (same but for one closes test).
- Rows control for this head: neg_rows4.txt = e3b8d234 (neg-rows4.txt).
- cmd at a38c26cd: 8+ of 17 failed, all time limits; main c397c9d7 failed 5. One stuck migrate stood in main's early migrations, not in mine.
- STILL: record the check at ef06b0a9 (dispatch result, verification v4 in force), final body (pr_head + pr_mid + pr_tail + pr_verif, facts read again), settled CI, architect's list, handoff_complete.

## 06:52Z
- Evidence that the runner was slow in the cmd run at a38c26cd: the SAME previous binary (328134a6) starts in 1.5-3.7 s there, 0.7-1.4 s on main's run; "rendered an OpenAPI document" (pure CPU) 0.3-1.6 s against 0.2-0.4 s. Scripts: boots.py, cmp.py (args: main log, my log).
- Architect (06:49Z): if one of the five still fails on ef06b0a9 and passes on main cb627055, run those alone, one after the other, on both; compare each test's time; look at the start of a server process, the fleet's registration, and waits on dispatch-priority-members. Send the comparison, put it in the PR with both logs.
- Facts read 06:49:43Z: four processes, all 750766b914.
- Rows control on the runner: e3b8d2344675930e5637d759924873a3d44fd832, run 20270102T064425Z-e3b8d2344675-12be, all four cases of (3) fail, rows stored status=todo last_seq=0.

## 06:58Z cmd at a38c26cd finished (run 20270102T063356Z-a38c26cd0177-2b35): 13 of 17 fail, main c397c9d7 (run 20270102T062500Z-c397c9d72e4e-a7b7) 5. All time limits. Rendering the SAME OpenAPI document (CPU only, no database; script cpu.py): median 355 ms on main's runner, 1027 ms on mine; the current build's 553 against 1379 ms. So that runner gave 2.5-3x less CPU. Side by side: fin-cmd and main-cmd (runs 20270102T064952Z-ef06b0a9a673-fa29, 20270102T064951Z-cb627055feb4-3788).

## 07:12Z
- fin-check1 and fin-check2 PASSED at ef06b0a9 (runs 20270102T064952Z-ef06b0a9a673-b7b3, 20270102T064952Z-ef06b0a9a673-37cb).
- cmd side by side: ef06b0a9 (run 20270102T064952Z-ef06b0a9a673-fa29) 16 of 17 pass, only dispatch_issue_list_test fails; main cb627055 (run 20270102T064951Z-cb627055feb4-3788) fails 4+ (issue list, 2 upkeep removals, results_rules): this time main had the slow runner (render median 841 against 637 ms). All five in question pass on mine, so the time limits follow the runner.
- store at b95bc4ac (20270102T064130Z-b95bc4ac1a22-b76f): 75 of 76; store_test_shard_5 all tests PASS, but TestTheCopyLetsGoOfAPostWhileAnotherOfItsBatchIsHeld took 74 s, cap 60. bg_150 runs the shard on both trees.
- api2: closes_test_shard_1, TestManagingParentResumeRefusals took 62 s, cap 60, all pass. In the pod, both trees in turn: tm*.txt / tc*.txt.
- rec_run/rec_obs/rec_neg/check_block.txt are ready for dispatch result and the body (surface api).
- twobuild at a38c26cd: exit 0 (run 20270102T065337Z-a38c26cd0177-bb01).

## 07:25Z
- REAL DEFECT at ef06b0a9: TestAReversalWhoseSecondRowMeetsAnOpenWriteKeepsTheFirstReversed (going_command_review_controls_test.go) makes its project twice -> 409 PROJECT_EXISTS. Fix: moved := w.FileIssue(t, "Moved chart"). Found by Full CI run 53262356597 (artifact bazel-bep-larger, unpacked in bep/, reader why3.py). One more push is needed.
- cmd comparison FINISHED: main 4 of 17 fail, mine 1 (issue list, fails on both).
- Close test in the pod, in turn, 3 times each: main 16.36/15.89/17.22 s, mine 16.50/16.49/16.83 s. Equal, so the 62 s on the runner was load.
- Full CI ("Larger package tests / ci", NOT the required check; required is only "ci") red at ef06b0a9: 27 targets. Known main repairs cover them: #22754 (Plan view rows, e2e 1060), #22783 (daemon task ends, way back), #22767 (issues and legion shards past their time limit), #22479 merged (issue list). Mine alone: the going test. bg_157 runs routes_2, docs_3/13/34, closes_2, issues_1/2, asks_1 on both trees (fin-full, main-full).
- main store_test_shard_5 passes in 60.2 s.
- Full CI at ef06b0a9 (run 53262356597): 606 targets, 578 pass, 28 fail, bep_status.json. All but the going test are time limits, or covered by a MAIN REPAIR (see above). dispatch_twobuild_previous_test there failed only on a 60 s cap (TestTwoBuildsSaveTheBlocksOfADocumentInTurn, 64 s).
- store_test_shard_5 passes on both trees alone; the capped test 32.5 s mine, 26.1 s main (the shards hold other sets of tests: 254 against 212).
- 07:21Z commit d2afd0d4dc5756fb35f870752ae69576495fecb7 (two test fixtures: going, milestones) on round2, checks run at it (fin4-check1, fin4-check2); push it to #22458 when api1 and bg_157 show nothing more.
- api1 and api3 at ef06b0a9 exit 0 (c777, df6d); api2 (2a63) only the two repaired tests and the 60 s cap of a closes test.
- 07:33Z PUSHED d2afd0d4dc5756fb35f870752ae69576495fecb7 to #22458. Eight shards (fin-full, main-full) end the same on both trees: only the milestone test, repaired in this head. Left: fin4 runs, dispatch result at d2afd0d4dc5756fb35f870752ae69576495fecb7, body, settled CI, handoff.
- 07:36Z check recorded pass at d2afd0d4 (result ac06737b-3644-492b-9691-ed5e8fcc43ac); body final (pr_final.md). Left: fin4-two, ci at d2afd0d4, handoff_complete. Keep the four control branches for the tester; delete -round2 and -scratch at the handoff.
- 08:12Z ci passed at d2afd0d4. Handoff sent. At the retro delete legion/INFRA-10576-scratch and the four -control-* branches.

## 09:48Z
- #22458 approved at d2afd0d4 (review 6589355382). All ten threads answered and resolved; all ten findings are correct; nothing pushed.
- The ARCHITECT records the ten findings with report_defect directly after the sign-off. Do NOT record them again at the retro. First one: a test of the second reading of the roots in dependency_trees_hold.
- At the retro: delete legion/INFRA-10576-scratch and the four -control-* branches.
