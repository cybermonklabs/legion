/// Four-request diagnostic fixtures for fairness and causal fault co-violations.
/// Their separate initial states and action slices are not the unrestricted model check.
module temporal_scenarios {
  import merge_window.* from "./merge_window"

  pure val fixtureFacts = { ...initialFacts, prs: PRS.mapBy(n => {
    val p = initialPR(n)
    { ...p, failedChecks: if (n == 2) Set() else Set("ci-ok") }
  }) }
  pure def diagnosticState(f: Facts, queue: List[int]): State = {
    facts: f, posted: postAll(f), queue: queue, groups: List(),
    pending: PRS, lost: Set(), ownPush: Set(), counts: EVENTS.mapBy(_ => 0), envCount: 0,
    entered: Set(), wasHeld: Set(), freed: Set(), landed: Set(), badEntry: false, raceEntry: false,
    badWindowExit: false, lastExit: emptyExit,
  }
  action scenarioInit = all { state' = diagnosticState(fixtureFacts, List()) }

  action closeHolder = closePR(2)
  action scenarioStep = any {
    closeHolder, loseEvent, evaluate, reconcile,
    enter1, enter2, enter3, enter4, build, resolveGroup, mergeGroup, ejectGroup, stutter,
  }

  // A failed check can stop a holder without dismissing its current approval.
  action failHolderCheck = checks(2, true)
  action failedHolderStep = any {
    failHolderCheck, evaluate, reconcile,
    enter1, enter2, enter3, enter4, build, resolveGroup, mergeGroup, ejectGroup, stutter,
  }

  // Queue-only readiness is lost by the dequeue fault; a second entrant can keep every post stale.
  pure val queueOnlyFacts = { ...fixtureFacts, prs: fixtureFacts.prs
    .setBy(2, p => { ...p, queued: true, approvals: Set(5) })
    .setBy(3, p => { ...p, failedChecks: Set() }) }
  action queueOnlyInit = all { state' = diagnosticState(queueOnlyFacts, List(2)) }
  action queueOnlyStep = any {
    evaluate, reconcile, enter1, enter2, enter3, enter4,
    build, resolveGroup, mergeGroup, ejectGroup, stutter,
  }
}
