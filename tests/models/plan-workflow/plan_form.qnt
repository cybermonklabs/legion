module plan_form {
  type Role = Impl | Test | Review | Other // R3
  type StepDef = { task: int, role: Role, agent: int, pos: int }
  type TaskDef = {
    parent: int, sub: bool, subAgent: int, needs: Set[int], merges: bool,
    attests: Set[int], hasAttests: bool, added: bool
  }
  type Plan = { name: str, tasks: int -> TaskDef, steps: int -> StepDef }
  // A bounded later version, given by its owner. `present` is the candidate's current task graph, separate from
  // the dormant R10 parts that its plan may reserve. Initial admission never reads the proposed graph.
  type Proposal = { owner: int, plan: Plan, present: Set[int] }
  type Shape = {
    tasks: int, parts: int, depth: int, steps: int, sharedKeys: int,
    separateMerges: int, longestChain: int
  }
  // A run's bounds (workflow.qnt): failed reports per step (`k`), failed CI results per task of
  // `ciTasks` (the others' CI passes), cleanup commits per attesting step, refused merges per task,
  // and the owner's stops, the owner's later versions and the defects, per issue.
  type Bounds = {
    k: int, ciFails: int, ciTasks: Set[int], cleanups: int, mergeRefusals: int,
    stops: int, versions: int, defects: int
  }
  // A setup of the model: its name (workflow.qnt, `FOCUS`; "" for a plan of `PLANS`), a plan, the
  // text that runs it, its bounds and whether Legion's moves run to quiescence first, all but those of
  // the module's `REDUCE_OUTSIDE` (workflow.qnt, `othersMayAct`). `twins` names each property whose
  // twin (workflow.qnt, `onFixtures`) reads this setup: a fixture of examples.qnt `FIXTURES` names them,
  // a plan of `PLANS` and a setup of `WITNESSES` none.
  type Setup = {
    name: str, plan: Plan, text: str, bounds: Bounds, reduce: bool, twins: Set[str], proposals: List[Proposal]
  }
  // The two scopes of the reduction (workflow.qnt, `REDUCE_OUTSIDE`; README.md, "Reductions"): the moves
  // of Legion, by name, that an act of an agent, the environment or the owner may come before; every
  // other move of Legion runs to quiescence first. `all`, the reading of the fast check (plan_workflow.qnt),
  // of sim_deep.qnt's fixtures, of the tests and of gen/'s modules: none, so every move of Legion runs to
  // quiescence.
  pure val REDUCE_ALL: Set[str] = Set()
  // `chains+uncoded`, the reading of the deeper run (deep.qnt): only the two chains that one transaction
  // of today's daemon makes (`startTask` with its first step made ready, `settle` with its outcome and the
  // retro's start) and the moves with no daemon code yet run to quiescence; another actor's act may come
  // before Legion's other moves (dispatch://INFRA-6542/comment/9a789687-641b-4be4-8c0e-72478d9927b4).
  pure val REDUCE_CHAINS_UNCODED: Set[str] = Set("acquire", "lastDone", "ciNotice", "close")
  // The role `Test` by a name that `quint test` does not take for a test, which ends in `Test`:
  // each corpus/*.qnt is a test file and imports the roles by name.
  pure val Tester: Role = Test

  pure def taskIds(p: Plan): Set[int] = p.tasks.keys()
  pure def stepIds(p: Plan): Set[int] = p.steps.keys()
  pure def taskSteps(p, t) = stepIds(p).filter(s => p.steps.get(s).task == t)
  pure def positions(p, t) = taskSteps(p, t).map(s => p.steps.get(s).pos)
  pure def groups(p, t) = positions(p, t).size()
  pure def group(p, t, g) = taskSteps(p, t).filter(s => p.steps.get(s).pos == g)
  pure def partsOf(p, t) = taskIds(p).filter(j => p.tasks.get(j).parent == t)
  pure def implSteps(p, t) = taskSteps(p, t).filter(s => p.steps.get(s).role == Impl)
  pure def implTask(p, t) = implSteps(p, t) != Set()
  pure def holdsWork(p, t) = implTask(p, t) or p.tasks.get(t).sub
  pure def attestingStep(p, s) = Set(Test, Review).contains(p.steps.get(s).role)
  pure def targets(p, s) = {
    val t = p.steps.get(s).task
    val d = p.tasks.get(t)
    if (not(attestingStep(p, s))) Set()
    else if (implTask(p, t)) Set(t)
    else (if (d.hasAttests) d.attests else d.needs)
      .intersect(taskIds(p)).filter(j => holdsWork(p, j))
  }
  pure def attestersOf(p, j) = stepIds(p).filter(s => targets(p, s).contains(j))
  pure def taskAttests(p, t, j) = taskSteps(p, t).exists(s => targets(p, s).contains(j))
  pure def mergesBy(p, t) = p.tasks.get(t).merges or (
    p.tasks.get(t).parent == -1 and taskIds(p).forall(j => not(p.tasks.get(j).needs.contains(t)))
  )

  pure def minInt(a, b) = if (a < b) a else b
  pure def maxInt(a, b) = if (a > b) a else b
  pure def firstImpl(p, t) = implSteps(p, t).fold(-1, (a, s) =>
    if (a == -1) s else if (p.steps.get(s).pos < p.steps.get(a).pos) s
    else if (p.steps.get(s).pos == p.steps.get(a).pos) minInt(a, s) else a)
  pure def lastImpl(p, t) = implSteps(p, t).fold(-1, (a, s) =>
    if (a == -1) s else if (p.steps.get(s).pos > p.steps.get(a).pos) s
    else if (p.steps.get(s).pos == p.steps.get(a).pos) maxInt(a, s) else a)

  // Iterate finite reachability; never recurse on a plan that might be refused.
  pure def reach(vertices, edges, seed) = vertices.fold(seed, (seen, _) =>
    seen.union(seen.intersect(vertices).map(edges).flatten()))
  pure def needsOf(p, t) = p.tasks.get(t).needs
  pure def ancestors(p, t) = reach(taskIds(p), j => needsOf(p, j), needsOf(p, t))
  pure def lineage(p, t) = reach(taskIds(p), j =>
    Set(p.tasks.get(j).parent).intersect(taskIds(p)), Set(t))
  pure def subtree(p, t) = reach(taskIds(p), j => partsOf(p, j), Set(t))
  pure def upstream(p, t) = {
    val inputs = lineage(p, t).map(j => needsOf(p, j)).flatten().intersect(taskIds(p))
    reach(taskIds(p), j => needsOf(p, j).intersect(taskIds(p)).union(partsOf(p, j)), inputs)
  }
  // R10: the tasks that the plan holds at its start: each task that is no added part and in no added part.
  pure def initialTasks(p: Plan): Set[int] =
    taskIds(p).filter(t => not(lineage(p, t).exists(j => p.tasks.get(j).added)))
  // The plan of the tasks `ts` alone, with their steps: the plan that holds those tasks at one time.
  pure def restrict(p: Plan, ts: Set[int]): Plan = p.with("tasks", ts.mapBy(t => p.tasks.get(t)))
    .with("steps", stepIds(p).filter(s => ts.contains(p.steps.get(s).task)).mapBy(s => p.steps.get(s)))

  // R16's finite universe reserves at most one additional task and all StepDefs named by the input proposals.
  // Each step ID keeps its first declared definition. The initial plan may omit reserved steps on an existing
  // task; a candidate contains every reserved step of each task it retains. Such additions are task changes
  // subject to R16, not exemptions. There is no separate numeric step-slot bound. Parent/sub-owner identities
  // stay fixed; needs, merges and attests may change. R14 refuses dangling descendants/references at delivery.
  // Text-only versions are outside Plan's representation, not a refusal of the running-task text rule.
  pure def versionShape(slots: Plan, after: Plan): bool =
    taskIds(after).subseteq(taskIds(slots)) and after.steps == restrict(slots, taskIds(after)).steps and
      taskIds(after).forall(t => {
        val d = slots.tasks.get(t)
        val n = after.tasks.get(t)
        d.with("needs", n.needs).with("merges", n.merges).with("attests", n.attests)
          .with("hasAttests", n.hasAttests) == n
      })

  // F-D: the early-start arm of first/fixes.go:waitCycle. Its L(t) is the
  // last-group report barrier, and its M(t) is finalization (including merge).
  // Separate starts, and extend the same edges to parents, parts, and merges.
  pure def waitCycle(p: Plan): bool = {
    val ts = taskIds(p)
    val ss = stepIds(p)
    pure def start(t) = ("start", t)
    pure def last(t) = ("last", t)
    pure def finish(t) = ("finish", t)
    pure def merged(t) = ("merge", t)
    pure def report(s) = ("report", s)
    pure def done(t) = if (mergesBy(p, t)) merged(t) else finish(t)
    pure def prereqs(t, j) = if (mergesBy(p, j) and not(taskAttests(p, t, j)))
      Set(merged(j)) else Set(last(j))
    pure def nodeDeps(tag, t) = {
      if (tag == "report") {
        val s = p.steps.get(t)
        if (s.pos == 0) Set(start(s.task)) else group(p, s.task, s.pos - 1).map(report)
      } else if (tag == "start") {
        val parent = p.tasks.get(t).parent
        needsOf(p, t).intersect(ts).map(j => prereqs(t, j)).flatten()
          .union(if (ts.contains(parent)) Set(start(parent)) else Set())
      } else if (tag == "last") {
        if (p.tasks.get(t).sub) Set(start(t)).union(partsOf(p, t)
          .filter(j => not(p.tasks.get(j).added)).map(done))
        else if (groups(p, t) == 0) Set(start(t))
        else group(p, t, groups(p, t) - 1).map(report)
      } else if (tag == "merge") {
        Set(finish(t)).union(needsOf(p, t).intersect(ts).map(done))
      } else {
        Set(last(t)).union(attestersOf(p, t).map(report))
          .union(upstream(p, t).map(j => attestersOf(p, j).map(report)).flatten())
          .union(ts.filter(j => j != t and taskAttests(p, t, j)).map(done))
      }
    }
    val events = ts.map(t => Set(start(t), last(t), finish(t))
      .union(if (mergesBy(p, t)) Set(merged(t)) else Set())).flatten().union(ss.map(report))
    val deps = events.mapBy(e => nodeDeps(e._1, e._2))
    val released = events.fold(Set(), (seen, _) => seen.union(events.filter(e => deps.get(e).subseteq(seen))))
    released != events
  }

  // The text of a run (workflow.qnt, `v40`): `approved` states dispatch://INFRA-3570/spec at version 40, with every
  // rule of workflow.qnt's RULES and the refusals below; `v37` states version 37, which only the tests of findings 1
  // to 7 run (workflow_test.qnt; README.md, "Findings").
  pure def isV40(text: str): bool = text == "approved"

  // R14. Version 40 refuses an attester keyed to an implementation step of its target and a cycle of waits; version
  // 37 refuses a keyed attester only where every attester of the task is keyed, and two joined steps with one key.
  // Version 40 reads the waits at each version of the plan and at each part that a sub-owner adds: here, among the
  // tasks that the plan holds at its start (`initialTasks`), and workflow.qnt's rules version-wait-cycle and
  // add-wait-cycle when the owner proposes a later version or the sub-owner adds a part.
  pure def refusalsAt(p: Plan, text: str, present: Set[int]): Set[str] = {
    val ts = taskIds(p)
    val ss = stepIds(p)
    val impls = ts.filter(t => implTask(p, t))
    pure def keyed(t, s) = implSteps(p, t).exists(i => p.steps.get(i).agent == p.steps.get(s).agent)
    val checks = Set(
      ("cycle", ts.exists(t => ancestors(p, t).contains(t))),
      ("needs-part", ts.exists(t => {
        val d = p.tasks.get(t)
        d.needs.exists(j => if (ts.contains(j)) p.tasks.get(j).parent != d.parent else true)
      })),
      ("steps-and-owner", ts.exists(t => p.tasks.get(t).sub and groups(p, t) > 0)),
      ("unattested", impls.exists(t => attestersOf(p, t) == Set())),
      ("attester-keyed", impls.exists(t => {
        val watch = attestersOf(p, t)
        if (isV40(text)) watch.exists(s => keyed(t, s))
        else watch != Set() and watch.forall(s => keyed(t, s))
      })),
      ("merge-wait", ts.exists(j => mergesBy(p, j) and attestersOf(p, j).exists(s =>
        ancestors(p, p.steps.get(s).task).intersect(ts).exists(u =>
          needsOf(p, u).contains(j) and not(taskAttests(p, u, j)))))),
      ("joined-key", not(isV40(text)) and ss.exists(s => {
        val d = p.steps.get(s)
        group(p, d.task, d.pos).exists(u => u != s and p.steps.get(u).agent == d.agent)
      })),
      ("wait-cycle", isV40(text) and waitCycle(restrict(p, present)))
    )
    checks.filter(c => c._2).map(c => c._1)
  }
  pure def refusals(p: Plan, text: str): Set[str] = refusalsAt(p, text, initialTasks(p))

  pure def shape(p: Plan): Shape = {
    val ts = initialTasks(p)
    val ss = stepIds(p).filter(s => ts.contains(p.steps.get(s).task))
    val agents = ss.map(s => p.steps.get(s).agent)
    pure def needs(t) = needsOf(p, t).intersect(ts).filter(j => p.tasks.get(j).parent == p.tasks.get(t).parent)
    val longest = if (ts.exists(t => ancestors(p, t).contains(t))) {
      // On refused cycles, count simple paths, not walks around the cycle.
      val paths = ts.fold(ts.map(t => (t, Set(t))), (seen, _) => seen.union(
        seen.map(e => needs(e._1).exclude(e._2).map(j => (j, e._2.union(Set(j))))).flatten()))
      paths.fold(0, (n, e) => maxInt(n, e._2.size()))
    } else {
      val lengths = ts.fold(ts.mapBy(_ => 1), (prev, _) =>
        ts.mapBy(t => 1 + needs(t).fold(0, (n, j) => maxInt(n, prev.get(j)))))
      ts.fold(0, (n, t) => maxInt(n, lengths.get(t)))
    }
    {
      tasks: ts.size(), parts: ts.filter(t => p.tasks.get(t).parent != -1).size(),
      depth: ts.fold(0, (n, t) => maxInt(n, lineage(p, t).size())), steps: ss.size(),
      sharedKeys: agents.filter(a => ss.filter(s => p.steps.get(s).agent == a)
        .map(s => p.steps.get(s).task).size() > 1).size(),
      separateMerges: ts.filter(t => mergesBy(p, t)).size(), longestChain: longest
    }
  }
}
