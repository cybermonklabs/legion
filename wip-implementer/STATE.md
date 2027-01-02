# INFRA-10403, implementer: state at 2027-01-02 14:25Z

- #22164 is MERGED (8fc2950b6ac6, 13:37Z). The landing was checked; the architect has the result. Everything dated before 13:40Z below is history.
- NOW, asked for by the architect at 13:51Z: on a branch of its own, case 1 (a held project gives its place in the order publisher back) and the tester's three weak tests. OPEN NO PULL REQUEST before the architect's word: the tester measures a close beside a reopen in the same tree, and a repair of that goes into the same pull request first.
- Branch legion/INFRA-10403-held-projects, head 632e93fa133e, from main a41e0bc13057, worktree `held`. 1c2d8a70b817 the test (red 10 of 10 on the old code), 42ae08929ed1 the repair, 632e93fa133e the tests' last form.
- Weak test 2 (TestACloseReadsNoOrder) has its old text back: with the old faults put in (run weakred) the old one is red 5 of 5 and my stricter one only 1 of 5.
- OPEN: that stricter one is red on TODAY's code: a PATCH close counted 176,312 and 227,487 rows of issues with 5,000 issues in the database. Cause unknown: run diag2 (legion/INFRA-10403-held-diag) names the statements. The architect is NOT told yet.
- Runs: waitonly (the wait alone; expected red), twelve (full repair; expected green), diag2 (always red on purpose). Results in <name>.out.
- NEXT: decide from diag2; then one run of all reached labels (onmain.A, onmain.B, rest, projects, issuestate, checks, workflow), vet with -tags testhooks; report; wait.
- Scratch branches stay until the issue closes.

## Before the merge


- #22164 stands at 0a726ed4fda06ea3021e8c40dec52202873da3a6: `ci` green, approved by the reviewer, passed by the tester, CLEAN. c-fixed and c-same are recorded there. Push nothing more to it. The description was written at 11:21Z.
- It lands with the merge train's group g0102-5b. The architect has said yes for our head; the landing waits for the architect's second line, by about 11:55Z, that the tests of the join are green. Send the train nothing.
- The join is 6c08521d98bd29b8be4fc613fa7a6a3a018b12f7 (branch legion/INFRA-10403-g5c: the train's cface2437812 and our head). Both packages compile there. Its Jobs are mve mvd (vet) and mk1 to mk7 (358 tests, labels in miss.mk1.txt to miss.mk7.txt).
- tr1 and tr2 are the labels of mk1 and mk2 on the train's tree alone, for the comparison of a red. `./redcmp.sh <name> <label...>` runs labels alone on all three commits.
- At the head: d16, od, oe repeat tests that had passed at an older commit. All 15 small tests are green alone.
- A red was every time a limit of time or memory on a full machine, or a flag for Go tests on another test. Run without `--request-limits`: it gives a run 7 CPUs only.

- The join has ended. Reds: (1) dispatch_role_failure_rollback_test, #23031 with #22268, repair 5465570ec56987689180474ca3cf2f37ef4a93aa passed once, failed once (healthz over its 15 s bound on a busy machine), repeats rbf1 to rbf4; (2) projects_test_shard_1, #21708; (3) TestTheCarriedHistoryReadsOnTheHeadAlone (`muted`), #22848, repair 421cf5f154963a04c54b18e64a0a6c055243aa8b runs as `twofix`; (4) TestBothBuildsWriteOneDatabaseAtOnce, #22379 (rule v2 of the task count), run alone as tpj tpt tph tpm. 1 to 3 are proven red on the train's tree alone.
- At our head d16 had two reds. A: TestAKilledHeadsSendsAreFinishedOnceAfterARollback, two publishes of one message; probably the race in the test that INFRA-9354 names (it releases the held sends before the listener has seen the killed sender's connection end). Runs Ahead Aacc Amain (old test with prints, 10 each), Afixed (repaired, 20), Aforced (main, listener that does not notice, 3); commits in proofa.commits, patch proofa.py; lines with PROOF. B: TestTwoBuildsAnswerQuestionsAfterTheNewerStopsAsTheOlderAlone, a limit of time known on main (INFRA-10201).
- The architect's second line to the train waits for A (and wants B alone at our head and main).

- 11:56Z: red 4 (#22379) is red alone on the train's tree (tpt) and the join (tpj): settled. Whole label dispatch_twobuild_same_test x3: our head kh1 deadlock, kh2 over the cap of 60 s per test, kh3 green; main km1 green, km2 and km3 deadlock. The deadlock is the one #23031 repairs. No doubled message in the six. `muted` repair passed in twofix.
- A is read with `passes.sh <run> KilledHeads; python3 -I proofread.py <run>` for Amain Aacc Ahead Aforced Afixed.

- 11:57Z: A answered to the architect (questions 1 and 3): Aforced red 3 of 3 on main's code with the same message; first publish 2 to 14 ms after the kill from the killed head, second about 8 s later from the restarted head. Amain 10/10 and Aacc 10/10 green. Afixed (question 2) still runs.

- 11:59Z: question 2 answered: Afixed 20/20, Ahead 10/10 green. tph red at our head in shard 12 (two tests cut by the shard's deadline, a limit of time); B did not fail there. Architect told that nothing known at our head speaks against the second line. Open: od oe tpm tr1 rbf1 to rbf4.

- 12:02Z: od has one red at our head: daemon_test_shard_54, TestACancelledSlotRestoredAndPassedOnDispatchTellsEachEndTheDaemonRead, cut by the shard's time. Main's own CI runs 53276013565 and 53280302521 show the same red. Judged not ours, told to the architect, who had put the train on hold for it. Times of the subtest alone: sh10 (our head, ed1366f04db3) and sm10 (main, 2cf386551934), script slotten.sh; whole shard dh1 dh2 dm1 dm2. tr1 and rbf1 to rbf4 stopped on the architect's word; tpm must keep running and its end goes to the architect.
- NEXT: when od and oe have ended with nothing new: put the jj workspace on 0a726ed4fda0, handoff_complete (architect wants it by about 12:10Z, before the group lands at about 12:45Z).

- 12:05Z: od ENDED 115 of 116 (only shard 54), oe ENDED 54 of 54. The architect's RULE for the hold: medians of (a) the subtest's length and (b) the gap from the first task-finished notice to the next turn's end, at our head at most 20 % over main's, and no run failed by an assertion: then not ours. Measured by sha shb (our head, fda60ca0e379) and sma smb (main, 7f283b40fbd6), ten each; read with `passes.sh <n> CancelledSlot; python3 -I gapread.py sha shb sma smb`. handoff_complete waits for the architect's answer to these numbers.
- tpm at main: shard 22 over the 60 s cap of one test, no failed test.

- 12:08Z: sha shb sma smb restarted at 12:06Z (pattern without `$`). tpm ended red at main (shard 22, 61.0 s over the 60 s cap). The description is ready in verif19.final.md with @@SLOT for the numbers of (a) and (b): fill it, copy to verif19.md, `python3 -I mk19.py`, push with `gh api -X PATCH`, then handoff_complete after the architect's answer.

- 12:14Z: shard 54 whole: our head dh1 62.7 s green, dh2 98.9 s RED (two other tests, cut by the cut-off); main dm1 72.6 s, dm2 73.2 s green. `shardcmp.py`: in dh2 and od tests without Dispatch are stretched as much as those with it (slow machine); in dh1 the Dispatch tests are 9 % over main while the rest is 16 % under. No verdict before sha shb sma smb.

- 12:23Z: rule met ((a) 0.994, (b) 1.009, 40 of 40 pass), description pushed at 12:20Z, handoff_complete ACCEPTED at 0a726ed4fda0. The jj workspace stands on that head. Left: only on the architect's word, if #17696 lands first, one commit that joins main with the seven files as in 6c08521d98bd (phase must be implementing). Clean up the scratch branches and directories after the group has landed; keep legion/INFRA-10403-tests4.

- 12:58Z: our head joined with today's main for the landing: 9fc9c2d86af2 (main 14efd23aaa5b, branch legion/INFRA-10403-onmain): both packages compile and vet, 24 of 24 tests pass (ota, otb). 0721d85d1bcd (main 81a9b21091d0, branch ...-onmain2): packages/envoy compiles and vets. Told to the architect. Delete both branches after the landing.

- 13:14Z, from the tester (session 01a2d659-0671-72b6-ad7e-dcd1644b6529), no push to this head for it; 1 to 3 confirmed by me in the code at 0a726ed4fda0, nothing run:
  1. api/tests/rest/issue_state_turn_test.go, TestAStateWriteOfAnIssueWhoseBlockerHasAnotherWaiterIsTaken wants only success. Repair: hold store.ProjectOwner("OTHER") with storetest.HoldInTurn and use process.requireAnswered meanwhile, as TestAStateThatTheIssueHasAlreadyWaitsForNoProject does with TEST. Failing control: make the write lock OTHER.
  2. api/tests/closes/issue_close_order_test.go, TestACloseReadsNoOrder sets enable_seqscan off, so it cannot see a plan that reads all of issues.
  3. api/tests/delivery/rank_order_publish_test.go, TestAnOrderIsPublishedWithinTenSecondsOfItsSave has 600 issues, not ten times today's load.
  4. #22016 (INFRA-7423): delivery/deploys.go, a first pass stored in parts of 25 and the flag `boot`; the tester tells their architect.

- #22164 MERGED 13:37:15Z as 8fc2950b6ac6 (squash, parent a0be52c60917). Description edited twice before (13:23Z the six others; 13:34Z the two limits).
- Check of the landing: join 78726ad05847 (main cbfb72250f1d, branch ...-onmain3): both packages compile and vet, 24 of 24 tests pass (ove3, ovd3, ota3, otb3). 8fc2950b6ac6 itself: packages/envoy compiles and vets (ove4). Told to the architect 13:52Z.
- #23152 closed by 13:44Z (would have declared code twice). d8ecda75af57 (three patches, scripts/e2e/testdata) still has to land, not ours.
- Next change, on the architect's word: case 1 (Wait of about 2 s on the step project-order, a test that holds four projects; dispatch://INFRA-10403/comment/e74ac482-3800-418d-9829-7b0052ec4439), and the three weak tests above.
- Scratch branches: delete once the architect says that the group has landed; also onmain3.

Next:
1. Tell the architect when mk1 has ended, when all seven have ended, and each red at once with its comparison.
2. After the join: in verif19.final.md fill @@SMALL (4 of the 15 more pass) and @@JOIN at 6c08521d98bd, `cp` it to verif19.md, `python3 -I mk19.py`, push pr-v19.md with `legion gh api -X PATCH repos/cybermonklabs/legion/pulls/22164 -F body=@pr-v19.md`.
3. Put the jj workspace on the head, `handoff_complete` when the architect agrees, tell architect, tester, reviewer.
4. Delete the scratch branches, worktrees and Jobs; keep legion/INFRA-10403-tests4.
