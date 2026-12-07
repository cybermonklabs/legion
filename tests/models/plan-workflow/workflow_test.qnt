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
  import plan_form.stepIds from "./plan_form"
  import plan_form.taskSteps from "./plan_form"
  import plan_form.implSteps from "./plan_form"
  import plan_form.positions from "./plan_form"
  import plan_form.partsOf from "./plan_form"
  import plan_form.subtree from "./plan_form"
  import plan_form.lineage from "./plan_form"
  import plan_form.needsOf from "./plan_form"
  import plan_form.taskAttests from "./plan_form"
  import plan_form.implTask from "./plan_form"
  import plan_form.holdsWork from "./plan_form"
  import plan_form.attestingStep from "./plan_form"
  import plan_form.Review from "./plan_form"
  import plan_form.Other from "./plan_form"
  import plan_form.REDUCE_ALL from "./plan_form"
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import examples.* from "./examples"
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = false,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as w from "./workflow"
  import workflow(PLANS = examplePlans, TEXTS = Set("variant"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = false,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as v from "./workflow"
  // The same texts under the reduction, with the scope `all`: every move of Legion runs to quiescence first.
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as wr from "./workflow"
  import workflow(PLANS = examplePlans, TEXTS = Set("variant"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as vr from "./workflow"
  // The approved text under the deeper run's reading of the reduction (deep.qnt): the moves of
  // REDUCE_CHAINS_UNCODED do not run to quiescence first, and every other move of Legion does.
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as wc from "./workflow"
  // Variant2: the variant's rules and the candidate rules for findings 1, 2 and 6 (README.md, "The five texts").
  import workflow(PLANS = examplePlans, TEXTS = Set("variant2"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = false,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as v2 from "./workflow"
  // Variant2, unreduced and reduced, and variant3, the second with its own rule v3-return-together in place of
  // v2-return-earlier (README.md, "The five texts"), on plan p6031 of the family ci_shape_1232 (examples.qnt,
  // `returnsTogether`, finding 8).
  import workflow(PLANS = [returnsTogether], TEXTS = Set("variant2"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as v2t from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("variant2"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as v2tr from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("variant3"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as v3 from "./workflow"
  // Variant4: variant3 with its own rule v4-return-ends-replay (README.md, "The five texts"), on plan p6031 of the
  // family ci_shape_1232 (examples.qnt, `returnsTogether`, finding 9).
  import workflow(PLANS = [returnsTogether], TEXTS = Set("variant4"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as v4 from "./workflow"

  pure def accepts(p) = w::accepts(p, "approved")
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
  // Variant2 refuses what the variant refuses.
  pure val variant2RefusalsTest = assert(examplePlans.foldl(true, (ok, p) =>
    ok and refusals(p, "variant2") == refusals(p, "variant")))
  // Variant3 refuses what the variant refuses.
  pure val variant3RefusalsTest = assert(examplePlans.concat([returnsTogether]).foldl(true, (ok, p) =>
    ok and refusals(p, "variant3") == refusals(p, "variant")))
  // Variant4 refuses what the variant refuses.
  pure val variant4RefusalsTest = assert(examplePlans.concat([returnsTogether]).foldl(true, (ok, p) =>
    ok and refusals(p, "variant4") == refusals(p, "variant")))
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
  // The facts that workflow.qnt computes once at init equal plan_form.qnt's definitions.
  pure def factsAgree(p) = {
    val i = w::facts(w::planSetup(p, "approved"))
    val ts = taskIds(p)
    val ss = stepIds(p)
    and {
      i.tasks == ts, i.steps == ss,
      ss.forall(s => and {
        i.taskOf.get(s) == p.steps.get(s).task, i.roleOf.get(s) == p.steps.get(s).role,
        i.assignedOf.get(s) == p.steps.get(s).agent, i.posOf.get(s) == p.steps.get(s).pos,
        i.targetsOf.get(s) == targets(p, s), i.attesting.contains(s) == attestingStep(p, s)
      }),
      ts.forall(t => and {
        i.stepsOf.get(t) == taskSteps(p, t), i.implOf.get(t) == implSteps(p, t),
        i.positionsOf.get(t) == positions(p, t), i.ngroups.get(t) == groups(p, t),
        to(-1, groups(p, t)).forall(g => i.groupAt.get((t, g)) == group(p, t, g)),
        i.attesters.get(t) == attestersOf(p, t),
        ts.forall(j => i.attestedBy.get(t).contains(j) == taskAttests(p, t, j)),
        i.needs.get(t) == needsOf(p, t).intersect(ts), i.parent.get(t) == p.tasks.get(t).parent,
        i.parts.get(t) == partsOf(p, t), i.subtree.get(t) == subtree(p, t),
        i.upstream.get(t) == upstream(p, t),
        ts.forall(j => i.downstream.get(j).contains(t) == (t != j and upstream(p, t).contains(j))),
        i.tracked.get(t) == upstream(p, t).filter(j => holdsWork(p, j) and attestersOf(p, j) != Set()),
        i.sub.contains(t) == p.tasks.get(t).sub, i.added.contains(t) == p.tasks.get(t).added,
        i.initial.contains(t) == not(lineage(p, t).exists(j => p.tasks.get(j).added)),
        i.mergesBy.contains(t) == mergesBy(p, t), i.implTasks.contains(t) == implTask(p, t),
        i.firstImpl.get(t) == firstImpl(p, t), i.lastImpl.get(t) == lastImpl(p, t)
      })
    }
  }
  pure val factsTest = assert(and {
    examplePlans.concat([returnsTogether]).foldl(true, (ok, p) => ok and factsAgree(p)),
    w::facts(w::planSetup(defaultPlan, "approved")).defaultShape == Set(0),
    w::facts(w::planSetup(independent, "approved")).defaultShape == Set(),
    w::facts(w::planSetup(nestedRepair, "approved")).addBranch.get(3) == Set(3),
    w::facts(w::planSetup(nestedRepair, "approved")).initial == Set(0, 1, 2)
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
    shapeIs(reviewByImplementer, 1, 0, 1, 3, 0, 1, 1),
    shapeIs(sharedImplementer, 2, 0, 1, 4, 1, 2, 1),
    shapeIs(shared, 2, 0, 1, 2, 1, 2, 1),
    shapeIs(returnsTogether, 3, 0, 1, 5, 0, 1, 2)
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

  // The two scopes of the reduction (README.md, "Reductions"), by the same moves on both instances: on
  // plan multitarget, step 0 is active and step 1 ready, and Legion's one move is acquire(1). Under
  // `chains+uncoded` (wc, the deeper run's) the agent of step 0 passes before it; under `all` (wr, the
  // fast check's) Legion acquires first, and the agent's pass is refused.
  run reduceScopeTest = all { wc::initPlan(multitarget), wr::initPlan(multitarget) }
    .then(all { wc::startTask(0), wr::startTask(0) }).then(all { wc::startTask(1), wr::startTask(1) })
    .then(all { wc::acquire(0), wr::acquire(0) })
    .expect(wc::state == wr::state and wr::legionMoves(wr::state) == Set(("acquire", wr::arg(1))))
    .then(all { wc::pass(0, true), wr::pass(0, true).fail() })
    .expect(wc::state.sst.get(0) == wc::Reported and wc::canAcquire(wc::state, 1) and wc::viol == Set())

  // Each finding below runs on the unreduced and on the reduced instance by the same
  // actions: every enabled Legion action fires before an agent's, the environment's or
  // the owner's act, which the reduction requires and the unreduced model allows.

  // Approved R24 returns to the last implementer even when it is a later group.
  run forwardReturnFindingTest = w::initPlan(stale).then(w::startTask(0)).then(w::acquire(0))
    .then(w::reportFailure(0, Set(0), -1)).then(w::settle(0))
    .expect(not(w::onlyAllowedStarts) and w::viol == Set("onlyAllowedStarts"))
  run forwardReturnReducedFindingTest = wr::initPlan(stale).then(wr::startTask(0)).then(wr::acquire(0))
    .then(wr::reportFailure(0, Set(0), -1)).then(wr::settle(0))
    .expect(not(wr::onlyAllowedStarts) and wr::viol == Set("onlyAllowedStarts"))

  // R7 protects a Done task from return, but approved R24 still removes the verdict.
  run doneTargetFailedAgainTest = w::initPlan(lateReturn).then(w::startTask(0)).then(w::acquire(0))
    .then(w::pass(0, true)).then(w::settle(0)).then(w::startTask(1)).then(w::acquire(1)).then(w::pass(1, false))
    .then(w::settle(1)).then(w::acquire(2)).then(w::ciReport(0, "pass")).then(w::lastDone(0)).then(w::merge(0))
    .then(w::reportFailure(2, Set(), 0)).then(w::settle(1)).then(w::acquire(1))
    .then(w::reportFailure(1, Set(0), -1)).then(w::settle(1))
    .expect(w::didStopNoReturn and w::state.passes == Set() and w::state.defects == 0 and
      w::doneStays and w::viol == Set())
  run doneTargetFailedAgainReducedTest = wr::initPlan(lateReturn).then(wr::startTask(0)).then(wr::acquire(0))
    .then(wr::pass(0, true)).then(wr::settle(0)).then(wr::startTask(1)).then(wr::acquire(1)).then(wr::pass(1, false))
    .then(wr::settle(1)).then(wr::acquire(2)).then(wr::ciReport(0, "pass")).then(wr::lastDone(0)).then(wr::merge(0))
    .then(wr::reportFailure(2, Set(), 0)).then(wr::settle(1)).then(wr::acquire(1))
    .then(wr::reportFailure(1, Set(0), -1)).then(wr::settle(1))
    .expect(wr::didStopNoReturn and wr::state.passes == Set() and wr::state.defects == 0 and
      wr::doneStays and wr::viol == Set())

  // Finding 7: a later version keeps a restarted attester's pass on a Done target (R16), until the
  // attester fails that target again (R24); the target does not return (R7), and the attesting task
  // merges its work with no current pass. Plan multitarget is done-target-restart (examples.qnt).
  run doneTargetRestartFindingTest = w::initPlan(multitarget).then(w::startTask(0)).then(w::startTask(1))
    .then(w::acquire(0)).then(w::acquire(1)).then(w::pass(0, true)).then(w::settle(0)).then(w::pass(1, true))
    .then(w::settle(1)).then(w::startTask(2)).then(w::acquire(2)).then(w::pass(2, false)).then(w::settle(2))
    .then(w::ciReport(0, "pass")).then(w::lastDone(0)).then(w::stop(2)).then(w::restart(2)).then(w::startTask(2))
    .expect(w::state.passes.map(p => p.target) == Set(0))
    .then(w::acquire(2)).then(w::reportFailure(2, Set(0, 1), -1)).then(w::settle(2))
    .expect(w::state.passes == Set() and w::viol == Set())
    .then(w::acquire(1)).then(w::pass(1, true)).then(w::settle(1)).then(w::rejoin(2)).then(w::acquire(2))
    .then(w::pass(2, false)).then(w::settle(2)).then(w::tellAttested(1)).then(w::ciReport(1, "pass"))
    .then(w::lastDone(1)).then(w::ciReport(2, "pass")).then(w::lastDone(2)).then(w::merge(2))
    .expect(w::didMerge and not(w::attestedMerge) and w::viol == Set("attestedMerge"))
  run doneTargetRestartReducedFindingTest = wr::initPlan(multitarget).then(wr::startTask(0)).then(wr::startTask(1))
    .then(wr::acquire(0)).then(wr::acquire(1)).then(wr::pass(0, true)).then(wr::settle(0)).then(wr::pass(1, true))
    .then(wr::settle(1)).then(wr::startTask(2)).then(wr::acquire(2)).then(wr::pass(2, false)).then(wr::settle(2))
    .then(wr::ciReport(0, "pass")).then(wr::lastDone(0)).then(wr::stop(2)).then(wr::restart(2)).then(wr::startTask(2))
    .expect(wr::state.passes.map(p => p.target) == Set(0))
    .then(wr::acquire(2)).then(wr::reportFailure(2, Set(0, 1), -1)).then(wr::settle(2))
    .expect(wr::state.passes == Set() and wr::viol == Set())
    .then(wr::acquire(1)).then(wr::pass(1, true)).then(wr::settle(1)).then(wr::rejoin(2)).then(wr::acquire(2))
    .then(wr::pass(2, false)).then(wr::settle(2)).then(wr::tellAttested(1)).then(wr::ciReport(1, "pass"))
    .then(wr::lastDone(1)).then(wr::ciReport(2, "pass")).then(wr::lastDone(2)).then(wr::merge(2))
    .expect(wr::didMerge and not(wr::attestedMerge) and wr::viol == Set("attestedMerge"))
  // The same acts under the variant, with the notices of the new attested heads that Legion sends
  // after the first pass: the failure of the Done target is a late defect and keeps its pass (F-C).
  run variantDoneTargetRestartTest = v::initPlan(multitarget).then(v::startTask(0)).then(v::startTask(1))
    .then(v::acquire(0)).then(v::acquire(1)).then(v::pass(0, true)).then(v::settle(0)).then(v::pass(1, true))
    .then(v::settle(1)).then(v::startTask(2)).then(v::acquire(2)).then(v::pass(2, false)).then(v::settle(2))
    .then(v::tellAttested(0)).then(v::tellAttested(1)).then(v::ciReport(0, "pass")).then(v::lastDone(0))
    .then(v::stop(2)).then(v::restart(2)).then(v::startTask(2)).expect(v::state.passes.map(p => p.target) == Set(0))
    .then(v::acquire(2)).then(v::reportFailure(2, Set(0, 1), -1)).then(v::settle(2))
    .expect(v::state.passes.map(p => p.target) == Set(0) and v::didLateDefect and v::viol == Set())
    .then(v::acquire(1)).then(v::pass(1, true)).then(v::settle(1)).then(v::rejoin(2)).then(v::acquire(2))
    .then(v::pass(2, false)).then(v::settle(2)).then(v::tellAttested(1)).then(v::ciReport(1, "pass"))
    .then(v::lastDone(1)).then(v::ciReport(2, "pass")).then(v::lastDone(2)).then(v::merge(2))
    .expect(v::didMerge and v::attestedMerge and v::viol == Set())
  run variantDoneTargetRestartReducedTest = vr::initPlan(multitarget).then(vr::startTask(0)).then(vr::startTask(1))
    .then(vr::acquire(0)).then(vr::acquire(1)).then(vr::pass(0, true)).then(vr::settle(0)).then(vr::pass(1, true))
    .then(vr::settle(1)).then(vr::startTask(2)).then(vr::acquire(2)).then(vr::pass(2, false)).then(vr::settle(2))
    .then(vr::tellAttested(0)).then(vr::tellAttested(1)).then(vr::ciReport(0, "pass")).then(vr::lastDone(0))
    .then(vr::stop(2)).then(vr::restart(2)).then(vr::startTask(2)).expect(vr::state.passes.map(p => p.target) == Set(0))
    .then(vr::acquire(2)).then(vr::reportFailure(2, Set(0, 1), -1)).then(vr::settle(2))
    .expect(vr::state.passes.map(p => p.target) == Set(0) and vr::didLateDefect and vr::viol == Set())
    .then(vr::acquire(1)).then(vr::pass(1, true)).then(vr::settle(1)).then(vr::rejoin(2)).then(vr::acquire(2))
    .then(vr::pass(2, false)).then(vr::settle(2)).then(vr::tellAttested(1)).then(vr::ciReport(1, "pass"))
    .then(vr::lastDone(1)).then(vr::ciReport(2, "pass")).then(vr::lastDone(2)).then(vr::merge(2))
    .expect(vr::didMerge and vr::attestedMerge and vr::viol == Set())

  // Each dead end below first spends the owner's one stop and one later version, which
  // could otherwise end it; the owner acts only while Legion is quiet.
  run mergeWaitCycleFindingTest = w::initPlan(mergeCycle).then(w::startTask(0)).then(w::startTask(1))
    .then(w::acquire(0)).then(w::acquire(1)).then(w::stop(0)).then(w::restart(0)).then(w::startTask(0))
    .then(w::acquire(0)).then(w::pass(0, true)).then(w::settle(0)).then(w::pass(1, true)).then(w::settle(1))
    .then(w::ciReport(0, "pass")).then(w::ciReport(1, "pass"))
    .expect(not(w::completion) and w::noSilentStuck and w::viol == Set())
  run mergeWaitCycleReducedFindingTest = wr::initPlan(mergeCycle).then(wr::startTask(0)).then(wr::startTask(1))
    .then(wr::acquire(0)).then(wr::acquire(1)).then(wr::stop(0)).then(wr::restart(0)).then(wr::startTask(0))
    .then(wr::acquire(0)).then(wr::pass(0, true)).then(wr::settle(0)).then(wr::pass(1, true)).then(wr::settle(1))
    .then(wr::ciReport(0, "pass")).then(wr::ciReport(1, "pass"))
    .expect(not(wr::completion) and wr::noSilentStuck and wr::viol == Set())

  run staleAttestationFindingTest = w::initPlan(stale).then(w::startTask(0)).then(w::acquire(0)).then(w::stop(0))
    .then(w::restart(0)).then(w::startTask(0)).then(w::acquire(0)).then(w::pass(0, false)).then(w::settle(0))
    .then(w::acquire(1)).then(w::pass(1, true)).then(w::settle(0)).then(w::ciReport(0, "pass"))
    .expect(w::didStalePass and not(w::completion) and w::viol == Set())
  run staleAttestationReducedFindingTest = wr::initPlan(stale).then(wr::startTask(0)).then(wr::acquire(0)).then(wr::stop(0))
    .then(wr::restart(0)).then(wr::startTask(0)).then(wr::acquire(0)).then(wr::pass(0, false)).then(wr::settle(0))
    .then(wr::acquire(1)).then(wr::pass(1, true)).then(wr::settle(0)).then(wr::ciReport(0, "pass"))
    .expect(wr::didStalePass and not(wr::completion) and wr::viol == Set())

  run keyedAttesterFindingTest = w::initPlan(ineligible).then(w::startTask(0)).then(w::acquire(0)).then(w::stop(0))
    .then(w::restart(0)).then(w::startTask(0)).then(w::acquire(0)).then(w::pass(0, true)).then(w::settle(0))
    .then(w::acquire(1)).then(w::acquire(2)).then(w::reportFailure(1, Set(0), -1)).then(w::pass(2, false))
    .then(w::settle(0)).then(w::acquire(0)).then(w::pass(0, true)).then(w::settle(0)).then(w::acquire(1))
    .then(w::acquire(2)).then(w::pass(2, false)).then(w::ciReport(0, "pass"))
    .expect(not(w::completion) and w::viol == Set())
  run keyedAttesterReducedFindingTest = wr::initPlan(ineligible).then(wr::startTask(0)).then(wr::acquire(0)).then(wr::stop(0))
    .then(wr::restart(0)).then(wr::startTask(0)).then(wr::acquire(0)).then(wr::pass(0, true)).then(wr::settle(0))
    .then(wr::acquire(1)).then(wr::acquire(2)).then(wr::reportFailure(1, Set(0), -1)).then(wr::pass(2, false))
    .then(wr::settle(0)).then(wr::acquire(0)).then(wr::pass(0, true)).then(wr::settle(0)).then(wr::acquire(1))
    .then(wr::acquire(2)).then(wr::pass(2, false)).then(wr::ciReport(0, "pass"))
    .expect(not(wr::completion) and wr::viol == Set())

  // R13: the last step starts the retro with the merger, so a refused merge and a second
  // pass of the last step start a second retro for one merge.
  run secondRetroFindingTest = w::initPlan(independent).then(w::startTask(0)).then(w::acquire(0))
    .then(w::pass(0, true)).then(w::settle(0)).then(w::acquire(1)).then(w::pass(1, false)).then(w::settle(0))
    .then(w::ciReport(0, "pass")).then(w::lastDone(0)).then(w::refuseMerge(0)).then(w::acquire(0))
    .then(w::pass(0, true)).then(w::settle(0)).then(w::acquire(1)).then(w::pass(1, false)).then(w::settle(0))
    .then(w::ciReport(0, "pass")).then(w::lastDone(0)).then(w::merge(0))
    .expect(w::state.retros.get(0) == 2 and w::viol == Set("oneRetroPerMerge"))
  run secondRetroReducedFindingTest = wr::initPlan(independent).then(wr::startTask(0)).then(wr::acquire(0))
    .then(wr::pass(0, true)).then(wr::settle(0)).then(wr::acquire(1)).then(wr::pass(1, false)).then(wr::settle(0))
    .then(wr::ciReport(0, "pass")).then(wr::lastDone(0)).then(wr::refuseMerge(0)).then(wr::acquire(0))
    .then(wr::pass(0, true)).then(wr::settle(0)).then(wr::acquire(1)).then(wr::pass(1, false)).then(wr::settle(0))
    .then(wr::ciReport(0, "pass")).then(wr::lastDone(0)).then(wr::merge(0))
    .expect(wr::state.retros.get(0) == 2 and wr::viol == Set("oneRetroPerMerge"))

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

  run variantSecondRetroFindingTest = v::initPlan(independent).then(v::startTask(0)).then(v::acquire(0))
    .then(v::pass(0, true)).then(v::settle(0)).then(v::acquire(1)).then(v::pass(1, false)).then(v::settle(0))
    .then(v::tellAttested(0)).then(v::ciReport(0, "pass")).then(v::lastDone(0)).then(v::refuseMerge(0))
    .then(v::acquire(0)).then(v::pass(0, true)).then(v::settle(0)).then(v::acquire(1)).then(v::pass(1, false))
    .then(v::settle(0)).then(v::tellAttested(0)).then(v::ciReport(0, "pass")).then(v::lastDone(0)).then(v::merge(0))
    .expect(v::state.retros.get(0) == 2 and v::viol == Set("oneRetroPerMerge"))
  run variantSecondRetroReducedFindingTest = vr::initPlan(independent).then(vr::startTask(0)).then(vr::acquire(0))
    .then(vr::pass(0, true)).then(vr::settle(0)).then(vr::acquire(1)).then(vr::pass(1, false)).then(vr::settle(0))
    .then(vr::tellAttested(0)).then(vr::ciReport(0, "pass")).then(vr::lastDone(0)).then(vr::refuseMerge(0))
    .then(vr::acquire(0)).then(vr::pass(0, true)).then(vr::settle(0)).then(vr::acquire(1)).then(vr::pass(1, false))
    .then(vr::settle(0)).then(vr::tellAttested(0)).then(vr::ciReport(0, "pass")).then(vr::lastDone(0)).then(vr::merge(0))
    .expect(vr::state.retros.get(0) == 2 and vr::viol == Set("oneRetroPerMerge"))

  // A failed CI check on a task with no implementer: no fix can start; the owner is told.
  run variantCiWithoutFixFindingTest = v::initPlan(stopped).then(v::startTask(0)).then(v::acquire(0))
    .then(v::stop(0)).then(v::restart(0)).then(v::startTask(0)).then(v::acquire(0)).then(v::pass(0, false))
    .then(v::settle(0)).then(v::ciReport(0, "fail")).then(v::ciNotice(0))
    .expect(not(v::completion) and v::noSilentStuck and v::viol == Set())
  run variantCiWithoutFixReducedFindingTest = vr::initPlan(stopped).then(vr::startTask(0)).then(vr::acquire(0))
    .then(vr::stop(0)).then(vr::restart(0)).then(vr::startTask(0)).then(vr::acquire(0)).then(vr::pass(0, false))
    .then(vr::settle(0)).then(vr::ciReport(0, "fail")).then(vr::ciNotice(0))
    .expect(not(vr::completion) and vr::noSilentStuck and vr::viol == Set())

  run variantForwardReturnFindingTest = v::initPlan(stale).then(v::startTask(0)).then(v::acquire(0))
    .then(v::reportFailure(0, Set(0), -1)).then(v::settle(0)).expect(v::viol == Set("onlyAllowedStarts"))
    .then(v::acquire(1)).then(v::pass(1, true)).then(v::settle(0)).then(v::confirm(0, 0)).then(v::acquire(0))
    .then(v::pass(0, false)).then(v::settle(0)).then(v::tellAttested(0)).then(v::ciReport(0, "pass"))
    .then(v::lastDone(0)).then(v::merge(0)).expect(v::didMerge and v::viol == Set("onlyAllowedStarts"))
  run variantForwardReturnReducedFindingTest = vr::initPlan(stale).then(vr::startTask(0)).then(vr::acquire(0))
    .then(vr::reportFailure(0, Set(0), -1)).then(vr::settle(0)).expect(vr::viol == Set("onlyAllowedStarts"))
    .then(vr::acquire(1)).then(vr::pass(1, true)).then(vr::settle(0)).then(vr::confirm(0, 0)).then(vr::acquire(0))
    .then(vr::pass(0, false)).then(vr::settle(0)).then(vr::tellAttested(0)).then(vr::ciReport(0, "pass"))
    .then(vr::lastDone(0)).then(vr::merge(0)).expect(vr::didMerge and vr::viol == Set("onlyAllowedStarts"))

  // The attested head Legion offers is A's own head, so T's cleanup stays on T's branch:
  // R needs only A, and its merge holds no commit of T.
  run variantSiblingCleanupTest = v::initPlan(twowatch).then(v::startTask(0)).then(v::acquire(0))
    .then(v::pass(0, true)).then(v::settle(0)).then(v::startTask(1)).then(v::startTask(2)).then(v::acquire(1))
    .then(v::acquire(2)).then(v::pass(1, true)).then(v::settle(1)).then(v::pass(2, false)).then(v::settle(2))
    .then(v::tellAttested(0)).then(v::takeHead(2)).then(v::ciReport(0, "pass")).then(v::lastDone(0))
    .then(v::ciReport(2, "pass")).then(v::lastDone(2)).then(v::merge(2))
    .expect(v::state.head.get(1).contains(11) and not(v::state.mainSet.contains(11)) and v::viol == Set())
  run variantSiblingCleanupReducedTest = vr::initPlan(twowatch).then(vr::startTask(0)).then(vr::acquire(0))
    .then(vr::pass(0, true)).then(vr::settle(0)).then(vr::startTask(1)).then(vr::startTask(2)).then(vr::acquire(1))
    .then(vr::acquire(2)).then(vr::pass(1, true)).then(vr::settle(1)).then(vr::pass(2, false)).then(vr::settle(2))
    .then(vr::tellAttested(0)).then(vr::takeHead(2)).then(vr::ciReport(0, "pass")).then(vr::lastDone(0))
    .then(vr::ciReport(2, "pass")).then(vr::lastDone(2)).then(vr::merge(2))
    .expect(vr::state.head.get(1).contains(11) and not(vr::state.mainSet.contains(11)) and vr::viol == Set())

  // Variant2's candidate rules (README.md, "The five texts"), each by the acts of its finding above.
  // v2-return-earlier: the failed test before the implementation step returns nothing, and the task goes on to the
  // implementation; the test runs again on it (`confirm`), and the task merges with that pass.
  run variant2ReturnEarlierTest = v2::initPlan(stale).then(v2::startTask(0)).then(v2::acquire(0))
    .then(v2::reportFailure(0, Set(0), -1)).then(v2::settle(0))
    .expect(v2::onlyAllowedStarts and v2::state.sst.get(1) == v2::Ready and v2::state.passes == Set() and
      v2::viol == Set())
    .then(v2::acquire(1)).then(v2::pass(1, true)).then(v2::settle(0)).then(v2::confirm(0, 0)).then(v2::acquire(0))
    .then(v2::pass(0, false)).then(v2::settle(0)).then(v2::tellAttested(0)).then(v2::ciReport(0, "pass"))
    .then(v2::lastDone(0)).then(v2::merge(0)).expect(v2::didMerge and v2::viol == Set())
  // v2-retro-once: after GitHub refused the merge, the second pass of the last step starts the merger alone.
  run variant2RetroOnceTest = v2::initPlan(independent).then(v2::startTask(0)).then(v2::acquire(0))
    .then(v2::pass(0, true)).then(v2::settle(0)).then(v2::acquire(1)).then(v2::pass(1, false)).then(v2::settle(0))
    .then(v2::tellAttested(0)).then(v2::ciReport(0, "pass")).then(v2::lastDone(0)).then(v2::refuseMerge(0))
    .then(v2::acquire(0)).then(v2::pass(0, true)).then(v2::settle(0)).then(v2::acquire(1)).then(v2::pass(1, false))
    .then(v2::settle(0)).then(v2::tellAttested(0)).then(v2::ciReport(0, "pass")).then(v2::lastDone(0)).then(v2::merge(0))
    .expect(v2::state.retros.get(0) == 1 and v2::oneRetroPerMerge and v2::viol == Set())
  // v2-ci-stop: the failed CI result on the task with no implementation step stops it, and its owner is told.
  run variant2CiStopTest = v2::initPlan(stopped).then(v2::startTask(0)).then(v2::acquire(0))
    .then(v2::stop(0)).then(v2::restart(0)).then(v2::startTask(0)).then(v2::acquire(0)).then(v2::pass(0, false))
    .then(v2::settle(0)).then(v2::ciReport(0, "fail")).then(v2::ciNotice(0))
    .expect(v2::completion and v2::didStopNoReturn and v2::viol == Set())
  // Finding 8 (README.md, "Findings"): variant2's counterexample of onlyAllowedStarts on plan p6031 of the family. Task
  // 1's tester runs again on the second implementer's commit (`confirm`), and it and task 0's tester both fail task 1:
  // one settle returns task 1 twice, each return alone, to its first implementation step for its own tester's failure
  // (v2-return-earlier) and to its last one for task 0's (R24), so that both implementation steps are Ready.
  run returnsTogetherFindingTest = v2t::initPlan(returnsTogether).then(v2t::startTask(2)).then(v2t::startTask(1))
    .then(v2t::acquire(4)).then(v2t::acquire(1)).then(v2t::pass(4, false)).then(v2t::settle(2))
    .then(v2t::ciReport(2, "pass")).then(v2t::lastDone(2)).then(v2t::pass(1, true)).then(v2t::settle(1))
    .then(v2t::acquire(2)).then(v2t::pass(2, false)).then(v2t::settle(1)).then(v2t::acquire(3))
    .then(v2t::reportFailure(3, Set(), 1)).then(v2t::settle(1)).then(v2t::acquire(2)).then(v2t::pass(2, false))
    .then(v2t::settle(1)).then(v2t::acquire(3)).then(v2t::pass(3, true)).then(v2t::settle(1)).then(v2t::startTask(0))
    .then(v2t::confirm(1, 1)).then(v2t::acquire(0)).then(v2t::acquire(2)).then(v2t::reportFailure(0, Set(1), -1))
    .then(v2t::reportFailure(2, Set(1), -1)).then(v2t::settle(0))
    .expect(not(v2t::onlyAllowedStarts) and v2t::state.sst.get(1) == v2t::Ready and
      v2t::state.sst.get(3) == v2t::Ready and v2t::viol == Set("onlyAllowedStarts"))
  run returnsTogetherReducedFindingTest = v2tr::initPlan(returnsTogether).then(v2tr::startTask(2))
    .then(v2tr::startTask(1)).then(v2tr::acquire(4)).then(v2tr::acquire(1)).then(v2tr::pass(4, false))
    .then(v2tr::settle(2)).then(v2tr::ciReport(2, "pass")).then(v2tr::lastDone(2)).then(v2tr::pass(1, true))
    .then(v2tr::settle(1)).then(v2tr::acquire(2)).then(v2tr::pass(2, false)).then(v2tr::settle(1))
    .then(v2tr::acquire(3)).then(v2tr::reportFailure(3, Set(), 1)).then(v2tr::settle(1)).then(v2tr::acquire(2))
    .then(v2tr::pass(2, false)).then(v2tr::settle(1)).then(v2tr::acquire(3)).then(v2tr::pass(3, true))
    .then(v2tr::settle(1)).then(v2tr::startTask(0)).then(v2tr::confirm(1, 1)).then(v2tr::acquire(0))
    .then(v2tr::acquire(2)).then(v2tr::reportFailure(0, Set(1), -1)).then(v2tr::reportFailure(2, Set(1), -1))
    .then(v2tr::settle(0))
    .expect(not(v2tr::onlyAllowedStarts) and v2tr::state.sst.get(1) == v2tr::Ready and
      v2tr::state.sst.get(3) == v2tr::Ready and v2tr::viol == Set("onlyAllowedStarts"))
  // v3-return-together (finding 8, README.md, "Findings"): the acts of variant2's counterexample on plan p6031. Task 1's
  // tester runs again on the second implementer's commit (`confirm`), and it and task 0's tester both fail task 1 in
  // one settle: task 1 goes back to the earliest step that either names, its first implementation step, and its later
  // steps are reset, so that only that step is Ready. Task 1 runs again, task 0's tester reads it again (`rejoin`),
  // and task 0 merges.
  run variant3ReturnTogetherTest = v3::initPlan(returnsTogether).then(v3::startTask(2)).then(v3::startTask(1))
    .then(v3::acquire(4)).then(v3::acquire(1)).then(v3::pass(4, false)).then(v3::settle(2))
    .then(v3::ciReport(2, "pass")).then(v3::lastDone(2)).then(v3::pass(1, true)).then(v3::settle(1))
    .then(v3::acquire(2)).then(v3::pass(2, false)).then(v3::settle(1)).then(v3::acquire(3))
    .then(v3::reportFailure(3, Set(), 1)).then(v3::settle(1)).then(v3::acquire(2)).then(v3::pass(2, false))
    .then(v3::settle(1)).then(v3::acquire(3)).then(v3::pass(3, true)).then(v3::settle(1)).then(v3::startTask(0))
    .then(v3::confirm(1, 1)).then(v3::acquire(0)).then(v3::acquire(2)).then(v3::reportFailure(0, Set(1), -1))
    .then(v3::reportFailure(2, Set(1), -1)).then(v3::settle(0))
    .expect(v3::onlyAllowedStarts and v3::state.pos.get(1) == 0 and v3::state.sst.get(1) == v3::Ready and
      v3::state.sst.get(2) == v3::Idle and v3::state.sst.get(3) == v3::Idle and v3::state.rep.get(2) == v3::noRep and
      v3::state.rep.get(3) == v3::noRep and v3::state.waitOn.get(0) == Set(1) and v3::viol == Set())
    .then(v3::acquire(1)).then(v3::pass(1, true)).then(v3::settle(1)).then(v3::acquire(2)).then(v3::pass(2, false))
    .then(v3::settle(1)).then(v3::acquire(3)).then(v3::pass(3, true)).then(v3::settle(1)).then(v3::confirm(1, 1))
    .then(v3::rejoin(0)).then(v3::acquire(0)).then(v3::acquire(2)).then(v3::pass(0, false)).then(v3::pass(2, false))
    .then(v3::settle(0)).then(v3::settle(1)).then(v3::tellAttested(1)).then(v3::ciReport(1, "pass"))
    .then(v3::lastDone(1)).then(v3::ciReport(0, "pass")).then(v3::lastDone(0)).then(v3::merge(0))
    .expect(v3::didMerge and v3::viol == Set())
  // v4-return-ends-replay (finding 9, README.md, "Findings"): the acts of TLC's counterexample of completion in
  // variant3 on plan p6031, with the CI passes that reduction R1 gave there as CI's reports. Task 0's tester fails task
  // 1 while a replay of task 1's tester is open (`confirm`), and the settle that returns task 1 to its last
  // implementation step ends the replay: the replayed tester goes back to its report, with its old pass. Once task 1
  // passes its last step again, that stale pass makes the tester run again (`staleStep`, `confirm`) at the head that
  // holds the rework; task 0's tester reads task 1 again (`rejoin`), both tasks are done and the issue closes.
  run variant4ReturnEndsReplayTest = v4::initPlan(returnsTogether).then(v4::startTask(1)).then(v4::startTask(2))
    .then(v4::acquire(1)).then(v4::acquire(4)).then(v4::pass(1, true)).then(v4::settle(1)).then(v4::pass(4, false))
    .then(v4::settle(2)).then(v4::ciReport(2, "pass")).then(v4::acquire(2)).then(v4::lastDone(2))
    .then(v4::pass(2, false)).then(v4::settle(1)).then(v4::acquire(3)).then(v4::pass(3, true)).then(v4::settle(1))
    .then(v4::startTask(0)).then(v4::confirm(1, 1)).then(v4::acquire(2)).then(v4::reportFailure(2, Set(1), -1))
    .then(v4::settle(1)).then(v4::acquire(1)).then(v4::pass(1, true)).then(v4::settle(1)).then(v4::acquire(2))
    .then(v4::pass(2, false)).then(v4::settle(1)).then(v4::acquire(3)).then(v4::acquire(0)).then(v4::pass(3, true))
    .then(v4::settle(1)).then(v4::confirm(1, 1)).then(v4::reportFailure(0, Set(1), -1)).then(v4::settle(0))
    .expect(v4::state.pos.get(1) == 2 and v4::state.probe.get(1) == Set() and v4::state.sst.get(3) == v4::Ready and
      v4::state.sst.get(2) == v4::Reported and v4::state.rep.get(2).ok and
      v4::state.rep.get(2).rd == Set(11, 12, 31) and
      v4::state.passes.contains({ step: 2, target: 1, rd: Set(11, 12, 31), agent: 3 }) and
      v4::state.waitOn.get(0) == Set(1) and v4::viol == Set())
    .then(v4::acquire(3)).then(v4::pass(3, true)).then(v4::settle(1))
    .expect(v4::state.phase.get(1) == v4::Last and v4::staleSteps(v4::state, 1) == Set(2) and
      v4::canConfirm(v4::state, 1, 1))
    .then(v4::confirm(1, 1))
    .expect(v4::state.probe.get(1) == Set(2) and v4::state.sst.get(2) == v4::Ready and
      v4::state.head.get(1) == Set(11, 12, 31, 32, 33) and v4::state.base.get(1) == v4::state.head.get(1))
    .then(v4::acquire(2)).then(v4::pass(2, false))
    .expect(v4::state.passes.contains({ step: 2, target: 1, rd: Set(11, 12, 31, 32, 33), agent: 3 }))
    .then(v4::settle(1)).then(v4::rejoin(0)).then(v4::acquire(0)).then(v4::pass(0, false)).then(v4::settle(0))
    .then(v4::tellAttested(1)).then(v4::ciReport(1, "pass")).then(v4::lastDone(1)).then(v4::ciReport(0, "pass"))
    .then(v4::lastDone(0)).then(v4::merge(0)).then(v4::close)
    .expect(v4::completion and v4::state.closed and v4::state.phase.get(0) == v4::Done and
      v4::state.phase.get(1) == v4::Done and v4::viol == Set())
}
