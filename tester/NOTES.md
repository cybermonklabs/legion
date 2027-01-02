# INFRA-10507, small-rows: the tester's drivers

These files are the tester's own. They are no part of pull request 20148.

- `one.sh <commit> legion-envoy-v102.5.0 all legion-envoy-v102.0.0` runs every case of the check `c-values-kept` in one cluster job. Set `DIRECT=1`, `TAGS='legion-envoy-v102.0.0 legion-envoy-v102.3.0'` and `BASE=<full commit of main that the head merged>`.
- `store.sh <commit>` runs the 30 parts of `store_test`.
- In the log, each `control-*` set must exit 1 and every other `RUN-SET` must exit 0. Read the log, not the job's exit code. The whole log is at `gs://theorem-build-io/out/legion/<run id>/pod.log`.
- The scripts expect this directory at `$TMPDIR/test10507-small-rows`.

Runs:

- `257df68dca`: run `20270102T042649Z-257df68dcae6-b04d`, job `legion-rt-fm8hq`. Beside v91.0.0 and v102.3.0. Its `migrate-untriggered` sets exit 1 because the test left 8 rows in the queue before it dropped the triggers. The test is repaired.
- `0bc8fdd540`: run `20270102T045022Z-0bc8fdd54051-30d8`, job `legion-rt-sxx8z`, beside v102.0.0 and v102.3.0. Tokens pass and the control fails as it must. The `kept` sets exit 1 on one line only: the test asked `artifacts` for a column `deleted_at` that the table never had. The test is repaired.
- `4407fe542f`: everything passes and every control fails as it must. All cases: run `20270102T050720Z-4407fe542fb3-d035` (its `kept` sets hold the old query and do not count). `kept` with the repaired test: run `20270102T053448Z-4407fe542fb3-e64a`. `store_test`: run `20270102T052411Z-4407fe542fb3-f68b`, 51 of 52 pass, `store_delivery_columns_test` ran out of its 60 s on a busy machine.
- `cae0c65691`: early signals only, since that head cannot land. All cases: run `20270102T060827Z-cae0c656911d-003b`. Sets that start an older build again exit 1 for the log line of `ci_merged_head_runs` alone; `zz_kept_test.go` now excuses that one line. `store_test`: run `20270102T061240Z-cae0c656911d-1f9e`, all 52 tests pass.

- `c5aef53665`, the head that holds #11493 (main side `be922da588`). These two runs are the ones to record. All cases: run `20270102T064634Z-c5aef536659d-ccfa`, job `legion-rt-z28ff`. `store_test`: run `20270102T065312Z-c5aef536659d-f495`, job `legion-rt-hjcsg`.

Still to do after them: read each set, give a fresh reader the evidence, record `c-values-kept` once at the head, and hand off.

## State at 2027-01-02 07:45Z, before the pod change
- Head on GitHub: c5aef53665. Next push: d25a01fdeb = c5aef53665 + 2accf80c81 (repair of search_term_queue_off_migration_test.go) + main a81f3478b3.
- c-values-kept at c5aef53665: run 20270102T064634Z-c5aef536659d-ccfa, all sets right except kept and its control (my key of 11 characters). Those run again: 20270102T072902Z-c5aef536659d-f43f, job builds/legion-rt-vgnwg, log gs://theorem-build-io/out/legion/20270102T072902Z-c5aef536659d-f43f/pod.log.
- store_test: ours at c5aef53665 20270102T065312Z-c5aef536659d-f495 (8 red, shard 28 is ours and repaired), plain main be922da588 20270102T072001Z-be922da58872-ff71 (1 red: store_one_source_test), ours at cae0c65691 20270102T061240Z-cae0c656911d-1f9e (52 pass). Their test logs: gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz. Open: are the seven other reds ours or a slow machine? Compare by test and by time.
- main be922da588..a81f3478b3 adds no migration; server changes: outbox task wakes, routing answer types, draftstream. Plan: carry c-values-kept if kept passes and an independent reader agrees; run store_test at the new head.
- Drafts: result/*.final. Open in them: @N1020, @N1023, @SLOW (from the kept run), and the head.

## Settled at 07:47Z: the seven other red store parts are a slow machine
Compared run f495 (ours, c5aef53665) with ff71 (plain main be922da588) by part and by start time. Parts that started before 07:05Z took 0.6 to 1.4 times main's time, median about 1. Parts that started from 07:05Z on took up to 2.2 times as long, whatever they test: store_down_files_1 x1.89 where files_3, 5, 6 and 9 had x1.0, store_builtin_ranker x2.23. All red parts started at 07:05Z or later. Ours at cae0c65691 (run 1f9e) took as long as main. main has one red of the same kind (store_one_source_test). TestNoWriteLimitsAPersonFromAFixedSnapshot met another session of its own database in an open transaction (update row_security_switch), and our diff names that table nowhere.

## New head on GitHub since 07:44Z: d25a01fdebef530c27c7fb7cc3e1ff30ba396e5d
Ours against c5aef53665: search_term_queue_off_migration_test.go alone. main: be922da588..a81f3478b3, nothing in internal/dispatch/store.
To do after the pod change: read the kept run f43f in the bucket; store.sh at d25a01fdeb; independent reader for the carry; ci; fresh reader; record; handoff. Implementer's run at c5aef53665: 20270102T064551Z-c5aef536659d-1193.

## 08:20Z: runs at d25a01fdeb
- kept run f43f at c5aef53665 passed beside v102.0.0 (366 of each) and v102.3.0 (359 of each), slowest write 802 ms; both controls failed with 409 RANK_CONTENDED and 503 FENCE_NOT_CHECKED.
- Production is v102.6.0 since this morning (/healthz of DISPATCH_URL gives the commit). So: all of c-values-kept at d25a01fdeb beside v102.6.0 and v102.7.1 (log all-d25a01fd..log), store_test there (store-d25a01fd.log), carry for v102.0.0 and v102.3.0 with the reader CarryReader.
- ci at d25a01fdeb is green. Implementer runs their five red targets again there.

## 08:33Z
- CarryReader (independent reader): CARRY the runs beside v102.0.0 and v102.3.0 from c5aef53665 to d25a01fdeb, if the runs beside v102.6.0 and v102.7.1 pass there. Nothing that differs reaches what was measured: no migration, no non-test Go file under store, docs, processes, refs, upkeep, embedqueue, legion, access or api. Strongest counter-argument: the outbox looks up task holders for more event types.
- implementerProof: verified in the logs. 20270102T081039Z-d25a01fdebef-cc5c: 8 of 8 pass at d25a01fdeb. 20270102T064551Z-c5aef536659d-1193: 221 of 226 at c5aef53665, the five red ones are those eight's targets.
- Left: store_test and all sets at d25a01fdeb (run ids: see `gcloud storage ls gs://theorem-build-io/out/legion/ | grep d25a01fdebef`), fresh reader, record, handoff.

## 09:02Z
- Run 0e52 at d25a01fdeb ended: every set beside v102.6.0 and v102.7.1 exits as it must, each control for its own reason. 348 and 354 of each write kept, slowest 622 ms; slowest during a migration 364 ms.
- Drafts are final (result/*.final). Left: fresh reader (VerdictReader, files in dl10507/verdict), dispatch result at d25a01fdeb, handoff. Next head: merge with #15987, carry.

## 09:08Z
- VerdictReader: no fault that holds the change; all notes. The gap worth closing: writes answered during the migration were not read back. So: new run "readback" at d25a01fdeb beside v102.6.0 and v102.0.0 (remote-readback.sh: migrate, migrate-held, kept), with READ BACK and ALONE lines in the log. Find its run id with `gcloud storage ls gs://theorem-build-io/out/legion/ | grep d25a01fdebef`; open in the drafts: @RBRUN, @RBN, @RBD.
- Notes for the handoff: no test holds server_processes while 20270101033000 runs (its lock_timeout of 500 ms is unguarded); TestAPersonCannotApproveAPlanOnceTheRunsTokenMayOnlyRead compares one sentence; role_pools numbers restate constants.

## 09:55Z
- Run eebd (read-back) at d25a01fdeb: the four migrate sets beside v102.6.0 and v102.0.0 exit 0; every write answered during the step is stored, and a read-only token got 403 each time. The two kept sets exit 1 on ONE line, my own slip: the load moves a card between two neighbours of rank M, and the rule gives each issue of rank M from `before` on a new rank, so the card that had M reads O. Repaired: the rank after the load is read in both builds, compared with the events of a renumbering and with the order, and then with what the older build alone reads. Kept sets run again (LOGTAG=kept2, ONLY_KEPT=1).
- Launch ecf3 of the second kept run never started (sign-in killed in a busy pod). Its successor: see the newest run id at d25a01fdebef. Expected: two kept sets exit 0, RANK: and ALONE: lines. Then: fresh reader, record, handoff.

## 09:56Z
- Repeat of the two kept sets: 20270102T095256Z-d25a01fdebef-17e5, job builds/legion-rt-ck645, runs at d25a01fdeb beside v102.6.0 and v102.0.0. Put this id at @RBRUN in result/run.final only when both sets exit 0. ReadBackReader (fresh reader) still reads. result/report.final is the handoff report. Record: dl10507/record.sh, here as record.sh.

## 10:02Z
- ReadBackReader: no fault that holds the change; the red line is a test fault (O is what placeRun gives). Drafts corrected as they asked. Still open: @RBRUN (two places in run.final). Expect card -5 "O", was "M", and card -9 "KU" with 0 events; exit=0 on both kept sets decides.

## 10:18Z
- Run 17e5: both kept sets exit 0 (336 and 370 of each write kept; -5 O, -9 KU). run.final filled. Left: FinalReader (dl10507/verdict3), record.sh, handoff with result/report.final.

## 10:27Z
- c-values-kept RECORDED as pass at d25a01fdebef530c27c7fb7cc3e1ff30ba396e5d. FinalReader: no fault; nine wording corrections taken. Next: handoff_complete pass with result/report.final. After #15987: carry to the merged head (run/carry list, independent reader, same controls).

## 10:28Z
- Handoff done (pass at d25a01fdeb, result 98547465-dcee-4666-8bad-c7c603b1df2f). Implementer: the next merge of main (train group g0102-5) has 20 conflicts, among them processes/processes.go, store/pool_leases.go, docs/moved_window_marks.go, refs/blocks.go. So the next head needs RUNS of the two-server sets and controls, not only a carry. Asked the implementer for the hand-solved list and the order of the migrations. Start: one.sh <head> <newest release> all legion-envoy-v102.0.0, plus readback. Check first which release is the newest and which one production runs.
- Reviewer, 10:28Z: run c-values-kept AND store_test (store.sh <head>) again at the next head. They read the solved merge before it is pushed; the implementer sends the head. Start nothing before that.

## 10:34Z
- MY ERROR: v102.7.1 was not the newest release in d25a01fdeb; v106.1.0 (07:43Z) was. Corrected result 636db741-8dc5-4abb-b826-e8d3b932822a. ALWAYS list the releases (gh api repos/cybermonklabs/legion/releases) and test ancestry right before a launch.
- Architect, 10:29Z: run the two-server sets AND controls on the implementer's solved scratch commit as soon as they send it, beside v102.0.0 and v106.1.0 (plus the newest release that commit contains, if later). Same tree in our files after the landing: carry. Else repeat what differs. v106.1.0 has #11493: a plain post is a comment there, so lines on message lists will read differently.

## 11:12Z
- Solved commit 93f05e817b43d170d7a1539fc903a2670629a296 (branch scratch/INFRA-10507-small-rows-train), base BASE=fd4236351981 (train group g0102-5). Not compiled yet: WAIT for the implementer's word and the commit id. Newest release in it: v107.1.0.
- FINDING sent: TestTheMarkOfOldPostsPassesOverAPostThatHoldsItsWindows came back in the merge, its condition is gone; must be deleted.
- Drivers changed: zz_prune_test uses processestest.AgeHeartbeat; the prune patch takes any parameter number; control-moved-windows is gone (its condition is gone), control-windows-base is new (main's side must change embedding_window_states, want=1); SKIP_TAIL=1 leaves out the package tests; TAGS takes a full commit id too.
- Two jobs, one after the other at the packing:
  A: SKIP_TAIL=1 DIRECT=1 LOGTAG=a TAGS='legion-envoy-v102.0.0 legion-envoy-v106.1.0' BASE=<full fd4236351981> one.sh <commit> legion-envoy-v107.1.0 all legion-envoy-v102.0.0
  B: DIRECT=1 LOGTAG=b TAGS='legion-envoy-v107.1.0 <full fd4236351981>' BASE=<same> one.sh <commit> legion-envoy-v107.1.0 all legion-envoy-v102.0.0
  then store.sh <commit>.

## 12:27Z
- LAUNCHED at 97387af8ef5cb768782afc82eaa3f2c978cfc1fc (branch scratch/INFRA-10507-small-rows-train-2), BASE and group G=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882. Run ids: dl10507/launch.A, launch.B (or `gcloud storage ls gs://theorem-build-io/out/legion/ | grep 97387af8ef5c`).
  A (LOGTAG=a, SKIP_TAIL=1): v102.3.0 (floor of this group, by its upgrade guide and the architect's comment 90888498) and v104.0.1 (production, 4387d391b34d).
  B (LOGTAG=b): v107.1.2 (newest release in the commit) and G, and the package tests with controls. control-moved-windows is back (our moved_window_marks.go runs again). control-windows-base is new.
  store_test: NOT started by me; the implementer runs the package store at the same commit, read that log.
- Every control-* exits 1, every other set 0. Launches go under locked.sh (the architect's lock) with LEGION_REMOTE_TEST_SRC_BUNDLE=off.
- The group's last commit is 22525e23fb32 (six more test files); the architect carries the join there.
- 12:26Z: job B is HELD BACK (not launched) until tester-4 says that the two vets for 3a6673358c and their four launches for #20257 are on the cluster. Command: export LEGION_REMOTE_TEST_SRC_BUNDLE=off; DIRECT=1 LOGTAG=b TAGS="legion-envoy-v107.1.2 $G" BASE=$G bash locked.sh $TMPDIR/dl10507/launch.B bash one.sh $S legion-envoy-v107.1.2 all legion-envoy-v102.3.0
- 12:41Z: the launch lock is over (architect, 12:39Z): launch without it, SRC_BUNDLE=off, one launch at a time per role. Job A = 20270102T123515Z-97387af8ef5c-761b (builds/legion-rt-p4hjg), log all-97387af8.a.log. Job B launched now, id in dl10507/launch.B, log all-97387af8.b.log. Do not use locked.sh any more.
- 13:22Z: JOB A PASSES: 20 of 20 sets as they must beside v102.3.0 and v104.0.1; controls for their own reasons; 338 and 326 of each write kept; slowest write 744 ms (kept), 460 ms during the step. judge.py (dl10507) reads a log. B still runs.
- 13:26Z: JOB B, so far: the six migrate sets beside v107.1.2 and G exit 1. Two causes: (1) my test counted messages in the table messages only and found exactly 0; from #11493 on a message should be stored as a comment. NOT PROVEN until job C. (2) migrate-held: main's migration 20270102040756 is already in the older build's database, so the case has no object there (it ran and passed beside v102.3.0 and v104.0.1 in job A).
- JOB C (LOGTAG=c, remote-readback.sh with NO_HELD=1 NO_KEPT=1): migrate and migrate-untriggered beside v107.1.2 and G, counting both tables. Want exit=0 on four sets, and lines "the table comments holds N of the N texts of kind message".

## 13:50Z
- JOB B = 20270102T124219Z-97387af8ef5c-199b: 21 of 27 sets as they must beside v107.1.2 and G; the six migrate sets were my test's fault (job C proves it: beside v107.1.2 comments holds 81 of 81 messages). Controls for their own reasons; control-windows-base works (main's side writes 2 rows more). Kept 336 and 352, slowest 695 ms.
- JOB C: id in dl10507/launch.C, log readback-97387af8.c.log. First set (v107.1.2 migrate) exit 0. Three to come.
- Implementer's long run 20270102T124134Z-97387af8ef5c-b054: 538 of 556, 18 red. 7 by another change, 9 by time limits (implementer runs them again alone), 2 open: closes_test 1 and dispatch_test 15. JOB D (remote-reds.sh, LOGTAG=d, log reds-97387af8.d.log) runs those two at G and at ours. Same red at G: not ours. Red only at ours: a finding.
- NO verdict before C and D, and the real head.

## 14:20Z
- JOB C (…-3e93): four migrate sets pass. A+C: 3752 stored, 1130 during, 938 tries 403.
- JOB D = 20270102T134408Z-97387af8ef5c-ab35: closes test red 4 of 4 at G AND at ours (not ours; #23414 repairs it on main). Lease test green 24 of 24 at G and 24 of 24 at ours, on a QUIET machine.
- The lease test's one red (b054, shard 15, 13:09:36Z) is NOT explained by D. Lease = session advisory lock; ours touches neither duty/ nor delivery/. Servers' output is not in the bucket.
- JOB E (remote-reds.sh, LOGTAG=e, log reds-97387af8.e.log): same test under load, 24 and 60 burners, 72 tries per commit, prints the servers' output of each failure (RED-OUT). Red at both under load: not ours. Red only at ours: tell architect and implementer at once.
- Drafts result/*.final for the real head are written; fill @SAME and @REDS.
