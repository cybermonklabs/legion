module plan_form {
  // `Tester` avoids the `Test` suffix that `quint test` uses to discover tests.
  type Role = Impl | Tester | Review | Other // R3
  type StepDef = { task: int, role: Role, agent: int, pos: int }
  type TaskDef = {
    parent: int, sub: bool, subAgent: int, needs: Set[int], merges: bool,
    attests: Set[int], hasAttests: bool, added: bool
  }
  type Plan = { name: str, tasks: int -> TaskDef, steps: int -> StepDef }
  // A bounded later version, given by its owner. `present` is the candidate's current task graph, separate from
  // the dormant R10 parts that its plan may reserve. Initial admission never reads the proposed graph.
  type WorkRef = { from: int, issue: int, block: int }
  type Disposition = { kind: str, reason: str, repository: int, head: Set[int], tag: int, binding: int }
  // `fence` is the management fence of the proposing owner's authority when it wrote the version (R30: a delayed
  // plan of an earlier manager is refused). `releases` names legacy compatibility waits that this explicit
  // selection replaces by its declared dependencies (R31, Design). `takes` names each waiting defect that a task
  // this version selects takes, which withdraws that defect (Design, "When an issue is done").
  // `afterNotice` marks a required owner repair, rather than an unsolicited version: deliver it only after these
  // role defects wait and their owner has been told. It adds original work and takes the reports through R16.
  type Proposal = {
    owner: int, plan: Plan, present: Set[int], dispositions: int -> Disposition, refs: Set[WorkRef], fence: int,
    releases: Set[Boundary], takes: int -> int, afterNotice: Set[int]
  }
  // A composition decorates existing Plan slots; it never copies their executable records.
  // Negative issue IDs are the canonical child views of inline sub-owner tasks.
  // `approved` is false while the source issue's required approval is pending; `denied` names the actors that lack
  // execution access to its work (R30, v-partial-work-claim). `parent` is the issue that contains an unbound filed
  // issue (0, the root, by default). `labelled` is whether the issue carries Legion's label, so that Legion hands it
  // over as a root of its own once the tree that contains it left the workflow (the Design of version 44).
  type IssueDef = {
    view: int, repository: int, accessible: bool, manager: int, live: bool, checks: Set[int],
    filed: bool, production: bool, approved: bool, denied: Set[int], parent: int, labelled: bool
  }
  type QueuedStart = { task: int, producer: int, fence: int }
  // `parent` is the containing issue that a takeover requests for the workflow, -1 for no change (R30).
  type Takeover = { issue: int, requester: int, fence: int, parent: int }
  type SubsetClaim = { requester: int, tasks: Set[int] }
  type Boundary = { task: int, child: int, at: int }
  type RoleDef = { kind: Role, model: int }
  // A management command that an earlier manager sent and that Legion delivers late (R30, v-workflow-handover).
  type Command = { kind: str, task: int, actor: int, fence: int }
  type Request = { id: int, by: str, issue: int, labelled: bool, active: bool }
  pure def requestDef(by: str): Request = { id: 0, by: by, issue: 0, labelled: true, active: true }
  // `ciChecks` names each CI check beyond the one check of each task: its id, which no task id takes, and its task.
  // `ownerKeys` names each step whose key is `owner` (R6): its agent is the task's owner when it first runs.
  // `observations` bounds the authoritative evidence observations other than a first pass: a failed or invalidated
  // check, a failed or unobserved production look, a child whose readiness is invalidated and a failed result
  // after the close. `reminders` bounds periodic reminders. Each request has a target and authoritative tree state.
  // `nextWork` is the only continuation definition: canonical issue -> ordered owner tasks, then default slots.
  // `closes` bounds explicit personal closes in addition to the original root `personClose` input.
  // `sources` qualifies original default work selected for an issue whose plan was absent, and a reserved task that
  // a later version selects as an issue's own work.
  // `resumes` bounds the resumes of an issue's agents in their own sessions, as after a relaunched pod.
  // `initialClosed` records the authoritative cause ("person" or "automatic") of each already closed issue, not a
  // close produced by this run. The cause remains available when a selected route refers to that earlier close.
  type Composition = {
    issues: int -> IssueDef, blocks: int -> int, aliases: (int, int) -> (int, int),
    elements: Set[(int, int)], refs: Set[WorkRef], keys: int -> (int, int), sessions: (int, int) -> int,
    starts: Set[QueuedStart], takeovers: Set[Takeover], claims: Set[SubsetClaim],
    legacy: Set[Boundary], archives: int, personClose: bool,
    roleIds: int -> int, roles: int -> RoleDef, models: Set[int], experiment: int, losses: int, cutovers: int,
    resumes: int, unplanned: Set[int], defaultIntegration: bool,
    ciChecks: int -> int, ownerKeys: Set[int], commands: Set[Command], observations: int, reminders: int,
    requests: Set[Request], nextWork: int -> List[int], parkable: Set[int], closes: int -> int, sources: int -> int,
    initialClosed: int -> str
  }
  pure val noComposition: Composition = {
    issues: Map(), blocks: Map(), aliases: Map(), elements: Set(), refs: Set(), keys: Map(), sessions: Map(),
    starts: Set(), takeovers: Set(), claims: Set(), legacy: Set(), archives: 0, personClose: false,
    roleIds: Map(), roles: Map(), models: Set(), experiment: 0, losses: 0, cutovers: 0, resumes: 0, unplanned: Set(),
    defaultIntegration: false,
    ciChecks: Map(), ownerKeys: Set(), commands: Set(), observations: 0, reminders: 0, requests: Set(),
    nextWork: Map(), parkable: Set(), closes: Map(), sources: Map(), initialClosed: Map()
  }
  pure def issueDef(view: int, manager: int): IssueDef = {
    view: view, repository: 0, accessible: true, manager: manager, live: true, checks: Set(),
    filed: true, production: false, approved: true, denied: Set(), parent: 0, labelled: false
  }
  type Shape = {
    tasks: int, parts: int, depth: int, steps: int, sharedKeys: int,
    separateMerges: int, longestChain: int
  }
  // A run's bounds (workflow.qnt): failed reports per step (`k`), failed CI results per task of
  // `ciTasks` (the others' CI passes), cleanup commits per attesting step, refused merges per task,
  // and the owner's stops, the owner's later versions and the defects, per issue. `reviewCap` and `hookEvery` are the
  // deployment's two settings of R7 and the Design's "Returns": `review_round_cap` (3 by default) and the hooks'
  // period (each fifth return by default); 0 turns a setting off.
  type Bounds = {
    k: int, ciFails: int, ciTasks: Set[int], cleanups: int, mergeRefusals: int,
    stops: int, versions: int, defects: int, reviewCap: int, hookEvery: int
  }
  // A setup of the model: its name (selected by workflow.qnt's FOCUS; "" for a plan selected by Plan.name), a plan, the
  // text that runs it, its bounds and whether Legion's moves run to quiescence first, all but those of
  // the module's `REDUCE_OUTSIDE` (workflow.qnt, `othersMayAct`). `twins` names each property whose
  // twin (workflow.qnt, `onFixtures`) reads this setup: a fixture of examples.qnt `FIXTURES` names them,
  // a plan of `PLANS` and a setup of `WITNESSES` none.
  type Setup = {
    name: str, plan: Plan, text: str, bounds: Bounds, reduce: bool, twins: Set[str],
    proposals: List[Proposal], composition: Composition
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
  pure def attestingStep(p, s) = Set(Tester, Review).contains(p.steps.get(s).role)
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

  // A missing map key rejects every non-singleton in both the simulator and TLC.
  pure def onlyElement(s: Set[a]): a = s.map(e => (s.size(), e)).setToMap().get(1)

  pure def listSet(l: List[int]): Set[int] = l.foldl(Set(), (s, x) => s.union(Set(x)))
  pure def allNext(c: Composition): Set[int] = c.nextWork.keys().map(i => listSet(c.nextWork.get(i))).flatten()
  pure def allNextWork(p: Plan, c: Composition): Set[int] = allNext(c).union(
    allNext(c).intersect(taskIds(p)).map(t => subtree(p, t)).flatten())
  pure def childIssue(c: Composition, t: int): int = {
    val bound = c.issues.keys().filter(i => c.issues.get(i).view == t)
    if (bound == Set()) -2 - t else bound.fold(0, (a, i) => a + i)
  }
  pure def sourceIssue(p: Plan, c: Composition, t: int): int = {
    val continuations = c.nextWork.keys().filter(i => listSet(c.nextWork.get(i)).contains(t))
    val parent = p.tasks.get(t).parent
    if (continuations != Set()) onlyElement(continuations)
    else if (c.sources.keys().contains(t)) c.sources.get(t)
    else if (parent == -1) 0 else childIssue(c, parent)
  }
  pure def original(p: Plan, c: Composition, t: int): (int, int) =
    (sourceIssue(p, c, t), if (c.blocks.keys().contains(t)) c.blocks.get(t) else t)
  pure def issueDefs(p: Plan, c: Composition): int -> IssueDef = {
    val inline = taskIds(p).filter(t => p.tasks.get(t).sub)
      .mapBy(t => issueDef(t, p.tasks.get(t).subAgent))
    val defaults = inline.keys().map(t => childIssue(c, t)).mapBy(i =>
      inline.get(onlyElement(taskIds(p).filter(t => p.tasks.get(t).sub and childIssue(c, t) == i))))
      .put(0, issueDef(-1, 0).with("parent", -1))
    c.issues.keys().fold(defaults, (m, i) => m.put(i, c.issues.get(i)))
  }
  pure def workIssue(p: Plan, c: Composition, t: int): int =
    if (p.tasks.get(t).sub) childIssue(c, t) else sourceIssue(p, c, t)
  pure def workRepository(p: Plan, c: Composition, t: int): int =
    issueDefs(p, c).get(workIssue(p, c, t)).repository
  // A foreign consumer reads a revision; it cannot carry the producer's Git history.
  pure def repositoryMerges(p: Plan, c: Composition, t: int): bool = {
    val parent = p.tasks.get(t).parent
    p.tasks.get(t).merges or
      ((parent == -1 or (taskIds(p).contains(parent) and
        workRepository(p, c, parent) != workRepository(p, c, t))) and
        taskIds(p).forall(j => not(p.tasks.get(j).needs.contains(t)) or
          workRepository(p, c, j) != workRepository(p, c, t)))
  }
  pure def repositoryPlan(p: Plan, c: Composition): Plan =
    p.with("tasks", taskIds(p).mapBy(t =>
      p.tasks.get(t).with("merges", repositoryMerges(p, c, t))))
  type WaitContext = {
    repositories: int -> int, starts: int -> int, needs: Set[(int, int)], parts: Set[(int, int)],
    holds: Set[(int, int, int)], attesters: Set[(int, int)], inputs: int -> Set[int], done: Set[int],
    merges: int -> bool, historical: Set[WorkRef]
  }
  pure val noWaitContext: WaitContext = {
    repositories: Map(), starts: Map(), needs: Set(), parts: Set(), holds: Set(), attesters: Set(), inputs: Map(), done: Set(),
    merges: Map(), historical: Set()
  }
  pure def repositoryContext(p: Plan, c: Composition): WaitContext =
    noWaitContext.with("repositories", taskIds(p).mapBy(t => workRepository(p, c, t)))
      .with("merges", taskIds(p).mapBy(t => repositoryMerges(p, c, t)))
  pure def resolveAlias(c: Composition, ref: (int, int)): (int, int) =
    c.aliases.keys().fold(ref, (at, _) => if (c.aliases.keys().contains(at)) c.aliases.get(at) else at)
  pure def resolveWork(p: Plan, c: Composition, ref: WorkRef): Set[int] = {
    val endpoint = resolveAlias(c, (ref.issue, ref.block))
    taskIds(p).filter(t => original(p, c, t) == endpoint)
  }
  // Qualified endpoints survive refusal, including inaccessible and non-executable references.
  type Refusal = { reason: str, from: (int, int), to: (int, int) }
  pure def unresolved(p: Plan, c: Composition, present: Set[int]): Set[Refusal] = {
    val issues = issueDefs(p, c)
    c.refs.map(r => {
      val endpoint = resolveAlias(c, (r.issue, r.block))
      val found = resolveWork(p, c, r).intersect(present)
      val aliasCycle = if (not(c.aliases.keys().contains(endpoint))) false else c.aliases.get(endpoint) != endpoint
      val reason = if (aliasCycle) "alias-cycle" else if (not(issues.keys().contains(endpoint._1))) "independent-group"
        else if (not(issues.get(endpoint._1).accessible)) "inaccessible"
        else if (c.elements.contains(endpoint)) "non-executable"
        else if (found.size() != 1 or not(present.contains(r.from))) "missing" else ""
      { reason: reason, from: if (taskIds(p).contains(r.from)) original(p, c, r.from) else (0, r.from), to: endpoint }
    }).filter(r => r.reason != "")
  }
  pure def composedPlan(p: Plan, c: Composition): Plan = if (c.refs == Set() and c.keys == Map()) p else
    p.with("tasks", taskIds(p).mapBy(t =>
    p.tasks.get(t).with("needs", p.tasks.get(t).needs.union(
      c.refs.filter(r => r.from == t).map(r => resolveWork(p, c, r)).flatten()))))
    .with("steps", stepIds(p).mapBy(s => p.steps.get(s).with("agent",
      if (c.keys.keys().contains(s)) c.sessions.get(c.keys.get(s)) else p.steps.get(s).agent)))
  // A containing merge also waits for external inputs consumed by its parts.
  pure def mergeInputs(p: Plan, t: int): Set[int] =
    needsOf(p, t).union(subtree(p, t).map(j => needsOf(p, j)).flatten().exclude(subtree(p, t)))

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
  // R29, R31: `holds` adds each child-boundary wait of the complete composition, as (task, boundary, view): the
  // boundary of the task (`at`: 0 its start, a group its reports, one past its groups the pass of its last step,
  // beyond that its finish) waits for the readiness of the child workflow whose sub-owner task is `view`, which is
  // that task's last pass and its attesters' reports. A child with no task in the plan adds no edge here.
  // The events that wait for themselves, or for such an event, through these waits; none where there is no cycle.
  pure def blockedEvents(p: Plan, holds: Set[(int, int, int)], context: WaitContext): Set[(str, int)] = {
    val ts = taskIds(p)
    val ss = stepIds(p)
    pure def start(t) = ("start", t)
    pure def last(t) = ("last", t)
    pure def finish(t) = ("finish", t)
    pure def merged(t) = ("merge", t)
    pure def report(s) = ("report", s)
    pure def merges(t) = if (context.merges.keys().contains(t)) context.merges.get(t) else mergesBy(p, t)
    pure def done(t) = if (merges(t)) merged(t) else finish(t)
    pure def foreign(t, j) = context.repositories.keys().contains(t) and context.repositories.keys().contains(j) and
      context.repositories.get(t) != context.repositories.get(j)
    pure def attesters(t) = attestersOf(p, t).filter(s => not(context.attesters.contains((t, s))))
    pure def prereqs(t, j) = if (foreign(t, j) and not(taskAttests(p, t, j)))
      Set(last(j)).union(attesters(j).map(report))
      else if (merges(j) and not(taskAttests(p, t, j))) Set(merged(j)) else Set(last(j))
    pure def inputs(t) = if (context.inputs.keys().contains(t)) context.inputs.get(t).intersect(ts) else Set()
    pure def nodeDeps(tag, t) = {
      if (tag == "report") {
        val s = p.steps.get(t)
        if (context.done.contains(s.task)) Set()
        else if (s.pos == 0) Set(start(s.task)) else group(p, s.task, s.pos - 1).map(report)
      } else if (context.done.contains(t)) Set()
      else if (tag == "start") {
        val parent = if (context.starts.keys().contains(t)) context.starts.get(t) else p.tasks.get(t).parent
        needsOf(p, t).intersect(ts).filter(j => not(context.needs.contains((t, j)))).map(j => prereqs(t, j)).flatten()
          .union(if (ts.contains(parent)) Set(start(parent)) else Set())
      } else if (tag == "last") {
        if (p.tasks.get(t).sub) Set(start(t)).union(partsOf(p, t)
          .filter(j => not(p.tasks.get(j).added) and not(context.parts.contains((t, j)))).map(done))
        else if (groups(p, t) == 0) Set(start(t))
        else group(p, t, groups(p, t) - 1).map(report)
      } else if (tag == "merge") {
        Set(finish(t)).union(mergeInputs(p, t).intersect(ts).union(inputs(t))
          .filter(j => not(context.needs.contains((t, j)))).map(done))
      } else {
        Set(last(t)).union(attesters(t).map(report))
          .union(upstream(p, t).union(inputs(t)).filter(j => not(context.needs.contains((t, j))))
            .map(j => attesters(j).map(report)).flatten())
          .union(ts.filter(j => j != t and taskAttests(p, t, j) and not(context.needs.contains((t, j)))).map(done))
      }
    }
    pure def heldAt(t, at) = if (at <= 0) Set(start(t))
      else if (at < groups(p, t)) group(p, t, at).map(report)
      else if (at == groups(p, t) and groups(p, t) > 0) Set(last(t)) else Set(finish(t))
    val holdEdges = holds.filter(h => ts.contains(h._1) and ts.contains(h._3) and not(context.holds.contains(h))).map(h =>
      heldAt(h._1, h._2).map(e => (e, Set(last(h._3)).union(attestersOf(p, h._3).map(report))))).flatten()
    val events = ts.map(t => Set(start(t), last(t), finish(t))
      .union(if (merges(t)) Set(merged(t)) else Set())).flatten().union(ss.map(report))
    val deps = events.mapBy(e => nodeDeps(e._1, e._2)
      .union(holdEdges.filter(h => h._1 == e).map(h => h._2).flatten()))
    val released = events.fold(Set(), (seen, _) => seen.union(events.filter(e => deps.get(e).subseteq(seen))))
    events.exclude(released)
  }
  pure def waitCycleWith(p: Plan, holds: Set[(int, int, int)]): bool = blockedEvents(p, holds, noWaitContext) != Set()
  pure def waitCycle(p: Plan): bool = waitCycleWith(p, Set())

  // The text of a run (workflow.qnt, `v40`): `approved` states dispatch://INFRA-3570/spec at version 50, retaining
  // every rule of workflow.qnt's RULES and the refusals below; `v37` states version 37, which only the tests of findings 1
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
