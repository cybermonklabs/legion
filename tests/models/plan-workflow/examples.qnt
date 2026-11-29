module examples {
  import plan_form.* from "./plan_form"

  pure def td(needs: Set[int]): TaskDef = {
    parent: -1, sub: false, subAgent: -1, needs: needs, merges: false,
    attests: Set(), hasAttests: false, added: false
  }
  pure def sd(t: int, g: int, role: Role, a: int): StepDef = { task: t, pos: g, role: role, agent: a }
  pure def example(name: str, tasks: int -> TaskDef, steps: int -> StepDef): Plan = {
    name: name, ntasks: tasks.keys().size(), nsteps: steps.keys().size(), tasks: tasks, steps: steps
  }

  // Root Design, "An example with five tasks": A, B, C, D, E.
  pure val fiveTasks = example("five-tasks",
    Map(0 -> td(Set()), 1 -> td(Set()), 2 -> td(Set(1)), 3 -> td(Set(0, 2)), 4 -> td(Set(3))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Review, 2), 2 -> sd(1, 0, Impl, 3),
        3 -> sd(1, 1, Review, 4), 4 -> sd(2, 0, Impl, 5), 5 -> sd(2, 1, Review, 6),
        6 -> sd(3, 0, Impl, 5), 7 -> sd(3, 1, Review, 6), 8 -> sd(4, 0, Test, 7)))
  pure val fiveTasksSeparate = fiveTasks.with("name", "five-tasks-B-merges")
    .with("tasks", fiveTasks.tasks.setBy(1, t => t.with("merges", true)))

  // Root Design, "An example of attestation": A, B, T, R, C.
  pure val attestation = example("attestation",
    Map(0 -> td(Set()), 1 -> td(Set()), 2 -> td(Set(0, 1)), 3 -> td(Set(0, 1)), 4 -> td(Set(2, 3))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Impl, 2), 2 -> sd(2, 0, Test, 3),
        3 -> sd(3, 0, Review, 4), 4 -> sd(4, 0, Impl, 5), 5 -> sd(4, 1, Review, 6)))

  // R5 default; also first/cases/default{,0}.json (the bound is not a plan field).
  pure val defaultPlan = example("default", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Other, 1), 1 -> sd(0, 1, Impl, 2), 2 -> sd(0, 2, Test, 3),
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
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Test, 2), 2 -> sd(2, 0, Other, 3)))
  pure val bothAuthor = example("both-author", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Test, 1)))
  pure val earlyMergeCycle = example("early-merge-cycle",
    Map(0 -> td(Set()), 1 -> td(Set(0)).with("merges", true),
        2 -> td(Set(0, 1)).with("attests", Set(0)).with("hasAttests", true)),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Other, 2), 2 -> sd(2, 0, Test, 3)))
  pure val earlyPlan = example("early", Map(0 -> td(Set()), 1 -> td(Set(0)), 2 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Test, 2), 2 -> sd(2, 0, Other, 3)))
  pure val independent = example("independent", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Review, 2))) // also sole-review.json
  pure val ineligible = example("ineligible", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Test, 1), 2 -> sd(0, 1, Review, 2)))
  pure val joinedWrite = example("joined-write", Map(0 -> td(Set()), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 0, Other, 2), 2 -> sd(1, 0, Test, 3)))
  pure val lateReturn = example("late-return", Map(0 -> td(Set()).with("merges", true), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Test, 2), 2 -> sd(1, 1, Other, 3)))
  pure val mergeCycle = example("merge-cycle",
    Map(0 -> td(Set()).with("merges", true), 1 -> td(Set()).with("merges", true),
        2 -> td(Set(0, 1)).with("attests", Set(0)).with("hasAttests", true),
        3 -> td(Set(0, 1)).with("attests", Set(1)).with("hasAttests", true)),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Impl, 2), 2 -> sd(2, 0, Test, 3), 3 -> sd(3, 0, Review, 4)))
  pure val multitarget = example("multitarget", Map(0 -> td(Set()), 1 -> td(Set()), 2 -> td(Set(0, 1))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Impl, 2), 2 -> sd(2, 0, Test, 3)))
  pure val noAttester = example("no-attester", Map(0 -> td(Set())), Map(0 -> sd(0, 0, Impl, 1)))
  pure val oldinput = example("oldinput", Map(0 -> td(Set()), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Test, 2), 2 -> sd(1, 0, Impl, 3), 3 -> sd(1, 1, Review, 1)))
  pure val plainCycle = example("plain-cycle", Map(0 -> td(Set(1)), 1 -> td(Set(0))),
    Map(0 -> sd(0, 0, Other, 1), 1 -> sd(1, 0, Other, 2)))
  pure val refusedMerge = earlyMergeCycle.with("name", "refused-merge").with("tasks", earlyMergeCycle.tasks
    .setBy(0, t => t.with("merges", true)).setBy(1, t => t.with("merges", false)))
  pure val serialClean = example("serial-clean", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Other, 1), 1 -> sd(0, 0, Other, 1)))
  pure val serial = example("serial", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Test, 1), 1 -> sd(0, 0, Review, 1)))
  pure val stale = example("stale", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Test, 1), 1 -> sd(0, 1, Impl, 2))) // also forward-ret.json
  pure val stopped = example("stopped", Map(0 -> td(Set())), Map(0 -> sd(0, 0, Test, 1)))
  pure val twowatch = example("twowatch", Map(0 -> td(Set()), 1 -> td(Set(0)), 2 -> td(Set(0))),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(1, 0, Test, 2), 2 -> sd(2, 0, Review, 3)))

  // Small controls for parent/step validation and session occupancy.
  pure val needsPart = nested.with("name", "needs-part").with("tasks", nested.tasks.setBy(0, t => t.with("needs", Set(1))))
  pure val stepsAndOwner = stopped.with("name", "steps-and-owner").with("tasks", stopped.tasks
    .setBy(0, t => t.with("sub", true).with("subAgent", 7)))
  pure val ownerAndImplementation = independent.with("name", "owner-and-implementation").with("tasks",
    independent.tasks.setBy(0, t => t.with("sub", true).with("subAgent", 7)))
  pure val shared = example("shared", Map(0 -> td(Set()), 1 -> td(Set())),
    Map(0 -> sd(0, 0, Other, 1), 1 -> sd(1, 0, Other, 1)))
  // A is attested by T; Z needs A's work only transitively through U.
  pure val earlyChain = example("early-chain", earlyPlan.tasks.put(3, td(Set(2))),
    earlyPlan.steps.put(3, sd(3, 0, Other, 4)))
  // The implementer also reviews, after an independent test: its review waits while
  // its own fix runs, so a step can be ready when the fix ends (fault fix-step-order).
  pure val reviewByImplementer = example("review-by-implementer", Map(0 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Test, 2), 2 -> sd(0, 2, Review, 1)))
  // One implementer for two tasks: one task's fix waits while the other is implemented
  // (fault no-open-fix).
  pure val sharedImplementer = example("shared-implementer", Map(0 -> td(Set()), 1 -> td(Set())),
    Map(0 -> sd(0, 0, Impl, 1), 1 -> sd(0, 1, Review, 2), 2 -> sd(1, 0, Impl, 1), 3 -> sd(1, 1, Review, 3)))

  pure val examplePlans = List(fiveTasks, fiveTasksSeparate, attestation, defaultPlan, nested, nestedRepair,
    afterAttester, bothAuthor, earlyMergeCycle, earlyPlan, independent, ineligible, joinedWrite, lateReturn,
    mergeCycle, multitarget, noAttester, oldinput, plainCycle, refusedMerge, serialClean, serial, stale, stopped,
    twowatch, needsPart, stepsAndOwner, ownerAndImplementation, shared, earlyChain, reviewByImplementer,
    sharedImplementer)
}
