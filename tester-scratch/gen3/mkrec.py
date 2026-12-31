"""mkrec.py: rec/<check>-{obs,nc}.txt for 94f96f96. Gaps in @..@ are filled from the last runs."""
import os
G=os.path.dirname(os.path.abspath(__file__)); R=G+'/rec/'; A='gs://theorem-build-io-us-central1/results/legion/'
head='Own run at 94f96f96991305633b4bc7bdd1354539e7cde9f4 (tree de2df80e, the join of eaad6933 and main 3ecce1a0) of cybermonklabs/legion#18690, against Verification v73 and spec v46, 31 December, on the build service, with real PostgreSQL and nats-server 2.15.4. '
def w(n,t): open(R+n+'.txt','w').write(t.strip()+'\n'); print(n,len(t))
w('c-burst-obs',head+'''Each test ran by name; NATS kept its files in /dev/shm, and the line "this run judges the counts alone" is absent, so the times were judged.

- TestACommitOfManyEventsTakesAFewRoundTrips: PASS. 200 events took 4 round trips to the owner's topics in each of three commits, 50 events took 2. The bus acknowledged the last of the 200 events 0.207 s, 0.195 s and 0.193 s after the commit; the fastest counts, 0.193 s, against 1 s.
- TestACommitOfManyEventsThatEachWakeAParentTakesAFewRoundTrips: PASS. 8 round trips to the parent for 200 events (at most 50 allowed), 4 to the topics.
- TestACommitOfManyEventsThatEachCopyASessionTakesAFewRoundTrips: PASS. With DISPATCH_SESSION_COPY_FORM off 8 round trips to the session, with it on 8 (at most 50 allowed), 4 to the topics in both.
- TestAFastBatchBesideAnotherOpenOneDoesNotStall: PASS, on a real NATS.

**This is the check's own part of R1.** The 1 s under the load test's traffic is c-burst-load's, after the merge.

**With real programs** (listener, broker and a roll from 69.0.0 to this head, on a stream that allows batches), 120 events of one commit were recorded as sent within 0.14 s, in 2 batches to the topics and 4 where each event also goes to a session. I wrote those events into the database in one transaction, in the form of the server's own append. Those copies went on the old subject. With DISPATCH_SESSION_COPY_FORM on, beside this head's listener and broker, they went on notifications.dispatch.agent.<project>.<session>, within 0.14 s, again in 2 and 4 batches (gs://theorem-build-io-us-central1/results/legion/20261231T133141Z-94f96f969913-97ec/artifacts.tar.gz).

'''+A+'20261231T132102Z-94f96f969913-8d9c/artifacts.tar.gz (the three tests, internal-dispatch-outbox-race-02.log), '+A+'20261231T131248Z-94f96f969913-3747/artifacts.tar.gz (the test beside an open batch, head-internal-bus.log).')
w('c-burst-nc','''Four faults of my own, each alone in a copy of 94f96f96. The same tests pass on the unchanged code in the same runs.

1. The lane's window is 1: 200 events take 400 round trips to their topics and 50 take 100, the three commits take 4.30 s, 4.30 s and 4.31 s, and each kind of copy takes 200 round trips, with the copy form off and on. All three tests fail.
2. Fast batches for the owner's topics alone: the parent takes 200 round trips, and so does the session with the copy form off and on, "want at most 50". Both tests of the copies fail.
3. main's condition of before this change is back in batchable: with DISPATCH_SESSION_COPY_FORM on, the session takes 200 round trips and that run fails; with it off, it takes 8 and passes.
4. The fast publisher keeps orbit.go's own limit of two unanswered flow answers: the batch beside the open one stops at 5 messages while the answers are held, and its test fails.

With real programs, main without this change (3ecce1a0) and the copy form on: 120 events that each also go to a session take the same 2 batches as without a session, so no copy goes in a batch. The drive reports it for each of the three commits (gs://theorem-build-io-us-central1/results/legion/20261231T133248Z-3ecce1a0373a-5bc1/artifacts.tar.gz).

'''+A+'20261231T131506Z-94f96f969913-fdb7/artifacts.tar.gz (1 and 3), '+A+'20261231T131616Z-94f96f969913-8f4a/artifacts.tar.gz (2), '+A+'20261231T131248Z-94f96f969913-3747/artifacts.tar.gz (4).')
w('c-stream-obs',head+'''Each test ran by name with the race detector, on a stream whose allow_batched is set as INFRA-7052's row sets it. All PASS:

- TestAnUpdateOfTheStreamKeepsAllowBatched: after the listener's start and after its update of a stream of this generation.
- TestTheKeeperKeepsAllowBatched: after the keeper's pass alone.
- TestTheSwitchOfRetentionKeepsAllowBatched: through the switch from limits to interest retention.
- TestAStreamOfTheGenerationBeforeKeepsAllowBatched: a stream with the stamp of the generation before, on limits and on interest retention, the latter read after the session listener confirmed the new durable.
- TestAKeeperOfALowerGenerationLeavesTheStreamAlone: a keeper of a lower generation leaves the stream as it is.
- TestAReconnectsEnsureKeepsAllowBatched: after the ensure that follows a reconnect.
- TestTheListenerSetsNoAllowBatchedOfItsOwn: a stream whose setting is off stays off.
- TestAnUpdateKeepsAllowBatchedSetAfterTheCallersRead: a setting made after the first read of the start, and of the switch of retention, stays on after that update.
- TestAServerVersionBelow214LeavesTheStreamAsTheListenerFindsIt: in process, a server below 2.14.
- //packages/envoy/internal/bus/legacycap:legacycap_test, on the real nats-server 2.10.29: PASSED.

**Generations:** streamConfigGeneration is 10 at this head and 10 on main. It is main's, since this change keeps the stream's own setting and writes no other settings than main's writer does. #18690 has no later merge of main than this one.

'''+A+'20261231T132551Z-94f96f969913-af7d/artifacts.tar.gz (all 12 tests of stream_batched_test.go), '+A+'20261231T132809Z-94f96f969913-71b3/artifacts.tar.gz (the 2.10.29 row).')
w('c-stream-nc','''Four faults of my own, each alone in a copy of 94f96f96. The same tests pass on the unchanged code in the same run.

1. The writer updates the stream through nats.go's legacy nats.StreamConfig: "after a start that raised the byte limit the stream serves allow_batched false, want true", and the same after the keeper's pass, after the switch of retention and on a stream of the generation before.
2. The writer always sets allow_batched: "after a start that updated the stream the stream serves allow_batched true, want false".
3. The update sends the setting that the start, or the switch, read first: "after a start that waits for the leader the stream serves allow_batched false, want true", and the same after a switch of retention. Both cases fail.
4. The listener fails its start when the server knows no fast batch: "start owning the stream: bus: the server 2.10.29 knows no fast batch". That is the in-process case. On the real nats-server 2.10.29 the same words come from TestTheListenerServesTheStreamOnA210ServerAsAtTheBase and two rows of TestOwningStreamHandlesTheLegacyConsumerCap (bazel exit 3); without the fault the label passes in the same Job.

'''+A+'20261231T131248Z-94f96f969913-3747/artifacts.tar.gz (s1 to s4), '+A+'20261231T132925Z-94f96f969913-075e/artifacts.tar.gz (4 on 2.10.29).')
w('c-import-obs','Own run at 94f96f96991305633b4bc7bdd1354539e7cde9f4 (tree de2df80e) of cybermonklabs/legion#18690, against Verification v73, 31 December. bazel test --config=ci //packages/envoy/internal/orbitimports:orbitimports_test: PASSED (exit 0). At this head only packages/envoy/internal/bus imports orbit.go.\n\n'+A+'20261231T132809Z-94f96f969913-71b3/artifacts.tar.gz (import-head.log).')
w('c-import-nc','''The same label at 94f96f96, once for each of three files of mine that import github.com/synadia-io/orbit.go/jetstreamext, each removed afterwards. Each run fails (bazel exit 3) and names the file:

- packages/envoy/internal/dispatch/outbox/zz_tester_import_control.go
- packages/envoy/internal/dispatch/zztester/zz_tester_import_control.go, a directory with no BUILD file
- packages/envoy/internal/bus/zzsub/zz_tester_import_control.go, a package under the bus's directory

'''+A+'20261231T132809Z-94f96f969913-71b3/artifacts.tar.gz (import-outbox.log, import-no-build.log, import-under-bus.log).')
w('c-order-obs',head+'''**746 cases ran by name and all pass, and nothing is carried from eaad6933.** [The list](dispatch://INFRA-9586/artifact/cases-18690-94f96f96-md) gives, for each sentence of this check, the tests that show it, then every test with its package. It marks the 122 tests of main whose body this change edits, and the 35 new ones.

- **In process, on real PostgreSQL and NATS:** the lost, refused, oversized and already stored messages of a window; the takes, late answers, late records and failed reads of the hold; the refused, withdrawn and returned grant of the outbox's inbox; a start while NATS is down; wakes and session copies in windows of their own, with DISPATCH_SESSION_COPY_FORM off and on; the outbox without ENVOY_MACHINE_ID, then with it, then with a window of 1.
- **Two real processes, main's build 3ecce1a0 and this head's, in both directions:** TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold passes.
- **On the real nats-server 2.10.29:** //packages/envoy/internal/dispatch/outbox:outbox_natslive_test passes (TestAnOldServerGetsNoFastBatchOnA210Server).
- **The containment render and the AWS health check:** TestTheContainmentRenderKeepsDispatchsInboxSubscribe, TestTheContainmentRenderAnswersDispatchsOutboxOnItsInbox and TestNoPushConsumerReachesDispatchsOutboxInbox in //packages/envoy/infra/core:layoutlive_test, and TestDispatchHoldsBackARefusedReleaseOnlyThroughTheTargetGroup and TestDispatchConstructTakesEveryInputFromAnotherResource in //packages/envoy/infra/aws:aws_test. All five pass by name in the stored test logs (20261231T132809Z-94f96f969913-71b3).
- **The base's order and fault tests** named in this check, and the bus's tests of a message past the max payload, pass.

**With real programs,** a roll from 69.0.0 to this head and back, on a stream that allows batches, beside production's listener 59.3.0 and broker 64.9.0: 1,060 posts over the API and 720 events that I wrote in six transactions reached each subject they should exactly once. The owner's order holds for all of them but the 181 posts of a concurrent burst, whose order nobody fixed. 

**The same roll with DISPATCH_SESSION_COPY_FORM on,** beside this head's own listener and broker: every event that the outbox sends arrives, to the topics and to the session, none twice and in the owner's order. One thing does not arrive there, and it is no fault of this change: a direct message, a role message or a mention, which Dispatch sends through the listener. My rig does not meet a condition of that setting: the changelog entry INFRA-9529-dispatch-copies-on-their-form says that the listener which Dispatch sends through must have Dispatch's NATS user, since it answers 403 otherwise. In my rig the listener has its own user, whose grant denies Dispatch's lane on purpose, so it answered 403 publish_denied. main without this change loses 133 posts that way and this head 131. No run of mine covers the listener with Dispatch's user.

Archives, all at this head: '''+A+''' 20261231T132102Z-94f96f969913-8d9c, 20261231T132206Z-94f96f969913-209a, 20261231T132327Z-94f96f969913-f5ed, 20261231T132431Z-94f96f969913-818e (the cases), 20261231T132658Z-94f96f969913-1b96 (two builds), 20261231T132809Z-94f96f969913-71b3 (2.10.29), 20261231T133036Z-94f96f969913-a12d (the roll with real programs).''')
w('c-order-nc','''All 37 faults of this check, 37 of 37, on patches of my own, each alone in a copy of 94f96f96. The tests that each must fail pass on the unchanged code in the same runs. In (8), (9), (18), (19), (26), (28) and (29) my patch also changes the test, so that it goes on past an earlier finding or a guard and reaches the point that the check names. Each fault makes its case fail:

- (1), (2) the 6th and later events are stored past the lost 5th. (3) The later events are missing at the end of the pass. (4) Events are stored twice. (5) The batch stops at the empty place, "Sent:40 Stored:8". (6) No batch goes once the stream takes them. (7) The forward is in the batch, 41 items for 40.
- (8), (9) in process, a batch goes to the server that answers below 2.14. For (9) the stand-in reports no allow_batched too. Neither ran on the 2.10.29 server.
- (10) Events count as published that the stream does not hold. (11), (31) the probes are ready while the inbox is refused. (12), (13), (16), (30) the probes are not ready where they must be. (14) Two sends go out after the withdrawal. (15) A confirmation replaces a newer refusal. (17) The timed-out publish counts an attempt. (18) The fence opens on the refused connection. (19) The refusal queued before the reconnect is not counted in its own life and marks the new life refused.
- (20), (21), (22), (23) an event that may have been sent goes in a fast batch; for (20) at the first take and at a later one alone. (24) The paused holder sends, with the variable and without it. (25) A late answer marks an event. (26) The turn whose read failed sends a batch. (27) In the roll of two real builds, the event is stored twice. (28) The late record marks events, and the process sends 40 publishes under the take that it had given up on. (29) Without the variable the lane goes as a batch.
- (32) Wakes are stored before the topic's answer. (33) A copy that may be stored goes in a batch. (34) A later wake, and a later session copy, is stored past the lost 5th, one patch each. (35) An event whose wake alone went does not count as sent. (36) The forward, or the copy that a mention decides, is in the run, and the stream holds a copy of the comment that its mention has already delivered. (37) With the copy form on, the stream holds events 2 to 20 twice.

Also mine: without closeBatch's own hold on older servers, or without publishBatch's, an older server takes a message of the batch. Beyond this check, 43 runs with the implementer's patches (the batch's waits, late copies, replies between two tries, role names, the hold's end) each failed their tests at eaad6933. At this head 21 of them had ended when I wrote this, and each failed its test.

Archives, all at 94f96f96: '''+A+''' 20261231T131248Z-94f96f969913-3747, 20261231T131356Z-94f96f969913-b0bd, 20261231T131506Z-94f96f969913-fdb7, 20261231T131616Z-94f96f969913-8f4a, 20261231T131726Z-94f96f969913-14bb (19 and 28) (mine), 20261231T132658Z-94f96f969913-1b96 (27), 20261231T131838Z-94f96f969913-2b6d, 20261231T131945Z-94f96f969913-350a (the implementer's).''')
