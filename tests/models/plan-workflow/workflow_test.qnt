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
  import plan_form.Setup from "./plan_form"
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
  // The same plan with one CI failure for each task and every other count 0: case 2 of the comparison of root spec
  // version 40 with the model's variant4 (the rule return-shares-rework), and the rule return-waits-fix.
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0,
    VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as c2 from "./workflow"
  // Failed replay and external return at the family bounds: K=1, every other count zero, no CI-pass choice.
  import workflow(PLANS = [replayForward, replayForwardImpl], TEXTS = Set("approved"), SETUPS = [], DROP = "",
    FOCUS = "", REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as rf from "./workflow"
  // Fixtures of examples.qnt that the tests of version 40's rules start from (`initSetup`), each with its own plan,
  // text and bounds. stale-twice and add-cycle run with every interleaving here, so that no CI pass comes by
  // reduction R1 at a choice of the simulator's.
  pure def fixtureNamed(name: str): Setup = FIXTURES.select(r => r.name == name)[0]
  import plan_form.restrict from "./plan_form"
  import plan_form.versionShape from "./plan_form"
  import plan_form.Impl from "./plan_form"
  pure val STALE_TWICE: Setup = fixtureNamed("stale-twice").with("reduce", false)
  pure val SHARED_PART: Setup = fixtureNamed("shared-part")
  pure val INDEPENDENT: Setup = fixtureNamed("independent")
  pure val STOPPED_CI_FAIL: Setup = fixtureNamed("stopped-ci-fail")
  pure val ADD_CYCLE: Setup = fixtureNamed("add-cycle").with("reduce", false)
  pure val VERSION_CYCLE: Setup = fixtureNamed("version-cycle").with("reduce", false)
  pure val VERSION_RUNNING: Setup = VERSION_CYCLE.with("name", "version-running").with("proposals",
    [proposal(0, versionBase.with("tasks", versionBase.tasks.setBy(0, t => t.with("merges", false))))])
  pure val VERSION_OWNER: Setup = VERSION_CYCLE.with("name", "version-other-owner")
    .with("proposals", [proposal(77, versionValid)])
  pure val VERSION_STOPPED: Setup = VERSION_CYCLE.with("name", "version-stopped")
    .with("bounds", VERSION_CYCLE.bounds.with("stops", 1)).with("proposals", [proposal(0, versionValid)])
  pure val VERSION_SLOT: Setup = fixtureNamed("version-slot").with("reduce", false)
  pure val VERSION_ADD_CYCLE: Setup = fixtureNamed("version-add-cycle").with("reduce", false)
  pure val VERSION_EDITABLE: Setup = fixtureNamed("version-editable").with("reduce", false)
  pure val VERSION_FOREIGN: Setup = fixtureNamed("version-owner").with("reduce", false)
  pure val VERSION_REFERENCE: Setup = fixtureNamed("version-reference").with("reduce", false)
  pure val VERSION_NEED: Setup = VERSION_REFERENCE.with("name", "version-need").with("proposals",
    [proposal(0, versionDangling.with("tasks", versionDangling.tasks.setBy(1, t => t.with("needs", Set(0)))))])
  pure val NESTED_REMOVED = restrict(nestedRepair, Set(0, 1, 3, 4))
  pure val VERSION_NESTED: Setup = fixture("version-nested", nestedRepair, "approved",
    noBounds.with("versions", 1), Set()).with("reduce", false).with("proposals", [proposal(7, NESTED_REMOVED)])
  pure val NESTED_ADDED = nested.with("tasks", nested.tasks.put(3, td(Set()).with("parent", 0).with("added", true)))
    .with("steps", nested.steps.put(4, sd(3, 0, Impl, 8)).put(5, sd(3, 1, Review, 9)))
  pure val VERSION_NESTED_ADD: Setup = fixture("version-nested-add", nested, "approved",
    noBounds.with("versions", 1), Set()).with("reduce", false)
    .with("proposals", [proposal(7, NESTED_ADDED).with("present", Set(0, 1, 2, 3))])
  pure val VERSION_DESCENDANTS: Setup = VERSION_NESTED.with("name", "version-descendants")
    .with("proposals", [proposal(0, restrict(nestedRepair, Set()))])
  pure val VERSION_ORPHAN: Setup = VERSION_NESTED.with("name", "version-orphan")
    .with("proposals", [proposal(7, restrict(nestedRepair, Set(1)))])
  // Later step IDs on existing tasks are in the reserved universe too. They are genuine task changes under R16.
  pure val STEP_CHANGED_RUNNING = shared.with("steps", shared.steps.put(2, sd(0, 1, Other, 9)))
  pure val STEP_CHANGED_WAITING = versionOwnerBase.with("steps", versionOwnerBase.steps.put(2, sd(1, 1, Other, 9)))
  pure val VERSION_STEP_RUNNING: Setup = fixture("version-step-running", shared, "approved",
    noBounds.with("versions", 1).with("stops", 1), Set()).with("reduce", false)
    .with("proposals", [proposal(0, STEP_CHANGED_RUNNING)])
  pure val VERSION_STEP_FOREIGN_RUNNING: Setup = VERSION_STEP_RUNNING.with("name", "version-step-foreign-running")
    .with("proposals", [proposal(77, STEP_CHANGED_RUNNING)])
  pure val VERSION_STEP_WAITING: Setup = fixture("version-step-waiting", versionOwnerBase, "approved",
    noBounds.with("versions", 1), Set()).with("reduce", false)
    .with("proposals", [proposal(0, STEP_CHANGED_WAITING)])
  pure val VERSION_STEP_FOREIGN: Setup = VERSION_STEP_WAITING.with("name", "version-step-foreign")
    .with("proposals", [proposal(77, STEP_CHANGED_WAITING)])
  import workflow(PLANS = [], TEXTS = Set("approved"),
    SETUPS = [STALE_TWICE, SHARED_PART, INDEPENDENT, STOPPED_CI_FAIL, ADD_CYCLE,
      VERSION_CYCLE, VERSION_RUNNING, VERSION_OWNER, VERSION_STOPPED, VERSION_SLOT, VERSION_ADD_CYCLE,
      VERSION_EDITABLE, VERSION_FOREIGN, VERSION_REFERENCE, VERSION_NEED, VERSION_NESTED, VERSION_NESTED_ADD,
      VERSION_DESCENDANTS, VERSION_ORPHAN, VERSION_STEP_RUNNING, VERSION_STEP_FOREIGN_RUNNING,
      VERSION_STEP_WAITING, VERSION_STEP_FOREIGN], DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0,
    DEFECTS = 0, WITNESS_FLAGS = true) as wx from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"),
    SETUPS = [VERSION_STEP_RUNNING.with("reduce", true)], DROP = "version-task-editable", FOCUS = "",
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 0, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as stepEditable from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"),
    SETUPS = [VERSION_STEP_FOREIGN.with("reduce", true)], DROP = "version-task-owner", FOCUS = "",
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 0, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as stepOwned from "./workflow"
  // v37, the text of root spec version 37, which only the tests of findings 1 to 7 run (README.md, "Findings"),
  // unreduced and reduced with the scope `all`.
  import workflow(PLANS = examplePlans, TEXTS = Set("v37"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = false,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as v37 from "./workflow"
  import workflow(PLANS = examplePlans, TEXTS = Set("v37"), SETUPS = List(), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as v37r from "./workflow"
  // Regression of the 24-state owner-return trace on INFRA-57 normal: its planner has not run when CI fails.
  import corpus_INFRA_57_normal as INFRA_57_normal from "./corpus/INFRA-57-normal"
  import workflow(PLANS = [INFRA_57_normal::PLAN], TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as ir from "./workflow"
  // Semantic controls for rules whose absence need not break one of R2's properties. Each checks the former
  // behavior with exactly one rule dropped, and fails when that DROP is restored to "".
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [STALE_TWICE], DROP = "rerun-failure-goes-on",
    FOCUS = "", REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as rfg from "./workflow"
  import workflow(PLANS = [independent], TEXTS = Set("approved"), SETUPS = [], DROP = "merger-at-attested",
    FOCUS = "", REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as mat from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = [], DROP = "replay-ended-notice",
    FOCUS = "", REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as ren from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = [], DROP = "return-waits-fix",
    FOCUS = "", REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as rwf from "./workflow"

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
    examplePlans.concat([returnsTogether, replayForward, replayForwardImpl]).foldl(true, (ok, p) => ok and factsAgree(p)),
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
  // first pass: the failure of the Done target is a late defect and keeps its pass. Task 2's last step starts its
  // merger at once (merger-at-attested): no step attests task 2.
  run doneTargetRestartTest = w::initPlan(multitarget).then(w::startTask(0)).then(w::startTask(1))
    .then(w::acquire(0)).then(w::acquire(1)).then(w::pass(0, true)).then(w::settle(0)).then(w::pass(1, true))
    .then(w::settle(1)).then(w::startTask(2)).then(w::acquire(2)).then(w::pass(2, false)).then(w::settle(2))
    .then(w::tellAttested(0)).then(w::tellAttested(1)).then(w::lastDone(2)).then(w::ciReport(0, "pass"))
    .then(w::lastDone(0)).then(w::stop(2)).then(w::restart(2)).then(w::startTask(2))
    .expect(w::state.passes.map(p => p.target) == Set(0))
    .then(w::acquire(2)).then(w::reportFailure(2, Set(0, 1), -1)).then(w::settle(2))
    .expect(w::state.passes.map(p => p.target) == Set(0) and w::didLateDefect and w::viol == Set())
    .then(w::acquire(1)).then(w::pass(1, true)).then(w::settle(1)).then(w::rejoin(2)).then(w::acquire(2))
    .then(w::pass(2, false)).then(w::settle(2)).then(w::tellAttested(1)).then(w::lastDone(2))
    .then(w::ciReport(1, "pass")).then(w::lastDone(1)).then(w::ciReport(2, "pass")).then(w::merge(2))
    .expect(w::didMerge and w::attestedMerge and w::viol == Set())
  run doneTargetRestartReducedTest = wr::initPlan(multitarget).then(wr::startTask(0)).then(wr::startTask(1))
    .then(wr::acquire(0)).then(wr::acquire(1)).then(wr::pass(0, true)).then(wr::settle(0)).then(wr::pass(1, true))
    .then(wr::settle(1)).then(wr::startTask(2)).then(wr::acquire(2)).then(wr::pass(2, false)).then(wr::settle(2))
    .then(wr::tellAttested(0)).then(wr::tellAttested(1)).then(wr::lastDone(2)).then(wr::ciReport(0, "pass"))
    .then(wr::lastDone(0)).then(wr::stop(2)).then(wr::restart(2)).then(wr::startTask(2))
    .expect(wr::state.passes.map(p => p.target) == Set(0))
    .then(wr::acquire(2)).then(wr::reportFailure(2, Set(0, 1), -1)).then(wr::settle(2))
    .expect(wr::state.passes.map(p => p.target) == Set(0) and wr::didLateDefect and wr::viol == Set())
    .then(wr::acquire(1)).then(wr::pass(1, true)).then(wr::settle(1)).then(wr::rejoin(2)).then(wr::acquire(2))
    .then(wr::pass(2, false)).then(wr::settle(2)).then(wr::tellAttested(1)).then(wr::lastDone(2))
    .then(wr::ciReport(1, "pass")).then(wr::lastDone(1)).then(wr::ciReport(2, "pass")).then(wr::merge(2))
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
  // R needs only A, and its merge holds no commit of T. The last steps of T and R start their mergers at once
  // (merger-at-attested), and R's merger takes A's head.
  run siblingCleanupTest = w::initPlan(twowatch).then(w::startTask(0)).then(w::acquire(0))
    .then(w::pass(0, true)).then(w::settle(0)).then(w::startTask(1)).then(w::startTask(2)).then(w::acquire(1))
    .then(w::acquire(2)).then(w::pass(1, true)).then(w::settle(1)).then(w::lastDone(1)).then(w::pass(2, false))
    .then(w::settle(2)).then(w::tellAttested(0)).then(w::lastDone(2)).then(w::takeHead(2))
    .then(w::ciReport(0, "pass")).then(w::lastDone(0)).then(w::ciReport(2, "pass")).then(w::merge(2))
    .expect(w::state.head.get(1).contains(11) and not(w::state.mainSet.contains(11)) and w::viol == Set())
  run siblingCleanupReducedTest = wr::initPlan(twowatch).then(wr::startTask(0)).then(wr::acquire(0))
    .then(wr::pass(0, true)).then(wr::settle(0)).then(wr::startTask(1)).then(wr::startTask(2)).then(wr::acquire(1))
    .then(wr::acquire(2)).then(wr::pass(1, true)).then(wr::settle(1)).then(wr::lastDone(1)).then(wr::pass(2, false))
    .then(wr::settle(2)).then(wr::tellAttested(0)).then(wr::lastDone(2)).then(wr::takeHead(2))
    .then(wr::ciReport(0, "pass")).then(wr::lastDone(0)).then(wr::ciReport(2, "pass")).then(wr::merge(2))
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

  // R24: on p7056, the failed replay names its next step (pos 1), before the external return's last implementer
  // (pos 2). These are the 21 acts before the observed settle(0), with no synthetic reports or CI passes.
  action replayForwardFailures = rf::startTask(0).then(rf::confirm(1, 0)).then(rf::acquire(0)).then(rf::acquire(1))
    .then(rf::reportFailure(0, Set(1), -1)).then(rf::reportFailure(1, Set(1), -1))
    .expect(rf::canSettle(rf::state, 0) and rf::canSettle(rf::state, 1) and
      rf::state.probe.get(1) == Set(1) and rf::state.pos.get(1) == 0 and
      rf::state.rep.get(1) == rf::noRep.with("ok", true).with("failed", Set(1)).with("rd", rf::state.head.get(1)) and
      rf::state.passes == Set() and rf::state.repairing == Set() and rf::viol == Set())
  action replayForwardPrefix = rf::initPlan(replayForward).then(rf::startTask(2)).then(rf::startTask(1))
    .then(rf::acquire(1)).then(rf::acquire(4)).then(rf::pass(1, false)).then(rf::settle(1))
    .then(rf::pass(4, false)).then(rf::settle(2)).then(rf::acquire(2)).then(rf::pass(2, false)).then(rf::settle(1))
    .then(rf::acquire(3)).then(rf::pass(3, true)).then(rf::settle(1))
    .expect(rf::state.head.get(1) == Set(31) and rf::state.phase.get(1) == rf::Last and rf::viol == Set())
    .then(replayForwardFailures)
  // p6621's actual prefix: the intermediate step is Impl, so its initial pass pushes commit 21.
  action replayForwardImplPrefix = rf::initPlan(replayForwardImpl).then(rf::startTask(1)).then(rf::startTask(2))
    .then(rf::acquire(1)).then(rf::acquire(4)).then(rf::pass(1, false)).then(rf::settle(1))
    .then(rf::acquire(2)).then(rf::pass(2, true)).then(rf::settle(1)).then(rf::pass(4, false)).then(rf::settle(2))
    .then(rf::acquire(3)).then(rf::pass(3, true)).then(rf::settle(1))
    .expect(rf::state.head.get(1) == Set(21, 31) and rf::state.phase.get(1) == rf::Last and rf::viol == Set())
    .then(replayForwardFailures)
  val replayForwardSafe = and {
    rf::onlyAllowedStarts, rf::state.pos.get(1) == 1, rf::state.phase.get(1) == rf::Run,
    rf::state.sst.get(2) == rf::Ready, rf::state.sst.get(3) == rf::Idle,
    rf::state.rep.get(2) == rf::noRep, rf::state.rep.get(3) == rf::noRep,
    rf::state.rep.get(1).ok, rf::state.rep.get(1).failed == Set(1), rf::state.probe.get(1) == Set(),
    rf::state.repairing == Set(1), rf::state.paused == Set(0), rf::state.waitOn.get(0) == Set(1),
    rf::state.notices == Set((1, "attestation-failed")),
    rf::canAcquire(rf::state, 2), not(rf::canAcquire(rf::state, 3)), not(rf::canRejoin(rf::state, 0)),
    rf::viol == Set()
  }
  // The intermediate step must report before the last implementer starts. Both attesters then reread the repair,
  // all three tasks finish, task 0 merges their work and the issue closes.
  action finishReplayForward(pushes) = rf::acquire(2).then(rf::pass(2, pushes))
    .expect(rf::state.sst.get(3) == rf::Idle and not(rf::canAcquire(rf::state, 3)) and rf::viol == Set())
    .then(rf::settle(1))
    .expect(rf::state.pos.get(1) == 2 and rf::state.sst.get(3) == rf::Ready and
      rf::state.rep.get(2).ok and not(rf::canRejoin(rf::state, 0)) and rf::viol == Set())
    .then(rf::acquire(3)).then(rf::pass(3, true)).then(rf::settle(1))
    .expect(not(rf::state.repairing.contains(1)) and rf::staleSteps(rf::state, 1) == Set(1) and
      rf::canRejoin(rf::state, 0) and rf::viol == Set())
    .then(rf::confirm(1, 0)).then(rf::rejoin(0)).then(rf::acquire(0)).then(rf::acquire(1))
    .then(rf::pass(0, false)).then(rf::pass(1, false)).then(rf::settle(0)).then(rf::settle(1))
    .then(rf::tellAttested(1)).then(rf::ciReport(1, "pass")).then(rf::lastDone(1))
    .then(rf::ciReport(2, "pass")).then(rf::lastDone(2))
    .then(rf::ciReport(0, "pass")).then(rf::lastDone(0)).then(rf::merge(0)).then(rf::close)
    .expect(rf::state.closed and rf::allDone(rf::state) and rf::completion and rf::viol == Set())
  run replayForwardTogetherTest = replayForwardPrefix.then(rf::settle(0)).expect(replayForwardSafe)
    .then(finishReplayForward(false)).expect(rf::state.mainSet == Set(31, 32))
  // Settling the own replay first must choose the same safe destination; the external return shares its rework.
  run replayForwardOwnFirstTest = replayForwardPrefix.then(rf::settle(1)).then(rf::settle(0))
    .expect(replayForwardSafe).then(finishReplayForward(false)).expect(rf::state.mainSet == Set(31, 32))
  run replayForwardImplTogetherTest = replayForwardImplPrefix.then(rf::settle(0)).expect(replayForwardSafe)
    .then(finishReplayForward(true)).expect(rf::state.mainSet == Set(21, 22, 31, 32))
  run replayForwardImplOwnFirstTest = replayForwardImplPrefix.then(rf::settle(1)).then(rf::settle(0))
    .expect(replayForwardSafe).then(finishReplayForward(true)).expect(rf::state.mainSet == Set(21, 22, 31, 32))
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
      wt::state.waitOn.get(0) == Set(1) and wt::state.notices.contains((1, "replay-ended")) and wt::viol == Set())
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

  // The rules of root spec version 40 where the model's variant4 departed from it (INFRA-6542, plan v47), each by acts
  // at which version 40's words hold.

  // fail-records-verdicts (R7, R24): case 1 of the comparison of version 40 with variant4, by its acts. The restarted
  // tester fails only task 0, which is done: the report counts as a pass of its step, and it records a pass on task 1,
  // which is not done. So task 1 is done, task 2 merges, and the issue closes.
  action case1 = w::initPlan(multitarget).then(w::startTask(0)).then(w::startTask(1))
    .then(w::acquire(0)).then(w::acquire(1)).then(w::pass(0, true)).then(w::settle(0)).then(w::pass(1, true))
    .then(w::settle(1)).then(w::startTask(2)).then(w::acquire(2)).then(w::pass(2, false)).then(w::settle(2))
    .then(w::tellAttested(0)).then(w::tellAttested(1)).then(w::ciReport(0, "pass")).then(w::lastDone(0))
    .then(w::stop(2)).then(w::restart(2)).then(w::startTask(2))
    .then(w::acquire(2)).then(w::reportFailure(2, Set(0), -1)).then(w::settle(2))
    .then(w::reportDefect(0)).then(w::ciReport(1, "pass")).then(w::ciReport(2, "pass"))
  run failRecordsVerdictsTest = case1
    .expect(w::completion and w::state.passes.contains({ step: 2, target: 1, rd: Set(1, 11), agent: 3 }) and
      w::viol == Set())
    .then(w::lastDone(1)).then(w::lastDone(2)).then(w::merge(2)).then(w::nextChange).then(w::nextChange)
    .then(w::close).expect(w::state.closed and w::viol == Set())
  // A report that fails task 0 and leaves task 1 unfailed, both not done, records a pass on task 1.
  run failRecordsUnfailedPassTest = w::initPlan(multitarget).then(w::startTask(0)).then(w::startTask(1))
    .then(w::acquire(0)).then(w::acquire(1)).then(w::pass(0, true)).then(w::settle(0)).then(w::pass(1, true))
    .then(w::settle(1)).then(w::startTask(2)).then(w::acquire(2)).then(w::reportFailure(2, Set(0), -1))
    .expect(w::state.passes == Set({ step: 2, target: 1, rd: Set(1, 11), agent: 3 }) and w::viol == Set())

  // return-shares-rework (R7a, R24): case 2 of the comparison, by its acts. Task 1's fix pushes, and its second way
  // returns task 1 to its tester (`afterFix`): one return, so task 1 is under rework. Task 0's tester then fails task 1,
  // and that return shares the rework: task 1's second implementation step starts only once its tester passed again,
  // and task 0's tester reads task 1 again only once that step passed.
  action case2 = c2::initPlan(returnsTogether).then(c2::startTask(1)).then(c2::startTask(2))
    .then(c2::acquire(1)).then(c2::acquire(4)).then(c2::pass(1, true)).then(c2::settle(1)).then(c2::pass(4, false))
    .then(c2::settle(2)).then(c2::acquire(2)).then(c2::pass(2, false)).then(c2::settle(1)).then(c2::acquire(3))
    .then(c2::pass(3, true)).then(c2::settle(1)).then(c2::startTask(0)).then(c2::acquire(0))
    .then(c2::ciReport(1, "fail")).then(c2::startFix(1)).then(c2::runFix(1)).then(c2::endFix(1, true))
    .then(c2::afterFix(1)).then(c2::reportFailure(0, Set(1), -1)).then(c2::settle(0))
  run returnSharesReworkTest = case2
    .expect(c2::onlyAllowedStarts and c2::state.repairing.contains(1) and c2::state.pos.get(1) == 1 and
      c2::state.sst.get(2) == c2::Ready and c2::state.sst.get(3) == c2::Idle and c2::state.waitOn.get(0) == Set(1) and
      c2::viol == Set())
    .then(c2::acquire(2)).then(c2::pass(2, false)).then(c2::settle(1))
    .expect(c2::state.sst.get(3) == c2::Ready and not(c2::canRejoin(c2::state, 0)) and c2::viol == Set())
    .then(c2::acquire(3)).then(c2::pass(3, true)).then(c2::settle(1))
    .expect(not(c2::state.repairing.contains(1)) and c2::canRejoin(c2::state, 0) and c2::viol == Set())

  // rerun-failure-goes-on (R7, R24): on the fixture stale-twice, the test, which comes before the implementation,
  // fails, the task goes on, and the test runs again once the implementation passed. Its second failure counts as one
  // return of the task: the task goes on to its next step, the implementation, with the report, under rework. The
  // test runs again once that step passed again, passes, and the issue closes.
  run rerunFailureGoesOnTest = wx::initSetup(STALE_TWICE).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::reportFailure(0, Set(0), -1)).then(wx::settle(0)).then(wx::acquire(1)).then(wx::pass(1, true))
    .then(wx::settle(0)).then(wx::confirm(0, 0)).then(wx::acquire(0)).then(wx::reportFailure(0, Set(0), -1))
    .then(wx::settle(0))
    .expect(wx::state.phase.get(0) == wx::Run and wx::state.pos.get(0) == 1 and wx::state.sst.get(1) == wx::Ready and
      wx::state.probe.get(0) == Set() and wx::state.nfail.get(0) == 2 and wx::state.repairing.contains(0) and
      wx::viol == Set())
    .then(wx::acquire(1)).then(wx::pass(1, true)).then(wx::settle(0))
    .expect(not(wx::state.repairing.contains(0)) and wx::canConfirm(wx::state, 0, 0))
    .then(wx::confirm(0, 0)).then(wx::acquire(0)).then(wx::pass(0, false)).then(wx::settle(0))
    .then(wx::ciReport(0, "pass")).then(wx::lastDone(0)).then(wx::merge(0)).then(wx::close)
    .expect(wx::state.closed and wx::viol == Set())

  // v2-ci-stop before the retro and the merge only (R7a): on the fixture stopped-ci-fail, the task with no
  // implementation step starts its merger once its last step passed (merger-at-attested), and a failed CI result at
  // its merge does not stop it: Legion tells its owner, the owner runs the job again (action-owner-ci), and the task
  // merges.
  run ciStopBeforeMergeTest = wx::initSetup(STOPPED_CI_FAIL).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::pass(0, false)).then(wx::settle(0)).then(wx::lastDone(0)).then(wx::ciReport(0, "fail"))
    .then(wx::ciNotice(0))
    .expect(wx::state.phase.get(0) == wx::Merging and wx::state.ci.get(0) == "fail-noticed" and
      wx::state.notices == Set((0, "told")) and wx::completion and wx::viol == Set())
    .then(wx::rerunCi(0, "pass")).then(wx::merge(0)).then(wx::close)
    .expect(wx::state.closed and wx::viol == Set())

  // merger-at-attested (R13): task 0's last step passed and its review has a current pass at its head, so its merger
  // and its retro start before CI passed there; the merge waits for the finish.
  run mergerAtAttestedTest = independentLast.then(w::lastDone(0))
    .expect(w::state.phase.get(0) == w::Merging and w::state.retros.get(0) == 1 and w::state.ci.get(0) == "none" and
      not(w::canMerge(w::state, 0)) and w::viol == Set())
    .then(w::ciReport(0, "pass")).then(w::merge(0)).expect(w::didMerge and w::viol == Set())

  // R24, with no condition that version 40 does not state on a head (v-notify-head): task 0's tester passes it while
  // its fix waits, and Legion tells that attested head to the tasks that need task 0's work.
  run notifyWhileFixWaitsTest = w::initPlan(earlyPlan).then(w::startTask(0)).then(passedGroup(0, 0, true))
    .then(w::startTask(1)).then(w::startTask(2)).then(w::ciReport(0, "fail")).then(w::startFix(0))
    .then(w::acquire(1)).then(w::pass(1, false))
    .expect(w::state.fix.get(0).st == "wait" and w::state.toTell.get(0) == { known: true, head: Set(1) } and
      w::canTellAttested(w::state, 0))
    .then(w::tellAttested(0)).expect(w::state.offers.get(2) == Set(1) and w::viol == Set())

  // return-waits-fix (R7, R7a): on plan p6031, task 1 waits at its last step for a fix of its first implementation step
  // when task 0's tester fails task 1. The return to task 1's second implementation step waits until the fix ended:
  // the fix holds it, task 1 stays where it was, and it is under rework.
  action returnLandsOnFix = c2::initPlan(returnsTogether).then(c2::startTask(1)).then(c2::startTask(2))
    .then(c2::acquire(1)).then(c2::acquire(4)).then(c2::pass(1, true)).then(c2::settle(1)).then(c2::pass(4, false))
    .then(c2::settle(2)).then(c2::acquire(2)).then(c2::pass(2, false)).then(c2::settle(1)).then(c2::acquire(3))
    .then(c2::pass(3, true)).then(c2::settle(1)).then(c2::startTask(0)).then(c2::acquire(0))
    .then(c2::ciReport(1, "fail")).then(c2::startFix(1)).then(c2::reportFailure(0, Set(1), -1)).then(c2::settle(0))
    .expect(c2::state.fix.get(1).st == "wait" and c2::state.fix.get(1).held == 2 and
      c2::state.phase.get(1) == c2::Last and c2::state.repairing.contains(1) and c2::viol == Set())
    .then(c2::runFix(1))
  // With no commit, the fix's third way leaves each step's result, and the return that waited applies: task 1 goes
  // back to its second implementation step.
  run returnWaitsFixTest = returnLandsOnFix.then(c2::endFix(1, false)).then(c2::afterFix(1))
    .expect(c2::state.fix.get(1) == c2::noFix and c2::state.pos.get(1) == 2 and c2::state.sst.get(3) == c2::Ready and
      c2::state.sst.get(2) == c2::Reported and c2::onlyAllowedStarts and c2::viol == Set())
  // With a commit, the fix's second way returns task 1 to the step after the fix, and the return that waited shares
  // that rework.
  run returnSharesFixReworkTest = returnLandsOnFix.then(c2::endFix(1, true)).then(c2::afterFix(1))
    .expect(c2::state.pos.get(1) == 1 and c2::state.sst.get(2) == c2::Ready and c2::state.sst.get(3) == c2::Idle and
      c2::state.repairing.contains(1) and c2::onlyAllowedStarts and c2::viol == Set())

  // add-wait-cycle (R10, R14): plan add-cycle is accepted at its start, where its tasks' waits form no cycle, and it
  // runs until GitHub refuses task 0's merge and its sub-owner adds part 2, whose waits form a cycle. Legion refuses
  // that part: the plan keeps its tasks, the sub-owner is told, and task 0 stops with its owner told.
  pure val addCycleTest = assert(and {
    refusals(addCycle, "approved") == Set(),
    wx::facts(ADD_CYCLE).refusedAdds == Set((Set(0, 1), 0))
  })
  run addWaitCycleTest = wx::initSetup(ADD_CYCLE).then(wx::startTask(0)).then(wx::startTask(1)).then(wx::acquire(0))
    .then(wx::pass(0, true)).then(wx::settle(1)).then(wx::acquire(1)).then(wx::pass(1, false)).then(wx::settle(1))
    .then(wx::ciReport(1, "pass")).then(wx::lastDone(1)).then(wx::subReport(0)).then(wx::ciReport(0, "pass"))
    .then(wx::lastDone(0)).then(wx::refuseMerge(0))
    .expect(wx::state.phase.get(0) == wx::Stopped and wx::state.present == Set(0, 1) and
      Set((0, "part-refused"), (0, "no-return")).subseteq(wx::state.notices) and wx::completion and wx::viol == Set())

  // action-owner-ci (R7a, R2): the acts of the trace of completion on the fixture shared-part. Part 1's implementer
  // pushes, CI fails, a fix starts and ends with no commit, CI fails again at the same head, no second fix starts, and
  // Legion tells the owner, while part 1 waits at its last step. The told owner runs the job again and it passes, or
  // returns part 1 to its implementation step; either way the issue closes.
  action sharedPartTold = wx::initSetup(SHARED_PART).then(wx::startTask(0)).then(wx::startTask(2))
    .then(wx::acquire(2)).then(wx::ciReport(0, "pass")).then(wx::ciReport(2, "pass")).then(wx::startTask(1))
    .then(wx::pass(2, false)).then(wx::settle(2)).then(wx::lastDone(2)).then(wx::acquire(0))
    .then(wx::ciReport(1, "pass")).then(wx::pass(0, true)).then(wx::ciReport(1, "fail")).then(wx::settle(1))
    .then(wx::acquire(1)).then(wx::startFix(1)).then(wx::pass(1, false)).then(wx::settle(1)).then(wx::runFix(1))
    .then(wx::endFix(1, false)).then(wx::ciReport(1, "fail")).then(wx::afterFix(1)).then(wx::tellAttested(1))
    .then(wx::ciNotice(1))
    .expect(wx::state.phase.get(1) == wx::Last and wx::state.ci.get(1) == "fail-noticed" and
      wx::state.fix.get(1) == wx::noFix and wx::state.notices.contains((1, "told")) and wx::completion and
      wx::viol == Set())
  run sharedPartRerunTest = sharedPartTold.then(wx::rerunCi(1, "pass")).then(wx::lastDone(1)).then(wx::subReport(0))
    .then(wx::ciReport(0, "pass")).then(wx::lastDone(0)).then(wx::merge(0)).then(wx::close)
    .expect(wx::state.closed and wx::viol == Set())
  run sharedPartReturnTest = sharedPartTold.then(wx::returnByOwner(1))
    .expect(wx::state.pos.get(1) == 0 and wx::state.sst.get(0) == wx::Ready and
      wx::state.ci.get(1) == "fail-returned" and wx::state.repairing.contains(1) and wx::viol == Set())
    .then(wx::acquire(0)).then(wx::pass(0, true)).then(wx::settle(1)).then(wx::acquire(1)).then(wx::pass(1, false))
    .then(wx::settle(1)).then(wx::tellAttested(1)).then(wx::ciReport(1, "pass")).then(wx::lastDone(1))
    .then(wx::subReport(0)).then(wx::ciReport(0, "pass")).then(wx::lastDone(0)).then(wx::merge(0)).then(wx::close)
    .expect(wx::state.closed and wx::viol == Set())
  // The same break on the fixture independent: task 0's last step passed and its review has a current pass, so its
  // merger starts at once (merger-at-attested); CI fails at its merge, where no fix starts, and Legion tells the owner.
  // The owner runs the job again, or returns task 0 to its implementation step.
  action independentTold = wx::initSetup(INDEPENDENT).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::pass(0, true)).then(wx::settle(0)).then(wx::acquire(1)).then(wx::pass(1, false)).then(wx::settle(0))
    .then(wx::lastDone(0)).then(wx::tellAttested(0)).then(wx::ciReport(0, "fail")).then(wx::ciNotice(0))
    .expect(wx::state.phase.get(0) == wx::Merging and wx::state.ci.get(0) == "fail-noticed" and
      wx::state.fix.get(0) == wx::noFix and wx::completion and wx::viol == Set())
  run independentRerunTest = independentTold.then(wx::rerunCi(0, "pass")).then(wx::merge(0)).then(wx::close)
    .expect(wx::state.closed and wx::viol == Set())
  run independentReturnTest = independentTold.then(wx::returnByOwner(0)).then(wx::acquire(0)).then(wx::pass(0, true))
    .then(wx::settle(0)).then(wx::acquire(1)).then(wx::pass(1, false)).then(wx::settle(0)).then(wx::lastDone(0))
    .then(wx::tellAttested(0)).then(wx::ciReport(0, "pass")).then(wx::merge(0)).then(wx::close)
    .expect(wx::state.closed and wx::state.retros.get(0) == 1 and wx::viol == Set())

  // approved-INFRA-57-owner-return-onlyAllowedStarts.itf.json, through its CI notice. Task 21 has reached only its
  // planner (step 40), not its implementation (step 41): a return must not make that implementation ready before
  // the planner passed. The owner's new run of the failed job is still offered, including after an unrelated CI
  // report from the trace.
  action ownerBeforeImplementation = ir::initPlan(INFRA_57_normal::PLAN).then(ir::stop(10)).then(ir::restart(10))
    .then(ir::startTask(0)).then(ir::ciReport(0, "fail")).then(ir::acquire(0)).then(ir::pass(0, true))
    .then(ir::ciReport(0, "pass")).then(ir::startTask(19)).then(ir::ciReport(19, "fail"))
    .then(ir::startTask(20)).then(ir::ciReport(20, "pass")).then(ir::startTask(21)).then(ir::startTask(1))
    .then(ir::startTask(2)).then(ir::startTask(3)).then(ir::ciReport(1, "pass")).then(ir::settle(0))
    .then(ir::startTask(14)).then(ir::acquire(26)).then(ir::ciReport(21, "fail")).then(ir::ciNotice(21))
  run ownerReturnBeforeImplementationTest = ownerBeforeImplementation
    .expect(ir::state.pos.get(21) == 0 and ir::state.sst.get(40) == ir::Ready and
      ir::state.sst.get(41) == ir::Idle and not(ir::canReturnByOwner(ir::state, 21)) and
      not(ir::otherMoves(ir::state).contains(("returnByOwner", ir::arg(21)))) and
      ir::otherMoves(ir::state).contains(("rerunCi", ir::arg(21).with("res", "pass"))) and ir::viol == Set())
    .then(ir::ciReport(3, "fail"))
    .expect(not(ir::canReturnByOwner(ir::state, 21)) and ir::canRerunCi(ir::state, 21, "pass") and
      not(ir::canRerunCi(ir::state, 21, "fail")) and ir::onlyAllowedStarts and ir::completion)
    .then(ir::rerunCi(21, "pass")).expect(ir::state.ci.get(21) == "pass" and ir::viol == Set())

  run rerunFailureGoesOnDroppedTest = rfg::initSetup(STALE_TWICE).then(rfg::startTask(0)).then(rfg::acquire(0))
    .then(rfg::reportFailure(0, Set(0), -1)).then(rfg::settle(0)).then(rfg::acquire(1)).then(rfg::pass(1, true))
    .then(rfg::settle(0)).then(rfg::confirm(0, 0)).then(rfg::acquire(0)).then(rfg::reportFailure(0, Set(0), -1))
    .then(rfg::settle(0)).expect(rfg::state.phase.get(0) == rfg::Last and rfg::state.pos.get(0) == 2 and
      rfg::canConfirm(rfg::state, 0, 0) and rfg::state.nfail.get(0) == 2 and rfg::viol == Set())

  run mergerAtAttestedDroppedTest = mat::initPlan(independent).then(mat::startTask(0)).then(mat::acquire(0))
    .then(mat::pass(0, true)).then(mat::settle(0)).then(mat::acquire(1)).then(mat::pass(1, false)).then(mat::settle(0))
    .expect(mat::state.ci.get(0) == "none" and not(mat::canLastDone(mat::state, 0)) and
      mat::state.retros.get(0) == 0 and mat::viol == Set())

  run replayEndedNoticeDroppedTest = ren::initPlan(returnsTogether).then(ren::startTask(1)).then(ren::startTask(2))
    .then(ren::acquire(1)).then(ren::acquire(4)).then(ren::pass(1, true)).then(ren::settle(1)).then(ren::pass(4, false))
    .then(ren::settle(2)).then(ren::ciReport(2, "pass")).then(ren::acquire(2)).then(ren::lastDone(2))
    .then(ren::pass(2, false)).then(ren::settle(1)).then(ren::acquire(3)).then(ren::pass(3, true)).then(ren::settle(1))
    .then(ren::startTask(0)).then(ren::confirm(1, 1)).then(ren::acquire(2)).then(ren::reportFailure(2, Set(1), -1))
    .then(ren::settle(1)).then(ren::acquire(1)).then(ren::pass(1, true)).then(ren::settle(1)).then(ren::acquire(2))
    .then(ren::pass(2, false)).then(ren::settle(1)).then(ren::acquire(3)).then(ren::acquire(0)).then(ren::pass(3, true))
    .then(ren::settle(1)).then(ren::confirm(1, 1)).then(ren::reportFailure(0, Set(1), -1)).then(ren::settle(0))
    .expect(ren::state.probe.get(1) == Set() and ren::state.sst.get(2) == ren::Reported and
      not(ren::state.notices.contains((1, "replay-ended"))) and ren::viol == Set())

  // The fault clears the waiting fix instead of holding the return. These acts inspect that loss and the existing
  // transition properties; the bounded fault search in the report checks the wider property set separately.
  run returnWaitsFixDroppedTest = rwf::initPlan(returnsTogether).then(rwf::startTask(1)).then(rwf::startTask(2))
    .then(rwf::acquire(1)).then(rwf::acquire(4)).then(rwf::pass(1, true)).then(rwf::settle(1)).then(rwf::pass(4, false))
    .then(rwf::settle(2)).then(rwf::acquire(2)).then(rwf::pass(2, false)).then(rwf::settle(1)).then(rwf::acquire(3))
    .then(rwf::pass(3, true)).then(rwf::settle(1)).then(rwf::startTask(0)).then(rwf::acquire(0))
    .then(rwf::ciReport(1, "fail")).then(rwf::startFix(1)).then(rwf::reportFailure(0, Set(1), -1))
    .then(rwf::settle(0)).expect(rwf::state.fix.get(1) == rwf::noFix and rwf::state.pos.get(1) == 2 and
      rwf::state.sst.get(3) == rwf::Ready and rwf::viol == Set())

  // The regression of `doPass`'s end of a rework (R24): the acts of the 39-state trace of completion on plan oldinput
  // that the search with return-waits-fix dropped found (no fix opens in it), up to the owner's return. GitHub refuses
  // task 1's merge, which returns task 1 to its implementation step (step 2); that step passes again, so task 1 is no
  // longer under rework when CI fails there, Legion tells the owner and the owner returns task 1. The return resets
  // task 1 to its implementation step: the trace's next act, the settle of task 1's first group, waits until that step
  // has reported again. Task 1 then finishes, merges with one retro, and the issue closes. Before the fix, task 1 stayed
  // under rework, the return shared that rework and reset nothing, and task 1 waited at its merge for a CI pass that
  // no act could bring.
  run ownerReturnAfterReworkTest = w::initPlan(oldinput).then(w::startTask(0)).then(w::stop(0)).then(w::restart(0))
    .then(w::startTask(0)).then(w::ciReport(0, "fail")).then(w::acquire(0)).then(w::pass(0, true)).then(w::settle(0))
    .then(w::ciReport(0, "pass")).then(w::acquire(1)).then(w::pass(1, true)).then(w::ciReport(0, "pass"))
    .then(w::tellAttested(0)).then(w::settle(0)).then(w::lastDone(0)).then(w::startTask(1)).then(w::reportDefect(0))
    .then(w::acquire(2)).then(w::pass(2, true)).then(w::ciReport(1, "pass")).then(w::settle(1)).then(w::acquire(3))
    .then(w::pass(3, false)).then(w::tellAttested(1)).then(w::settle(1)).then(w::lastDone(1)).then(w::refuseMerge(1))
    .expect(w::state.repairing.contains(1) and w::viol == Set())
    .then(w::acquire(2)).then(w::pass(2, true))
    .expect(not(w::state.repairing.contains(1)) and w::viol == Set())
    .then(w::ciReport(1, "fail")).then(w::ciNotice(1)).then(w::returnByOwner(1))
    .expect(w::state.phase.get(1) == w::Run and w::state.pos.get(1) == 0 and w::state.sst.get(2) == w::Ready and
      w::state.sst.get(3) == w::Idle and w::state.repairing.contains(1) and w::state.ci.get(1) == "fail-returned" and
      not(w::canSettle(w::state, 1)) and w::completion and w::viol == Set())
    .then(w::acquire(2)).then(w::pass(2, true)).then(w::settle(1)).then(w::acquire(3)).then(w::pass(3, false))
    .then(w::settle(1)).then(w::tellAttested(1)).then(w::lastDone(1)).then(w::ciReport(1, "pass")).then(w::merge(1))
    .then(w::nextChange).then(w::close)
    .expect(w::completion and w::state.closed and w::state.retros.get(1) == 1 and w::state.merges.get(1) == 1 and
      w::viol == Set())

  // R14/R16: init accepts the earlier plan, not either candidate. The owner first gives an acyclic edit of task 2,
  // while both implementers run. It changes the accepted waits without ending, starting or restarting a step.
  pure val versionPlansTest = assert(and {
    refusals(versionBase, "approved") == Set(), refusals(versionValid, "approved") == Set(),
    refusals(versionCycle, "approved") == Set("wait-cycle")
  })
  action versionRunning = wx::initSetup(VERSION_CYCLE).then(wx::startTask(0)).then(wx::startTask(1))
    .then(wx::acquire(0)).then(wx::acquire(1))
    .expect(wx::state.versions[0].plan == versionBase and wx::state.left.versions == 2 and
      wx::state.sst.get(0) == wx::Active and wx::state.sst.get(1) == wx::Active)
  action validVersion = versionRunning.then(wx::proposeVersion)
    .expect(wx::state.versions[0].plan == versionValid and wx::state.info == wx::facts(VERSION_CYCLE.with("plan", versionValid))
      and wx::state.info.needs.get(2) == Set(0, 1) and wx::state.left.versions == 1 and
      wx::state.phase.get(2) == wx::Wait and wx::state.sst.get(0) == wx::Active and
      wx::state.sst.get(1) == wx::Active and wx::state.restarted == Set() and wx::state.notices == Set() and
      wx::viol == Set())
    .then(wx::pass(0, true)).then(wx::settle(0)).then(wx::ciReport(0, "pass"))
    .expect(wx::state.head.get(0) == Set(1) and wx::state.writes.get(0) == 1 and
      wx::state.phase.get(0) == wx::Last and wx::state.sst.get(1) == wx::Active and wx::viol == Set())
  run validVersionTest = validVersion.expect(wx::completion and wx::measureDecreases and wx::didVersion)

  // Compare the whole state across the refusal. Only the delivered proposal, version budget, owner notice and
  // derived measure change; this includes the accepted plan/facts, every runtime map, reports, heads and sessions.
  // A singleton choice pins the pre-state across expect; a val is a state-dependent definition, not a snapshot.
  action refusedVersionPreserves = {
    nondet before = Set(wx::state).oneOf()
    val expected = before.with("versions", [before.versions[0]])
      .with("left", before.left.with("versions", before.left.versions - 1))
      .with("notices", before.notices.union(Set((0, "version-refused"))))
    all {
      wx::versionRefusals(before) == Set("wait-cycle"),
      wx::otherMoves(before).contains(("proposeVersion", wx::arg(-1))),
      wx::proposeVersion
    }.expect(wx::state == expected.with("measured", wx::measure(expected)))
  }
  // After refusing the second version, the accepted earlier workflow still runs to its unchanged end: reviewer 3
  // releases task 1's merge, which releases tester 2, which releases task 0's merge, and the issue closes.
  run refusedVersionTest = validVersion.then(refusedVersionPreserves)
    .expect(wx::state.versions[0].plan == versionValid and wx::state.left.versions == 0 and
      wx::state.notices.contains((0, "version-refused")) and wx::viol == Set())
    .then(wx::pass(1, true)).then(wx::settle(1)).then(wx::ciReport(1, "pass"))
    .then(wx::startTask(3)).then(wx::acquire(3)).then(wx::pass(3, false)).then(wx::settle(3))
    .then(wx::tellAttested(1)).then(wx::lastDone(1)).then(wx::merge(1))
    .then(wx::lastDone(3)).then(wx::ciReport(3, "pass")).then(wx::merge(3))
    .then(wx::startTask(2)).then(wx::acquire(2)).then(wx::pass(2, false)).then(wx::settle(2))
    .then(wx::tellAttested(0)).then(wx::lastDone(0)).then(wx::merge(0))
    .then(wx::lastDone(2)).then(wx::ciReport(2, "pass")).then(wx::merge(2)).then(wx::close)
    .expect(wx::state.closed and wx::completion and wx::viol == Set())

  run versionRunningTaskRefusedTest = wx::initSetup(VERSION_RUNNING).then(wx::startTask(0)).then(wx::acquire(0))
    .expect(wx::versionRefusals(wx::state) == Set("version-task"))
    .then(wx::proposeVersion).expect(wx::state.versions[0].plan == versionBase and
      wx::state.sst.get(0) == wx::Active and wx::state.notices == Set((0, "version-refused")) and wx::viol == Set())
  run versionOtherOwnerRefusedTest = wx::initSetup(VERSION_OWNER).then(wx::startTask(0)).then(wx::acquire(0))
    .expect(wx::versionRefusals(wx::state) == Set("version-owner"))
    .then(wx::proposeVersion).expect(wx::state.versions[0].plan == versionBase and
      wx::state.notices == Set((77, "version-refused")) and wx::viol == Set())
  run versionStoppedTaskTest = wx::initSetup(VERSION_STOPPED).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::stop(2)).then(wx::proposeVersion)
    .expect(wx::state.versions[0].plan == versionValid and wx::state.phase.get(2) == wx::Wait and
      wx::state.pos.get(2) == -1 and wx::state.restarted == Set(2) and wx::state.sst.get(0) == wx::Active and
      wx::state.subst.get(0) == -1 and wx::state.subst.get(2) == -1 and wx::viol == Set())

  // All new runtime slots exist as idle reservations, but neither participate in the accepted graph nor affect
  // its waits before delivery. Addition changes only the accepted graph, presence, delivery budget and measure.
  action addReservedTask = wx::initSetup(VERSION_SLOT).then(wx::startTask(0)).then(wx::acquire(0))
    .expect(wx::state.present == Set(0, 1) and wx::state.info.tasks == Set(0, 1) and
      wx::state.phase.get(2) == wx::Wait and wx::state.sst.get(2) == wx::Idle and wx::state.sst.get(3) == wx::Idle)
    .then({
      nondet before = Set(wx::state).oneOf()
      val expected = before.with("versions", [proposal(0, versionSlotAdded), proposal(0, versionSlotBase)])
        .with("left", before.left.with("versions", 1)).with("present", Set(0, 1, 2))
        .with("versionChanged", true)
        .with("info", wx::extendFacts(before.info, wx::facts(VERSION_SLOT.with("plan", versionSlotAdded))))
      wx::proposeVersion.expect(wx::state == expected.with("measured", wx::measure(expected)))
    })
    .expect(wx::state.info.tasks == Set(0, 1, 2) and wx::state.head.get(2) == Set() and
      wx::state.writes.get(2) == 0 and wx::state.nfail.get(2) == 0 and wx::state.rep.get(2) == wx::noRep and
      wx::state.subst.get(2) == -1 and wx::state.fix.get(2) == wx::noFix and wx::viol == Set())
  run versionAdditionTest = addReservedTask.then(wx::startTask(2)).then(wx::acquire(2))
    .then(wx::pass(2, true)).then(wx::settle(2)).then(wx::acquire(3)).then(wx::pass(3, false)).then(wx::settle(2))
    .then(wx::tellAttested(2)).then(wx::lastDone(2)).then(wx::ciReport(2, "pass")).then(wx::merge(2))
    .expect(wx::state.phase.get(2) == wx::Done and wx::state.mainSet.contains(21) and wx::viol == Set())

  action removeReservedTask = {
    nondet before = Set(wx::state).oneOf()
    val expected = before.with("versions", [proposal(0, versionSlotBase)]).with("present", Set(0, 1))
      .with("left", before.left.with("versions", 0))
      .with("info", wx::extendFacts(before.info, wx::facts(VERSION_SLOT)))
    wx::proposeVersion.expect(wx::state == expected.with("measured", wx::measure(expected)))
  }
  action finishSlotBase = wx::pass(0, false).then(wx::settle(0)).then(wx::lastDone(0))
    .then(wx::ciReport(0, "pass")).then(wx::merge(0)).then(wx::startTask(1)).then(wx::acquire(1))
    .then(wx::pass(1, false)).then(wx::settle(1)).then(wx::lastDone(1)).then(wx::ciReport(1, "pass"))
    .then(wx::merge(1)).expect(wx::noLostWork and wx::viol == Set())
    .then(wx::close).expect(wx::state.closed)
  run versionWaitingRemovalTest = addReservedTask.then(removeReservedTask)
    .expect(wx::state.info.tasks == Set(0, 1) and wx::state.phase.get(2) == wx::Wait and
      not(wx::enabledWork(wx::state).contains(("startTask", wx::arg(2)))) and wx::viol == Set())
    .then(finishSlotBase).expect(wx::noLostWork and wx::viol == Set())
  // Version 40 permits removal, but the removed implementer's commit never reaches main.
  // The monitor must report that lost work at closure without changing the retained session.
  run versionStoppedRemovalTest = addReservedTask.then(wx::startTask(2)).then(wx::acquire(2))
    .then(wx::pass(2, true)).then(wx::settle(2)).then(wx::stop(2))
    .expect(wx::state.head.get(2) == Set(21) and wx::state.writes.get(2) == 1 and
      wx::state.notices.contains((2, "stopped")) and wx::state.subst.get(2) == -1)
    .then(removeReservedTask).then(finishSlotBase)
    .expect(wx::state.head.get(2) == Set(21) and wx::state.writes.get(2) == 1 and
      wx::state.notices.contains((2, "stopped")) and wx::state.subst.get(2) == -1 and
      wx::state.mainSet == Set() and not(wx::noLostWork) and wx::viol == Set("noLostWork"))

  // Adding a task can itself introduce a cycle, without editing any running task. The old implementation has
  // already pushed; refusal preserves every runtime field, then the earlier graph continues to its normal close.
  action addedCycleRefused = wx::initSetup(VERSION_ADD_CYCLE).then(wx::startTask(0)).then(wx::startTask(1))
    .then(wx::acquire(0)).then(wx::acquire(1)).then(wx::pass(0, true)).then(wx::settle(0))
    .then(wx::ciReport(0, "pass")).then({
      nondet before = Set(wx::state).oneOf()
      val expected = before.with("versions", [before.versions[0]]).with("left", before.left.with("versions", 0))
        .with("notices", Set((0, "version-refused")))
      all { wx::versionRefusals(before) == Set("wait-cycle"), wx::proposeVersion }
        .expect(wx::state == expected.with("measured", wx::measure(expected)))
    })
  run versionAddedCycleRefusedTest = addedCycleRefused
    .expect(wx::state.info.tasks == Set(0, 1, 2, 3) and not(wx::state.present.contains(4)) and wx::viol == Set())
    .then(wx::pass(1, true)).then(wx::settle(1)).then(wx::ciReport(1, "pass"))
    .then(wx::startTask(3)).then(wx::acquire(3)).then(wx::pass(3, false)).then(wx::settle(3))
    .then(wx::tellAttested(1)).then(wx::lastDone(1)).then(wx::merge(1))
    .then(wx::lastDone(3)).then(wx::ciReport(3, "pass")).then(wx::merge(3))
    .then(wx::startTask(2)).then(wx::acquire(2)).then(wx::pass(2, false)).then(wx::settle(2))
    .then(wx::tellAttested(0)).then(wx::lastDone(0)).then(wx::merge(0))
    .then(wx::lastDone(2)).then(wx::ciReport(2, "pass")).then(wx::merge(2)).then(wx::close)
    .expect(wx::state.closed and wx::viol == Set())

  // R16's two refusals are distinct. Both retain the accepted plan and the whole runtime, apart from the answer.
  action removalRefused(by) = {
    nondet before = Set(wx::state).oneOf()
    val expected = before.with("versions", [before.versions[0]]).with("left", before.left.with("versions", 0))
      .with("notices", before.notices.union(Set((by, "version-refused"))))
    all {
      before.versions[1].owner == by,
      wx::versionRefusals(before) != Set(),
      wx::proposeVersion
    }.expect(wx::state == expected.with("measured", wx::measure(expected)))
  }
  run versionRunningRemovalRefusedTest = wx::initSetup(VERSION_EDITABLE).then(wx::startTask(0)).then(wx::acquire(0))
    .expect(wx::versionRefusals(wx::state) == Set("version-task"))
    .then(removalRefused(0)).expect(wx::versionEditable and wx::versionOwned and wx::viol == Set())
  run versionDoneRemovalRefusedTest = wx::initSetup(VERSION_EDITABLE).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::pass(0, false)).then(wx::settle(0)).then(wx::lastDone(0)).then(wx::ciReport(0, "pass"))
    .then(wx::merge(0)).then(wx::startTask(1)).then(wx::acquire(1))
    .expect(wx::versionRefusals(wx::state) == Set("version-task"))
    .then(removalRefused(0)).expect(wx::state.phase.get(0) == wx::Done and wx::viol == Set())
  run versionForeignRemovalRefusedTest = wx::initSetup(VERSION_FOREIGN).then(wx::startTask(0)).then(wx::acquire(0))
    .expect(wx::versionRefusals(wx::state) == Set("version-owner"))
    .then(removalRefused(77)).expect(wx::state.notices.contains((77, "version-refused")) and wx::viol == Set())
  run versionRemovedReferenceRefusedTest = wx::initSetup(VERSION_REFERENCE).then(wx::startTask(2)).then(wx::acquire(2))
    .expect(wx::versionRefusals(wx::state) == Set("version-reference"))
    .then(removalRefused(0)).expect(wx::versionReferences and wx::viol == Set())
  run versionRemovedNeedRefusedTest = wx::initSetup(VERSION_NEED).then(wx::startTask(2)).then(wx::acquire(2))
    .expect(wx::versionRefusals(wx::state).contains("needs-part"))
    .then(removalRefused(0)).expect(wx::viol == Set())
  run versionSubownerRemovalTest = wx::initSetup(VERSION_NESTED).then(wx::startTask(0)).then(wx::startTask(1))
    .then(wx::acquire(0)).then(wx::proposeVersion)
    .expect(wx::state.info.tasks == Set(0, 1, 3, 4) and wx::state.present == Set(0, 1) and
      wx::state.sst.get(0) == wx::Active and wx::viol == Set())
  run versionSubownerAdditionTest = wx::initSetup(VERSION_NESTED_ADD).then(wx::startTask(0)).then(wx::startTask(1))
    .then(wx::acquire(0)).then(wx::proposeVersion)
    .expect(wx::state.present == Set(0, 1, 2, 3) and wx::state.info.parent.get(3) == 0 and
      wx::state.phase.get(3) == wx::Wait and wx::state.sst.get(4) == wx::Idle and wx::state.sst.get(0) == wx::Active and
      wx::viol == Set())
  pure val versionDescendantsTest = assert(versionShape(nested, restrict(nested, Set(1))) and
    not(wx::referencesPresent(restrict(nested, Set(1)))))
  run versionForeignDescendantsRefusedTest = wx::initSetup(VERSION_DESCENDANTS).then(wx::startTask(0))
    .expect(wx::versionRefusals(wx::state).contains("version-owner"))
    .then(removalRefused(0)).expect(wx::state.present == Set(0, 1, 2) and wx::viol == Set())
  run versionOrphanRefusedTest = wx::initSetup(VERSION_ORPHAN).then(wx::startTask(0))
    .expect(wx::canProposeVersion(wx::state) and wx::versionRefusals(wx::state).contains("version-reference"))
    .then(removalRefused(7)).expect(wx::state.present == Set(0, 1, 2) and wx::viol == Set())

  // Nonvacuity of the R14/R16 properties: each fixed act is offered by the actual reduced/unreduced selector.
  // The accepted version changes the graph by making the reserved implementation task present.
  action versionWitnessAct(name: str, id: int): bool = all {
    wx::enabledWork(wx::state).contains((name, wx::arg(id))),
    if (name == "startTask") wx::startTask(id)
    else if (name == "acquire") wx::acquire(id)
    else wx::doProposeVersion
  }
  run didVersionTest = wx::initSetup(VERSION_SLOT).expect(not(wx::didVersion))
    .then(versionWitnessAct("startTask", 0)).then(versionWitnessAct("acquire", 0))
    .expect(not(wx::didVersion))
    .then(versionWitnessAct("proposeVersion", -1))
    .expect(wx::didVersion and wx::state.versions[0].plan == versionSlotAdded and wx::state.present.contains(2) and
      wx::versionEditable and wx::versionOwned and wx::versionReferences and wx::viol == Set())

  // The reported owner-77 probe remains an offered candidate, but neither R16 refusal can be bypassed by
  // changing only a task's steps. The captured frame proves that refusal also retains its running session.
  run runningForeignStepChangeRefusedTest = wx::initSetup(VERSION_STEP_FOREIGN_RUNNING)
    .then(wx::startTask(0)).then(wx::acquire(0))
    .expect(wx::canProposeVersion(wx::state) and
      wx::versionRefusals(wx::state) == Set("version-task", "version-owner"))
    .then(removalRefused(77))
    .expect(not(wx::state.versions[0].plan.steps.keys().contains(2)) and wx::state.sst.get(0) == wx::Active and
      wx::state.info.ngroups.get(0) == 1 and wx::versionEditable and wx::versionOwned and wx::viol == Set())
  run runningOwnedStepChangeRefusedTest = wx::initSetup(VERSION_STEP_RUNNING)
    .then(wx::startTask(0)).then(wx::acquire(0))
    .expect(wx::canProposeVersion(wx::state) and wx::versionRefusals(wx::state) == Set("version-task"))
    .then(removalRefused(0)).expect(wx::state.sst.get(0) == wx::Active and wx::state.sst.get(2) == wx::Idle and
      wx::state.info.ngroups.get(0) == 1 and wx::viol == Set())
  run foreignWaitingStepChangeRefusedTest = wx::initSetup(VERSION_STEP_FOREIGN)
    .then(wx::startTask(0)).then(wx::acquire(0))
    .expect(wx::canProposeVersion(wx::state) and wx::versionRefusals(wx::state) == Set("version-owner"))
    .then(removalRefused(77)).expect(wx::state.phase.get(1) == wx::Wait and wx::state.info.ngroups.get(1) == 1 and
      not(wx::state.versions[0].plan.steps.keys().contains(2)) and wx::viol == Set())
  run doneStepChangeRefusedTest = wx::initSetup(VERSION_STEP_RUNNING).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::pass(0, false)).then(wx::settle(0)).then(wx::lastDone(0)).then(wx::ciReport(0, "pass"))
    .then(wx::merge(0)).then(wx::startTask(1)).then(wx::acquire(1))
    .expect(wx::canProposeVersion(wx::state) and wx::versionRefusals(wx::state) == Set("version-task"))
    .then(removalRefused(0)).expect(wx::state.phase.get(0) == wx::Done and wx::state.sst.get(1) == wx::Active and
      wx::state.info.ngroups.get(0) == 1 and wx::viol == Set())

  // A reserved StepDef can validly extend an owned waiting task. Its new group really executes; merely
  // checking a refusal string would not catch a discarded step or an incorrect step/session definition.
  run ownedWaitingStepChangeTest = wx::initSetup(VERSION_STEP_WAITING).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::proposeVersion)
    .expect(wx::state.versions[0].plan == STEP_CHANGED_WAITING and wx::state.info.ngroups.get(1) == 2 and
      wx::state.phase.get(1) == wx::Wait and wx::state.sst.get(0) == wx::Active and wx::state.sst.get(2) == wx::Idle and
      wx::didVersion and wx::viol == Set())
    .then(wx::pass(0, false)).then(wx::settle(0)).then(wx::ciReport(0, "pass")).then(wx::lastDone(0))
    .then(wx::startTask(1)).then(wx::acquire(1)).then(wx::pass(1, false)).then(wx::settle(1))
    .expect(wx::state.pos.get(1) == 1 and wx::state.sst.get(2) == wx::Ready and wx::agent(wx::state, 2) == 9)
    .then(wx::acquire(2)).then(wx::pass(2, false)).then(wx::settle(1)).then(wx::lastDone(1))
    .then(wx::ciReport(1, "pass")).then(wx::merge(1)).then(wx::close)
    .expect(wx::state.closed and wx::viol == Set())
  run ownedStoppedStepChangeTest = wx::initSetup(VERSION_STEP_RUNNING).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::stop(0)).then(wx::proposeVersion)
    .expect(wx::state.versions[0].plan == STEP_CHANGED_RUNNING and wx::state.phase.get(0) == wx::Wait and
      wx::state.pos.get(0) == -1 and wx::state.restarted == Set(0) and wx::state.info.ngroups.get(0) == 2 and
      wx::state.sst.get(2) == wx::Idle and wx::agent(wx::state, 0) == 1 and wx::didVersion and wx::viol == Set())
    .then(wx::startTask(0)).then(wx::acquire(0)).then(wx::pass(0, false)).then(wx::settle(0))
    .expect(wx::state.pos.get(0) == 1 and wx::state.sst.get(2) == wx::Ready and wx::agent(wx::state, 2) == 9)
    .then(wx::acquire(2)).then(wx::pass(2, false)).then(wx::settle(0)).then(wx::lastDone(0))
    .then(wx::ciReport(0, "pass")).then(wx::merge(0)).then(wx::startTask(1)).then(wx::acquire(1))
    .then(wx::pass(1, false)).then(wx::settle(1)).then(wx::lastDone(1)).then(wx::ciReport(1, "pass"))
    .then(wx::merge(1)).then(wx::close).expect(wx::state.closed and wx::viol == Set())

  // The independent monitors must also detect forbidden step-only acceptance when their rule is dropped.
  // Every act below is checked against the deeper reduction's actual enabledWork set.
  run runningStepChangeEditableFaultTest = stepEditable::initSetup(VERSION_STEP_RUNNING.with("reduce", true))
    .expect(stepEditable::enabledWork(stepEditable::state).contains(("startTask", stepEditable::arg(0))))
    .then(stepEditable::startTask(0))
    .expect(stepEditable::enabledWork(stepEditable::state).contains(("startTask", stepEditable::arg(1))))
    .then(stepEditable::startTask(1))
    .expect(stepEditable::enabledWork(stepEditable::state).contains(("acquire", stepEditable::arg(0))))
    .then(stepEditable::acquire(0))
    .expect(stepEditable::enabledWork(stepEditable::state).contains(("proposeVersion", stepEditable::arg(-1))))
    .then(stepEditable::proposeVersion)
    .expect(stepEditable::state.versions[0].plan.steps.keys().contains(2) and
      stepEditable::state.sst.get(0) == stepEditable::Active and not(stepEditable::versionEditable))
  run foreignStepChangeOwnedFaultTest = stepOwned::initSetup(VERSION_STEP_FOREIGN.with("reduce", true))
    .expect(stepOwned::enabledWork(stepOwned::state).contains(("startTask", stepOwned::arg(0))))
    .then(stepOwned::startTask(0))
    .expect(stepOwned::enabledWork(stepOwned::state).contains(("acquire", stepOwned::arg(0))))
    .then(stepOwned::acquire(0))
    .expect(stepOwned::enabledWork(stepOwned::state).contains(("proposeVersion", stepOwned::arg(-1))))
    .then(stepOwned::proposeVersion)
    .expect(stepOwned::state.versions[0].owner == 77 and stepOwned::state.versions[0].plan.steps.keys().contains(2) and
      stepOwned::state.phase.get(1) == stepOwned::Wait and not(stepOwned::versionOwned))
}
