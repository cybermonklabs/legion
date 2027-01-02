- Integration: TestTheParentKeepsItsSlotWhenItCancelsAChildWaitingInTodo (fault 7.2) is on branch infra-3570/tests-07 (head 9ed19c87df49ed84f2c3006b3905707c9af756df), not on main; its rows hold only when that branch lands with this map.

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
