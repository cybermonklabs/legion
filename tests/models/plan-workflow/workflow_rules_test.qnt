// The later half of the fixed-action tests of the plan workflow, in the order they had in workflow_test.qnt: the rules
// of root spec version 40 where the model's variant4 departed from it, the owner's acts after a CI notice, the controls
// of dropped rules and the later versions of a plan. The two halves are two modules so that the one `quint test` call
// of each fits in a CI leg of its own. The instance `w` and the acts report, passedGroup and independentLast are the
// same as workflow_test.qnt's.
module workflow_rules_test {
  import plan_form.refusals from "./plan_form"
  import plan_form.Review from "./plan_form"
  import plan_form.Other from "./plan_form"
  import plan_form.REDUCE_ALL from "./plan_form"
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import plan_form.Setup from "./plan_form"
  import examples.* from "./examples"
  // The approved text, unreduced.
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = Set(), REDUCE = false,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as w from "./workflow"
  // The same plan with one CI failure for each task and every other count 0: case 2 of the comparison of root spec
  // version 40 with the model's variant4 (the rule return-shares-rework), and the rule return-waits-fix.
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = Set(),
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0,
    VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as c2 from "./workflow"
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
      VERSION_STEP_WAITING, VERSION_STEP_FOREIGN], DROP = "", FOCUS = Set(), REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0,
    DEFECTS = 0, WITNESS_FLAGS = true) as wx from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"),
    SETUPS = [VERSION_STEP_RUNNING.with("reduce", true)], DROP = "version-task-editable", FOCUS = Set(),
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 0, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as stepEditable from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"),
    SETUPS = [VERSION_STEP_FOREIGN.with("reduce", true)], DROP = "version-task-owner", FOCUS = Set(),
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 0, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as stepOwned from "./workflow"
  // Regression of the 24-state owner-return trace on INFRA-57 normal: its planner has not run when CI fails.
  import corpus_INFRA_57_normal as INFRA_57_normal from "./corpus/INFRA-57-normal"
  import workflow(PLANS = [INFRA_57_normal::PLAN], TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = Set(),
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as ir from "./workflow"
  // Semantic controls for rules whose absence need not break one of R2's properties. Each checks the former
  // behavior with exactly one rule dropped, and fails when that DROP is restored to "".
  import workflow(PLANS = [independent], TEXTS = Set("approved"), SETUPS = [], DROP = "merger-at-attested",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as mat from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = [], DROP = "replay-ended-notice",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as ren from "./workflow"

  action report(s, pushes) = w::acquire(s).then(w::pass(s, pushes))
  action passedGroup(t, s, pushes) = report(s, pushes).then(w::settle(t))
  // R22 and the Design: the default steps of a next change's task t, from its first step s0 (workflow.qnt,
  // `defaultNextWork`): a planner, an implementer, a tester and a reviewer together, and the owner's acceptance; then
  // its CI pass and its merge.
  action defaultNextChange(t, s0) = w::startTask(t).then(passedGroup(t, s0, false)).then(passedGroup(t, s0 + 1, true))
    .then(w::acquire(s0 + 2)).then(w::acquire(s0 + 3)).then(w::pass(s0 + 2, false)).then(w::pass(s0 + 3, false))
    .then(w::settle(t)).then(passedGroup(t, s0 + 4, false)).then(w::ciReport(t, "pass")).then(w::lastDone(t))
    .then(w::merge(t))
  action independentLast = w::initPlan(independent).then(w::startTask(0))
    .then(passedGroup(0, 0, true)).then(passedGroup(0, 1, false))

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
    .expect(w::completion and w::state.passes.contains({ step: 2, stepRun: 0, target: 1, runId: 0, rd: Set(1, 11), agent: 3 }) and
      w::viol == Set())
    // One next change takes both waiting defects, the late one and the reported one, and runs the default steps of
    // its task 3 (steps 3 to 7) before the issue closes.
    .then(w::lastDone(1)).then(w::lastDone(2)).then(w::merge(2)).then(w::endMerger(2)).then(w::nextChange(0))
    .expect(w::state.present == Set(0, 1, 2, 3) and w::waitingDefects(w::state) == Set() and w::viol == Set())
    .then(defaultNextChange(3, 3)).then(w::close(0)).expect(w::state.closed.contains(0) and w::viol == Set())
  // A report that fails task 0 and leaves task 1 unfailed, both not done, records a pass on task 1.
  run failRecordsUnfailedPassTest = w::initPlan(multitarget).then(w::startTask(0)).then(w::startTask(1))
    .then(w::acquire(0)).then(w::acquire(1)).then(w::pass(0, true)).then(w::settle(0)).then(w::pass(1, true))
    .then(w::settle(1)).then(w::startTask(2)).then(w::acquire(2)).then(w::reportFailure(2, Set(0), -1))
    .expect(w::state.passes == Set({ step: 2, stepRun: 0, target: 1, runId: 0, rd: Set(1, 11), agent: 3 }) and w::viol == Set())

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
    .then(wx::ciReport(0, "pass")).then(wx::lastDone(0)).then(wx::merge(0)).then(wx::close(0))
    .expect(wx::state.closed.contains(0) and wx::viol == Set())

  // v2-ci-stop before the retro and the merge only (R7a): on the fixture stopped-ci-fail, the task with no
  // implementation step starts its merger once its last step passed (merger-at-attested), and a failed CI result at
  // its merge does not stop it: Legion tells its owner, the owner runs the job again (action-owner-ci), and the task
  // merges.
  run ciStopBeforeMergeTest = wx::initSetup(STOPPED_CI_FAIL).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::pass(0, false)).then(wx::settle(0)).then(wx::lastDone(0)).then(wx::ciReport(0, "fail"))
    .then(wx::ciNotice(0))
    .expect(wx::state.phase.get(0) == wx::Merging and wx::state.ci.get(0) == "fail-noticed" and
      wx::state.notices == Set((0, "told")) and wx::completion and wx::viol == Set())
    .then(wx::rerunCi(0, "pass")).then(wx::merge(0)).then(wx::close(0))
    .expect(wx::state.closed.contains(0) and wx::viol == Set())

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
    .then(wx::ciReport(0, "pass")).then(wx::lastDone(0)).then(wx::merge(0)).then(wx::close(0))
    .expect(wx::state.closed.contains(0) and wx::viol == Set())
  run sharedPartReturnTest = sharedPartTold.then(wx::returnByOwner(1))
    .expect(wx::state.pos.get(1) == 0 and wx::state.sst.get(0) == wx::Ready and
      wx::state.ci.get(1) == "fail-returned" and wx::state.repairing.contains(1) and wx::viol == Set())
    .then(wx::acquire(0)).then(wx::pass(0, true)).then(wx::settle(1)).then(wx::acquire(1)).then(wx::pass(1, false))
    .then(wx::settle(1)).then(wx::tellAttested(1)).then(wx::ciReport(1, "pass")).then(wx::lastDone(1))
    .then(wx::subReport(0)).then(wx::ciReport(0, "pass")).then(wx::lastDone(0)).then(wx::merge(0)).then(wx::close(0))
    .expect(wx::state.closed.contains(0) and wx::viol == Set())
  // The same break on the fixture independent: task 0's last step passed and its review has a current pass, so its
  // merger starts at once (merger-at-attested); CI fails at its merge, where no fix starts, and Legion tells the owner.
  // The owner runs the job again, or returns task 0 to its implementation step.
  action independentTold = wx::initSetup(INDEPENDENT).then(wx::startTask(0)).then(wx::acquire(0))
    .then(wx::pass(0, true)).then(wx::settle(0)).then(wx::acquire(1)).then(wx::pass(1, false)).then(wx::settle(0))
    .then(wx::lastDone(0)).then(wx::tellAttested(0)).then(wx::ciReport(0, "fail")).then(wx::ciNotice(0))
    .expect(wx::state.phase.get(0) == wx::Merging and wx::state.ci.get(0) == "fail-noticed" and
      wx::state.fix.get(0) == wx::noFix and wx::completion and wx::viol == Set())
  run independentRerunTest = independentTold.then(wx::rerunCi(0, "pass")).then(wx::merge(0)).then(wx::close(0))
    .expect(wx::state.closed.contains(0) and wx::viol == Set())
  run independentReturnTest = independentTold.then(wx::returnByOwner(0)).then(wx::acquire(0)).then(wx::pass(0, true))
    .then(wx::settle(0)).then(wx::acquire(1)).then(wx::pass(1, false)).then(wx::settle(0)).then(wx::lastDone(0))
    .then(wx::tellAttested(0)).then(wx::ciReport(0, "pass")).then(wx::merge(0)).then(wx::close(0))
    .expect(wx::state.closed.contains(0) and wx::state.retros.get(0) == 1 and wx::viol == Set())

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

  // The regression of `doPass`'s end of a rework (R24): the acts of the 39-state trace of completion on plan oldinput
  // that the search with return-waits-fix dropped found (no fix opens in it), up to the owner's return. GitHub refuses
  // task 1's merge, which returns task 1 to its implementation step (step 2); that step passes again, so task 1 is no
  // longer under rework when CI fails there, Legion tells the owner and the owner returns task 1. The return resets
  // task 1 to its implementation step: the trace's next act, the settle of task 1's first group, waits until that step
  // has reported again. Task 1 then finishes, merges with one retro, and the issue closes. Before the fix, task 1 stayed
  // under rework, the return shared that rework and reset nothing, and task 1 waited at its merge for a CI pass that
  // no act could bring. The defect reported of task 0 then starts a next change, which runs the default steps of its
  // task 2 (steps 4 to 8).
  action ownerReturnAfterRework = w::initPlan(oldinput).then(w::startTask(0)).then(w::stop(0)).then(w::restart(0))
    .then(w::startTask(0)).then(w::ciReport(0, "fail")).then(w::acquire(0)).then(w::pass(0, true)).then(w::settle(0))
    .then(w::ciReport(0, "pass")).then(w::acquire(1)).then(w::pass(1, true)).then(w::ciReport(0, "pass"))
    .then(w::tellAttested(0)).then(w::settle(0)).then(w::lastDone(0)).then(w::startTask(1)).then(w::reportDefect(0))
    .then(w::acquire(2)).then(w::pass(2, true)).then(w::ciReport(1, "pass")).then(w::settle(1)).then(w::acquire(3))
    .then(w::pass(3, false)).then(w::tellAttested(1)).then(w::settle(1)).then(w::lastDone(1)).then(w::refuseMerge(1))
    .expect(w::state.repairing.contains(1) and w::viol == Set())
    .then(w::acquire(2)).then(w::pass(2, true))
    .expect(not(w::state.repairing.contains(1)) and w::viol == Set())
    .then(w::ciReport(1, "fail")).then(w::ciNotice(1)).then(w::returnByOwner(1))
  run ownerReturnAfterReworkTest = ownerReturnAfterRework
    .expect(w::state.phase.get(1) == w::Run and w::state.pos.get(1) == 0 and w::state.sst.get(2) == w::Ready and
      w::state.sst.get(3) == w::Idle and w::state.repairing.contains(1) and w::state.ci.get(1) == "fail-returned" and
      not(w::canSettle(w::state, 1)) and w::completion and w::viol == Set())
    .then(w::acquire(2)).then(w::pass(2, true)).then(w::settle(1)).then(w::acquire(3)).then(w::pass(3, false))
    .then(w::settle(1)).then(w::tellAttested(1)).then(w::lastDone(1)).then(w::ciReport(1, "pass")).then(w::merge(1))
    .then(w::endMerger(1)).then(w::nextChange(0)).then(defaultNextChange(2, 4)).then(w::close(0))
    .expect(w::completion and w::state.closed.contains(0) and w::state.retros.get(1) == 1 and w::state.merges.get(1) == 1 and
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
    .then(wx::lastDone(2)).then(wx::ciReport(2, "pass")).then(wx::merge(2)).then(wx::close(0))
    .expect(wx::state.closed.contains(0) and wx::completion and wx::viol == Set())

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
        .with("graph", before.graph.with("definition", versionSlotAdded))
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
      .with("graph", before.graph.with("definition", versionSlotBase).with("dispositions",
        before.graph.dispositions.put(2, proposal(0, versionSlotBase).dispositions.get(2))))
      .with("info", wx::extendFacts(before.info, wx::facts(VERSION_SLOT)))
    wx::proposeVersion.expect(wx::state == expected.with("measured", wx::measure(expected)))
  }
  action finishSlotBase = wx::pass(0, false).then(wx::settle(0)).then(wx::lastDone(0))
    .then(wx::ciReport(0, "pass")).then(wx::merge(0)).then(wx::startTask(1)).then(wx::acquire(1))
    .then(wx::pass(1, false)).then(wx::settle(1)).then(wx::lastDone(1)).then(wx::ciReport(1, "pass"))
    .then(wx::merge(1)).expect(wx::noLostWork and wx::viol == Set())
    .then(wx::close(0)).expect(wx::state.closed.contains(0))
  run versionWaitingRemovalTest = addReservedTask.then(removeReservedTask)
    .expect(wx::state.info.tasks == Set(0, 1) and wx::state.phase.get(2) == wx::Wait and
      not(wx::enabledWork(wx::state).contains(("startTask", wx::arg(2)))) and wx::viol == Set())
    .then(finishSlotBase).expect(wx::noLostWork and wx::viol == Set())
  // R16: stopped implementation work cannot disappear without the owner's retained disposition.
  // The historical loss is exercised only by dispositionGuardOffRetainedDomainTest.
  run versionStoppedRemovalTest = addReservedTask.then(wx::startTask(2)).then(wx::acquire(2))
    .then(wx::pass(2, true)).then(wx::settle(2)).then(wx::stop(2))
    .expect(wx::state.head.get(2) == Set(21) and wx::state.writes.get(2) == 1 and
      wx::state.notices.contains((2, "stopped")) and wx::state.subst.get(2) == -1)
    .then(wx::proposeVersion)
    .expect(wx::state.info.tasks == Set(0, 1, 2) and wx::state.present == Set(0, 1, 2) and
      wx::state.notices.contains((0, "version-refused")) and wx::state.head.get(2) == Set(21) and
      wx::state.writes.get(2) == 1 and wx::state.subst.get(2) == -1 and wx::noLostWork and wx::viol == Set())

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
    .then(wx::lastDone(2)).then(wx::ciReport(2, "pass")).then(wx::merge(2)).then(wx::close(0))
    .expect(wx::state.closed.contains(0) and wx::viol == Set())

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
    .then(wx::ciReport(1, "pass")).then(wx::merge(1)).then(wx::close(0))
    .expect(wx::state.closed.contains(0) and wx::viol == Set())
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
    .then(wx::merge(1)).then(wx::close(0)).expect(wx::state.closed.contains(0) and wx::viol == Set())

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
