## A. Tester at 4095448d (build Jobs, `-count=1`)

**Where the runs ran.** legion-remote-test's --go and --sh modes start no PostgreSQL or NATS at a ref that holds main's ad0ac473 (#11787), which deleted .github/ci-images.yaml; the architect filed this as INFRA-9954. So I ran at scratch commit 1f952a16 (scratch/INFRA-9372-tester-ci): 4095448d plus main's last .github/ci-images.yaml from 2bb25204. `git diff --stat 4095448d 1f952a16` lists only that file, and no file under api, outbox, routes, listener, store, testpg or testnats reads it. Each run's log shows the services line (PostgreSQL 18.6, nats-server 2.15.4). The clean run reports 0 skipped, and no control's log has a `--- SKIP` or a 'DISPATCH_TEST_DATABASE_URL must be set' line. My first runs at 4095448d itself, which had no sidecars, were stopped and are not used.

**Run-or-carry** (h7/run-carry.md). c-guard and c-senders-skip run: the walk moved, the ref helpers changed, R11 moved the expiry observation, the api sweep's keys are spelled through the model, and the message relay's lock statement was rewritten in place. c-message-replay, c-no-route-closes and c-edge-frames carry from my runs at 57e7ed01: the inlined statement has the same text (same sha1) and the same call, and nothing else on their path changed. An independent reader confirmed all three.

**Clean** (run 20261224T225114Z-1f952a16c19e-f37d). 7 passed, 0 failed, 0 skipped: TestEveryCommentRouteRefusesAnOwnerlessComment 39.43 s, TestTheReferenceReadsSkipAnOwnerlessComment 11.61 s, TestAShortIDSkipsAnOwnerlessComment 7.79 s, TestTheOutboxLeavesARelease1PostAlone 44.56 s, TestTheSweepLeavesARelease1PostAlone 3.76 s, TestADeleteSettlesOnlyThisBuildsPendingAttempts 3.12 s, TestAQueueFallbackWhoseRenewalWaitsPastTheBoundPublishesNothing 1.59 s.

**Controls.** V34's 57 controls of the two checks are 62 mutations: c-guard 27, c-senders-skip 35 with t26b. Each was applied alone at 1f952a16 with its check's named test run, then reversed, and the tree checked clean after each reversal. Every one makes its named test fail with no build error and prints the row it names; none skipped (h7/judge-all.txt; per-control first failing lines in h7/ledger-4095.tsv on scratch/INFRA-9372-tester):
- R4's control fails only R4's row, now W:651 in the moved walk.
- Senders control 31 fails only the lock-wait subtest; control 30 fails both race subtests.
- c-guard control 20 fails B:169 with 409 KEY_IN_FLIGHT.
- The R11 move holds: t26b (the lock only for the issue-owned post) fails OS:400 "stands at notice 3 with the backends [289] that asked for T-2's owner lock"; t26 (every owner) still stops at notice 0 on the ownerless post's refusal.

**Findings.** None of mine at this head.

**CI at 4095448d.** Red: run 51676492436's 'Build and test' hit its 20-minute timeout while still building ([35,958 / 86,240] actions; 'Analyzed 5154 targets', selection complete for the head). The architect agreed that the implementer spends this head's one rerun on it.
