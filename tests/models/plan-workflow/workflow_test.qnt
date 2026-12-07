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
  // The approved text, which states dispatch://INFRA-3570/spec at version 40: unreduced, and reduced with the scope
  // `all`, where every move of Legion runs to quiescence first.
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = false,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as w from "./workflow"
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as wr from "./workflow"
  // The approved text under the deeper run's reading of the reduction (deep.qnt): the moves of
  // REDUCE_CHAINS_UNCODED do not run to quiescence first, and every other move of Legion does.
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as wc from "./workflow"
  // The approved text on plan p6031 of the family ci_shape_1232 (examples.qnt, `returnsTogether`, findings 8 and 9).
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as wt from "./workflow"
  // v37, the text of root spec version 37, which only the tests of findings 1 to 7 run (README.md, "Findings"),
  // unreduced and reduced with the scope `all`.
  import workflow(PLANS = examplePlans, TEXTS = Set("v37"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = false,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as v37 from "./workflow"
  import workflow(PLANS = examplePlans, TEXTS = Set("v37"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as v37r from "./workflow"

  pure def accepts(p) = w::accepts(p, "approved")
  // Every cycle of needs is a cycle of waits too.
  pure val cycleTest = assert(refusals(plainCycle, "approved") == Set("cycle", "wait-cycle") and accepts(shared))
  // A need of a part of another task is refused; needs-part's is a cycle of waits too, needs-added-part's is not.
  pure val needsPartTest = assert(and {
    refusals(needsPart, "approved") == Set("needs-part", "wait-cycle"),
    refusals(needsAddedPart, "approved") == Set("needs-part"), accepts(nested)
  })
  pure val stepsAndOwnerTest = assert(refusals(stepsAndOwner, "approved") == Set("steps-and-owner") and accepts(nested))
  pure val unattestedTest = assert(refusals(noAttester, "approved") == Set("unattested") and accepts(independent))
  // Any attester with the key of an implementation step of its target is refused.
  pure val attesterKeyedTest = assert(and {
    refusals(bothAuthor, "approved") == Set("attester-keyed"), refusals(ineligible, "approved") == Set("attester-keyed"),
    accepts(independent)
  })
  pure val mergeWaitTest = assert(refusals(refusedMerge, "approved").contains("merge-wait") and accepts(lateReturn))
  // Two joined steps with one key are not refused: R6 runs them one after the other (v-serialize-joined).
  pure val joinedKeyTest = assert(and { accepts(serial), accepts(serialClean), accepts(defaultPlan) })
  pure val waitCycleTest = assert(and {
    refusals(earlyMergeCycle, "approved") == Set("wait-cycle"), refusals(mergeCycle, "approved") == Set("wait-cycle"),
    accepts(attestation), accepts(nested)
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

  // Findings 1 to 7 (README.md, "Findings"): each runs in v37, the text of root spec version 37 that the model found
  // them in, on the unreduced and on the reduced instance by the same actions: every enabled Legion action fires
  // before an agent's, the environment's or the owner's act, which the reduction requires and the unreduced model
  // allows. Each fails unless the finding's property breaks at its end.

  // Finding 1: v37's R24 returns to the last implementer even when it is a later group.
  run forwardReturnFindingTest = v37::initPlan(stale).then(v37::startTask(0)).then(v37::acquire(0))
    .then(v37::reportFailure(0, Set(0), -1)).then(v37::settle(0))
    .expect(not(v37::onlyAllowedStarts) and v37::viol == Set("onlyAllowedStarts"))
  run forwardReturnReducedFindingTest = v37r::initPlan(stale).then(v37r::startTask(0)).then(v37r::acquire(0))
    .then(v37r::reportFailure(0, Set(0), -1)).then(v37r::settle(0))
    .expect(not(v37r::onlyAllowedStarts) and v37r::viol == Set("onlyAllowedStarts"))

  // Finding 7, its first half: R7 protects a Done task from return, but v37's R24 still removes the verdict, and the
  // attesting task, alone, stops with its owner told.
  run doneTargetFailedAgainTest = v37::initPlan(lateReturn).then(v37::startTask(0)).then(v37::acquire(0))
    .then(v37::pass(0, true)).then(v37::settle(0)).then(v37::startTask(1)).then(v37::acquire(1))
    .then(v37::pass(1, false)).then(v37::settle(1)).then(v37::acquire(2)).then(v37::ciReport(0, "pass"))
    .then(v37::lastDone(0)).then(v37::merge(0)).then(v37::reportFailure(2, Set(), 0)).then(v37::settle(1))
    .then(v37::acquire(1)).then(v37::reportFailure(1, Set(0), -1)).then(v37::settle(1))
    .expect(v37::didStopNoReturn and v37::state.passes == Set() and v37::state.defects == 0 and
      v37::doneStays and v37::viol == Set())
  run doneTargetFailedAgainReducedTest = v37r::initPlan(lateReturn).then(v37r::startTask(0)).then(v37r::acquire(0))
    .then(v37r::pass(0, true)).then(v37r::settle(0)).then(v37r::startTask(1)).then(v37r::acquire(1))
    .then(v37r::pass(1, false)).then(v37r::settle(1)).then(v37r::acquire(2)).then(v37r::ciReport(0, "pass"))
    .then(v37r::lastDone(0)).then(v37r::merge(0)).then(v37r::reportFailure(2, Set(), 0)).then(v37r::settle(1))
    .then(v37r::acquire(1)).then(v37r::reportFailure(1, Set(0), -1)).then(v37r::settle(1))
    .expect(v37r::didStopNoReturn and v37r::state.passes == Set() and v37r::state.defects == 0 and
      v37r::doneStays and v37r::viol == Set())

  // Finding 7: a later version keeps a restarted attester's pass on a Done target (R16), until the
  // attester fails that target again (R24); the target does not return (R7), and the attesting task
  // merges its work with no current pass. Plan multitarget is done-target-restart (examples.qnt).
  run doneTargetRestartFindingTest = v37::initPlan(multitarget).then(v37::startTask(0)).then(v37::startTask(1))
    .then(v37::acquire(0)).then(v37::acquire(1)).then(v37::pass(0, true)).then(v37::settle(0))
    .then(v37::pass(1, true)).then(v37::settle(1)).then(v37::startTask(2)).then(v37::acquire(2))
    .then(v37::pass(2, false)).then(v37::settle(2)).then(v37::ciReport(0, "pass")).then(v37::lastDone(0))
    .then(v37::stop(2)).then(v37::restart(2)).then(v37::startTask(2))
    .expect(v37::state.passes.map(p => p.target) == Set(0))
    .then(v37::acquire(2)).then(v37::reportFailure(2, Set(0, 1), -1)).then(v37::settle(2))
    .expect(v37::state.passes == Set() and v37::viol == Set())
    .then(v37::acquire(1)).then(v37::pass(1, true)).then(v37::settle(1)).then(v37::rejoin(2)).then(v37::acquire(2))
    .then(v37::pass(2, false)).then(v37::settle(2)).then(v37::tellAttested(1)).then(v37::ciReport(1, "pass"))
    .then(v37::lastDone(1)).then(v37::ciReport(2, "pass")).then(v37::lastDone(2)).then(v37::merge(2))
    .expect(v37::didMerge and not(v37::attestedMerge) and v37::viol == Set("attestedMerge"))
  run doneTargetRestartReducedFindingTest = v37r::initPlan(multitarget).then(v37r::startTask(0))
    .then(v37r::startTask(1)).then(v37r::acquire(0)).then(v37r::acquire(1)).then(v37r::pass(0, true))
    .then(v37r::settle(0)).then(v37r::pass(1, true)).then(v37r::settle(1)).then(v37r::startTask(2))
    .then(v37r::acquire(2)).then(v37r::pass(2, false)).then(v37r::settle(2)).then(v37r::ciReport(0, "pass"))
    .then(v37r::lastDone(0)).then(v37r::stop(2)).then(v37r::restart(2)).then(v37r::startTask(2))
    .expect(v37r::state.passes.map(p => p.target) == Set(0))
    .then(v37r::acquire(2)).then(v37r::reportFailure(2, Set(0, 1), -1)).then(v37r::settle(2))
    .expect(v37r::state.passes == Set() and v37r::viol == Set())
    .then(v37r::acquire(1)).then(v37r::pass(1, true)).then(v37r::settle(1)).then(v37r::rejoin(2))
    .then(v37r::acquire(2)).then(v37r::pass(2, false)).then(v37r::settle(2)).then(v37r::tellAttested(1))
    .then(v37r::ciReport(1, "pass")).then(v37r::lastDone(1)).then(v37r::ciReport(2, "pass"))
    .then(v37r::lastDone(2)).then(v37r::merge(2))
    .expect(v37r::didMerge and not(v37r::attestedMerge) and v37r::viol == Set("attestedMerge"))

  // Each dead end below first spends the owner's one stop and one later version, which
  // could otherwise end it; the owner acts only while Legion is quiet.
  // Finding 3: waits in a circle.
  run mergeWaitCycleFindingTest = v37::initPlan(mergeCycle).then(v37::startTask(0)).then(v37::startTask(1))
    .then(v37::acquire(0)).then(v37::acquire(1)).then(v37::stop(0)).then(v37::restart(0)).then(v37::startTask(0))
    .then(v37::acquire(0)).then(v37::pass(0, true)).then(v37::settle(0)).then(v37::pass(1, true))
    .then(v37::settle(1)).then(v37::ciReport(0, "pass")).then(v37::ciReport(1, "pass"))
    .expect(not(v37::completion) and v37::noSilentStuck and v37::viol == Set())
  run mergeWaitCycleReducedFindingTest = v37r::initPlan(mergeCycle).then(v37r::startTask(0))
    .then(v37r::startTask(1)).then(v37r::acquire(0)).then(v37r::acquire(1)).then(v37r::stop(0))
    .then(v37r::restart(0)).then(v37r::startTask(0)).then(v37r::acquire(0)).then(v37r::pass(0, true))
    .then(v37r::settle(0)).then(v37r::pass(1, true)).then(v37r::settle(1)).then(v37r::ciReport(0, "pass"))
    .then(v37r::ciReport(1, "pass"))
    .expect(not(v37r::completion) and v37r::noSilentStuck and v37r::viol == Set())

  // Finding 4: a stale pass that nothing runs again.
  run staleAttestationFindingTest = v37::initPlan(stale).then(v37::startTask(0)).then(v37::acquire(0))
    .then(v37::stop(0)).then(v37::restart(0)).then(v37::startTask(0)).then(v37::acquire(0))
    .then(v37::pass(0, false)).then(v37::settle(0)).then(v37::acquire(1)).then(v37::pass(1, true))
    .then(v37::settle(0)).then(v37::ciReport(0, "pass"))
    .expect(v37::didStalePass and not(v37::completion) and v37::viol == Set())
  run staleAttestationReducedFindingTest = v37r::initPlan(stale).then(v37r::startTask(0)).then(v37r::acquire(0))
    .then(v37r::stop(0)).then(v37r::restart(0)).then(v37r::startTask(0)).then(v37r::acquire(0))
    .then(v37r::pass(0, false)).then(v37r::settle(0)).then(v37r::acquire(1)).then(v37r::pass(1, true))
    .then(v37r::settle(0)).then(v37r::ciReport(0, "pass"))
    .expect(v37r::didStalePass and not(v37r::completion) and v37r::viol == Set())

  // Finding 5: an attester keyed to the implementer.
  run keyedAttesterFindingTest = v37::initPlan(ineligible).then(v37::startTask(0)).then(v37::acquire(0))
    .then(v37::stop(0)).then(v37::restart(0)).then(v37::startTask(0)).then(v37::acquire(0))
    .then(v37::pass(0, true)).then(v37::settle(0)).then(v37::acquire(1)).then(v37::acquire(2))
    .then(v37::reportFailure(1, Set(0), -1)).then(v37::pass(2, false)).then(v37::settle(0)).then(v37::acquire(0))
    .then(v37::pass(0, true)).then(v37::settle(0)).then(v37::acquire(1)).then(v37::acquire(2))
    .then(v37::pass(2, false)).then(v37::ciReport(0, "pass"))
    .expect(not(v37::completion) and v37::viol == Set())
  run keyedAttesterReducedFindingTest = v37r::initPlan(ineligible).then(v37r::startTask(0)).then(v37r::acquire(0))
    .then(v37r::stop(0)).then(v37r::restart(0)).then(v37r::startTask(0)).then(v37r::acquire(0))
    .then(v37r::pass(0, true)).then(v37r::settle(0)).then(v37r::acquire(1)).then(v37r::acquire(2))
    .then(v37r::reportFailure(1, Set(0), -1)).then(v37r::pass(2, false)).then(v37r::settle(0))
    .then(v37r::acquire(0)).then(v37r::pass(0, true)).then(v37r::settle(0)).then(v37r::acquire(1))
    .then(v37r::acquire(2)).then(v37r::pass(2, false)).then(v37r::ciReport(0, "pass"))
    .expect(not(v37r::completion) and v37r::viol == Set())

  // Finding 2: the last step starts the retro with the merger (R13), so a refused merge and a second pass of the
  // last step start a second retro for one merge.
  run secondRetroFindingTest = v37::initPlan(independent).then(v37::startTask(0)).then(v37::acquire(0))
    .then(v37::pass(0, true)).then(v37::settle(0)).then(v37::acquire(1)).then(v37::pass(1, false))
    .then(v37::settle(0)).then(v37::ciReport(0, "pass")).then(v37::lastDone(0)).then(v37::refuseMerge(0))
    .then(v37::acquire(0)).then(v37::pass(0, true)).then(v37::settle(0)).then(v37::acquire(1))
    .then(v37::pass(1, false)).then(v37::settle(0)).then(v37::ciReport(0, "pass")).then(v37::lastDone(0))
    .then(v37::merge(0))
    .expect(not(v37::oneRetroPerMerge) and v37::state.retros.get(0) == 2 and v37::viol == Set("oneRetroPerMerge"))
  run secondRetroReducedFindingTest = v37r::initPlan(independent).then(v37r::startTask(0)).then(v37r::acquire(0))
    .then(v37r::pass(0, true)).then(v37r::settle(0)).then(v37r::acquire(1)).then(v37r::pass(1, false))
    .then(v37r::settle(0)).then(v37r::ciReport(0, "pass")).then(v37r::lastDone(0)).then(v37r::refuseMerge(0))
    .then(v37r::acquire(0)).then(v37r::pass(0, true)).then(v37r::settle(0)).then(v37r::acquire(1))
    .then(v37r::pass(1, false)).then(v37r::settle(0)).then(v37r::ciReport(0, "pass")).then(v37r::lastDone(0))
    .then(v37r::merge(0))
    .expect(not(v37r::oneRetroPerMerge) and v37r::state.retros.get(0) == 2 and
      v37r::viol == Set("oneRetroPerMerge"))

  // Finding 6: a failed CI check on a task with no implementation step: no fix can start, the owner is told, and the
  // task waits for a CI pass that no step can make.
  run ciWithoutFixFindingTest = v37::initPlan(stopped).then(v37::startTask(0)).then(v37::acquire(0))
    .then(v37::stop(0)).then(v37::restart(0)).then(v37::startTask(0)).then(v37::acquire(0))
    .then(v37::pass(0, false)).then(v37::settle(0)).then(v37::ciReport(0, "fail")).then(v37::ciNotice(0))
    .expect(not(v37::completion) and v37::noSilentStuck and v37::viol == Set())
  run ciWithoutFixReducedFindingTest = v37r::initPlan(stopped).then(v37r::startTask(0)).then(v37r::acquire(0))
    .then(v37r::stop(0)).then(v37r::restart(0)).then(v37r::startTask(0)).then(v37r::acquire(0))
    .then(v37r::pass(0, false)).then(v37r::settle(0)).then(v37r::ciReport(0, "fail")).then(v37r::ciNotice(0))
    .expect(not(v37r::completion) and v37r::noSilentStuck and v37r::viol == Set())

  // The rules of the approved text, each by the acts of its finding, which no longer break the finding's property.

  // v-late-defect (F-C), by finding 7's acts with the notices of the new attested heads that Legion sends after the
  // first pass: the failure of the Done target is a late defect and keeps its pass.
  run doneTargetRestartTest = w::initPlan(multitarget).then(w::startTask(0)).then(w::startTask(1))
    .then(w::acquire(0)).then(w::acquire(1)).then(w::pass(0, true)).then(w::settle(0)).then(w::pass(1, true))
    .then(w::settle(1)).then(w::startTask(2)).then(w::acquire(2)).then(w::pass(2, false)).then(w::settle(2))
    .then(w::tellAttested(0)).then(w::tellAttested(1)).then(w::ciReport(0, "pass")).then(w::lastDone(0))
    .then(w::stop(2)).then(w::restart(2)).then(w::startTask(2)).expect(w::state.passes.map(p => p.target) == Set(0))
    .then(w::acquire(2)).then(w::reportFailure(2, Set(0, 1), -1)).then(w::settle(2))
    .expect(w::state.passes.map(p => p.target) == Set(0) and w::didLateDefect and w::viol == Set())
    .then(w::acquire(1)).then(w::pass(1, true)).then(w::settle(1)).then(w::rejoin(2)).then(w::acquire(2))
    .then(w::pass(2, false)).then(w::settle(2)).then(w::tellAttested(1)).then(w::ciReport(1, "pass"))
    .then(w::lastDone(1)).then(w::ciReport(2, "pass")).then(w::lastDone(2)).then(w::merge(2))
    .expect(w::didMerge and w::attestedMerge and w::viol == Set())
  run doneTargetRestartReducedTest = wr::initPlan(multitarget).then(wr::startTask(0)).then(wr::startTask(1))
    .then(wr::acquire(0)).then(wr::acquire(1)).then(wr::pass(0, true)).then(wr::settle(0)).then(wr::pass(1, true))
    .then(wr::settle(1)).then(wr::startTask(2)).then(wr::acquire(2)).then(wr::pass(2, false)).then(wr::settle(2))
    .then(wr::tellAttested(0)).then(wr::tellAttested(1)).then(wr::ciReport(0, "pass")).then(wr::lastDone(0))
    .then(wr::stop(2)).then(wr::restart(2)).then(wr::startTask(2)).expect(wr::state.passes.map(p => p.target) == Set(0))
    .then(wr::acquire(2)).then(wr::reportFailure(2, Set(0, 1), -1)).then(wr::settle(2))
    .expect(wr::state.passes.map(p => p.target) == Set(0) and wr::didLateDefect and wr::viol == Set())
    .then(wr::acquire(1)).then(wr::pass(1, true)).then(wr::settle(1)).then(wr::rejoin(2)).then(wr::acquire(2))
    .then(wr::pass(2, false)).then(wr::settle(2)).then(wr::tellAttested(1)).then(wr::ciReport(1, "pass"))
    .then(wr::lastDone(1)).then(wr::ciReport(2, "pass")).then(wr::lastDone(2)).then(wr::merge(2))
    .expect(wr::didMerge and wr::attestedMerge and wr::viol == Set())

  run didSubstituteTest = w::initPlan(oldinput).then(w::startTask(0))
    .then(passedGroup(0, 0, true)).then(passedGroup(0, 1, false))
    .then(w::startTask(1)).then(passedGroup(1, 2, true)).then(w::acquire(3)).then(w::pass(3, false))
    .expect(w::didSubstitute and w::state.passes.exists(p =>
      p.step == 3 and p.agent == w::state.subst.get(3) and p.agent != 1) and w::viol == Set())
  run didConfirmTest = w::initPlan(stale).then(w::startTask(0))
    .then(passedGroup(0, 0, false)).then(passedGroup(0, 1, true))
    .then(w::confirm(0, 0)).then(w::acquire(0)).then(w::pass(0, false))
    .expect(w::didConfirm and w::viol == Set()).then(w::settle(0))
    .then(w::ciReport(0, "pass")).then(w::lastDone(0)).then(w::merge(0))
    .expect(w::didMerge and w::viol == Set())
  run didLateDefectTest = w::initPlan(lateReturn).then(w::startTask(0))
    .then(passedGroup(0, 0, true)).then(w::startTask(1)).then(passedGroup(1, 1, false))
    .then(w::ciReport(0, "pass")).then(w::lastDone(0)).then(w::merge(0)).then(w::acquire(2))
    .then(w::reportFailure(2, Set(), 0)).then(w::settle(1)).then(w::acquire(1))
    .then(w::reportFailure(1, Set(0), -1)).then(w::settle(1))
    .expect(w::didLateDefect and w::state.passes.size() == 1 and w::state.defects == 1 and
      not(w::didStopNoReturn) and w::viol == Set())

  // v-notify-head: the attested head Legion offers is A's own head, so T's cleanup stays on T's branch:
  // R needs only A, and its merge holds no commit of T.
  run siblingCleanupTest = w::initPlan(twowatch).then(w::startTask(0)).then(w::acquire(0))
    .then(w::pass(0, true)).then(w::settle(0)).then(w::startTask(1)).then(w::startTask(2)).then(w::acquire(1))
    .then(w::acquire(2)).then(w::pass(1, true)).then(w::settle(1)).then(w::pass(2, false)).then(w::settle(2))
    .then(w::tellAttested(0)).then(w::takeHead(2)).then(w::ciReport(0, "pass")).then(w::lastDone(0))
    .then(w::ciReport(2, "pass")).then(w::lastDone(2)).then(w::merge(2))
    .expect(w::state.head.get(1).contains(11) and not(w::state.mainSet.contains(11)) and w::viol == Set())
  run siblingCleanupReducedTest = wr::initPlan(twowatch).then(wr::startTask(0)).then(wr::acquire(0))
    .then(wr::pass(0, true)).then(wr::settle(0)).then(wr::startTask(1)).then(wr::startTask(2)).then(wr::acquire(1))
    .then(wr::acquire(2)).then(wr::pass(1, true)).then(wr::settle(1)).then(wr::pass(2, false)).then(wr::settle(2))
    .then(wr::tellAttested(0)).then(wr::takeHead(2)).then(wr::ciReport(0, "pass")).then(wr::lastDone(0))
    .then(wr::ciReport(2, "pass")).then(wr::lastDone(2)).then(wr::merge(2))
    .expect(wr::state.head.get(1).contains(11) and not(wr::state.mainSet.contains(11)) and wr::viol == Set())

  // v2-retro-once (finding 2): after GitHub refused the merge, the second pass of the last step starts the merger
  // alone.
  run v2RetroOnceTest = w::initPlan(independent).then(w::startTask(0)).then(w::acquire(0))
    .then(w::pass(0, true)).then(w::settle(0)).then(w::acquire(1)).then(w::pass(1, false)).then(w::settle(0))
    .then(w::tellAttested(0)).then(w::ciReport(0, "pass")).then(w::lastDone(0)).then(w::refuseMerge(0))
    .then(w::acquire(0)).then(w::pass(0, true)).then(w::settle(0)).then(w::acquire(1)).then(w::pass(1, false))
    .then(w::settle(0)).then(w::tellAttested(0)).then(w::ciReport(0, "pass")).then(w::lastDone(0)).then(w::merge(0))
    .expect(w::state.retros.get(0) == 1 and w::oneRetroPerMerge and w::viol == Set())
  // v2-ci-stop (finding 6): the failed CI result on the task with no implementation step stops it, and its owner is
  // told.
  run v2CiStopTest = w::initPlan(stopped).then(w::startTask(0)).then(w::acquire(0))
    .then(w::stop(0)).then(w::restart(0)).then(w::startTask(0)).then(w::acquire(0)).then(w::pass(0, false))
    .then(w::settle(0)).then(w::ciReport(0, "fail")).then(w::ciNotice(0))
    .expect(w::completion and w::didStopNoReturn and w::viol == Set())
  // v3-return-together (finding 8, README.md, "Findings"): the acts of finding 8's counterexample on plan p6031. Task
  // 1's tester runs again on the second implementer's commit (`confirm`), and it and task 0's tester both fail task 1
  // in one settle: task 1 goes back to the earliest step that either names, its first implementation step, and its
  // later steps are reset, so that only that step is Ready. Task 1 runs again, task 0's tester reads it again
  // (`rejoin`), and task 0 merges.
  run v3ReturnTogetherTest = wt::initPlan(returnsTogether).then(wt::startTask(2)).then(wt::startTask(1))
    .then(wt::acquire(4)).then(wt::acquire(1)).then(wt::pass(4, false)).then(wt::settle(2))
    .then(wt::ciReport(2, "pass")).then(wt::lastDone(2)).then(wt::pass(1, true)).then(wt::settle(1))
    .then(wt::acquire(2)).then(wt::pass(2, false)).then(wt::settle(1)).then(wt::acquire(3))
    .then(wt::reportFailure(3, Set(), 1)).then(wt::settle(1)).then(wt::acquire(2)).then(wt::pass(2, false))
    .then(wt::settle(1)).then(wt::acquire(3)).then(wt::pass(3, true)).then(wt::settle(1)).then(wt::startTask(0))
    .then(wt::confirm(1, 1)).then(wt::acquire(0)).then(wt::acquire(2)).then(wt::reportFailure(0, Set(1), -1))
    .then(wt::reportFailure(2, Set(1), -1)).then(wt::settle(0))
    .expect(wt::onlyAllowedStarts and wt::state.pos.get(1) == 0 and wt::state.sst.get(1) == wt::Ready and
      wt::state.sst.get(2) == wt::Idle and wt::state.sst.get(3) == wt::Idle and wt::state.rep.get(2) == wt::noRep and
      wt::state.rep.get(3) == wt::noRep and wt::state.waitOn.get(0) == Set(1) and wt::viol == Set())
    .then(wt::acquire(1)).then(wt::pass(1, true)).then(wt::settle(1)).then(wt::acquire(2)).then(wt::pass(2, false))
    .then(wt::settle(1)).then(wt::acquire(3)).then(wt::pass(3, true)).then(wt::settle(1)).then(wt::confirm(1, 1))
    .then(wt::rejoin(0)).then(wt::acquire(0)).then(wt::acquire(2)).then(wt::pass(0, false)).then(wt::pass(2, false))
    .then(wt::settle(0)).then(wt::settle(1)).then(wt::tellAttested(1)).then(wt::ciReport(1, "pass"))
    .then(wt::lastDone(1)).then(wt::ciReport(0, "pass")).then(wt::lastDone(0)).then(wt::merge(0))
    .expect(wt::didMerge and wt::viol == Set())
  // v4-return-ends-replay (finding 9, README.md, "Findings"): the acts of TLC's counterexample of completion on plan
  // p6031 without the rule, with the CI passes that reduction R1 gave there as CI's reports. Task 0's tester fails
  // task 1 while a replay of task 1's tester is open (`confirm`), and the settle that returns task 1 to its last
  // implementation step ends the replay: the replayed tester goes back to its report, with its old pass. Once task 1
  // passes its last step again, that stale pass makes the tester run again (`staleStep`, `confirm`) at the head that
  // holds the rework; task 0's tester reads task 1 again (`rejoin`), both tasks are done and the issue closes.
  run v4ReturnEndsReplayTest = wt::initPlan(returnsTogether).then(wt::startTask(1)).then(wt::startTask(2))
    .then(wt::acquire(1)).then(wt::acquire(4)).then(wt::pass(1, true)).then(wt::settle(1)).then(wt::pass(4, false))
    .then(wt::settle(2)).then(wt::ciReport(2, "pass")).then(wt::acquire(2)).then(wt::lastDone(2))
    .then(wt::pass(2, false)).then(wt::settle(1)).then(wt::acquire(3)).then(wt::pass(3, true)).then(wt::settle(1))
    .then(wt::startTask(0)).then(wt::confirm(1, 1)).then(wt::acquire(2)).then(wt::reportFailure(2, Set(1), -1))
    .then(wt::settle(1)).then(wt::acquire(1)).then(wt::pass(1, true)).then(wt::settle(1)).then(wt::acquire(2))
    .then(wt::pass(2, false)).then(wt::settle(1)).then(wt::acquire(3)).then(wt::acquire(0)).then(wt::pass(3, true))
    .then(wt::settle(1)).then(wt::confirm(1, 1)).then(wt::reportFailure(0, Set(1), -1)).then(wt::settle(0))
    .expect(wt::state.pos.get(1) == 2 and wt::state.probe.get(1) == Set() and wt::state.sst.get(3) == wt::Ready and
      wt::state.sst.get(2) == wt::Reported and wt::state.rep.get(2).ok and
      wt::state.rep.get(2).rd == Set(11, 12, 31) and
      wt::state.passes.contains({ step: 2, target: 1, rd: Set(11, 12, 31), agent: 3 }) and
      wt::state.waitOn.get(0) == Set(1) and wt::viol == Set())
    .then(wt::acquire(3)).then(wt::pass(3, true)).then(wt::settle(1))
    .expect(wt::state.phase.get(1) == wt::Last and wt::staleSteps(wt::state, 1) == Set(2) and
      wt::canConfirm(wt::state, 1, 1))
    .then(wt::confirm(1, 1))
    .expect(wt::state.probe.get(1) == Set(2) and wt::state.sst.get(2) == wt::Ready and
      wt::state.head.get(1) == Set(11, 12, 31, 32, 33) and wt::state.base.get(1) == wt::state.head.get(1))
    .then(wt::acquire(2)).then(wt::pass(2, false))
    .expect(wt::state.passes.contains({ step: 2, target: 1, rd: Set(11, 12, 31, 32, 33), agent: 3 }))
    .then(wt::settle(1)).then(wt::rejoin(0)).then(wt::acquire(0)).then(wt::pass(0, false)).then(wt::settle(0))
    .then(wt::tellAttested(1)).then(wt::ciReport(1, "pass")).then(wt::lastDone(1)).then(wt::ciReport(0, "pass"))
    .then(wt::lastDone(0)).then(wt::merge(0)).then(wt::close)
    .expect(wt::completion and wt::state.closed and wt::state.phase.get(0) == wt::Done and
      wt::state.phase.get(1) == wt::Done and wt::viol == Set())
}
