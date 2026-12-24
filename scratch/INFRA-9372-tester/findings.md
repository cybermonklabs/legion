# Tester at the implementer's next head (spec v39, Verification v34)

The pod was deleted at about 15:21Z; the tester's harness, mutations and probes were lost (lost-pod.md). Rebuilt here from the implementer's evidence archive (pass/ctlh: harness, its 90 mutations at 888dfacb, its batch logs at 8bccd2c9 and 888dfacb).

## Harness
- h4/ctl.py: the archive's ctl.py, T at $TMPDIR/t9372/h4, bucket from CTL_BUCKET, default test timeout 10m.
- ../anchors.py: rewritten.
- Controls per check (V34): c-guard 25, c-senders-skip 32, c-message-replay 3, c-no-route-closes 2, c-edge-frames 11 (h4/<check>.controls.txt).
- Mutations: rebuilt by three authors from the archive (h4/muts), numbered by V34: guard.json 27 (k01-k25, k22x extra = G21's old stand-in swap, k23a/b), senders.json 34 (t01-t32, t01x extra = S01's mutation on the api tests, t08a/b), small.json 23 (q01-q03, n01, n02 with n02a status and n02b code, f01-f08, f09a/b, f10a-e, f11). 84 entries; anchors.py at 888dfacb: 0 failures; ids unique. Only t20 (V34 senders 20 narrowed to "in the due read") is a new edit never run. k10's run widened to tests (1) and (2).
- Dropped from the archive: G24 (also refuses the no-credential row), G24b (cookie filter, exit 0 at 888dfacb), E12/E13 (no V34 control), T5CTL/T7CTL/T8CTL (implementer test-point controls).
- Scratch branch scratch/INFRA-9372-tester on origin at f0e0c27b (harness 4934a6ba + mutations).
- Pre-check: the implementer's scratch merge ef589f51 (888dfacb + main 2bb25204, scratch/INFRA-9372-implementer): anchors.py 0 failures for all 84 entries.

## Probes
- Lost: the relay-race, run-header and edge delivery-line probes. Not rebuilt: at 888dfacb each behaviour has a named-test row (the race and lock-wait rows, c-guard 24's unrecorded-run row, the 24 delivery-line omission rows), and the controls prove those rows catch the break.

## Results
- pending the implementer's merge head.

## Implementer-found at 57e7ed01 (for the combined message)
- R22-x (17:51Z): the api sweep and delete tests' release-1 comment intents on posts with a message side carry the mention key (api/release1_senders_test.go:302, :343; api/post_delete_later_release_test.go:157); spec v39:133 gives the message key. The sweep's key row (:166) then passes a relay that recomputes the mention key. Planned: seed with MessageIdempotencyKey, check the key row against it.

## Runs at 57e7ed017a0dfa120d32ee8966097bf7b9694489
- Edge (run 20261224T173810Z-57e7ed017a0d-269a, h4/clean-edge.log, -count=1): TestTheEdgePassesADirectPostToItsOwnSession PASS, 246 subtests, 0 fail, 0 skip.
- Real surface (h4/surface.log, surface.sh + guardoff.patch = k01's edit): head build of cmd/dispatch over HTTP, header identity, fresh database, ownerless comment written by SQL after dropping comments_one_owner. Head round: project/issue/owned comment 201; owned GET 200 with its text; ownerless GET v1, PUT v2 state, PATCH v1, DELETE v1 each 403 THREAD_FORBIDDEN, no text; ownerless row unchanged (body same, deleted_at null; the script's one MISMATCH is its own literal 't' where psql prints 'true'); no credential 401; absent id 404; owned PATCH 200; no-route v1 404 NOT_FOUND and v2 404 NO_ROUTE each with Connection: close, two no-route requests take two connections, two served requests share one. Guard-off round: ownerless GET v1 200 with the text, PUT v2 state 200, PATCH and DELETE v1 400 OWNER_INVALID; all other observations as at the head.
- Clean server tests (run 20261224T174310Z-57e7ed017a0d-ecd4, h4/clean.log, -count=1): 9 passed, 0 failed, 0 skipped: TestEveryCommentRouteRefusesAnOwnerlessComment 35.13s, TestTheReferenceReadsSkipAnOwnerlessComment 12.07s, TestAShortIDSkipsAnOwnerlessComment 8.42s, TestTheOutboxLeavesARelease1PostAlone 37.49s, TestTheSweepLeavesARelease1PostAlone 3.19s, TestADeleteSettlesOnlyThisBuildsPendingAttempts 2.94s, TestAMessageReplayWithNoMessageAsksAgain 7.21s, TestTheNoRouteAnswerClosesItsConnection 0.48s, TestAQueueFallbackWhoseRenewalWaitsPastTheBoundPublishesNothing 1.49s.

## Joint pass at 57e7ed01
- 19:03Z reviewer not relaunched at 57e7ed01 (recorded head 888dfacb; daemon ECONNREFUSED). 19:10Z: architect decided the reviewer reads each pushed head by SHA without a relaunch (dispatch://INFRA-9372/comment/03ea3827-5e11-4615-8205-9327ec2455cd); the reviewer sends the combined message with section-a.md verbatim. Reviewer adds: CI runs at the head cancelled around 19:00Z with nothing tested; the 60 s per-case cap.
