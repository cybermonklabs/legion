module examples {
  import plan_form.* from "./plan_form"

  pure def td(needs: Set[int]): TaskDef = {
    parent: -1, sub: false, subAgent: -1, needs: needs, merges: false,
    attests: Set(), hasAttests: false, added: false
  }
  pure def sd(t: int, g: int, role: Role, a: int): StepDef = { task: t, pos: g, role: role, agent: a }
  pure def example(name: str, tasks: int -> TaskDef, steps: int -> StepDef): Plan = {
    name: name, tasks: tasks, steps: steps
  }

  // Root Design, "An example with five tasks": A, B, C, D, E.
  pure val fiveTasks = example("five-tasks",
    Map(0 -> td(Set()), 1 -> td(Set()), 2 -> td(Set(1)), 3 -> td(Set(0, 2)), 4 -> td(Set(3))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Review, 2), 2 -> sd(1, 0, Impl, 3),
        3 -> sd(1, 1, Review, 4), 4 -> sd(2, 0, Impl, 5), 5 -> sd(2, 1, Review, 6),
        6 -> sd(3, 0, Impl, 5), 7 -> sd(3, 1, Review, 6), 8 -> sd(4, 0, Tester, 7)))
  pure val fiveTasksSeparate = fiveTasks.with("name", "five-tasks-B-merges")
    .with("tasks", fiveTasks.tasks.setBy(1, t => t.with("merges", true)))

  // Root Design, "An example of attestation": A, B, T, R, C.
  pure val attestation = example("attestation",
    Map(0 -> td(Set()), 1 -> td(Set()), 2 -> td(Set(0, 1)), 3 -> td(Set(0, 1)), 4 -> td(Set(2, 3))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Impl, 2), 2 -> sd(2, 0, Tester, 3),
        3 -> sd(3, 0, Review, 4), 4 -> sd(4, 0, Impl, 5), 5 -> sd(4, 1, Review, 6)))

  // R5 default; also first/cases/default{,0}.json (the bound is not a plan field).
  pure val defaultPlan = example("default", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Other, 1), 1 -> sd(0, 1, Impl, 2), 2 -> sd(0, 2, Tester, 3),
        3 -> sd(0, 2, Review, 4), 4 -> sd(0, 3, Other, 0)))

  // Root Design F and F1; F2 depends on F1. F2's review is by its owner.
  pure val nested = example("nested",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7),
        1 -> td(Set()).with("parent", 0), 2 -> td(Set(1)).with("parent", 0)),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2),
        2 -> sd(2, 0, Impl, 3), 3 -> sd(2, 1, Review, 7)))
  // Two reserved parts, each used only if the sub-owner receives a return.
  pure val nestedRepair = example("nested-repair",
    nested.tasks.put(3, td(Set()).with("parent", 0).with("added", true))
      .put(4, td(Set(3)).with("parent", 0).with("added", true)),
    nested.steps.put(4, sd(3, 0, Impl, 8)).put(5, sd(3, 1, Review, 9))
      .put(6, sd(4, 0, Impl, 8)).put(7, sd(4, 1, Review, 9)))

  // Small plans from first/cases. Bound-only duplicates share a value.
  pure val afterAttester = example("after-attester", Map(0 -> td(Set()), 1 -> td(Set(0)), 2 -> td(Set(1))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Tester, 2), 2 -> sd(2, 0, Other, 3)))
  pure val bothAuthor = example("both-author", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Tester, 1)))
  pure val earlyMergeCycle = example("early-merge-cycle",
    Map(0 -> td(Set()), 1 -> td(Set(0)).with("merges", true),
        2 -> td(Set(0, 1)).with("attests", Set(0)).with("hasAttests", true)),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Other, 2), 2 -> sd(2, 0, Tester, 3)))
  pure val earlyPlan = example("early", Map(0 -> td(Set()), 1 -> td(Set(0)), 2 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Tester, 2), 2 -> sd(2, 0, Other, 3)))
  pure val independent = example("independent", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Review, 2))) // also sole-review.json
  pure val ineligible = example("ineligible", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Tester, 1), 2 -> sd(0, 1, Review, 2)))
  pure val joinedWrite = example("joined-write", Map(0 -> td(Set()), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 0, Other, 2), 2 -> sd(1, 0, Tester, 3)))
  pure val lateReturn = example("late-return", Map(0 -> td(Set()).with("merges", true), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Tester, 2), 2 -> sd(1, 1, Other, 3)))
  pure val mergeCycle = example("merge-cycle",
    Map(0 -> td(Set()).with("merges", true), 1 -> td(Set()).with("merges", true),
        2 -> td(Set(0, 1)).with("attests", Set(0)).with("hasAttests", true),
        3 -> td(Set(0, 1)).with("attests", Set(1)).with("hasAttests", true)),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Impl, 2), 2 -> sd(2, 0, Tester, 3), 3 -> sd(3, 0, Review, 4)))
  pure val multitarget = example("multitarget", Map(0 -> td(Set()), 1 -> td(Set()), 2 -> td(Set(0, 1))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Impl, 2), 2 -> sd(2, 0, Tester, 3)))
  pure val noAttester = example("no-attester", Map(0 -> td(Set())), Map(0 -> sd(0, 0, Impl, 1)))
  pure val oldinput = example("oldinput", Map(0 -> td(Set()), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Tester, 2), 2 -> sd(1, 0, Impl, 3), 3 -> sd(1, 1, Review, 1)))
  pure val plainCycle = example("plain-cycle", Map(0 -> td(Set(1)), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Other, 1), 1 -> sd(1, 0, Other, 2)))
  pure val refusedMerge = earlyMergeCycle.with("name", "refused-merge").with("tasks", earlyMergeCycle.tasks
    .setBy(0, t => t.with("merges", true)).setBy(1, t => t.with("merges", false)))
  pure val serialClean = example("serial-clean", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Other, 1), 1 -> sd(0, 0, Other, 1)))
  pure val serial = example("serial", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Tester, 1), 1 -> sd(0, 0, Review, 1)))
  pure val stale = example("stale", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Tester, 1), 1 -> sd(0, 1, Impl, 2))) // also forward-ret.json
  pure val stopped = example("stopped", Map(0 -> td(Set())), Map(0 -> sd(0, 0, Tester, 1)))
  pure val twowatch = example("twowatch", Map(0 -> td(Set()), 1 -> td(Set(0)), 2 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Tester, 2), 2 -> sd(2, 0, Review, 3)))

  // Small controls for parent/step validation and session occupancy.
  pure val needsPart = nested.with("name", "needs-part").with("tasks", nested.tasks.setBy(0, t => t.with("needs", Set(1))))
  // A task at the top that needs a part of another task, which its sub-owner adds only after a return: the need of
  // a part, refused (R14), with no cycle of waits (refuse-needs-part's fixture). It is kept out of examplePlans.
  pure val needsAddedPart = example("needs-added-part",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0),
        2 -> td(Set()).with("parent", 0).with("added", true), 3 -> td(Set(2))),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2), 2 -> sd(2, 0, Impl, 3), 3 -> sd(2, 1, Review, 4),
        4 -> sd(3, 0, Other, 5)))
  pure val stepsAndOwner = stopped.with("name", "steps-and-owner").with("tasks", stopped.tasks
    .setBy(0, t => t.with("sub", true).with("subAgent", 7)))
  pure val ownerAndImplementation = independent.with("name", "owner-and-implementation").with("tasks",
    independent.tasks.setBy(0, t => t.with("sub", true).with("subAgent", 7)))
  pure val shared = example("shared", Map(0 -> td(Set()), 1 -> td(Set())),
    Map(0 -> sd(0, 0, Other, 1), 1 -> sd(1, 0, Other, 1)))
  // A is attested by T; Z needs A's work only transitively through U.
  pure val earlyChain = example("early-chain", earlyPlan.tasks.put(3, td(Set(2))),
    earlyPlan.steps.put(3, sd(3, 0, Other, 4)))
  // The implementer also reviews, after an independent test: its review waits while its own fix
  // runs, so a step can be ready when the fix ends. The first half of rule fix-step-order keeps it
  // waiting until Legion acts on that end, which in the reduction's scope `chains+uncoded` Legion
  // does first anyway (README.md, "Reductions").
  pure val reviewByImplementer = example("review-by-implementer", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Tester, 2), 2 -> sd(0, 2, Review, 1)))
  // A second implementation step, by another agent, after a test: a failed CI result once the first
  // passed starts its fix while the test runs, and the second waits while the fix waits or runs
  // (fault fix-step-order, in both scopes of the reduction).
  pure val laterImplementation = example("later-implementation", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Tester, 2), 2 -> sd(0, 2, Impl, 3), 3 -> sd(0, 3, Review, 4)))
  // One implementer for two tasks: one task's fix waits while the other is implemented
  // (fault no-open-fix).
  pure val sharedImplementer = example("shared-implementer", Map(0 -> td(Set()), 1 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Review, 2), 2 -> sd(1, 0, Impl, 1), 3 -> sd(1, 1, Review, 3)))
  // Finding 7 (README.md, "Findings"): two implementation tasks, and a task with one testing step
  // that needs both and so attests both; multitarget's tasks and steps under the finding's name.
  pure val doneTargetRestart = multitarget.with("name", "done-target-restart")
  // One implementer shared across two parts of a sub-owner: part 1's fix waits while part 2 runs,
  // and part 1 finishes without merging while part 0 keeps the issue open (fault no-open-fix).
  pure val sharedPart = example("shared-part",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7),
        1 -> td(Set()).with("parent", 0), 2 -> td(Set()).with("parent", 0)),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2), 2 -> sd(2, 0, Other, 1)))
  // Plan p6031 of the family ci_shape_1232 (README.md, "Findings", 8 and 9), by hand: a tester alone (task 0) that
  // needs tasks 1 and 2, and so attests task 1; task 1 an implementer, a tester and a second implementer; task 2 one
  // step of the owner. Once task 1's tester runs again on the second implementer's commit, it and task 0's tester both
  // fail task 1, and one settle decides both returns (the rule v3-return-together); task 0's tester fails task 1 while
  // that replay is open (the rule v4-return-ends-replay). It is kept out of examplePlans, which sim_deep.qnt runs with
  // every bound 1.
  pure val returnsTogether = example("returns-together",
    Map(0 -> td(Set(1, 2)), 1 -> td(Set()), 2 -> td(Set())),
    Map(0 -> sd(0, 0, Tester, 1), 1 -> sd(1, 0, Impl, 2), 2 -> sd(1, 1, Tester, 3), 3 -> sd(1, 2, Impl, 4),
        4 -> sd(2, 0, Other, 0)))
  // A tester before any implementation, then an intermediate step and the last implementer: the replayed
  // tester's failure advances to the intermediate step while an external failure returns to the last implementer.
  // One settle must choose the earlier destination. These are ci_shape_1232's p7056 and p6621 by hand; in the
  // latter the intermediate step is Impl and its first pass pushes commit 21. Neither joins examplePlans.
  pure val replayForward = example("replay-forward",
    Map(0 -> td(Set(1, 2)), 1 -> td(Set()), 2 -> td(Set())),
    Map(0 -> sd(0, 0, Tester, 1), 1 -> sd(1, 0, Tester, 2), 2 -> sd(1, 1, Other, 3), 3 -> sd(1, 2, Impl, 4),
        4 -> sd(2, 0, Other, 5)))
  pure val replayForwardImpl = replayForward.with("name", "replay-forward-impl")
    .with("steps", replayForward.steps.setBy(2, s => s.with("role", Impl)))
  // R14, "Waits in a circle" of the root's Design, and the rule add-wait-cycle: a sub-owner (task 0) with one part at
  // its start (task 1) and a part that it adds only after a return (task 2), itself a sub-owner whose parts (tasks 3
  // to 6) are mergeCycle's tasks, whose waits form a cycle. The plan runs until its sub-owner adds task 2: Legion reads
  // the waits there and refuses that part. It is kept out of examplePlans.
  pure val addCycle = example("add-cycle",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0),
        2 -> td(Set()).with("parent", 0).with("sub", true).with("subAgent", 8).with("added", true),
        3 -> td(Set()).with("parent", 2).with("merges", true), 4 -> td(Set()).with("parent", 2).with("merges", true),
        5 -> td(Set(3, 4)).with("parent", 2).with("attests", Set(3)).with("hasAttests", true),
        6 -> td(Set(3, 4)).with("parent", 2).with("attests", Set(4)).with("hasAttests", true)),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2), 2 -> sd(3, 0, Impl, 3), 3 -> sd(4, 0, Impl, 4),
        4 -> sd(5, 0, Tester, 5), 5 -> sd(6, 0, Review, 6)))

  // R14/R16: two independent implementations and their separate attesters. The first later version makes tester 2
  // wait for task 1's merge, still acyclic. The next makes reviewer 3 wait for task 0's merge too: mergeCycle's
  // cycle, introduced only after the earlier workflow ran. All four tasks merge explicitly so these edits change
  // no already-started task's merge choice.
  pure val versionBase = mergeCycle.with("name", "version-cycle").with("tasks", mergeCycle.tasks
    .setBy(2, t => t.with("needs", Set(0)).with("merges", true))
    .setBy(3, t => t.with("needs", Set(1)).with("merges", true)))
  pure val versionValid = versionBase.with("tasks", versionBase.tasks.setBy(2, t => t.with("needs", Set(0, 1))))
  pure val versionCycle = versionValid.with("tasks", versionValid.tasks.setBy(3, t => t.with("needs", Set(0, 1))))
  pure def proposal(by: int, p: Plan): Proposal =
    { owner: by, plan: p, present: initialTasks(p), refs: Set(), fence: 0, releases: Set(), takes: Map(), afterNotice: Set(),
      dispositions: to(0, taskIds(p).fold(0, (n, t) => maxInt(n, t)) + 1).exclude(taskIds(p))
        .mapBy(_ => cancelled(Set(), -1)) }

  // One additional reserved task. The acyclic earlier plan can run task 0's implementation before delivery.
  // Adding task 4 alone creates the same cross-merge cycle: task 1's finish now also needs task 4's review, whose
  // start waits for task 0's merge. No accepted task definition changes.
  pure val versionAddCycleBase = versionValid.with("name", "version-add-cycle")
  pure val versionAddCycle = versionAddCycleBase
    .with("tasks", versionAddCycleBase.tasks.put(4, td(Set(0, 1)).with("merges", true)
      .with("attests", Set(1)).with("hasAttests", true)))
    .with("steps", versionAddCycleBase.steps.put(4, sd(4, 0, Review, 5)))

  // A reserved implementation task with its own independent review. Adding it initializes one task's two steps;
  // removing it while waiting or stopped retains its runtime, including any work it already wrote.
  pure val versionSlotBase = shared.with("name", "version-slot")
  pure val versionSlotAdded = versionSlotBase.with("tasks", versionSlotBase.tasks.put(2, td(Set())))
    .with("steps", versionSlotBase.steps.put(2, sd(2, 0, Impl, 2)).put(3, sd(2, 1, Review, 3)))
  pure val versionRemoveBase = shared.with("name", "version-remove")
  pure val versionRemoved = restrict(versionRemoveBase, Set(1))
  pure val versionOwnerBase = versionRemoveBase.with("name", "version-owner")
    .with("tasks", versionRemoveBase.tasks.setBy(1, t => t.with("needs", Set(0))))
  // The implementation waits for task 2; its separate attester also waits for task 2. Removing the waiting
  // implementation without updating the attester's explicit reference must be refused, not silently trimmed.
  pure val versionReferenceBase = example("version-reference",
    Map(0 -> td(Set(2)), 1 -> td(Set(2)).with("attests", Set(0)).with("hasAttests", true), 2 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Tester, 2), 2 -> sd(2, 0, Other, 3)))
  pure val versionDangling = restrict(versionReferenceBase, Set(1, 2))

  pure val examplePlans = List(fiveTasks, fiveTasksSeparate, attestation, defaultPlan, nested, nestedRepair,
    afterAttester, bothAuthor, earlyMergeCycle, earlyPlan, independent, ineligible, joinedWrite, lateReturn,
    mergeCycle, multitarget, noAttester, oldinput, plainCycle, refusedMerge, serialClean, serial, stale, stopped,
    twowatch, needsPart, stepsAndOwner, ownerAndImplementation, shared, earlyChain, reviewByImplementer,
    laterImplementation, sharedImplementer)

  // No failed report, CI failure, cleanup, refused merge, stop, later version or defect; the deployment's notice
  // settings of R7 at their defaults (`review_round_cap` 3, a hook at each fifth return).
  pure val noBounds: Bounds = {
    k: 0, ciFails: 0, ciTasks: Set(), cleanups: 0, mergeRefusals: 0, stops: 0, versions: 0, defects: 0,
    reviewCap: 3, hookEvery: 5
  }
  // One failed report per step, and one stop and one later version of the owner (finding 7).
  pure val restartOnce: Bounds = noBounds.with("k", 1).with("stops", 1).with("versions", 1)
  // A fixture: the moves of Legion outside the module's REDUCE_OUTSIDE run to quiescence before any
  // other move (workflow.qnt, `othersMayAct`), as in the reduced half of faults_test.qnt, which runs each
  // fault test reduced and unreduced; `stopped`, `stopped-defect`, `shared-part`, `composition-subset` and
  // `composition-composite-subset` run every interleaving.
  // Its name is what a fault's test in faults_deep_test.qnt names (`FIXTURE`; the fault's `fixture` in
  // gen/faults.ts).
  pure def fixture(name: str, p: Plan, text: str, bounds: Bounds, twins: Set[str]): Setup =
    { name: name, plan: p, text: text, bounds: bounds, reduce: true, twins: twins, proposals: [],
      composition: noComposition }

  // The setup of each fault test of faults_test.qnt: its plan and text, and the bounds that its
  // counterexample uses, without a stop, a later version or a defect that only spends the owner's
  // way out of a dead end. `twins` names the property whose twin (workflow.qnt, `onFixtures`) the
  // fault breaks on this setup; without a fault the setup keeps that property. The comment names
  // the faults of each setup; where random runs seldom break it with the test's bounds, the comment
  // says what the setup adds, and where the test runs another plan, which. The setup at the end
  // holds finding 7, and is the fixture of action-restart too.
  // R16/R22: the original reserved-task stop/remove/close path, with explicit retention.
  pure def cancelled(retainedHead: Set[int], tag: int): Disposition =
    { kind: "cancel", reason: "owner cancels this work", repository: 0, head: retainedHead, tag: tag, binding: -1 }
  pure val removeWithArchive = proposal(0, versionSlotBase)
    .with("dispositions", Map(2 -> cancelled(Set(21), 2)))
  pure val transferOriginal = proposal(0, versionSlotBase).with("dispositions",
    Map(2 -> cancelled(Set(21), -1).with("kind", "transfer").with("reason", "owner transfers original work").with("binding", 1)))
  pure val dispositionInputs = noComposition.with("archives", 1)
  pure val lastCancelled = proposal(0, restrict(independent, Set()))
    .with("dispositions", Map(0 -> cancelled(Set(1), 0)))
  pure val agreedInputs = dispositionInputs.with("issues",
    Map(0 -> issueDef(-1, 0).with("checks", Set(0)).with("production", true)))

  // One selected parent-child graph. Block 10 occurs in both source issues.
  // Task 3 needs child task 1; child task 2 needs parent task 4; task 5 is unrelated.
  pure val compositionPlan = example("composition",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7),
      1 -> td(Set()).with("parent", 0), 2 -> td(Set()).with("parent", 0),
      3 -> td(Set()), 4 -> td(Set()).with("merges", true), 5 -> td(Set())),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2),
      2 -> sd(2, 0, Other, 3), 3 -> sd(3, 0, Other, 4),
      4 -> sd(4, 0, Impl, 5), 5 -> sd(4, 1, Review, 6), 6 -> sd(5, 0, Other, 8)))
  pure val compositionRefs: Set[WorkRef] = Set(
    { from: 3, issue: 1, block: 11 }, { from: 2, issue: 0, block: 40 })
  pure val compositionInputs = noComposition
    .with("issues", Map(0 -> issueDef(-1, 0), 1 -> issueDef(0, 7).with("repository", 1)))
    .with("blocks", Map(0 -> 0, 1 -> 10, 2 -> 20, 3 -> 10, 4 -> 40, 5 -> 50))
    .with("aliases", Map((1, 11) -> (1, 10))).with("refs", compositionRefs)
    .with("keys", Map(0 -> (1, 1), 4 -> (0, 1)))
    .with("sessions", Map((1, 1) -> 1, (0, 1) -> 5))
  pure val readySubjectPlan = compositionPlan.with("tasks", compositionPlan.tasks.setBy(4, t => t.with("merges", false)))
  pure val readySubjectBounds = noBounds.with("ciFails", 1).with("ciTasks", Set(4))
  pure val qualifiedAttesterPlan = compositionPlan.with("steps",
    stepIds(compositionPlan).exclude(Set(1)).mapBy(s => compositionPlan.steps.get(s))
      .setBy(3, s => s.with("role", Tester).with("agent", 1)))
  pure val qualifiedAttesterInputs = compositionInputs.with("keys", compositionInputs.keys.put(3, (0, 1)))
  pure val doneAttesterBase = independent.with("tasks", independent.tasks.setBy(0, t => t.with("merges", true)))
  pure val doneAttesterAdded = doneAttesterBase.with("tasks", doneAttesterBase.tasks.put(1, td(Set(0))))
    .with("steps", doneAttesterBase.steps.put(2, sd(1, 0, Tester, 3)))
  pure val compositionCycle = proposal(0, compositionPlan).with("refs",
    compositionRefs.union(Set({ from: 4, issue: 1, block: 20 })))
  pure val compositionMissing = proposal(0, compositionPlan).with("refs", compositionRefs.union(Set(
    { from: 3, issue: 1, block: 999 }, { from: 4, issue: 2, block: 0 })))
  pure val inaccessibleInputs = compositionInputs.with("issues", compositionInputs.issues
    .put(2, issueDef(-1, -1).with("accessible", false)))
  pure val takeoverInputs = noComposition.with("issues", Map(1 -> issueDef(0, 7)))
    .with("takeovers", Set({ issue: 1, requester: 8, fence: 0, parent: -1 }, { issue: 1, requester: 9, fence: 0, parent: -1 }))
    .with("starts", Set({ task: 2, producer: 7, fence: 0 }))
  pure val claimPlan = example("subset-claim",
    Map(0 -> td(Set()), 1 -> td(Set()), 2 -> td(Set())),
    Map(0 -> sd(0, 0, Other, 1), 1 -> sd(1, 0, Other, 2), 2 -> sd(2, 0, Other, 3)))
  pure val claimInputs = noComposition.with("claims",
    Set({ requester: 8, tasks: Set(0, 1) }, { requester: 9, tasks: Set(1) }))
  pure val aliasPlan = example("queued-views",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0)),
    Map(0 -> sd(1, 0, Other, 1)))
  pure val aliasInputs = noComposition.with("issues", Map(1 -> issueDef(0, -1).with("live", false)))
    .with("starts", Set({ task: 0, producer: 8, fence: 0 }, { task: 0, producer: 9, fence: 0 }))
    .with("takeovers", Set({ issue: 1, requester: 8, fence: 0, parent: -1 }))
  pure val childInputs = noComposition.with("issues",
    Map(1 -> issueDef(-1, 0).with("filed", false))).with("defaultIntegration", true)
  pure val defaultAdded = defaultPlan.with("tasks", defaultPlan.tasks.put(1, td(Set())))
    .with("steps", defaultPlan.steps.put(5, sd(1, 0, Other, 5)))
  pure val readinessPlan = example("child-readiness",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7),
      1 -> td(Set()).with("parent", 0), 2 -> td(Set(0))),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2), 2 -> sd(2, 0, Other, 3)))
  pure val readinessInputs = noComposition.with("issues",
    Map(1 -> issueDef(0, 7).with("checks", Set(0)))).with("personClose", true)
  pure val cancelledChildView = restrict(readinessPlan, Set(2))
    .with("tasks", Map(2 -> readinessPlan.tasks.get(2).with("needs", Set())))
  // R22 and the root architect's reading (External interruption), on composition-readiness's plan: child 1's work
  // reaches a real merge only through parent task 2's merge, so a person's close of the parent interrupts the child.
  // Its owner 7 recovers it with integration work over the retained original work, since R16 changes no finished task:
  // a later version adds task 3, a task of child 1 (`sources`) that needs the child's work and merges it.
  pure val recoveredPlan = readinessPlan.with("tasks", readinessPlan.tasks.put(3, td(Set(0)).with("merges", true)))
    .with("steps", readinessPlan.steps.put(3, sd(3, 0, Other, 8)))
  pure val recoveryInputs = readinessInputs.with("sources", Map(3 -> 1))
  // Fixture ten: the 16-state fixture, one resume of the child's agents, and the owner's later version.
  pure val interruptionInputs = recoveryInputs.with("resumes", 1)
  // Fixture twelve: child 1 carries Legion's label, so Legion hands it over as a root of its own once its parent
  // closes.
  pure val labelledInputs = recoveryInputs.with("issues",
    Map(1 -> issueDef(0, 7).with("checks", Set(0)).with("labelled", true)))
  // Fixture eleven: composition-readiness's child 1 and parent task 2, with child 2 (view 3, part 4) in repository 1,
  // which merges by itself, so its route does not pass through the parent; its part 4 needs child 1's part 1 at its
  // readiness, through a qualified need. Task 5, of issue 3 in repository 1 (`sources`), needs parent task 2 at its
  // readiness, a milestone that the parent's close makes unreachable.
  pure val scopePlan = example("interruption-scope",
    readinessPlan.tasks.put(3, td(Set()).with("sub", true).with("subAgent", 8)).put(4, td(Set()).with("parent", 3))
      .put(5, td(Set(2))),
    readinessPlan.steps.put(3, sd(4, 0, Impl, 10)).put(4, sd(4, 1, Review, 11)).put(5, sd(5, 0, Other, 12)))
  pure val scopeInputs = readinessInputs.with("issues", Map(1 -> issueDef(0, 7).with("checks", Set(0)),
      2 -> issueDef(3, 8).with("repository", 1), 3 -> issueDef(-1, 9).with("repository", 1)))
    .with("refs", Set({ from: 4, issue: 1, block: 1 })).with("sources", Map(5 -> 3))
  // A finished producer in issue 4 can reach main only through task 5. A person's close of issue 0 makes task 5's
  // prerequisite 2 unreachable even though task 5's own issue stays open. The producer has real, independently
  // attested implementation work, not a bare unattested implementation slot.
  pure val deadCarrierPlan = scopePlan.with("name", "interruption-dead-carrier")
    .with("tasks", scopePlan.tasks.setBy(5, t => t.with("needs", Set(2, 6))).put(6, td(Set())))
    .with("steps", scopePlan.steps.put(6, sd(6, 0, Impl, 13)).put(7, sd(6, 1, Review, 14)))
  pure val deadCarrierInputs = scopeInputs
    .with("issues", scopeInputs.issues.put(4, issueDef(-1, 10).with("repository", 1)))
    .with("sources", scopeInputs.sources.put(6, 4))
  // Root v44 Design, "When an issue is done": each task must be Done before the next change starts. Task 6 merges
  // independently in issue 3; its role defect must not be hidden by task 5's interruption. Task 7 is explicit reserved
  // next work of issue 3, with its own implementation and independent review, so a missing continuation is not the
  // cause.
  pure val interruptedDefectPlan = scopePlan.with("name", "interruption-unaffected-defect")
    .with("tasks", scopePlan.tasks.put(6, td(Set())).put(7, td(Set())))
    .with("steps", scopePlan.steps.put(6, sd(6, 0, Impl, 13)).put(7, sd(6, 1, Review, 14))
      .put(8, sd(7, 0, Impl, 15)).put(9, sd(7, 1, Review, 16)))
  pure val interruptedDefectInputs = scopeInputs.with("sources", scopeInputs.sources.put(6, 3).put(7, 3))
    .with("nextWork", Map(3 -> [7]))
  // One original R16 repair slot, not the canonical task 7 reserved for the next generation. Its source is issue 3,
  // its implementation and independent review have fresh IDs, and it consumes none of task 5's retained work.
  // keepNextWork retains dormant task 7 and its reservation when the owner selects this original repair plan.
  pure val defectRepairBase = restrict(interruptedDefectPlan, taskIds(interruptedDefectPlan).exclude(Set(7)))
  pure val defectRepairPlan = defectRepairBase.with("tasks", defectRepairBase.tasks.put(8,
      td(Set()).with("merges", true)))
    .with("steps", defectRepairBase.steps.put(10, sd(8, 0, Impl, 17)).put(11, sd(8, 1, Review, 18)))
  pure val defectRepairInputs = interruptedDefectInputs.with("sources", interruptedDefectInputs.sources.put(8, 3))
  pure val defectRepairProposal = proposal(9, defectRepairPlan).with("refs", defectRepairInputs.refs)
    .with("takes", Map(0 -> 8)).with("afterNotice", Set(0))
  pure val legacyInputs = noComposition.with("issues", Map(1 -> issueDef(-1, 0)))
    .with("legacy", Set({ task: 0, child: 1, at: 0 }))
  pure val legacyAdded = shared.with("tasks", shared.tasks.put(2, td(Set())))
    .with("steps", shared.steps.put(2, sd(2, 0, Other, 2)))

  pure val sessionInputs = noComposition.with("losses", 1).with("cutovers", 1)
  pure val declarationInputs = noComposition.with("roleIds", Map(0 -> 10, 1 -> 11))
    .with("roles", Map(10 -> { kind: Other, model: 0 }, 11 -> { kind: Other, model: 0 }))
    .with("models", Set(0))
  pure val ownerOnly = example("owner-only", Map(0 -> td(Set())), Map(0 -> sd(0, 0, Impl, 0)))
  pure val unplannedBase = example("unplanned-child",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7)), Map())
  pure val unplannedSelected = unplannedBase.with("tasks", unplannedBase.tasks.put(1, td(Set()).with("parent", 0)))
    .with("steps", Map(0 -> sd(1, 0, Other, 1)))
  pure val unplannedInputs = noComposition.with("issues", Map(1 -> issueDef(0, -1).with("live", false)))
    .with("unplanned", Set(1)).with("takeovers", Set({ issue: 1, requester: 8, fence: 0, parent: -1 }))
  // R6, R24, R26: the implementer's session of task 0 is lost before its write. Its fresh session writes task 0 and
  // holds the review of task 1, whose change holds that write, so that review gets another fresh agent.
  pure val resubstituteInputs = noComposition.with("losses", 1)
  pure val zeroReviewPlan = oldinput.with("steps", oldinput.steps
    .set(0, oldinput.steps.get(3)).set(3, oldinput.steps.get(0)))
  // R7a, R25: task 1's joined external reports reach task 0's open fix before that fix settles.
  pure val deferredReviewPlan = example("deferred-review",
    Map(0 -> td(Set()), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 2 -> sd(1, 0, Tester, 3), 3 -> sd(1, 0, Review, 4)))
  pure val selectedReparentInputs = noComposition.with("issues",
    Map(1 -> issueDef(0, 7), 2 -> issueDef(-1, 9)))
    .with("takeovers", Set({ issue: 1, requester: 8, fence: 0, parent: 2 },
      { issue: 2, requester: 8, fence: 0, parent: 1 }))
  // R7a, v-fix: task 0 has two CI checks, its own (0) and check 100.
  pure val twoChecksInputs = noComposition.with("ciChecks", Map(100 -> 0))
  // R13, R22 and the Design: task 0 merges under an agreed check and a production check of the issue. Task 1 is the
  // owner's plan of the first next change; a second one runs the default steps.
  pure val nextChangePlan = independent.with("name", "next-change")
    .with("tasks", independent.tasks.put(1, td(Set())))
    .with("steps", independent.steps.put(2, sd(1, 0, Impl, 3)).put(3, sd(1, 1, Review, 4)))
  pure val evidenceInputs = noComposition
    .with("issues", Map(0 -> issueDef(-1, 0).with("checks", Set(0)).with("production", true)))
    .with("observations", 2).with("reminders", 1).with("nextWork", Map(0 -> [1]))
  pure val requestInputs = noComposition.with("requests", Set(requestDef("person"))).with("nextWork", Map(0 -> [1]))
  // The Design: a defect of task 0 waits while task 1 runs; the owner adds task 2, which takes it.
  pure val withdrawBase = shared.with("name", "defect-withdrawn")
  pure val withdrawAdded = withdrawBase.with("tasks", withdrawBase.tasks.put(2, td(Set())))
    .with("steps", withdrawBase.steps.put(2, sd(2, 0, Other, 5)))
  // R30, v-partial-work-claim: child 1's source approval is pending, and actor 8 has no execution access to the work
  // of child 2.
  pure val approvalPlan = example("approval",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0),
      2 -> td(Set()).with("sub", true).with("subAgent", 7), 3 -> td(Set()).with("parent", 2)),
    Map(0 -> sd(1, 0, Other, 1), 1 -> sd(3, 0, Other, 2)))
  pure val approvalInputs = noComposition
    .with("issues", Map(1 -> issueDef(0, 7).with("approved", false), 2 -> issueDef(2, 7).with("denied", Set(8))))
    .with("claims", Set({ requester: 8, tasks: Set(3) }))
  // R29, R30: the owner takes over independent workflow 2, managed by 9, and includes it as its child; it then asks
  // to move 2 under issue 4, which 2 contains. Issue 3 asks for a parent that the composition does not hold.
  pure val reparentInputs = childInputs.with("issues", childInputs.issues
      .put(2, issueDef(-1, 9).with("parent", -1)).put(3, issueDef(-1, 9).with("parent", -1))
      .put(4, issueDef(-1, 9).with("parent", 2)))
    .with("takeovers", Set({ issue: 2, requester: 0, fence: 0, parent: 0 }, { issue: 2, requester: 0, fence: 1, parent: 4 },
      { issue: 3, requester: 0, fence: 0, parent: 7 }))
  // R30, v-workflow-handover: management of child 1 moves from 7 to 8, and on to 9 or back to 7. 7's
  // acknowledgement of 9 at fence 0, and its stop of task 1 and its plan, both written at fence 0, can come late.
  pure val handoverChainInputs = noComposition.with("issues", Map(1 -> issueDef(0, 7)))
    .with("takeovers", Set({ issue: 1, requester: 8, fence: 0, parent: -1 }, { issue: 1, requester: 9, fence: 0, parent: -1 },
      { issue: 1, requester: 9, fence: 1, parent: -1 }, { issue: 1, requester: 7, fence: 1, parent: -1 },
      { issue: 1, requester: 9, fence: 2, parent: -1 }))
    .with("commands", Set({ kind: "stop", task: 1, actor: 7, fence: 0 }))
  pure val handoverPlan = aliasPlan.with("tasks", aliasPlan.tasks.setBy(1, t => t.with("merges", true)))
  // R6, R30: the owner of task 2, child 1's manager, does its review (the key `owner`); management moves to 8 first.
  pure val ownerKeyInputs = noComposition.with("issues", Map(1 -> issueDef(0, 7)))
    .with("takeovers", Set({ issue: 1, requester: 8, fence: 0, parent: -1 })).with("ownerKeys", Set(3))
  // R29, R31: composition-needs without child part 2's need of task 4, and task 4's legacy wait for child 1. The
  // later version that adds that need closes a cycle through the wait: task 4's start waits for child 1's readiness,
  // which waits for part 2, which waits for task 4's merge.
  pure val holdCycleLegacy: Set[Boundary] = Set({ task: 4, child: 1, at: 0 })
  pure val holdCycleInputs = compositionInputs.with("refs", Set({ from: 3, issue: 1, block: 11 }))
    .with("legacy", holdCycleLegacy)
  // R31, Design: task 3's legacy wait for child 1, which a selection replaces by task 3's declared need of task 0,
  // the child's sub-owner task. Task 0 merges explicitly, so the new need changes no merge choice.
  pure val replaceBase = compositionPlan.with("name", "legacy-replace")
    .with("tasks", compositionPlan.tasks.setBy(0, t => t.with("merges", true)))
  pure val replacedPlan = replaceBase.with("tasks", replaceBase.tasks.setBy(3, t => t.with("needs", Set(0))))
  pure val replacedWait: Boundary = { task: 3, child: 1, at: 0 }
  pure val replaceInputs = compositionInputs.with("legacy", Set(replacedWait))
  // Design: child 1, which the owner files and may park, has an agreed check.
  pure val parkInputs = childInputs.with("issues", Map(1 -> issueDef(-1, 0).with("filed", false).with("checks", Set(0))))
    .with("parkable", Set(1))
  pure val invalidateInputs = legacyInputs.with("observations", 1)
  // Child 1's own continuation runs beside root task 2; only consumer 3 needs the child's work.
  pure val issueContinuationPlan = example("issue-continuation",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7),
      1 -> td(Set()).with("parent", 0), 2 -> td(Set()), 3 -> td(Set(0)), 4 -> td(Set())),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2), 2 -> sd(2, 0, Other, 3),
      3 -> sd(3, 0, Other, 4), 4 -> sd(4, 0, Impl, 5), 5 -> sd(4, 1, Review, 6)))
  pure val issueContinuationInputs = noComposition.with("issues",
    Map(1 -> issueDef(0, 7).with("checks", Set(0)).with("repository", 1)))
    .with("nextWork", Map(1 -> [4])).with("observations", 2)
  pure val cancelledContinuation = proposal(0, restrict(nextChangePlan, Set(0)))
    .with("dispositions", Map(1 -> cancelled(Set(), 1)))
  pure val ordinaryRootInputs = resubstituteInputs.with("losses", 0).with("personClose", true)
    .with("requests", Set(requestDef("person")))
  pure val ordinaryChildPlan = example("ordinary-child",
    Map(0 -> td(Set()).with("sub", true).with("subAgent", 7), 1 -> td(Set()).with("parent", 0),
      2 -> td(Set()).with("sub", true).with("subAgent", 8), 3 -> td(Set()).with("parent", 2), 4 -> td(Set())),
    Map(0 -> sd(1, 0, Impl, 1), 1 -> sd(1, 1, Review, 2), 2 -> sd(3, 0, Other, 3), 3 -> sd(4, 0, Other, 4)))
  pure val childRequest = requestDef("person").with("issue", 1)
  pure val ordinaryChildInputs = noComposition.with("issues", Map(1 -> issueDef(0, 7), 2 -> issueDef(2, 8)))
    .with("personClose", true).with("closes", Map(1 -> 1)).with("requests", Set(childRequest))
  pure val emptySelected = example("empty-selected", Map(), Map())
  pure val FIXTURES: List[Setup] = [
    // start-needs, merge-needs
    fixture("early", earlyPlan, "approved", noBounds, Set()),
    // part-parent, parts-done, action-subReport
    fixture("nested", nested, "approved", noBounds, Set("completion")),
    // part-added
    fixture("nested-repair", nestedRepair, "approved", noBounds, Set()),
    // agent-free
    fixture("shared", shared, "approved", noBounds, Set()),
    // fix-step-order
    fixture("later-implementation", laterImplementation, "approved",
      noBounds.with("ciFails", 1).with("ciTasks", Set(0)), Set("onlyAllowedStarts")),
    // fix-only-push, fix-eligible, fix-once, fix-drained; and action-owner-ci, which a test of workflow_test.qnt runs
    // here too: a failed CI result at the merge that no fix takes, and the owner told.
    fixture("independent", independent, "approved",
      noBounds.with("ciFails", 2).with("ciTasks", Set(0)).with("cleanups", 1), Set("onlyAllowedStarts", "completion")),
    // own-pass, which breaks no property in the approved text (gen/faults.ts): the text refuses this plan.
    fixture("ineligible", ineligible, "approved", noBounds, Set()),
    // return-destination, group-reported, default-common-head
    fixture("default", defaultPlan, "approved", noBounds.with("k", 1).with("cleanups", 1),
      Set("onlyAllowedStarts")),
    // current-ci, merge-retro, close-done: every interleaving, since under reduction R1 (`ciPassOnly`)
    // settling task 0 to `Last` nondeterministically sets its CI pass on half of runs, where dropping
    // `current-ci` breaks nothing so a fixed-action test (faults_deep_test.qnt) cannot force the break.
    fixture("stopped", stopped, "approved", noBounds, Set("completion", "oneRetroPerMerge"))
      .with("reduce", false),
    // preserve-done: one task keeps the issue open while the owner stops the other, Done one; two
    // stops, since random runs often spend one on a task that is not Done yet.
    fixture("shared-stops", shared, "approved", noBounds.with("stops", 2), Set()),
    // close-no-defect: every interleaving, since the deeper run's TLC reads the reduction with the scope
    // `chains+uncoded` (deep.qnt), where `nextChange` runs to quiescence and `close` does not: once the
    // task is done, the next change consumes the waiting defect before the issue can close, so a reduced
    // run that drops the rule breaks nothing.
    fixture("stopped-defect", stopped, "approved", noBounds.with("defects", 1), Set())
      .with("reduce", false),
    // restart-stopped: two tasks and three later versions, so that one task can be Done while the
    // owner still has a version left to restart it with.
    fixture("shared-versions", shared, "approved", noBounds.with("versions", 3), Set()),
    // rejoin-repaired, which breaks no property in the approved text (gen/faults.ts)
    fixture("late-return", lateReturn, "approved", noBounds.with("k", 1), Set("completion")),
    // all-attesters
    fixture("after-attester", afterAttester, "approved", noBounds, Set()),
    // separate-merge
    fixture("early-chain", earlyChain, "approved", noBounds, Set("attestedMerge")),
    // no-open-fix: every interleaving, so the review's cleanup commit can run while the fix waits
    // and part 1 finishes without merging while part 0 keeps the issue open. action-owner-ci: a fix of part 1 with no
    // commit, a second failed CI result at the same head that no fix takes, and its owner told.
    fixture("shared-part", sharedPart, "approved",
      noBounds.with("ciFails", 2).with("ciTasks", Set(1)).with("cleanups", 1), Set("completion"))
      .with("reduce", false),
    // v-confirm-stale
    fixture("stale", stale, "approved", noBounds, Set("completion")),
    // rerun-failure-goes-on, detected by returnAccounting: two failed reports of the test, which comes
    // before the implementation, so that the test fails again when it runs again after the implementation.
    fixture("stale-twice", stale, "approved", noBounds.with("k", 2), Set()),
    // v-substitute
    fixture("oldinput", oldinput, "approved", noBounds.with("k", 1), Set("completion")),
    // v-late-defect
    fixture("multitarget", multitarget, "approved",
      noBounds.with("k", 1).with("ciFails", 1).with("ciTasks", Set(1)), Set("completion")),
    // v-serialize-joined
    fixture("serial", serial, "approved", noBounds, Set()),
    // v-notify-head: a failed CI result of task 0.
    fixture("early-ci-fail", earlyPlan, "approved", noBounds.with("ciFails", 1).with("ciTasks", Set(0)),
      Set("completion")),
    // v-adopt-head: a failed test of A keeps A unattested while Z finishes.
    fixture("early-chain-fail", earlyChain, "approved", noBounds.with("k", 1), Set("attestedMerge")),
    // v-targets-done: a failed CI result of task 0.
    fixture("after-attester-ci-fail", afterAttester, "approved",
      noBounds.with("ciFails", 1).with("ciTasks", Set(0)), Set("completion")),
    // Findings 2 and 6 (README.md, "Findings"), each on the plan of the finding's test of workflow_test.qnt, and the
    // faults of their rules. v2-retro-once: GitHub refuses the merge once, so that in v37 the second pass of the last
    // step starts a second retro (finding 2).
    fixture("retro-refused", independent, "approved", noBounds.with("mergeRefusals", 1), Set("oneRetroPerMerge")),
    // v2-ci-stop: a failed CI result on the task with no implementation step.
    fixture("stopped-ci-fail", stopped, "approved", noBounds.with("ciFails", 1).with("ciTasks", Set(0)),
      Set("completion")),
    // v3-return-together and v4-return-ends-replay: findings 8 and 9 (README.md, "Findings"), on plan p6031 of the
    // family ci_shape_1232 with the family's bounds, one failed report for each step: two returns land on task 1 in
    // one settle, and a return lands on task 1 while a replay of its tester is open.
    fixture("returns-together", returnsTogether, "approved", noBounds.with("k", 1),
      Set("onlyAllowedStarts", "completion")),
    // refuse-cycle, which breaks no property in the approved text (gen/faults.ts)
    fixture("plain-cycle", plainCycle, "approved", noBounds, Set("completion")),
    // A need of a part that is a cycle of waits too: with refuse-needs-part dropped, refuse-wait-cycle refuses it.
    fixture("needs-part", needsPart, "approved", noBounds, Set("completion")),
    // refuse-needs-part: task 3 needs the added part 2, which no return adds, so task 3 never starts.
    fixture("needs-added-part", needsAddedPart, "approved", noBounds, Set("completion")),
    // refuse-steps-and-owner
    fixture("owner-and-implementation", ownerAndImplementation, "approved", noBounds, Set("completion")),
    // refuse-unattested
    fixture("no-attester", noAttester, "approved", noBounds, Set()),
    // refuse-attester-keyed, which breaks no property in the approved text (gen/faults.ts)
    fixture("both-author", bothAuthor, "approved", noBounds.with("k", 1), Set("completion")),
    // refuse-merge-wait, which breaks no property in the approved text (gen/faults.ts)
    fixture("refused-merge", refusedMerge, "approved", noBounds, Set("completion")),
    // refuse-wait-cycle
    fixture("merge-cycle", mergeCycle, "approved", noBounds, Set("completion")),
    // add-wait-cycle: GitHub refuses task 0's merge once, and its sub-owner adds task 2, whose waits form a cycle.
    fixture("add-cycle", addCycle, "approved", noBounds.with("mergeRefusals", 1), Set("completion")),
    // version-wait-cycle: delivery, not init, reads each candidate's waits. Two proposals share the version budget
    // with the unchanged-plan restart; neither is a restart, and the second must preserve the accepted runtime.
    fixture("version-cycle", versionBase, "approved", noBounds.with("versions", 2), Set("completion"))
      .with("proposals", [proposal(0, versionValid), proposal(0, versionCycle)]),
    fixture("version-add-cycle", versionAddCycleBase, "approved", noBounds.with("versions", 1), Set("completion"))
      .with("proposals", [proposal(0, versionAddCycle)]),
    fixture("version-slot", versionSlotBase, "approved", noBounds.with("versions", 2).with("stops", 1), Set())
      .with("proposals", [proposal(0, versionSlotAdded), proposal(0, versionSlotBase)]),
    // Each R16 rule has its own fault: a running task removed by its owner, and a waiting task removed by a
    // foreign owner. The proposal remains an offered act when its rule is restored, so controls reach the assertion.
    fixture("version-editable", versionRemoveBase, "approved", noBounds.with("versions", 1), Set())
      .with("proposals", [proposal(0, versionRemoved)]),
    fixture("version-owner", versionOwnerBase, "approved", noBounds.with("versions", 1), Set())
      .with("proposals", [proposal(77, restrict(versionOwnerBase, Set(0)))]),
    fixture("version-reference", versionReferenceBase, "approved", noBounds.with("versions", 1), Set())
      .with("proposals", [proposal(0, versionDangling)]),
    // Finding 7 (README.md, "Findings"; workflow_test.qnt, doneTargetRestartFindingTest): the tester
    // passes both, task 0 becomes done, the owner stops task 2 and a later version starts it again,
    // the tester fails both, task 0 stays done, task 1 returns and its implementer pushes, the tester
    // passes task 1, task 2 merges and puts task 0's commit on main. v37 breaks attestedMerge there:
    // task 0 loses the tester's pass. The approved text keeps a done task's verdicts (v-late-defect),
    // and the setup names attestedMerge, whose twin checks that it holds. action-restart: the owner
    // stops a task with a later version left, and no restart is offered.
    fixture("done-target-restart", doneTargetRestart, "approved", restartOnce, Set("attestedMerge")),
    fixture("disposition-cancel", versionSlotBase, "approved",
      noBounds.with("versions", 2).with("stops", 1), Set())
      .with("composition", dispositionInputs)
      .with("proposals", [proposal(0, versionSlotAdded), removeWithArchive]),
    fixture("disposition-invalid", versionSlotBase, "approved",
      noBounds.with("versions", 2).with("stops", 1).with("cleanups", 1), Set())
      .with("composition", dispositionInputs)
      .with("proposals", [proposal(0, versionSlotAdded), removeWithArchive]),
    fixture("disposition-check", independent, "approved", noBounds.with("versions", 1).with("stops", 1), Set())
      .with("composition", agreedInputs).with("proposals", [lastCancelled]),
    fixture("composition-needs", compositionPlan, "approved", noBounds, Set())
      .with("composition", compositionInputs),
    fixture("composition-cycle", compositionPlan, "approved", noBounds.with("versions", 1), Set())
      .with("composition", compositionInputs).with("proposals", [compositionCycle]),
    fixture("composition-missing", compositionPlan, "approved", noBounds.with("versions", 1), Set())
      .with("composition", inaccessibleInputs).with("proposals", [compositionMissing]),
    fixture("composition-handover", nested, "approved", noBounds, Set())
      .with("composition", takeoverInputs),
    // claim-source, claim-exclusive: every interleaving, since a claim takes only a waiting task (`claimReady`) and
    // the reduction starts each task before any claim comes, so that no reduced run reaches a granted claim.
    fixture("composition-subset", claimPlan, "approved", noBounds, Set())
      .with("composition", claimInputs).with("reduce", false),
    fixture("composition-views", aliasPlan, "approved", noBounds, Set())
      .with("composition", aliasInputs),
    fixture("composition-default-child", defaultPlan, "approved", noBounds.with("versions", 1), Set())
      .with("composition", childInputs).with("proposals", [proposal(0, defaultAdded)]),
    fixture("composition-readiness", readinessPlan, "approved", noBounds, Set())
      .with("composition", readinessInputs),
    fixture("composition-legacy", shared, "approved", noBounds.with("versions", 1), Set())
      .with("composition", legacyInputs).with("proposals", [proposal(0, legacyAdded)]),
    fixture("session-loss", independent, "approved", noBounds, Set()).with("composition", sessionInputs),
    fixture("role-declarations", serialClean, "approved", noBounds, Set()).with("composition", declarationInputs),
    fixture("experiment-default", defaultPlan, "approved", noBounds, Set())
      .with("composition", noComposition.with("experiment", 1)),
    fixture("experiment-owner", ownerOnly, "approved", noBounds, Set())
      .with("composition", noComposition.with("experiment", 2)),
    // R30: 8 writes the child's plan after its takeover, at the child's management fence 1.
    fixture("composition-unplanned", unplannedBase, "approved", noBounds.with("versions", 1), Set())
      .with("composition", unplannedInputs).with("proposals", [proposal(8, unplannedSelected).with("fence", 1)]),
    fixture("composition-explicit-child", defaultPlan, "approved", noBounds, Set())
      .with("composition", childInputs.with("defaultIntegration", false)),
    fixture("composition-current-owner-pass", readySubjectPlan, "approved", readySubjectBounds, Set())
      .with("composition", compositionInputs),
    fixture("composition-qualified-attester", qualifiedAttesterPlan, "approved", noBounds, Set())
      .with("composition", qualifiedAttesterInputs),
    fixture("version-done-attester", doneAttesterBase, "approved", noBounds.with("versions", 1), Set())
      .with("proposals", [proposal(0, doneAttesterAdded)]),
    fixture("disposition-transfer", versionSlotBase, "approved",
      noBounds.with("versions", 3).with("stops", 1), Set())
      .with("composition", noComposition.with("issues", Map(1 -> issueDef(-1, 8))))
      .with("proposals", [proposal(0, versionSlotAdded), transferOriginal]),
    // Every interleaving, as for composition-subset: the claim of task 0 is granted only before Legion starts it.
    fixture("composition-composite-subset", readinessPlan, "approved", noBounds, Set())
      .with("composition", noComposition.with("issues", Map(1 -> issueDef(0, 7)))
        .with("claims", Set({ requester: 8, tasks: Set(0) })))
      .with("reduce", false),
    fixture("composition-cancelled-view", readinessPlan, "approved",
      noBounds.with("stops", 1).with("versions", 1), Set())
      .with("composition", noComposition.with("issues", Map(1 -> issueDef(0, 0).with("checks", Set(0)))))
      .with("proposals", [proposal(0, cancelledChildView)]),
    // R6, R24, R26: resubstitute-current.
    fixture("session-resubstitute", oldinput, "approved", noBounds, Set()).with("composition", resubstituteInputs),
    // R7a, v-fix: two checks fail at one head; the second while the fix waits for its agent (fix-delivers).
    fixture("ci-two-checks", sharedImplementer, "approved", noBounds.with("ciFails", 3).with("ciTasks", Set(0)), Set())
      .with("composition", twoChecksInputs),
    // R7a, v-fix: the fix itself fails and names an earlier step (fix-failure).
    fixture("fix-failure", defaultPlan, "approved",
      noBounds.with("k", 1).with("ciFails", 1).with("ciTasks", Set(0)), Set()),
    // R7, R25: a joined return of the tester and the reviewer counts once, as a review round, with each notice at a
    // count of 1 (return-counts, returns-never-stop).
    fixture("returns-counted", defaultPlan, "approved",
      noBounds.with("k", 1).with("reviewCap", 1).with("hookEvery", 1), Set()),
    // R13, R22, R23: failed and missing evidence after the merge, the next change and its end, reminders, the close,
    // and a failed result after it (check-failure-next, evidence-invalidates, production-look, post-close-notifies,
    // next-change-work, next-change-done).
    fixture("evidence-lifecycle", nextChangePlan, "approved", noBounds.with("reviewCap", 1), Set())
      .with("composition", evidenceInputs),
    // R22: a person's request for new work on the closed issue whose work merged.
    fixture("new-work-request", nextChangePlan, "approved", noBounds, Set()).with("composition", requestInputs),
    // R13, R23 and the Design: the merger's return carries a waiting defect (defect-exclusive); the retro's findings
    // after the close go to the controller.
    fixture("defect-returned", independent, "approved", noBounds.with("defects", 1).with("mergeRefusals", 1), Set()),
    // The Design: the owner adds a task for a waiting defect and withdraws it.
    fixture("defect-withdrawn", withdrawBase, "approved", noBounds.with("defects", 1).with("versions", 1), Set())
      .with("proposals", [proposal(0, withdrawAdded).with("takes", Map(0 -> 2))]),
    // R30: pending source approval and denied execution access (source-approval, execution-access).
    fixture("composition-approval", approvalPlan, "approved", noBounds, Set()).with("composition", approvalInputs),
    // R29, R30: a takeover with a requested parent (reparent-supported).
    fixture("composition-reparent", defaultPlan, "approved", noBounds, Set()).with("composition", reparentInputs),
    // R30: consecutive handovers, and late acknowledgements, commands and plans (ack-current).
    fixture("composition-handover-chain", aliasPlan, "approved", noBounds.with("versions", 1), Set())
      .with("composition", handoverChainInputs).with("proposals", [proposal(7, handoverPlan)]),
    // R6, R30: an owner-keyed step after a management handover (owner-key-current).
    fixture("composition-owner-key", nested, "approved", noBounds, Set()).with("composition", ownerKeyInputs),
    // R29, R31: child 1's manager 7 gives part 2 its need of task 4, which closes a cycle through a legacy wait
    // (composition-holds).
    fixture("composition-hold-cycle", compositionPlan, "approved", noBounds.with("versions", 1), Set())
      .with("composition", holdCycleInputs).with("proposals", [proposal(7, compositionPlan).with("refs", compositionRefs)]),
    // R31, Design: an explicit selection replaces a legacy wait by a declared dependency.
    fixture("composition-legacy-replace", replaceBase, "approved", noBounds.with("versions", 1), Set())
      .with("composition", replaceInputs).with("proposals", [proposal(0, replacedPlan).with("refs", compositionRefs)
        .with("releases", Set(replacedWait))]),
    // Design: a parked child releases its hold, not its check (park-keeps-verification).
    fixture("composition-park", defaultPlan, "approved", noBounds, Set()).with("composition", parkInputs),
    // Design: an invalidated child readiness holds only the work that consumes it (invalidation-scoped).
    fixture("composition-invalidate", shared, "approved", noBounds, Set()).with("composition", invalidateInputs),
    fixture("session-zero-review", zeroReviewPlan, "approved", noBounds, Set()).with("composition", resubstituteInputs),
    fixture("deferred-review", deferredReviewPlan, "approved",
      noBounds.with("k", 1).with("ciFails", 1).with("ciTasks", Set(0)).with("reviewCap", 1), Set()),
    fixture("selected-reparent", nested, "approved", noBounds, Set()).with("composition", selectedReparentInputs),
    fixture("legacy-part-replace", replaceBase, "approved", noBounds.with("versions", 1), Set())
      .with("composition", replaceInputs).with("proposals",
        [proposal(0, replaceBase).with("refs", compositionRefs).with("releases", Set(replacedWait))]),
    fixture("issue-continuation", issueContinuationPlan, "approved", noBounds, Set())
      .with("composition", issueContinuationInputs),
    fixture("request-cancel", nextChangePlan, "approved", noBounds.with("versions", 1), Set())
      .with("composition", requestInputs).with("proposals", [cancelledContinuation]),
    fixture("controller-cancel", nextChangePlan, "approved", noBounds.with("versions", 1), Set())
      .with("composition", requestInputs.with("requests", Set(requestDef("controller"))))
      .with("proposals", [cancelledContinuation]),
    fixture("ordinary-root", oldinput, "approved", noBounds, Set()).with("composition", ordinaryRootInputs),
    fixture("ordinary-child", ordinaryChildPlan, "approved", noBounds, Set()).with("composition", ordinaryChildInputs),
    fixture("detached-child", ordinaryChildPlan, "approved", noBounds, Set())
      .with("composition", ordinaryChildInputs.with("requests", Set(childRequest.with("active", false)))),
    fixture("request-empty-selected", emptySelected, "approved", noBounds.with("versions", 1), Set())
      .with("composition", noComposition.with("requests", Set(requestDef("person"))))
      .with("proposals", [proposal(0, independent)]),
    fixture("request-absent-plan", emptySelected, "approved", noBounds, Set())
      .with("composition", noComposition.with("unplanned", Set(0)).with("initialClosed", Map(0 -> "automatic"))
        .with("requests", Set(requestDef("controller")))),
    // External interruption (c-composition-model's fixtures ten to twelve): interruption-notice, interruption-stands
    // and interruption-open; interruption-scope; handover-selection.
    fixture("composition-interruption", readinessPlan, "approved", noBounds.with("versions", 1), Set())
      .with("composition", interruptionInputs).with("proposals", [proposal(7, recoveredPlan)]),
    fixture("composition-interruption-scope", scopePlan, "approved", noBounds, Set())
      .with("composition", scopeInputs),
    fixture("composition-labelled-handover", readinessPlan, "approved", noBounds.with("versions", 1), Set())
      .with("composition", labelledInputs).with("proposals", [proposal(7, recoveredPlan)]),
    // A told owner fairly supplies this valid R16 repair: one version and one original slot, not a next generation.
    // The restricted versions=0 diagnostic remains a separate fixed-action case, with its original inputs.
    fixture("composition-interruption-defect", interruptedDefectPlan, "approved",
      noBounds.with("defects", 1).with("versions", 1), Set())
      .with("composition", defectRepairInputs).with("proposals", [defectRepairProposal]),
    // The same one-version/one-extra-slot R16 route recovery as fixture ten, with one role defect left waiting.
    // Once the route is valid, the report is owed again and the existing next change must actually repair it.
    fixture("composition-interruption-defect-route", readinessPlan, "approved",
      noBounds.with("versions", 1).with("defects", 1), Set())
      .with("composition", recoveryInputs).with("proposals", [proposal(7, recoveredPlan)]),
    // Fixture sixteen: fixture fourteen plus exactly one resume credit; original inputs stay untouched.
    fixture("composition-interruption-own-defect", interruptedDefectPlan, "approved",
      noBounds.with("defects", 1).with("versions", 1), Set())
      .with("composition", defectRepairInputs.with("resumes", 1)).with("proposals", [defectRepairProposal])
  ]

  // late-return with one more step after the test: either later step can send the test back to run
  // again after A merged, when its failure of A is a late defect (v-late-defect, witness didLateDefect).
  pure val lateReturnTwice = example("late-return-twice", lateReturn.tasks,
    lateReturn.steps.put(3, sd(1, 2, Other, 4)))

  // Finding 7 (README.md, "Findings") in v37 with fewer choices for the ci simulator: one implementation
  // task (0), one tester (1) that attests it, a sub-owner (3) that reports after 0 reaches Last so
  // the merging sub-owner (2, needing 0 and 3) usually starts after 1 attested 0 (empty `early`),
  // and no owner stops: a refused merge stops 1 (no implementation step), a later version restarts
  // it while keeping its pass on Done task 0, the restarted tester fails 0 and drops its pass, and
  // task 2 merges task 0's commit with no current pass.
  pure val doneTargetRefused = example("done-target-refused",
    Map(0 -> td(Set()), 1 -> td(Set(0)),
        2 -> td(Set(0, 3)).with("sub", true).with("subAgent", 4),
        3 -> td(Set(0)).with("sub", true).with("subAgent", 3)),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Tester, 2)))
  // Setups that reach a witness that random runs of the plans above, with every bound 1, seldom
  // reach, and that the simulator's runs on plan_workflow.qnt (its witnesses and its properties)
  // reach no other way. Each `witness` setup runs every interleaving; the last, written with
  // `fixture`, runs reduced. A setup that appears more than once, under other names, is drawn that
  // much more often (workflow.qnt, `init`). The comment names the witnesses of each setup.
  pure def witness(name: str, p: Plan, text: str, bounds: Bounds): Setup =
    fixture(name, p, text, bounds, Set()).with("reduce", false)
  pure val WITNESSES: List[Setup] = [
    // didAddPart, didMergeRefused: a refused merge returns the sub-owner task, which adds its part.
    witness("add-part", nestedRepair, "approved", noBounds.with("mergeRefusals", 1)),
    // didStopAndRestart, didRestartedDone: the owner stops the task and a later version restarts it.
    witness("stop-and-restart", independent, "approved", noBounds.with("stops", 1).with("versions", 1)),
    // didDefect: a defect that the retro or the merger reports once the task's last step passed.
    witness("defect", stopped, "approved", noBounds.with("defects", 1)),
    // Finding 1's plan (README.md, "Findings"): a failed test before the implementation step, which in
    // v37 returns the task to that later step and breaks onlyAllowedStarts (workflow_test.qnt,
    // forwardReturnFindingTest); in the approved text the task goes on (v3-return-together).
    witness("forward-return", stale, "approved", noBounds.with("k", 1)),
    // didLateDefect, the rarest witness: about 1 random run in 20 of late-return-twice reaches it,
    // so that setup appears eight times.
    witness("late-defect", lateReturn, "approved", noBounds.with("k", 1)),
    witness("late-defect-twice-1", lateReturnTwice, "approved", noBounds.with("k", 1)),
    witness("late-defect-twice-2", lateReturnTwice, "approved", noBounds.with("k", 1)),
    witness("late-defect-twice-3", lateReturnTwice, "approved", noBounds.with("k", 1)),
    witness("late-defect-twice-4", lateReturnTwice, "approved", noBounds.with("k", 1)),
    witness("late-defect-twice-5", lateReturnTwice, "approved", noBounds.with("k", 1)),
    witness("late-defect-twice-6", lateReturnTwice, "approved", noBounds.with("k", 1)),
    witness("late-defect-twice-7", lateReturnTwice, "approved", noBounds.with("k", 1)),
    witness("late-defect-twice-8", lateReturnTwice, "approved", noBounds.with("k", 1)),
    // didSubstitute
    witness("substitute", oldinput, "approved", noBounds),
    // Finding 7 (attestedMerge), which v37 breaks here, reduced with no owner stops (doneTargetRefused
    // above); the approved text keeps a done task's verdicts (v-late-defect).
    fixture("done-target-refused", doneTargetRefused, "approved",
      noBounds.with("k", 1).with("mergeRefusals", 1).with("versions", 2), Set())
  ].concat(FIXTURES.select(r => Set("disposition-cancel", "disposition-invalid", "disposition-check",
    "composition-needs", "composition-cycle", "composition-missing", "composition-handover", "composition-subset",
    "composition-views", "composition-default-child", "composition-readiness", "composition-legacy",
    "session-loss", "role-declarations", "experiment-default", "experiment-owner", "composition-unplanned",
    "composition-explicit-child", "composition-current-owner-pass", "composition-qualified-attester",
    "version-done-attester", "disposition-transfer", "composition-composite-subset", "composition-cancelled-view").contains(r.name)))

  // The refused example plans that no setup of FIXTURES holds, each a setup at no bound. They exist so that deep.qnt's
  // refusal probes reach every refused plan: a probe's DROP (workflow.qnt, `refusalFaults` or `refusalProbes`) lets in
  // the one setup that its singleton FOCUS names. With DROP "" Legion refuses each, so a run that holds them checks no
  // more states.
  pure val REFUSED_EXAMPLES: List[Setup] = [
    fixture("review-by-implementer", reviewByImplementer, "approved", noBounds, Set()),
    fixture("steps-and-owner", stepsAndOwner, "approved", noBounds, Set()),
    fixture("early-merge-cycle", earlyMergeCycle, "approved", noBounds, Set())
  ]
}
