module workflow_test {
  // Do not import the Role constructor Test into the CLI's test discovery scope.
  import plan_form.refusals from "./plan_form"
  import plan_form.targets from "./plan_form"
  import plan_form.attestersOf from "./plan_form"
  import plan_form.taskIds from "./plan_form"
  import plan_form.mergesBy from "./plan_form"
  import plan_form.upstream from "./plan_form"
  import plan_form.groups from "./plan_form"
  import plan_form.group from "./plan_form"
  import plan_form.firstImpl from "./plan_form"
  import plan_form.lastImpl from "./plan_form"
  import plan_form.shape from "./plan_form"
  import plan_form.Review from "./plan_form"
  import plan_form.Other from "./plan_form"
  import examples.* from "./examples"
  import workflow(PLANS = examplePlans, TEXT = "approved", DROP = "", K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1) as w from "./workflow"
  import workflow(PLANS = examplePlans, TEXT = "variant", DROP = "", K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1) as v from "./workflow"

  pure def accepts(p) = refusals(p, "approved") == Set()
  pure val cycleTest = assert(refusals(plainCycle, "approved") == Set("cycle") and accepts(shared))
  pure val needsPartTest = assert(refusals(needsPart, "approved") == Set("needs-part") and accepts(nested))
  pure val stepsAndOwnerTest = assert(refusals(stepsAndOwner, "approved") == Set("steps-and-owner") and accepts(nested))
  pure val unattestedTest = assert(refusals(noAttester, "approved") == Set("unattested") and accepts(independent))
  pure val attesterKeyedTest = assert(and {
    refusals(bothAuthor, "approved") == Set("attester-keyed"), accepts(ineligible),
    refusals(ineligible, "variant") == Set("attester-keyed"), refusals(independent, "variant") == Set()
  })
  pure val mergeWaitTest = assert(refusals(refusedMerge, "approved") == Set("merge-wait") and accepts(lateReturn))
  pure val joinedKeyTest = assert(and {
    refusals(serial, "approved") == Set("joined-key"), accepts(defaultPlan),
    refusals(serial, "variant") == Set(), refusals(serialClean, "variant") == Set()
  })
  pure val waitCycleTest = assert(and {
    accepts(earlyMergeCycle), refusals(earlyMergeCycle, "variant") == Set("wait-cycle"),
    accepts(mergeCycle), refusals(mergeCycle, "variant") == Set("wait-cycle"),
    refusals(attestation, "variant") == Set(), refusals(nested, "variant") == Set()
  })
  pure val targetsTest = assert(and {
    targets(fiveTasks, 0) == Set(), targets(fiveTasks, 7) == Set(3), targets(fiveTasks, 8) == Set(3),
    targets(attestation, 2) == Set(0, 1), targets(mergeCycle, 2) == Set(0),
    targets(afterAttester.with("steps", afterAttester.steps.setBy(2, s => s.with("role", Review))), 2) == Set(),
    targets(earlyPlan.with("tasks", earlyPlan.tasks.setBy(0, t => t.with("sub", true)))
      .with("steps", earlyPlan.steps.setBy(0, s => s.with("role", Other))), 1) == Set(0),
    attestersOf(attestation, 0) == Set(2, 3), attestersOf(fiveTasks, 3) == Set(7, 8)
  })
  pure val mergesByTest = assert(and {
    taskIds(fiveTasks).filter(t => mergesBy(fiveTasks, t)) == Set(4),
    taskIds(fiveTasksSeparate).filter(t => mergesBy(fiveTasksSeparate, t)) == Set(1, 4),
    taskIds(nested).filter(t => mergesBy(nested, t)) == Set(0)
  })
  pure val planDerivationsTest = assert(and {
    upstream(fiveTasks, 4) == Set(0, 1, 2, 3), upstream(nested, 2) == Set(1),
    groups(defaultPlan, 0) == 4, group(defaultPlan, 0, 2) == Set(2, 3),
    firstImpl(stale, 0) == 1, lastImpl(stale, 0) == 1, firstImpl(stopped, 0) == -1,
    lastImpl(defaultPlan, 0) == 1, lastImpl(nested, 0) == -1
  })
  pure def shapeIs(p, tasks, parts, depth, steps, sharedKeys, merges, chain) = shape(p) == {
    tasks: tasks, parts: parts, depth: depth, steps: steps, sharedKeys: sharedKeys,
    separateMerges: merges, longestChain: chain
  }
  pure val shapeTest = assert(and {
    shapeIs(fiveTasks, 5, 0, 1, 9, 2, 1, 4),
    shapeIs(fiveTasksSeparate, 5, 0, 1, 9, 2, 2, 4),
    shapeIs(attestation, 5, 0, 1, 6, 0, 1, 3),
    shapeIs(defaultPlan, 1, 0, 1, 5, 0, 1, 1),
    shapeIs(nested, 3, 2, 2, 4, 0, 1, 2),
    shapeIs(nestedRepair, 3, 2, 2, 4, 0, 1, 2),
    shapeIs(afterAttester, 3, 0, 1, 3, 0, 1, 3),
    shapeIs(bothAuthor, 1, 0, 1, 2, 0, 1, 1),
    shapeIs(earlyMergeCycle, 3, 0, 1, 3, 0, 2, 3),
    shapeIs(earlyPlan, 3, 0, 1, 3, 0, 2, 2),
    shapeIs(independent, 1, 0, 1, 2, 0, 1, 1),
    shapeIs(ineligible, 1, 0, 1, 3, 0, 1, 1),
    shapeIs(joinedWrite, 2, 0, 1, 3, 0, 1, 2),
    shapeIs(lateReturn, 2, 0, 1, 3, 0, 2, 2),
    shapeIs(mergeCycle, 4, 0, 1, 4, 0, 4, 2),
    shapeIs(multitarget, 3, 0, 1, 3, 0, 1, 2),
    shapeIs(noAttester, 1, 0, 1, 1, 0, 1, 1),
    shapeIs(oldinput, 2, 0, 1, 4, 1, 1, 2),
    shapeIs(plainCycle, 2, 0, 1, 2, 0, 0, 2),
    shapeIs(refusedMerge, 3, 0, 1, 3, 0, 2, 3),
    shapeIs(serialClean, 1, 0, 1, 2, 0, 1, 1),
    shapeIs(serial, 1, 0, 1, 2, 0, 1, 1),
    shapeIs(stale, 1, 0, 1, 2, 0, 1, 1),
    shapeIs(stopped, 1, 0, 1, 1, 0, 1, 1),
    shapeIs(twowatch, 3, 0, 1, 3, 0, 2, 2),
    shapeIs(needsPart, 3, 2, 2, 4, 0, 1, 2),
    shapeIs(stepsAndOwner, 1, 0, 1, 1, 0, 1, 1),
    shapeIs(ownerAndImplementation, 1, 0, 1, 2, 0, 1, 1),
    shapeIs(earlyChain, 4, 0, 1, 4, 0, 2, 3),
    shapeIs(shared, 2, 0, 1, 2, 1, 2, 1)
  })

  action report(s, pushes) = w::acquire(s).then(w::pass(s, pushes))
  action passedGroup(t, s, pushes) = report(s, pushes).then(w::settle(t))
  action completeReports(t) = w::ciReport(t, "pass").then(w::lastDone(t))
  action independentLast = w::initPlan(independent).then(w::startTask(0))
    .then(passedGroup(0, 0, true)).then(passedGroup(0, 1, false))
  action independentMerger = independentLast.then(completeReports(0))
  action independentMerged = independentMerger.then(w::merge(0))

  run didMergeTest = independentMerged.expect(w::didMerge and w::viol == Set())
  run didRetroTest = independentMerger.expect(w::didRetro and w::viol == Set())
  run didCloseTest = independentMerged.then(w::close).expect(w::didClose and w::viol == Set())
  run didMergeRefusedTest = independentMerger.then(w::refuseMerge(0))
    .expect(w::didMergeRefused and w::viol == Set())
  run didDefectTest = independentMerger.then(w::reportDefect(0)).expect(w::didDefect and w::viol == Set())
  run didNextChangeTest = independentMerger.then(w::reportDefect(0)).then(w::merge(0)).then(w::nextChange)
    .expect(w::didNextChange and w::viol == Set())

  action fixing = w::initPlan(independent).then(w::startTask(0)).then(passedGroup(0, 0, true))
    .then(w::ciReport(0, "fail")).then(w::startFix(0)).then(w::runFix(0))
  run didFixTest = fixing.then(w::endFix(0, true)).expect(w::didFix and w::viol == Set())
    .then(w::afterFix(0)).expect(w::viol == Set())
  run didFixNoCommitTest = fixing.then(w::endFix(0, false)).expect(w::didFixNoCommit and w::viol == Set())
    .then(w::afterFix(0)).expect(w::viol == Set())
  run didStalePassTest = w::initPlan(stale).then(w::startTask(0)).then(passedGroup(0, 0, false))
    .then(report(1, true)).expect(w::didStalePass and w::viol == Set())

  action partReports = w::initPlan(nestedRepair).then(w::startTask(0)).then(w::startTask(1))
    .then(passedGroup(1, 0, true)).then(passedGroup(1, 1, false)).then(completeReports(1))
    .then(w::startTask(2)).then(passedGroup(2, 2, true)).then(passedGroup(2, 3, false)).then(completeReports(2))
    .then(w::subReport(0))
  run didSubReportTest = partReports.expect(w::didSubReport and w::viol == Set())
  run didAddPartTest = partReports.then(completeReports(0)).then(w::refuseMerge(0))
    .expect(w::didAddPart and w::state.present.contains(3) and not(w::state.present.contains(4)) and w::viol == Set())

  action stoppedAndRestarted = w::initPlan(independent).then(w::startTask(0)).then(w::acquire(0))
    .then(w::stop(0)).then(w::restart(0))
  run didStopAndRestartTest = stoppedAndRestarted.expect(w::didStopAndRestart and w::viol == Set())
  run didRestartedDoneTest = stoppedAndRestarted.then(w::startTask(0)).then(passedGroup(0, 0, true))
    .then(passedGroup(0, 1, false)).then(completeReports(0)).then(w::merge(0))
    .expect(w::didRestartedDone and w::viol == Set())
  run didStopNoReturnTest = w::initPlan(stopped).then(w::startTask(0)).then(w::acquire(0))
    .then(w::reportFailure(0, Set(), -1)).then(w::settle(0)).expect(w::didStopNoReturn and w::viol == Set())
  run didAgentWaitTest = w::initPlan(shared).then(w::startTask(0)).then(w::startTask(1))
    .then(w::acquire(0)).expect(w::didAgentWait and not(w::canAcquire(w::state, 1)) and w::viol == Set())

  action earlyConsumer = w::initPlan(earlyPlan).then(w::startTask(0)).then(passedGroup(0, 0, true))
    .then(w::startTask(2))
  action failedAttestation = earlyConsumer.then(w::startTask(1)).then(w::acquire(1))
    .then(w::reportFailure(1, Set(0), -1)).then(w::settle(1))
  run didEarlyStartTest = earlyConsumer.expect(w::didEarlyStart and w::viol == Set())
  run didReturnAfterAttestationTest = failedAttestation.expect(w::didReturnAfterAttestation and w::viol == Set())
  run didNoticeFailedTest = failedAttestation.expect(w::didNoticeFailed and w::viol == Set())
  run didTakeHeadTest = failedAttestation.then(passedGroup(0, 0, true)).then(w::rejoin(1))
    .then(passedGroup(1, 1, false)).then(w::tellAttested(0)).then(w::takeHead(2))
    .expect(w::didTakeHead and w::state.head.get(2) == Set(1, 2) and w::viol == Set())
  run didJoinedReturnTest = w::initPlan(defaultPlan).then(w::startTask(0)).then(passedGroup(0, 0, false))
    .then(passedGroup(0, 1, true)).then(w::acquire(2)).then(w::acquire(3))
    .then(w::reportFailure(2, Set(0), -1)).expect(not(w::canSettle(w::state, 0)))
    .then(w::reportFailure(3, Set(0), -1)).then(w::settle(0))
    .expect(w::didJoinedReturn and w::state.pos.get(0) == 1 and w::viol == Set())

  // Approved R24 returns to the last implementer even when it is a later group.
  run forwardReturnFindingTest = w::initPlan(stale).then(w::startTask(0)).then(w::acquire(0))
    .then(w::reportFailure(0, Set(0), -1)).then(w::settle(0))
    .expect(not(w::onlyAllowedStarts) and w::viol == Set("onlyAllowedStarts"))

  // R7 protects a Done task from return, but approved R24 still removes the verdict.
  run doneTargetFailedAgainTest = w::initPlan(lateReturn).then(w::startTask(0))
    .then(passedGroup(0, 0, true)).then(w::startTask(1)).then(passedGroup(1, 1, false))
    .then(completeReports(0)).then(w::merge(0)).then(w::acquire(2))
    .then(w::reportFailure(2, Set(), 0)).then(w::settle(1)).then(w::acquire(1))
    .then(w::reportFailure(1, Set(0), -1)).then(w::settle(1))
    .expect(w::didStopNoReturn and w::state.passes == Set() and w::state.defects == 0 and
      w::doneStays and w::viol == Set())

  // Consume the optional owner actions before checking unconditional dead ends.
  action spentOwnerActions(p) = w::initPlan(p).then(w::stop(0)).then(w::restart(0))
  run mergeWaitCycleFindingTest = spentOwnerActions(mergeCycle).then(w::startTask(0))
    .then(passedGroup(0, 0, true)).then(w::ciReport(0, "pass"))
    .then(w::startTask(1)).then(passedGroup(1, 1, true)).then(w::ciReport(1, "pass"))
    .expect(not(w::completion) and w::noSilentStuck and w::viol == Set("completion"))
  run staleAttestationFindingTest = spentOwnerActions(stale).then(w::startTask(0))
    .then(passedGroup(0, 0, false)).then(passedGroup(0, 1, true)).then(w::ciReport(0, "pass"))
    .expect(w::didStalePass and not(w::completion) and w::viol == Set("completion"))
  run keyedAttesterFindingTest = spentOwnerActions(ineligible).then(w::startTask(0))
    .then(passedGroup(0, 0, true)).then(w::acquire(1)).then(w::reportFailure(1, Set(0), -1))
    .then(report(2, false)).then(w::settle(0)).then(passedGroup(0, 0, true))
    .then(w::acquire(1)).then(report(2, false)).then(w::ciReport(0, "pass"))
    .expect(not(w::completion) and w::viol == Set("completion"))

  run secondRetroFindingTest = independentMerger.then(w::refuseMerge(0))
    .then(passedGroup(0, 0, true)).then(passedGroup(0, 1, false)).then(completeReports(0))
    .then(w::merge(0)).expect(w::state.retros.get(0) == 2 and w::viol == Set("oneRetroPerMerge"))

  action variantGroup(t, s, pushes) = v::acquire(s).then(v::pass(s, pushes)).then(v::settle(t))
  run didSubstituteTest = v::initPlan(oldinput).then(v::startTask(0))
    .then(variantGroup(0, 0, true)).then(variantGroup(0, 1, false))
    .then(v::startTask(1)).then(variantGroup(1, 2, true)).then(v::acquire(3)).then(v::pass(3, false))
    .expect(v::didSubstitute and v::state.passes.exists(p =>
      p.step == 3 and p.agent == v::state.subst.get(3) and p.agent != 1) and v::viol == Set())
  run didConfirmTest = v::initPlan(stale).then(v::startTask(0))
    .then(variantGroup(0, 0, false)).then(variantGroup(0, 1, true))
    .then(v::confirm(0, 0)).then(v::acquire(0)).then(v::pass(0, false))
    .expect(v::didConfirm and v::viol == Set()).then(v::settle(0))
    .then(v::ciReport(0, "pass")).then(v::lastDone(0)).then(v::merge(0))
    .expect(v::didMerge and v::viol == Set())
  run didLateDefectTest = v::initPlan(lateReturn).then(v::startTask(0))
    .then(variantGroup(0, 0, true)).then(v::startTask(1)).then(variantGroup(1, 1, false))
    .then(v::ciReport(0, "pass")).then(v::lastDone(0)).then(v::merge(0)).then(v::acquire(2))
    .then(v::reportFailure(2, Set(), 0)).then(v::settle(1)).then(v::acquire(1))
    .then(v::reportFailure(1, Set(0), -1)).then(v::settle(1))
    .expect(v::didLateDefect and v::state.passes.size() == 1 and v::state.defects == 1 and
      not(v::didStopNoReturn) and v::viol == Set())

  run variantSecondRetroFindingTest = v::initPlan(independent).then(v::startTask(0))
    .then(variantGroup(0, 0, true)).then(variantGroup(0, 1, false))
    .then(v::ciReport(0, "pass")).then(v::lastDone(0)).then(v::refuseMerge(0))
    .then(variantGroup(0, 0, true)).then(variantGroup(0, 1, false))
    .then(v::ciReport(0, "pass")).then(v::lastDone(0)).then(v::merge(0))
    .expect(v::state.retros.get(0) == 2 and v::viol == Set("oneRetroPerMerge"))

  run variantCiWithoutFixFindingTest = v::initPlan(stopped).then(v::stop(0)).then(v::restart(0))
    .then(v::startTask(0)).then(variantGroup(0, 0, false)).then(v::ciReport(0, "fail")).then(v::ciNotice(0))
    .expect(not(v::completion) and v::noSilentStuck and v::viol == Set("completion"))

  run variantForwardReturnFindingTest = v::initPlan(stale).then(v::startTask(0)).then(v::acquire(0))
    .then(v::reportFailure(0, Set(0), -1)).then(v::settle(0))
    .expect(v::viol == Set("onlyAllowedStarts"))
    .then(variantGroup(0, 1, true)).then(v::confirm(0, 0)).then(variantGroup(0, 0, false))
    .then(v::ciReport(0, "pass")).then(v::lastDone(0)).then(v::merge(0))
    .expect(v::didMerge and v::viol == Set("onlyAllowedStarts"))

  // A certified input includes both external verdict heads. This can import
  // a sibling's cleanup into a branch that does not need that sibling.
  run variantSiblingCleanupFindingTest = v::initPlan(twowatch).then(v::startTask(0))
    .then(variantGroup(0, 0, true)).then(v::startTask(1)).then(variantGroup(1, 1, true))
    .then(v::startTask(2)).then(variantGroup(2, 2, false))
    .then(v::ciReport(0, "pass")).then(v::lastDone(0)).then(v::tellAttested(0)).then(v::takeHead(2))
    .then(v::confirm(2, 0)).then(v::acquire(2)).expect(not(v::canPass(v::state, 2, true)))
    .then(v::pass(2, false)).then(v::settle(2)).then(v::ciReport(2, "pass")).then(v::lastDone(2))
    .then(v::merge(2)).expect(v::state.mainSet.contains(11) and v::viol == Set("mergeOrder"))
}
