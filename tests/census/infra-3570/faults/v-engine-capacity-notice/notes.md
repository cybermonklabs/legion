# v-engine-capacity-notice and v-engine-capacity-notice-combined
Both checks have the same negative control, so each patch is here once and each rows file names it.
- (a) Struck or merged: none. The negative control names seven changes, and the list plus the extra list hold each of them once.
- Reading: the negative control says "in separate runs" and "each change must fail its own check", so each fault is a product change with its own patch, not a control case that a test plants.
- Fault 2: the patch writes `cancelled` as the status and keeps `closed_at`. With `closed_at` left empty, the close-time statement finds no row and the route answers 404. That failure does not name the fault.
- Fault 3: the patch is in the daemon's blocker rule (`completedByClose`), which is the earlier blocker handling. No test in the census of v-engine-capacity-notice fails with it: `TestACancelledChildEndsItsParentsWaitOnce` stays green. That check's file therefore has a treatment row and a control row for `TestACancelledCloseDoesNotFinishTheWorkADependentWaitsOn`. The target `//packages/daemon/internal/blockers:blockers_test` is the `go_test` in `packages/daemon/internal/blockers/BUILD.bazel`, and the combined census names the same label.
- Faults 4 and 5 use the same test with different assertions. Fault 4 records a verified close on the managing parent's reasoned request (subtest `the_managing_parent's_request_with_a_reason`). Fault 5 fails only `a_person's_request_without_a_reason`. Fault 4 also fails that second subtest at the same assertion as fault 5, because the revoked pass lets the request close.
- Fault 5: the patch has two hunks: the close judgement and the plan of the stop that a cancellation makes. With only the judgement changed, the write is refused with 409 PARENT_CONTENDED ("its stop was not locked"), which does not name the fault.
- Fault 6: the patch stops matching the architect role to the issue at the parent's place in the child-status scope, so a role held on the child's former parent counts. The row uses `TestTheManagingParentCancelsAChildWaitingInTodoAndKeepsItsAdmission` because its failing line names the former parent's session as the closer. The same patch also fails `TestTheCurrentParentCanCancelAVerifyingChildByFoldingIt`, the test the list maps, where the former parent's fold answers 200.
- (b) Faults the approved words require: 7 (1 park an unadmitted child from todo; 2 cancelled as an issue status; 3 cancellation treated as delivery; 4 a revoked pass accepted at commit; 5 cancellation without a reason; 6 a past parent's request accepted; 7 the parent's slot released). Fault 7 has two parts: 7.1 on the Dispatch side and 7.2 on the daemon side.
- (c) Seen to fail at the right assertion: 8 of 8 (1 to 6, 7.1 and 7.2), each with its own patch, and each test passes on the clean tree.
- Fault 7.1 is the patch `7.patch` (the file keeps that name). In Dispatch, what the parent holds of its slot is its own row. The patch sends the running parent back to `todo` when its child's close is a cancellation, and `TestTheManagingParentCancelsAChildWaitingInTodoAndKeepsItsAdmission` catches it.
- Fault 7.2 is the patch `7.2.patch`. The parent's admission slot is the parent's row in the daemon's `slots` table. The patch makes the workflow engine release that row in `wakeParentOfCancelledChild` (`packages/daemon/internal/workflow/engine_dispatch.go`) when it takes a child's cancelled close, before it reads whether the parent waits on its children.
- Fault 7.2, the test is new: `TestTheParentKeepsItsSlotWhenItCancelsAChildWaitingInTodo` in `packages/daemon/internal/admit/cancelled_child_parent_slot_test.go`. With one slot, the parent at its work holds it and another root waits; the child waits in todo; the cancelled close goes through the production handlers of a fact. With the patch, the waiting root takes the slot, and the test fails at its slot assertion; on the clean tree it passes.
- Fault 7.2, why no test on main caught it: with the patch, these daemon tests stay green: `TestACancelledChildEndsItsParentsWaitOnce` (in the census), `TestAChildThatItsParentClosesIsNoLongerStoppedForItsPod` and `TestACancelledCloseStopsTheChildsWorkAndEveryOpenDescendantOfItsProject` (workflow), `TestARecoveryListingWakesTheParentOfACancelledChildWithNoRecord` (admit), and `TestACancelledChildsCutLeavesAClosedMembersLiveClaimRunning`, `TestAMovedChildKeepsItsWorkThroughAReplayAndItsFormerParentsStopWhileTheLauncherEndsTheTree`, `TestNativeBootAppliesAReasonedCancellationMissedWhileTheDaemonWasDown`, `TestNativeTaskQueueAppliesAReasonedCancellationOfAChild` and `TestADoneChildsMissedReasonedCancellationLeavesNoResidue` (daemon). These are the daemon tests that deliver a cancelled close. They read the parent's wait, claims, stops, the mirror and the log, and none reads the slots after the cancellation.
- Fault 7.2, reading: the test uses a child that the daemon holds no row for. Under the positional admission of the admit package's fixture, a child recorded in todo under a working parent already makes the parent wait on its children and give its slot back before any cancellation (as `TestOpenChildOnlyReleasesAParentSlotUnderPositionalAdmission` shows for positional admission), so a recorded child cannot show the parent keeping its slot there. Under task admission the parent keeps its slot with an open child. This is not a finding against the check, whose words are about the cancellation.
- Fault 7.2, target: `//packages/daemon/internal/admit:admit_test_shard_8`. The package's `go_test` has 8 shards. The test is at position 159 (from 0) of the 619 tests that the package's test binary lists (`go test -list`), so by position it is in shard 8. A shard target also runs a test that a name filter selects (`bazel/go/wrapper.sh`). `BUILD.bazel` needs no change: the test sources are a kept glob and the new file imports only packages in the test's deps, so `tests/BUILD.diff` is empty. The test takes about 3 seconds, under the default case cap of 60 seconds, so the cap fragment needs no line.
- Integration: TestTheParentKeepsItsSlotWhenItCancelsAChildWaitingInTodo (fault 7.2) is on branch infra-3570/tests-07 (head 9ed19c87df49ed84f2c3006b3905707c9af756df), not on main; its rows hold only when that branch lands with this map.
- Rows of faults 1 and 4 name subtests (Bazel replay at 62510ddc with -test.v, judged by go_cases): under patch 1, TestManagingParentCannotParkAnUnadmittedChild has no failure line of its own, and all fourteen leaf subtests (two project groups, seven routes) fail at the Expect, so the row names them. Under patch 4 the parent has no failure line of its own; only `the_managing_parent's_request_with_a_reason` fails at the Expect, so the row names it. The twin file's rows are the same.

## Reader gaps closed on 2027-01-02

These are the gaps a reader found at check-cases 188e631d. TestTheParentKeepsItsOneSlotWhileItClosesAndCancelsItsChildren in
packages/daemon/internal/daemon/capacity_notice_scenario_test.go follows one parent and its
children through a scratch Dispatch and the daemon's production fact handlers (admit.Handlers)
at capacity one. Each gap below gives the line that asserts it.

- The parent's architect cannot park the child waiting in todo: the 403 STATUS_WRITE_NOT_PERMITTED
  at packages/daemon/internal/daemon/capacity_notice_scenario_test.go:170; the child still todo with no new event at
  packages/daemon/internal/daemon/capacity_notice_scenario_test.go:173 and packages/daemon/internal/daemon/capacity_notice_scenario_test.go:175.
- That same child, started by a person and with its approved check passing, closes on the managing
  parent's request sent with the daemon's credential. Its status, its close and the parent's slot
  are each read on their own: status done at packages/daemon/internal/daemon/capacity_notice_scenario_test.go:206; close
  closed and verified at packages/daemon/internal/daemon/capacity_notice_scenario_test.go:209; slot, where the real close events
  of the child go through the handlers and the parent keeps the one slot row it held while the root
  behind it stays in todo, at packages/daemon/internal/daemon/capacity_notice_scenario_test.go:335 and
  packages/daemon/internal/daemon/capacity_notice_scenario_test.go:338.
- The child waiting in todo takes the architect's request with a reason: done at
  packages/daemon/internal/daemon/capacity_notice_scenario_test.go:227; a cancelled close event with the reason and the
  request at packages/daemon/internal/daemon/capacity_notice_scenario_test.go:240. Its results, verified closes, merged
  pulls, qualified deliveries and close disposition are read before at
  packages/daemon/internal/daemon/capacity_notice_scenario_test.go:217 and after at
  packages/daemon/internal/daemon/capacity_notice_scenario_test.go:243. The parent's close counts it as open before and not
  after: packages/daemon/internal/daemon/capacity_notice_scenario_test.go:212 and packages/daemon/internal/daemon/capacity_notice_scenario_test.go:249.
- The dependent that needs delivery stays blocked in Dispatch before and after the cancellation
  (packages/daemon/internal/daemon/capacity_notice_scenario_test.go:220,
  packages/daemon/internal/daemon/capacity_notice_scenario_test.go:246). In the daemon, the real cancellation
  event through the handlers and Dispatch's listing through blockers.Reconcile are applied in both
  orders, in the subtests the_event,_then_the_listing and the_listing,_then_the_event. After each
  input the dependent still waits on the child, whose mirror row is done and cancelled at the
  event's sequence (packages/daemon/internal/daemon/capacity_notice_scenario_test.go:350, packages/daemon/internal/daemon/capacity_notice_scenario_test.go:354),
  and the parent keeps its slot, also after an owed admission pass (packages/daemon/internal/daemon/capacity_notice_scenario_test.go:374).
- A pass retracted while a close is in flight is observed in
  TestAPassRetractedAfterTheCloseReadItRecordsNoVerifiedClose. The scratch Dispatch binary has no
  hook between a close's check read and its commit, and only the in-process rig
  (api.ServerResultsPrefetchedForTest) can pause there. The child's delivery and close evidence
  (close disposition, verified closes, integrations and qualified merges through
  store.IssueBlockerDecisionJoin) and a dependent's listed eligibility are read after the in-flight
  refusal (packages/envoy/internal/dispatch/api/tests/closes/close_checks_test.go:1263), after the
  reasoned cancellation (packages/envoy/internal/dispatch/api/tests/closes/close_checks_test.go:1274) and after the
  refusal without a reason (packages/envoy/internal/dispatch/api/tests/closes/close_checks_test.go:1281), with
  the checks at packages/envoy/internal/dispatch/api/tests/closes/close_checks_test.go:1216.
- Control 4 is now faults/v-engine-capacity-notice/k01.patch. The close commits on the check read
  it made before its lock and confirms neither the revision nor the check inputs at commit. The
  in-flight request itself then takes a verified close, which fails both subtests at their
  in-flight refusal check (packages/envoy/internal/dispatch/api/tests/closes/close_checks_test.go:1258), before any retry.
