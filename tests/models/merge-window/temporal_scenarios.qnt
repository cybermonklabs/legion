/// Two four-request diagnostic fixtures for the co-violations of the approval-only and window-dequeues faults.
/// The manifest checks the temporal properties on each (README, "Every original check and where it runs"); their
/// action slices are not the unrestricted model check.
module temporal_scenarios {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)).* from "./merge_window"

  // Only request 2 can enter: 1, 3 and 4 have a failed required check.
  pure val fixtureFacts = { ...initialFacts, prs: PRS.mapBy(n => {
    val p = initialPR(n)
    { ...p, failedChecks: if (n == 2) Set() else Set("ci-ok") }
  }) }
  action scenarioInit = all { state' = startState(fixtureFacts, List()) }

  // A failed check can stop a holder without dismissing its current approval.
  action failHolderCheck = checks(2, true, true)
  action failedHolderStep = any {
    failHolderCheck, evaluate, reconcile,
    enterAny, build, resolveGroup, mergeGroup, ejectGroup, stutter,
  }

  // Queue-only readiness is lost by the dequeue fault; a second entrant can keep every post stale.
  pure val queueOnlyFacts = { ...fixtureFacts, prs: fixtureFacts.prs
    .setBy(2, p => { ...p, queued: true, approvals: Set(5) })
    .setBy(3, p => { ...p, failedChecks: Set() }) }
  action queueOnlyInit = all { state' = startState(queueOnlyFacts, List(2)) }
  action queueOnlyStep = any {
    evaluate, reconcile, enterAny,
    build, resolveGroup, mergeGroup, ejectGroup, stutter,
  }

  // Model-local aliases for the shared runner. Each equals the temporal property of `merge_window` it names,
  // declared here so that a manifest property, whose name is unique across the model, can check it from one
  // fixture's init and step. None changes a property.
  temporal staleBecomesCurrentOnFailedHolder = staleBecomesCurrent
  temporal holderEventuallyReleasedOnFailedHolder = holderEventuallyReleased
  temporal readyReachesQueueOnFailedHolder = readyReachesQueue
  temporal topReachesQueueOnFailedHolder = topReachesQueue
  temporal orderHolderEventuallyReleasedOnFailedHolder = orderHolderEventuallyReleased
  temporal staleBecomesCurrentOnQueueOnly = staleBecomesCurrent
  temporal holderEventuallyReleasedOnQueueOnly = holderEventuallyReleased
  temporal readyReachesQueueOnQueueOnly = readyReachesQueue
  temporal topReachesQueueOnQueueOnly = topReachesQueue
  temporal orderHolderEventuallyReleasedOnQueueOnly = orderHolderEventuallyReleased
}
