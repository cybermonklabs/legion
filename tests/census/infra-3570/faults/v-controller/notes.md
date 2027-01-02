# v-controller notes

- Struck: none.
- 3 (omit one event) has its own patch, the same as v-event-progress 3.patch: a park event is marked delivered but its change is never applied when the issue's own stop already holds it, while the other events of the issue go on. TestDispatchLifecycleEventsCommitWhileModelTotalsArePending fails in each subtest at event_progress_test.go:331, naming the one move that did not commit. 1.patch (all events wait for the statistics read) is a different fault.
- Historical proofs: none used.
- Existing planted cases used instead of a patch: 11 (the_later_role_left_the_repository) and 14 (control:_the_stop's_fence_removed).
- 6 and 7 are mutants on TestDispatchEventsCommitWhileModelTotalsArePending. 6.patch makes the daemon's deadline end the read as a plain cancellation; it fails at the :198 check of the deadline case (event_progress_test.go:199). 7.patch makes the daemon cancel its own read right after the request frame is written, while the worker holds the reply; the test's loop control at :185 cancels a context the test made, so the daemon-side cancel shows at the first held read, event_progress_test.go:68. 7.patch has two hunks (the daemon hands its cancel to the stream, which calls it after the write), so the cancel always follows the write. The two Expects do not match each other's failure.
- 2 uses a test outside the check's rows (TestDeliveredEndRecoveryCommitsWhileAnotherReadConsumesTheWindow), so rows.tsv has its treatment row and its control row.

## Joined scenario test

Test: TestAControllerIssueCommitsItsEventsAndRecoveryWhileItsStatisticsReadIsHeld in
packages/daemon/internal/daemon/controller_held_statistics_story_test.go (F below), its own part
daemon_controller_held_statistics_test (test_parts.bzl _ATTESTATION). One issue and its architect on the real
Dispatch, the controlled pod runtime and one daemon with two restarts; a second issue gives the other-issue read
and the next event after recovery.

Sentences 7-17 of the words (agents kept through loss, silence, a Backlog move and a Dispatch outage) are the
story of v-controller-combined: TestTheIssueKeepsItsAgentsThroughLossSilenceABacklogMoveAndADispatchOutage
(daemon_test_shard_39). This check has a second test because the two together did not finish in 60 s on the build
cluster: with the story first, this part started at about 35 s and its first Dispatch read failed on a client
timeout at about 40 s of the 53 s Go timeout, on check-cases and on main. The rows for sentences 7-17 on the story
test are listed below.

### Words part and sentence -> assertion (F:line)

| Sentence | What the test observes | Lines |
|---|---|---|
| 1 both events take effect before the held reply returns | two events commit while the architect holds its reply; each joins the pending read; no second request | F:179-200 (waits F:187, F:193; join F:195; count F:198) |
| 1 (recovery case) | the missed stop and the next event on the other issue commit before the reply is sent | F:387, F:395, reply F:396-399 |
| 2 a failed collection delays neither event | the other issue's read held: two events commit (F:212-216); the replacement holds then refuses: two events commit first | F:212-216, F:277-287 |
| 3 recovery and next event while the reply is unavailable | restart with a missed stop; the recovery read starts at the live launch; stop, shutdown row and next event commit while it is held; the runtime then releases that launch | F:354-409 |
| 4 a missing count stays unknown | after the refusal the replacement's count stays unknown | F:287-290 |
| 5 a delayed count belongs only to the original launch | the reply reaches the transport, the architect exits, one replacement starts, the reply then reaches the collector: kept on the original, the replacement unknown | F:225-268 |
| 6 the request stays pending until both effects, also in recovery | each commit wait checks the daemon-side read is still pending; F:221 and F:389 check it directly; cancel, the daemon's deadline and an early reply are rejected (F:292-321); recovery: the daemon's deadline before the recovered stop commits is rejected (F:345-352) | F:221, F:292-321, F:345-352, F:389 |
| 7 (part) the missing agent starts once after its observed exit | exactly one new launch, new incarnation | F:229-239 |

### Controls

| Control | Patch | First failing assertion |
|---|---|---|
| 1 synchronous wait | 1.patch | F:187, the setup event did not commit while the read was pending |
| 3 one event dropped | 3.patch | F:395, the Icebox move of the other issue did not commit |
| 6 deadline classified as cancel | 6.patch | F:316, the deadline trial |
| 7 the daemon cancels its own read | 7.patch | F:187, the first held read ends as cancelled |
| 17 recovery blocked (new) | 17.patch | F:387, the recovered stop did not commit |
| 18 delayed count on the replacement (new) | 18.patch | F:258 |
| 19 zero kept for a refused count (new) | 19.patch | F:289 |

17 is planted in the Backlog case of the snapshot lifecycle recovery (task_lifecycle_snapshot.go), the step this
restart takes. 2, 4 and 5 leave this test green: the legacy delivered-end recovery and the workflow step records
are not reached by a native task issue; their existing rows stay. Each red run has one failing case, and its
message matches the patch's Expect (gocases.py); no panic, timeout or skip.

### Build runs (Bazel, -race, part daemon_controller_held_statistics_test)

Artifact: gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz; ref, run, artifact sha256:
- check-cases eff142a16868 base, PASS 8.68 s: 653d0280cff4 20270102T140414Z-653d0280cff4-acd9 1b86560a30f53226992b601bc8d9a653397af1cfdfb511f3bcf315578f44967e
- main 455a7a553337 base, PASS 14.00 s: a8516f197516 20270102T140429Z-a8516f197516-1bd0 d8b522a3957be00c677b7da8a7884b95a8439f8e2a8f10f78730cc205b98571e
- control 1: 67898936c871 20270102T140430Z-67898936c871-062e 4f4ba618f43b581fc298897aed17081b37428935794fc2494eb9e6ca590ed8c6
- control 3: 9bc7dd7cda5d 20270102T140429Z-9bc7dd7cda5d-2dc9 52d4a6b526e53419156f0493cad60e7a2e3011c9794a0905480e7999e6bf6883
- control 6: 364eec154442 20270102T140432Z-364eec154442-7ab9 7341d690817d077033c72f650d3ac4a130665effaa3a1dafd154ef139e029a53
- control 7: a71e1f04dcea 20270102T140433Z-a71e1f04dcea-3ff8 c69b587941d47188643692e2f9a9e47809db105145989e1b5e8316f204bfd3f3
- control 17: 66a9b06ca363 20270102T140421Z-66a9b06ca363-d89f 21aedda3c38bb22b7e04d9f1687b4d5240cc9c60f6f04e8c96b9dc4b19facb98
- control 18: ad5ce9cb6fa1 20270102T140418Z-ad5ce9cb6fa1-d654 a3ae98475d5c879f755c75b7cf341e402d3577a6869954656868b71d65fff17f
- control 19: 8dc68384bdd3 20270102T140422Z-8dc68384bdd3-50a1 94d0c7beed2c10b6420c77f70bc2b08ae87805e6646d65c5c67f8fdeba8f2e52

### Sentences 7-17 on the v-controller-combined story test

Rows on TestTheIssueKeepsItsAgentsThroughLossSilenceABacklogMoveAndADispatchOutage (daemon_test_shard_39): one treatment row
and one control row per fault below. Each patch here has the same diff as the v-controller-combined patch named beside it,
so that check's build runs on the same story file are the evidence (its notes carry the artifact sha256). The story's
check-cases base: run 20270102T140212Z-2a2ff1c25626-7f76 (48.5 s) and 20270102T142507Z-2a2ff1c25626-a1ea (48.9 s alone);
main: 20270102T140212Z-d940dfa3d4ff-da1a (40.2 s).

| v-controller fault | patch | same diff as v-controller-combined | run (red at its Expect) |
|---|---|---|---|
| 8 | 8.2.patch | 1.patch | 20270102T140214Z-6d19efff0f03-f31d |
| 9 | 9.3.patch | 10.patch | 20270102T140229Z-aac949927129-80d3 |
| 10 | 10.2.patch | 3.patch | 20270102T140215Z-7aca34e66295-853f |
| 11 | 11.patch | 4.patch | 20270102T140217Z-0c56585a01b1-991f |
| 12 | 12.2.patch | 5.patch | 20270102T140219Z-a45037b6eb14-8fe5 |
| 13 | 13.3.patch | 11.patch | 20270102T140229Z-28e41ea21e42-1655 |
| 15 | 15.2.patch | 8.patch | 20270102T140222Z-19fb85580254-18dd |
| 16 | 16.2.patch | 9.patch | 20270102T140228Z-2078719639b8-0f98 |

9 and 13: the v-controller-combined plants 2 and 6 of the same words hold paths the story does not take (a delivery through
deliverNow; one of the three stops of the Backlog move), so the story rows use its re-plants 10 and 11 (here 9.3 and 13.3).
The existing rows of 9 and 13 stay.
14 (a restart with the old authority): no patch. The story's old start row is held by guards other than the stop fence
(daemon/outbox.go:4306-4331, supervise/end.go:314 and 329, supervise/machine.go:2705-2718, core/taskgraph/start_left.go:140-143
and 162-163), so a plant at the fence cannot fail this story; the census case for an architect's retry before a stop covers it.
See the v-controller-combined notes, Control 7, for the chain.

### Finds

- No new product gap in sentences 1-6. The daemon leaves task workers out of an event's statistics read
  (workflow/step_models.go:86-108), so the held read is the issue's architect's; the words say only that the
  request comes from the active issue.
- Sentence 15 (a corrected plan starts the later task) is a product gap on check-cases: see the runner-none row.
  PR #23643 builds it; the variant test runs on that PR's head.
