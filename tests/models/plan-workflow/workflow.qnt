module workflow {
  import plan_form.* from "./plan_form"

  // Each plan of PLANS runs with each text of TEXTS that accepts it, under the bounds K to DEFECTS;
  // each setup of SETUPS with its own text and bounds (examples.qnt: FIXTURES and WITNESSES).
  // Init picks one setup.
  const PLANS: List[Plan]
  const TEXTS: Set[str]
  const SETUPS: List[Setup]
  // The planted fault of every run: one rule of RULES, one refusal of `refusalFaults`, the sub-owner's
  // report ("action-subReport"), the owner's restart ("action-restart"), the told owner's CI actions
  // ("action-owner-ci") or the reduction R1 ("reduction-r1"); "" for none.
  // `facts` records it in the run's Info, where `rule` and `actionOn` read it.
  const DROP: str
  // "" runs every setup; the name of one setup of SETUPS runs that setup alone. A fault's test in
  // faults_deep_test.qnt names the fixture it starts from.
  const FOCUS: str
  // The reduction of the setups of PLANS: Legion handles each event to quiescence. While one of
  // Legion's moves outside REDUCE_OUTSIDE is enabled, no other move fires: of an agent, the
  // environment, the owner, or Legion in REDUCE_OUTSIDE. Each setup of SETUPS names its own reduction,
  // with the same REDUCE_OUTSIDE.
  const REDUCE: bool
  // The moves of Legion, by name, that an act of an agent, the environment or the owner may come before
  // in a reduced run: plan_form.qnt's REDUCE_ALL (none, `all`) or REDUCE_CHAINS_UNCODED (`chains+uncoded`;
  // README.md, "Reductions"). Every other move of Legion runs to quiescence.
  const REDUCE_OUTSIDE: Set[str]
  const K: int
  const CI_FAILS: int
  const CLEANUPS: int
  const MERGE_REFUSALS: int
  const STOPS: int
  const VERSIONS: int
  const DEFECTS: int
  // Whether the state records the last act's flags (tookHead, joinedReturn, nextChanged) that only the witnesses
  // didTakeHead, didJoinedReturn and didNextChange read. A check of the properties alone sets it false: each
  // property reads the same state without them.
  const WITNESS_FLAGS: bool

  pure val RULES: Set[str] = Set(
    "start-needs",       // R7
    "part-parent",       // R10
    "part-added",        // R10, R24
    "agent-free",        // R6 (steps and fixes)
    "fix-step-order",    // R7a
    "fix-only-push",     // R7a
    "own-pass",          // R26
    "return-destination",// R7, R24
    "group-reported",    // R25
    "default-common-head", // R25
    "preserve-done",     // R7
    "rejoin-repaired",   // R24
    "take-offer",        // R24
    "last-at-head",      // R7
    "all-attesters",     // R7, R24, R26
    "no-open-fix",       // R7a
    "current-ci",        // R7, R7a
    "separate-merge",    // R12
    "merge-needs",       // R12
    "merge-retro",       // R13
    "parts-done",        // R10
    "fix-eligible",      // R7a
    "fix-once",          // R7a
    "fix-drained",       // R7a
    "ci-notice-once",    // R7a
    "restart-stopped",   // R16
    "defect-after-last", // R22, R23
    "next-change-done",  // R22
    "close-done",        // R22
    "close-ci",          // R22
    "close-no-defect",   // R22
    "v-confirm-stale",   // R7, R13, R24; F-A: fixes.go confirmations
    "v-cleanup-readonly",// R24, R26; F-A: fixes.go confirmations
    "v-substitute",      // R6, R24, R26: variants.go mustReplace
    "v-late-defect",     // R7, R22; F-C: model.go report
    "v-serialize-joined",// R6, R14; F-E: model.go acquisition, including joined keys
    "v-notify-head",     // R24; F-A: fixes.go broadcast
    "v-adopt-head",      // R24; F-A: model.go earlyOK, fixes.go broadcast
    "v-targets-done",    // R7, R24; the early-start arm: variants.go canFinalize
    "v2-retro-once",     // R13; finding 2 (INFRA-6542 R5)
    "v2-ci-stop",        // R7a; finding 6 (INFRA-6542 R5)
    "v3-return-together",// R7, R24; finding 8 (INFRA-6542 R5)
    "v4-return-ends-replay", // R7, R24; finding 9 (INFRA-6542 R5)
    // Root spec version 40's rules where the model's variant4 departed from it (INFRA-6542, plan v47)
    "fail-records-verdicts", // R7, R24
    "return-shares-rework",  // R7a, R24
    "rerun-failure-goes-on", // R7, R24
    "merger-at-attested",    // R7, R13
    "replay-ended-notice",   // R24
    "return-waits-fix",      // R7, R7a
    "add-wait-cycle",        // R10, R14
    "version-wait-cycle",    // R14, R16
    "version-add-wait-cycle",// R14, R16: delivery of an additional slot
    "version-task-editable", // R16
    "version-task-owner",    // R16
    "version-references"     // R14, R16: references to removed tasks
  )
  // A guard of rule `name` of RULES: `condition`, or true in a run that drops the rule.
  pure def rule(w: WorkflowState, name: str, condition: bool): bool = condition or name == w.info.drop
  // Whether the action fault `dropName` leaves its action on in run w.
  pure def actionOn(w: WorkflowState, dropName: str): bool = w.info.drop != dropName

  type Phase = Wait | Run | Last | Merging | Done | Stopped
  type SState = Idle | Ready | Active | Reported
  type Head = Set[int]
  type Rep = { ok: bool, failed: Set[int], ret: int, rd: Head, toFix: bool }
  type Pass = { step: int, target: int, rd: Head, agent: int }
  type Notice = (int, str)
  type Offer = { known: bool, head: Head }
  // A fix: its state, the head it reads, whether it got a failed report or pushed, and `held`, the step that a
  // return which landed on the task while the fix was open sends the task to once the fix ended (-1 for none;
  // the rule return-waits-fix).
  type Fix = { st: str, from: Head, gotRep: bool, pushed: bool, held: int }
  type ProbeBack = { phase: Phase, pos: int, base: Head, readOnly: Set[int] }
  type Budget = {
    ciFails: int -> int, cleanups: int -> int, mergeRefusals: int -> int,
    stops: int, versions: int, defects: int
  }
  // Every fact that depends only on the accepted plan, text, bounds and fault, computed by `facts` from
  // plan_form.qnt's definitions. Only acceptance of a later version replaces it; VERSIONS=0 keeps it constant.
  type Info = {
    name: str, text: str, bounds: Bounds, reduce: bool, twins: Set[str], drop: str,
    tasks: Set[int], steps: Set[int], taskOf: int -> int, roleOf: int -> Role,
    assignedOf: int -> int, posOf: int -> int, stepsOf: int -> Set[int], implOf: int -> Set[int],
    positionsOf: int -> Set[int], ngroups: int -> int, groupAt: (int, int) -> Set[int],
    targetsOf: int -> Set[int], attesters: int -> Set[int], attestedBy: int -> Set[int],
    attesting: Set[int], needs: int -> Set[int], parent: int -> int, parts: int -> Set[int],
    subtree: int -> Set[int], upstream: int -> Set[int], downstream: int -> Set[int],
    tracked: int -> Set[int], sub: Set[int], added: Set[int], addBranch: int -> Set[int],
    initial: Set[int], mergesBy: Set[int], implTasks: Set[int], firstImpl: int -> int,
    lastImpl: int -> int, defaultShape: Set[int], freshAgent: int,
    // The rule add-wait-cycle: each pair of the tasks present before a sub-owner adds its next part and that
    // sub-owner's task, where that part makes a cycle of waits with the tasks present (plan_form.qnt, `waitCycle`).
    refusedAdds: Set[(Set[int], int)]
  }
  type WorkflowState = {
    info: Info, phase: int -> Phase, pos: int -> int, head: int -> Head,
    startHead: int -> Head, base: int -> Head, sst: int -> SState, rep: int -> Rep,
    writes: int -> int, nfail: int -> int, passes: Set[Pass], mainSet: Head,
    retros: int -> int, merges: int -> int, notices: Set[Notice], offers: int -> Head,
    waitOn: int -> Set[int], early: int -> Set[int], ci: int -> str, fix: int -> Fix,
    fixedAt: Set[int], left: Budget, defects: int, closed: bool,
    subst: int -> int, probe: int -> Set[int],
    present: Set[int], repairing: Set[int], announce: Set[int], paused: Set[int],
    restarted: Set[int], tookHead: bool, joinedReturn: bool, nextChanged: bool,
    sent: int -> Offer, toTell: int -> Offer,
    probeBack: int -> ProbeBack,
    // Only setups with explicit proposals retain their accepted plan and pending candidates here. The first
    // entry is accepted; each later entry is a proposal, unread by admission. With no proposals (in particular
    // every existing VERSIONS=0 plan) this is the constant empty list and no new action is enabled.
    versions: List[Proposal],
    // A version-enabled setup reserves at most one additional task, with its fixed steps. This constant plan
    // supplies slot identities and archived commit/session metadata; `info.tasks` and `present` remain accepted.
    // With no version proposals this is [], so fixed-plan runs gain only a constant empty field.
    slots: List[Plan],
    // Witness-only: an accepted nonempty version change, not a restart or refusal. Constant false at VERSIONS=0.
    versionChanged: bool,
    // The completion measure of this state (`measure`), a function of the rest: each step computes the
    // measure of the state it reaches alone and compares it with this one.
    measured: List[int]
  }
  // Arguments for action selection and transition monitors, not state.
  type Args = { id: int, push: bool, targets: Set[int], ret: int, res: str }
  var state: WorkflowState
  var viol: Set[str]

  pure val noRep: Rep = { ok: false, failed: Set(), ret: -1, rd: Set(), toFix: false }
  pure val noOffer: Offer = { known: false, head: Set() }
  pure val noFix: Fix = { st: "none", from: Set(), gotRep: false, pushed: false, held: -1 }
  pure val noProbe: ProbeBack = { phase: Wait, pos: -1, base: Set(), readOnly: Set() }
  pure def arg(id: int): Args = { id: id, push: false, targets: Set(), ret: -1, res: "" }
  // The run's text, from the state's constant part: `approved` states root spec version 40 and applies every rule of
  // RULES (plan_form.qnt, `isV40`); `v37` states version 37, which only the tests of findings 1 to 7 run
  // (workflow_test.qnt; README.md, "Findings"): it applies none of the rules that version 40 adds, and takes version
  // 37's path in their place. `v40Rule` is a rule that only the approved text applies.
  pure def v40(w: WorkflowState): bool = isV40(w.info.text)
  pure def v40Rule(w: WorkflowState, name: str): bool = v40(w) and not(rule(w, name, false))

  pure def owner(p: Plan, t: int): int = {
    val parent = p.tasks.get(t).parent
    if (parent == -1) 0 else p.tasks.get(parent).subAgent
  }
  // R5, R25: the default steps' fixed shape; the acceptance is the owner's.
  pure def defaultShaped(p: Plan, t: int): bool = {
    pure def roles(g) = group(p, t, g).map(s => p.steps.get(s).role)
    and {
      groups(p, t) == 4, taskSteps(p, t).size() == 5, roles(0) == Set(Other), roles(1) == Set(Impl),
      roles(2) == Set(Tester, Review),
      group(p, t, 3).forall(s => p.steps.get(s).role == Other and p.steps.get(s).agent == owner(p, t))
    }
  }
  pure def facts(r: Setup): Info = {
    val p = r.plan
    val ts = taskIds(p)
    val ss = stepIds(p)
    val ups = ts.mapBy(t => upstream(p, t))
    val lastPos = ts.mapBy(t => positions(p, t).fold(-1, (n, g) => maxInt(n, g)))
    val tg = ss.mapBy(s => targets(p, s))
    val att = ts.mapBy(j => ss.filter(s => tg.get(s).contains(j)))
    val subs = ts.filter(t => p.tasks.get(t).sub)
    val addedParts = ts.filter(t => p.tasks.get(t).added)
    // The tasks that an added part brings in: itself and its parts not added in turn.
    val branches = ts.mapBy(u => {
      val branch = subtree(p, u)
      branch.filter(v => lineage(p, v).intersect(branch).exclude(Set(u)).forall(x => not(p.tasks.get(x).added)))
    })
    val initial = initialTasks(p)
    // The part that sub-owner j adds next where the tasks `present` are present (`resetTarget`), -1 for none.
    pure def toAdd(present, j) = nextPart(partsOf(p, j), addedParts, present)
    // Every set of tasks that a run can hold: the tasks at the start, and each part that a sub-owner adds.
    val presents = ts.fold(Set(initial), (seen, _) => seen.union(seen.map(s => subs.intersect(s)
      .filter(j => toAdd(s, j) != -1).map(j => s.union(branches.get(toAdd(s, j))))).flatten()))
    {
      name: p.name, text: r.text, bounds: r.bounds, reduce: r.reduce, twins: r.twins, drop: DROP,
      tasks: ts, steps: ss,
      taskOf: ss.mapBy(s => p.steps.get(s).task), roleOf: ss.mapBy(s => p.steps.get(s).role),
      assignedOf: ss.mapBy(s => p.steps.get(s).agent), posOf: ss.mapBy(s => p.steps.get(s).pos),
      stepsOf: ts.mapBy(t => taskSteps(p, t)), implOf: ts.mapBy(t => implSteps(p, t)),
      positionsOf: ts.mapBy(t => positions(p, t)), ngroups: ts.mapBy(t => groups(p, t)),
      // Every group a task can be at: -1 before its start, one past its last at Last.
      groupAt: ts.map(t => to(-1, lastPos.get(t) + 1).map(g => (t, g))).flatten()
        .mapBy(k => group(p, k._1, k._2)),
      targetsOf: tg, attesters: att,
      attestedBy: ts.mapBy(t => taskSteps(p, t).map(s => tg.get(s)).flatten()),
      attesting: ss.filter(s => attestingStep(p, s)),
      needs: ts.mapBy(t => needsOf(p, t).intersect(ts)),
      parent: ts.mapBy(t => p.tasks.get(t).parent),
      parts: ts.mapBy(t => partsOf(p, t)), subtree: ts.mapBy(t => subtree(p, t)),
      upstream: ups, downstream: ts.mapBy(j => ts.filter(t => t != j and ups.get(t).contains(j))),
      tracked: ts.mapBy(t => ups.get(t).filter(j => holdsWork(p, j) and att.get(j) != Set())),
      sub: subs, added: addedParts, addBranch: branches, initial: initial,
      mergesBy: ts.filter(t => mergesBy(p, t)), implTasks: ts.filter(t => implTask(p, t)),
      firstImpl: ts.mapBy(t => firstImpl(p, t)), lastImpl: ts.mapBy(t => lastImpl(p, t)),
      defaultShape: ts.filter(t => defaultShaped(p, t)),
      freshAgent: ss.fold(ts.fold(0, (n, j) => maxInt(n, p.tasks.get(j).subAgent)),
        (n, u) => maxInt(n, p.steps.get(u).agent)) + 1,
      refusedAdds: if (not(isV40(r.text))) Set() else presents.map(s => subs.intersect(s)
        .filter(j => toAdd(s, j) != -1 and waitCycle(restrict(p, s.union(branches.get(toAdd(s, j))))))
        .map(j => (s, j))).flatten()
    }
  }

  // Override only the supplied keys, retaining runtime and metadata for dormant or removed slots.
  pure def overlay(before, after) = after.keys().fold(before, (m, k) => m.put(k, after.get(k)))
  pure def reservedPlan(r: Setup): Plan = r.proposals.foldl(r.plan, (p, v) =>
    p.with("tasks", overlay(v.plan.tasks, p.tasks)).with("steps", overlay(v.plan.steps, p.steps)))
  // Derive the accepted graph through the existing facts helper. Inactive map entries retain their last values:
  // heads on another task or on main may still name their commits, and a removed stopped task keeps its session.
  pure def extendFacts(before: Info, current: Info): Info = current
    .with("taskOf", overlay(before.taskOf, current.taskOf))
    .with("roleOf", overlay(before.roleOf, current.roleOf))
    .with("assignedOf", overlay(before.assignedOf, current.assignedOf))
    .with("posOf", overlay(before.posOf, current.posOf))
    .with("stepsOf", overlay(before.stepsOf, current.stepsOf))
    .with("implOf", overlay(before.implOf, current.implOf))
    .with("positionsOf", overlay(before.positionsOf, current.positionsOf))
    .with("ngroups", overlay(before.ngroups, current.ngroups))
    .with("groupAt", overlay(before.groupAt, current.groupAt))
    .with("targetsOf", overlay(before.targetsOf, current.targetsOf))
    .with("attesters", overlay(before.attesters, current.attesters))
    .with("attestedBy", overlay(before.attestedBy, current.attestedBy))
    .with("needs", overlay(before.needs, current.needs))
    .with("parent", overlay(before.parent, current.parent))
    .with("parts", overlay(before.parts, current.parts))
    .with("subtree", overlay(before.subtree, current.subtree))
    .with("upstream", overlay(before.upstream, current.upstream))
    .with("downstream", overlay(before.downstream, current.downstream))
    .with("tracked", overlay(before.tracked, current.tracked))
    .with("addBranch", overlay(before.addBranch, current.addBranch))
    .with("firstImpl", overlay(before.firstImpl, current.firstImpl))
    .with("lastImpl", overlay(before.lastImpl, current.lastImpl))
    .with("freshAgent", maxInt(before.freshAgent, current.freshAgent))

  // R1, R14: no execution starts from a refused plan. A run lets in the one refusal that its fault
  // (DROP) drops: each refusal of the approved text has one. v37's refusal of two joined steps with one key
  // (plan_form.qnt, `joined-key`) has none.
  pure val refusalFaults = Map("refuse-cycle" -> "cycle", "refuse-needs-part" -> "needs-part",
    "refuse-steps-and-owner" -> "steps-and-owner", "refuse-unattested" -> "unattested",
    "refuse-attester-keyed" -> "attester-keyed", "refuse-merge-wait" -> "merge-wait",
    "refuse-wait-cycle" -> "wait-cycle")
  pure def admits(r: Setup): bool = {
    val allowed = if (refusalFaults.keys().contains(DROP)) Set(refusalFaults.get(DROP)) else Set()
    refusals(r.plan, r.text).subseteq(allowed)
  }
  // Whether text `text` admits plan p as a plan of PLANS, whose setups drop DROP (workflow_test.qnt).
  pure def accepts(p: Plan, text: str): bool = admits(planSetup(p, text))
  pure def planSetup(p: Plan, text: str): Setup = {
    name: "", plan: p, text: text, reduce: REDUCE, twins: Set(), proposals: [],
    bounds: {
      k: K, ciFails: CI_FAILS, ciTasks: taskIds(p), cleanups: CLEANUPS, mergeRefusals: MERGE_REFUSALS,
      stops: STOPS, versions: VERSIONS, defects: DEFECTS
    }
  }
  // Every setup that init can pick: only one whose plan and text `refusals` accepts with its fault
  // dropped (`admits`), and with FOCUS only the setup it names.
  pure val planSetups: Set[Setup] = if (FOCUS != "") Set() else PLANS.indices().map(i => PLANS[i])
    .map(p => TEXTS.map(text => planSetup(p, text))).flatten().filter(admits)
  pure val ownSetups: Set[Setup] = SETUPS.indices().map(i => SETUPS[i])
    .filter(r => admits(r) and (FOCUS == "" or r.name == FOCUS))
  pure val setups: Set[Setup] = planSetups.union(ownSetups)
  // Init picks from SETUPS as often as from the plans of PLANS, however many plans there are, so that
  // random runs reach each fixture and each witness setup. TLC starts from every setup either way.
  action init = {
    nondet group = Set(planSetups, ownSetups).filter(g => g != Set()).oneOf()
    nondet r = group.oneOf()
    initSetup(r)
  }
  // A test starts a plan of PLANS with the one text of TEXTS that each test instance binds. It picks
  // nothing at random, so that `quint test` runs each test once.
  action initPlan(p) = all {
    TEXTS.size() == 1,
    initSetup(planSetup(p, TEXTS.getOnlyElement()))
  }
  action initSetup(r) = {
    val b = r.bounds
    val versioned = b.versions > 0 and r.proposals != []
    val slots = if (versioned) reservedPlan(r) else r.plan
    val i = if (slots == r.plan) facts(r) else extendFacts(facts(r.with("plan", slots)), facts(r))
    val ts = taskIds(slots)
    val ss = stepIds(slots)
    val initial = {
      info: i, phase: ts.mapBy(_ => Wait), pos: ts.mapBy(_ => -1),
      head: ts.mapBy(_ => Set()), startHead: ts.mapBy(_ => Set()), base: ts.mapBy(_ => Set()),
      sst: ss.mapBy(_ => Idle), rep: ss.mapBy(_ => noRep), writes: ss.mapBy(_ => 0),
      nfail: ss.mapBy(_ => 0), passes: Set(), mainSet: Set(),
      retros: ts.mapBy(_ => 0), merges: ts.mapBy(_ => 0), notices: Set(),
      offers: ts.mapBy(_ => Set()), waitOn: ts.mapBy(_ => Set()), early: ts.mapBy(_ => Set()),
      ci: ts.mapBy(_ => "none"), fix: ts.mapBy(_ => noFix), fixedAt: Set(),
      left: {
        ciFails: ts.mapBy(t => if (b.ciTasks.contains(t)) b.ciFails else 0),
        cleanups: ss.mapBy(_ => b.cleanups), mergeRefusals: ts.mapBy(_ => b.mergeRefusals),
        stops: b.stops, versions: b.versions, defects: b.defects
      },
      defects: 0, closed: false, subst: ss.mapBy(_ => -1), probe: ts.mapBy(_ => Set()),
      present: i.initial,
      repairing: Set(), announce: Set(), paused: Set(), restarted: Set(),
      tookHead: false, joinedReturn: false, nextChanged: false,
      versionChanged: false,
      sent: ts.mapBy(_ => noOffer), toTell: ts.mapBy(_ => noOffer), probeBack: ts.mapBy(_ => noProbe),
      versions: if (not(versioned)) [] else [{ owner: 0, plan: r.plan, present: i.initial }].concat(r.proposals),
      slots: if (versioned) [slots] else [],
      measured: List()
    }
    all {
      setups.contains(r),
      taskIds(slots).exclude(taskIds(r.plan)).size() <= 1,
      not(versioned) or taskIds(slots).forall(t => {
        val parent = slots.tasks.get(t).parent
        parent == -1 or (taskIds(slots).contains(parent) and slots.tasks.get(parent).sub)
      }),
      state' = initial.with("measured", measure(initial)),
      viol' = Set()
    }
  }

  pure def task(w: WorkflowState, s: int): int = w.info.taskOf.get(s)
  pure def assigned(w: WorkflowState, s: int): int = w.info.assignedOf.get(s)
  pure def agent(w: WorkflowState, s: int): int =
    if (w.subst.get(s) == -1) assigned(w, s) else w.subst.get(s)
  pure def position(w: WorkflowState, s: int): int = w.info.posOf.get(s)
  pure def roleOf(w: WorkflowState, s: int): Role = w.info.roleOf.get(s)
  pure def grp(w: WorkflowState, t: int, g: int): Set[int] = w.info.groupAt.get((t, g))
  pure def stepsOf(w: WorkflowState, t: int): Set[int] = w.info.stepsOf.get(t)
  pure def tgt(w: WorkflowState, s: int): Set[int] = w.info.targetsOf.get(s)
  pure def nGroups(w: WorkflowState, t: int): int = w.info.ngroups.get(t)
  pure def lastGroup(w: WorkflowState, t: int): Set[int] = grp(w, t, nGroups(w, t) - 1)
  pure def firstOf(w: WorkflowState, t: int): int = w.info.firstImpl.get(t)
  pure def lastOf(w: WorkflowState, t: int): int = w.info.lastImpl.get(t)
  pure def isSub(w: WorkflowState, t: int): bool = w.info.sub.contains(t)
  pure def current(w, t) = if (w.probe.get(t) == Set()) grp(w, t, w.pos.get(t)) else w.probe.get(t)
  // A task's CI result at its head: "none", "pass", "fail", "fail-noticed" (a failure that R7a told the owner of) or
  // "fail-returned" (a told failure for which the owner returned the task, `returnByOwner`); a write resets it.
  pure def currentCi(w, t, res) = w.ci.get(t) == res or (res == "fail" and w.ci.get(t) == "fail-noticed")
  pure def started(w, t) = Set(Run, Last, Merging).contains(w.phase.get(t))
  pure def openFix(w, t) = Set("wait", "run").contains(w.fix.get(t).st)
  pure def activeSteps(w) = w.info.steps.filter(s => w.sst.get(s) == Active)
  pure def tasksFixing(w) = w.info.tasks.filter(t => w.fix.get(t).st == "run")
  // R6: agent a does no step but those of `ignored`, and no fix.
  pure def freeExcept(w, a, ignored) = not(activeSteps(w).exists(s => agent(w, s) == a and not(ignored.contains(s)))) and
    not(tasksFixing(w).exists(t => agent(w, firstOf(w, t)) == a))
  pure def addIf(c, value) = if (c) Set(value) else Set()
  pure def recipients(w, j) = w.info.downstream.get(j).filter(t => started(w, t))
  // A commit's id is its step times ten plus its run, 1 to MAX_RUNS: a step writes at most MAX_RUNS commits.
  pure val MAX_RUNS = 9
  pure def commitOf(s, n) = s * 10 + n
  pure def commitStep(c) = c / 10
  pure def behavior(w: WorkflowState, h: Head): Head = h.filter(c => roleOf(w, commitStep(c)) == Impl)
  pure def authored(w, a, h) = behavior(w, h.exclude(w.mainSet))
    .exists(c => agent(w, commitStep(c)) == a)
  pure def counted(w, j, h) = w.passes.filter(v => v.target == j and h.subseteq(v.rd)
    and not(authored(w, v.agent, v.rd)))
  pure def attestedAt(w, j, h) = w.info.attesters.get(j).subseteq(counted(w, j, h).map(v => v.step))
  // R24: an input's attested head is its own head, at which its attestation is current. The approved text reads each
  // input that a step attests (`tracked`, v-adopt-head); v37 reads the inputs that were not attested at the start.
  pure def earlySatisfied(w, t) = {
    val inputs = if (v40(w)) w.info.tracked.get(t) else w.early.get(t)
    inputs.forall(j => attestedAt(w, j, w.head.get(j)) and w.head.get(j).subseteq(w.head.get(t)))
  }
  pure def needsAllow(w, t) = w.info.needs.get(t).forall(j =>
    Set(Last, Merging, Done).contains(w.phase.get(j)) and
    (not(w.info.mergesBy.contains(j)) or w.phase.get(j) == Done or w.info.attestedBy.get(t).contains(j)))
  pure def parentAllows(w, t) = {
    val parent = w.info.parent.get(t)
    if (parent == -1) true else w.phase.get(parent) == Run
  }
  pure def inputHead(w, j) = {
    // R24: an attesting-only prerequisite contributes its passed reads and pushes.
    if (w.info.implTasks.contains(j)) w.head.get(j)
    else stepsOf(w, j).filter(s => w.info.attesting.contains(s) and w.rep.get(s).ok)
      .map(s => w.rep.get(s).rd).flatten().union(w.head.get(j))
  }
  pure def lastAtHead(w, t) = isSub(w, t) or lastGroup(w, t).forall(s =>
    w.sst.get(s) == Reported and w.rep.get(s).ok and w.rep.get(s).rd == w.head.get(t))

  // Starting a group repins its base. Only that group and its successors are reset.
  pure def enter(w: WorkflowState, t: int, g: int): WorkflowState = {
    val suffix = stepsOf(w, t).filter(s => position(w, s) >= g)
    val ready = grp(w, t, g)
    w.with("phase", w.phase.set(t, if (g == nGroups(w, t)) Last else Run))
      .with("pos", w.pos.set(t, g)).with("base", w.base.set(t, w.head.get(t)))
      .with("sst", suffix.fold(w.sst, (m, s) => m.set(s, if (ready.contains(s)) Ready else Idle)))
      .with("rep", suffix.fold(w.rep, (m, s) => m.set(s, noRep)))
      .with("probe", w.probe.set(t, Set()))
  }
  pure def stopOne(w: WorkflowState, t: int, kind: str): WorkflowState = {
    val ss = stepsOf(w, t)
    w.with("phase", w.phase.set(t, Stopped)).with("probe", w.probe.set(t, Set()))
      .with("sst", ss.fold(w.sst, (m, s) => m.set(s, Idle)))
      .with("fix", w.fix.set(t, noFix)).with("waitOn", w.waitOn.set(t, Set()))
      .with("paused", w.paused.exclude(Set(t)))
      .with("notices", w.notices.union(Set((t, kind))))
  }

  // The moves of `moves` that run to quiescence in a reduced run: those not in REDUCE_OUTSIDE.
  pure def inScope(moves: Set[(str, Args)]): Set[(str, Args)] = moves.filter(m => not(REDUCE_OUTSIDE.contains(m._1)))
  // In a reduced run, an agent's, the environment's or the owner's act waits while Legion can make a move
  // outside REDUCE_OUTSIDE. Legion's own actions carry no such guard: `step` offers one in REDUCE_OUTSIDE
  // only then (`enabledWork`), and a test fires them in an order that `step` allows.
  pure def othersMayAct(w) = not(w.info.reduce) or inScope(legionMoves(w)) == Set()

  // R7, R8, R10, R24: start and pin the joined prerequisite head.
  pure def canStartTask(w, t) = w.phase.get(t) == Wait and
    rule(w, "part-parent", parentAllows(w, t)) and rule(w, "part-added", w.present.contains(t)) and
    rule(w, "start-needs", needsAllow(w, t))
  action startTask(t) = all {
    canStartTask(state, t),
    {
      val w = state
      val parent = w.info.parent.get(t)
      val inherited = if (parent == -1) Set() else w.startHead.get(parent)
      val inputs = w.info.tracked.get(t)
      // R24: the approved text starts from the head of each input at which each step that attests it has a current
      // pass; v37 skips an input under rework too.
      val certified = inputs.filter(j => attestedAt(w, j, w.head.get(j)) and (v40(w) or not(w.repairing.contains(j))))
      val extra = if (v40Rule(w, "v-adopt-head")) certified.map(j => w.head.get(j)).flatten() else Set()
      val h = w.info.needs.get(t).map(j => inputHead(w, j)).flatten()
        .union(w.mainSet).union(inherited).union(w.head.get(t)).union(extra)
      val early = w.info.upstream.get(t).filter(j => w.info.implTasks.contains(j) and not(certified.contains(j)))
      val sub = isSub(w, t)
      val seeded = w.with("head", w.head.set(t, h))
        .with("startHead", if (sub) w.startHead.set(t, h) else w.startHead)
        .with("early", w.early.set(t, early))
      val updated = if (sub) seeded.with("phase", w.phase.set(t, Run)) else enter(seeded, t, 0)
      recordStep(updated, "startTask", arg(t))
    }
  }

  // R6, R7a: acquisition uses the assigned session, including during fixes.
  pure def proposedAgent(w, s) = {
    val t = task(w, s)
    if (w.subst.get(s) == -1 and v40Rule(w, "v-substitute") and tgt(w, s) != Set() and
        authored(w, assigned(w, s), w.base.get(t))) w.info.freshAgent + s
    else agent(w, s)
  }
  // F-E: joined steps that share an agent run in turn; with that rule dropped in the approved text they run together,
  // and R6 still excludes other tasks' steps and fixes.
  pure def freeForStep(w, s, a) = freeExcept(w, a,
    if (v40(w) and rule(w, "v-serialize-joined", false)) current(w, task(w, s)).exclude(Set(s)) else Set())
  pure def canAcquire(w, s) = {
    val t = task(w, s)
    w.sst.get(s) == Ready and w.phase.get(t) == Run and not(w.paused.contains(t)) and
      rule(w, "agent-free", freeForStep(w, s, proposedAgent(w, s))) and
      rule(w, "fix-step-order", w.fix.get(t).st != "ended" and
        (not(openFix(w, t)) or roleOf(w, s) != Impl or w.probe.get(t).contains(s)))
  }
  action acquire(s) = all {
    canAcquire(state, s),
    {
      val w = state
      val a = proposedAgent(w, s)
      val replacing = a != agent(w, s)
      val updated = w.with("sst", w.sst.set(s, Active))
        .with("subst", if (replacing) w.subst.set(s, a) else w.subst)
      recordStep(updated, "acquire", arg(s))
    }
  }

  // The targets of step s that are not done yet: its pass records a verdict on each.
  pure def liveTargets(w, s) = tgt(w, s).filter(j => w.phase.get(j) != Done)
  // R7, R7a, R24, R26: report at the group's base plus this step's own push.
  pure def canPass(w: WorkflowState, s: int, pushes: bool): bool = {
    val t = task(w, s)
    val implementation = roleOf(w, s) == Impl
    val mayWrite = w.info.attesting.contains(s) and w.left.cleanups.get(s) > 0
    and {
      w.sst.get(s) == Active,
      if (implementation) pushes or w.probe.get(t).contains(s) else not(pushes) or mayWrite,
      not(pushes) or w.writes.get(s) < MAX_RUNS,
      not(v40(w)) or rule(w, "v-cleanup-readonly", not(pushes) or not(w.probeBack.get(t).readOnly.contains(s)) or
        not(w.probe.get(t).contains(s))),
      rule(w, "fix-only-push", not(pushes) or w.fix.get(t).st != "run"),
      rule(w, "own-pass", liveTargets(w, s) == Set() or not(authored(w, agent(w, s), w.base.get(t))))
    }
  }
  action doPass(s, pushes) = all {
    canPass(state, s, pushes),
    {
      val w = state
      val t = task(w, s)
      val written = addIf(pushes, commitOf(s, w.writes.get(s) + 1))
      val rd = w.base.get(t).union(written)
      val live = liveTargets(w, s)
      val verdicts: Set[Pass] = live.map(j => { step: s, target: j, rd: rd, agent: agent(w, s) })
      val cleanup = pushes and w.info.attesting.contains(s)
      val updated = w.with("sst", w.sst.set(s, Reported)).with("rep", w.rep.set(s, noRep.with("ok", true).with("rd", rd)))
        .with("head", w.head.setBy(t, h => h.union(written)))
        .with("writes", if (pushes) w.writes.setBy(s, n => n + 1) else w.writes)
        .with("passes", w.passes.filter(v => v.step != s or not(live.contains(v.target))).union(verdicts))
        .with("left", if (cleanup) w.left.with("cleanups", w.left.cleanups.setBy(s, n => n - 1)) else w.left)
        // R24: a task stays under rework until it passes its last implementation step again.
        .with("repairing", if (v40(w) and s == lastOf(w, t)) w.repairing.exclude(Set(t)) else w.repairing)
      recordStep(updated, "pass", arg(s).with("push", pushes))
    }
  }
  action pass(s, pushes) = all { othersMayAct(state), doPass(s, pushes) }

  // R7, R24: ordinary failures name earlier groups; attestation failures name targets.
  pure def failureTargets(w, s) = tgt(w, s).powerset()
  pure def returnChoices(w, s) = w.info.positionsOf.get(task(w, s)).union(Set(-1))
  pure def canFail(w, s, failedTargets, ret) =
    w.sst.get(s) == Active and w.nfail.get(s) < w.info.bounds.k and
    rule(w, "return-destination", if (tgt(w, s) != Set())
      ret == -1 and failedTargets != Set() and failedTargets.subseteq(tgt(w, s))
    else failedTargets == Set() and (ret == -1 or (ret < position(w, s) and
      w.info.positionsOf.get(task(w, s)).contains(ret))))
  // R24: in v37 a failed attestation returns its task to its last implementation step, which can come after the
  // failed step (finding 1, README.md, "Findings"; R7 returns a task only to an earlier step). The approved text's rule
  // `v3-return-together` (R7, R24; finding 8) names the last implementation step at or before the failed step's
  // group, and nowhere (-1) where there is none (a red test first, plan `stale`); `settle` decides together the
  // returns that land on one task.
  pure def ownReturn(w, s) = {
    val t = task(w, s)
    if (v40Rule(w, "v3-return-together"))
      w.info.implOf.get(t).map(u => position(w, u)).filter(g => g <= position(w, s)).fold(-1, (a, g) => maxInt(a, g))
    else implPos(w, lastOf(w, t))
  }
  // `fail` is Quint's built-in test operator.
  action doReportFailure(s, failedTargets, ret) = all {
    canFail(state, s, failedTargets, ret),
    {
      val w = state
      val t = task(w, s)
      val late = if (v40Rule(w, "v-late-defect")) failedTargets.filter(j => w.phase.get(j) == Done) else Set()
      val failed = failedTargets.exclude(late)
      // Finding 1 and the approved text's rule v3-return-together: a failure of its own task that returns nothing
      // (`ownReturn`) lets the task go on to its next group (`ok`, as a late defect does). The step loses its pass, and
      // the failure stays in `failed`, so that the step runs again after the task's implementation (`staleStep`): a
      // later attestation must pass.
      val goesOn = failed.contains(t) and ownReturn(w, s) == -1
      // R7, R24, the approved text's rule fail-records-verdicts: a report records its verdict for each target that it
      // attests and that is not done, at the head that it read, as a pass does (`doPass`): a failure on each target
      // that it fails, which loses the step's pass, and a pass on each other one. So a report that fails only targets
      // that are done, which counts as a pass of its step, passes its other targets too.
      val records = v40Rule(w, "fail-records-verdicts")
      val live = liveTargets(w, s)
      val verdicts: Set[Pass] = if (not(records)) Set() else
        live.exclude(failed).map(j => { step: s, target: j, rd: w.base.get(t), agent: agent(w, s) })
      val judged = failed.union(if (records) live else Set())
      val updated = w.with("sst", w.sst.set(s, Reported))
        .with("rep", w.rep.set(s, { ok: goesOn or (late != Set() and failed == Set()), failed: failed, ret: ret,
          rd: w.base.get(t), toFix: false }))
        .with("nfail", w.nfail.setBy(s, n => n + 1))
        .with("passes", w.passes.filter(v => v.step != s or not(judged.contains(v.target))).union(verdicts))
        .with("defects", w.defects + late.size())
        .with("notices", w.notices.union(late.map(j => (j, "late-defect"))))
      recordStep(updated, "fail", arg(s).with("targets", failedTargets).with("ret", ret))
    }
  }
  action reportFailure(s, failedTargets, ret) = all { othersMayAct(state), doReportFailure(s, failedTargets, ret) }

  pure def implPos(w: WorkflowState, s: int): int = if (s == -1) -1 else position(w, s)
  pure def localReturn(w, s) = {
    val t = task(w, s)
    val r = w.rep.get(s)
    val first = implPos(w, firstOf(w, t))
    if (r.ok or r.toFix) -1
    else if (r.failed.contains(t)) ownReturn(w, s)
    else if (r.failed != Set()) -1
    else if (r.ret >= 0) r.ret
    else if (first < position(w, s)) first else -1
  }
  pure def earliest(gs) = gs.filter(g => g >= 0).fold(-1, (a, g) => if (a == -1) g else minInt(a, g))
  pure def failedIn(w, t) = current(w, t).filter(s => w.sst.get(s) == Reported and not(w.rep.get(s).ok))
  pure def externalFailures(w, t) = failedIn(w, t).map(s => w.rep.get(s).failed).flatten().exclude(Set(t))
  pure def reportedGroup(w, t) = current(w, t).forall(s => w.sst.get(s) == Reported)
  pure def defaultBarrier(w, t) = w.info.defaultShape.contains(t) and w.pos.get(t) == 2 and
    current(w, t).map(s => roleOf(w, s)) == Set(Tester, Review)
  // R24/R25: concurrently open attesting groups at the same head share a return.
  pure def reportBatch(w, t) = {
    val ts = w.info.tasks
    if (externalFailures(w, t) == Set()) Set(t) else ts.fold(Set(t), (seen, _) => {
      val bad = seen.map(u => externalFailures(w, u)).flatten()
      seen.union(ts.filter(u => w.phase.get(u) == Run and not(w.paused.contains(u)) and
        w.base.get(u) == w.base.get(t) and current(w, u).exists(s => tgt(w, s).intersect(bad) != Set())))
    })
  }
  // R10: the part that a sub-owner adds next to its parts `parts`, of the added parts `added`, where the tasks
  // `present` are present: the first that is not present yet, -1 for none.
  pure def nextPart(parts: Set[int], added: Set[int], present: Set[int]): int =
    earliest(parts.exclude(present).intersect(added))
  pure def resetTarget(w: WorkflowState, j: int, dest: int): WorkflowState = {
    // R7, R7a, the approved text's rule return-waits-fix: a return that lands on task j while a fix of j is open or
    // not acted on yet goes to the fix. Where the fix runs or waits at the step that the return names, the fix gets
    // the report (R7). A return to another step waits until the fix ended, and Legion acts on it with the fix
    // (`afterFix`, the first way, and a settle of a drained fix, `groupReturn`): the fix holds the earliest step that
    // the returns that wait send j to. The fix's own return, where it pushed or got a report, sends j to the step
    // after the fix, which comes first, so the returns share that rework (R24). j is under rework from now on (the
    // rule return-shares-rework), so that a later return shares it too. Without the rule, the return clears the fix.
    if (v40Rule(w, "return-waits-fix") and w.fix.get(j).st != "none")
      w.with("fix", w.fix.setBy(j, f => if (openFix(w, j) and dest == implPos(w, firstOf(w, j))) f.with("gotRep", true)
        else f.with("held", earliest(Set(f.held, dest)))))
        .with("repairing", w.repairing.union(Set(j)))
    else {
      // R7, R24, the approved text's rule v4-return-ends-replay (finding 9): a return that lands on task j while a
      // replay of its stale passes (`confirm`, j's `probe`) is open ends that replay. Each replayed step that has not
      // reported goes back to the report it had before the replay: `confirm` clears neither its `rep` nor its pass,
      // so once j has passed its last step again, `staleStep` takes the stale pass again and a replay runs the step
      // at the head that holds the rework. Without the rule, `enter` resets only the steps from `dest` on, so a
      // replayed step of an earlier group stays Ready outside j's group, and once j leaves Run no act starts it
      // (finding 9, README.md, "Findings"). The rule is here and not in `enter`, which `rejoin` and `afterFix` call
      // too: here its callers are a settle that returns j, whose failed report pays in `measure` for the replay it
      // ends, GitHub's refusal of a merge, which finds no replay open (a replay puts its task in Run), and the
      // owner's return (`returnByOwner`). The approved text's rule replay-ended-notice (R24): Legion tells the agent
      // of each step whose run it ends that the run ended and why, a notice of j's (`replay-ended`).
      val replayed = w.probe.get(j).filter(s => w.sst.get(s) != Reported)
      val ended = if (v40Rule(w, "v4-return-ends-replay"))
        w.with("sst", replayed.fold(w.sst, (m, s) => m.set(s, Reported)))
          .with("notices", w.notices.union(addIf(replayed != Set() and v40Rule(w, "replay-ended-notice"),
            (j, "replay-ended"))))
        else w
      val clean = ended.with("waitOn", w.waitOn.set(j, Set())).with("paused", w.paused.exclude(Set(j)))
        .with("fix", w.fix.set(j, noFix)).with("repairing", w.repairing.union(Set(j)))
      if (isSub(w, j)) {
        val part = nextPart(w.info.parts.get(j), w.info.added, w.present)
        // R10, R14, the approved text's rule add-wait-cycle: Legion reads the waits at each part that a sub-owner adds,
        // and refuses a part that makes a cycle of waits with the tasks present (`refusedAdds`). The plan stays as it
        // was: R10 names no report of a refused part, and R16 answers a refused version to the one who gave it, so
        // Legion tells the sub-owner (`part-refused`), and the return finds no part to add: j stops, as where its
        // sub-owner has no part left to add, and its owner is told.
        val refused = part != -1 and v40Rule(w, "add-wait-cycle") and w.info.refusedAdds.contains((w.present, j))
        if (part == -1) stopOne(clean, j, "no-return")
        else if (refused) stopOne(clean.with("notices", clean.notices.union(Set((j, "part-refused")))), j, "no-return")
        else clean.with("phase", clean.phase.set(j, Run))
          .with("present", clean.present.union(w.info.addBranch.get(part)))
      } else if (dest == -1) stopOne(clean, j, "no-return")
      else enter(clean, j, dest)
    }
  }
  pure def tellFailure(w: WorkflowState, j: int): WorkflowState = {
    val told = addIf(recipients(w, j) != Set(), (j, "attestation-failed"))
    w.with("notices", w.notices.union(told)).with("announce", w.announce.union(Set(j)))
  }
  pure def currentOrEarlierAttester(w, u, j) =
    stepsOf(w, u).exists(s => tgt(w, s).contains(j) and position(w, s) <= w.pos.get(u))
  pure def scheduleRechecks(before: WorkflowState, after: WorkflowState, returned: Set[int]): WorkflowState = {
    after.with("waitOn", before.info.tasks.fold(after.waitOn, (m, u) => {
      val affected = returned.filter(j => j != u and currentOrEarlierAttester(before, u, j))
      if (started(after, u)) m.setBy(u, js => js.union(affected)) else m
    }))
  }
  pure def acceptableSettlement(w, t) = {
    val failed = failedIn(w, t)
    val first = implPos(w, firstOf(w, t))
    w.fix.get(t).st != "ended" and (not(openFix(w, t)) or failed == Set() or
      (first >= 0 and failed.forall(s => localReturn(w, s) == first))) and
      rule(w, "default-common-head", not(defaultBarrier(w, t)) or failed != Set() or
        w.probe.get(t) != Set() or current(w, t).forall(s => w.rep.get(s).rd == w.head.get(t)))
  }

  // R25: every group of t's batch reported, and each may settle.
  pure def batchSettles(w, t) = {
    val batch = reportBatch(w, t)
    rule(w, "group-reported", batch.forall(u => reportedGroup(w, u))) and batch.forall(u => acceptableSettlement(w, u))
  }
  // R7, R7a, R24, R25: act on all reports once, at the group barrier.
  pure def canSettle(w, t) = w.phase.get(t) == Run and not(isSub(w, t)) and
    not(w.paused.contains(t)) and (not(openFix(w, t)) or not(w.fix.get(t).gotRep)) and batchSettles(w, t)
  // R7, R24, rerun-failure-goes-on: a failed replay with no earlier implementation step counts as a return to
  // the step after the replay's group. The report goes with it; the failed step runs again after the last step
  // passed again (`staleStep`). -1 where no replay failure advances the task.
  pure def replayOnward(before: WorkflowState, t: int): int =
    if (before.probe.get(t) != Set() and v40Rule(before, "rerun-failure-goes-on") and
        current(before, t).exists(s => before.rep.get(s).failed.contains(t))) before.pos.get(t) + 1
    else -1
  // The destination of t's own group: `settleGroup` applies it and `settle` combines it with external returns.
  // Failed reports and drained fixes keep priority. Only when none names a step, no unhandled failure remains
  // and no external return pauses t does a failed replay advance it (`replayOnward`). -1 for no destination,
  // including a group whose failures an open fix takes.
  pure def groupReturn(before: WorkflowState, t: int, returned: Set[int]): int = {
    val failed = failedIn(before, t).filter(s => not(before.rep.get(s).toFix))
    val f = before.fix.get(t)
    val resume = implPos(before, firstOf(before, t)) + 1
    val drained = f.st == "drain"
    val named = earliest(failed.map(s => localReturn(before, s)).union(addIf(drained and (f.pushed or f.gotRep), resume))
      .union(addIf(drained, f.held)))
    if (failed != Set() and openFix(before, t)) -1
    else if (named >= 0 or failed != Set() or externalFailures(before, t).intersect(returned) != Set()) named
    else replayOnward(before, t)
  }
  // R7a, R24, the approved text's rule return-shares-rework: each return of task t, to step `dest`, marks t as under
  // rework until it passes its last implementation step again, so that a later return shares it: a return by a
  // settle of its own group, by a step of another task (`resetTarget`), and a fix's first or second way, each of which
  // counts as one return (`afterFix`). A return to a step after the last implementation step, or of a task with
  // none, marks nothing: the task does not pass that step again.
  pure def rework(w: WorkflowState, t: int, dest: int): WorkflowState =
    if (v40Rule(w, "return-shares-rework") and dest >= 0 and dest <= implPos(w, lastOf(w, t)))
      w.with("repairing", w.repairing.union(Set(t))) else w
  pure def settleGroup(before: WorkflowState, after: WorkflowState, t: int, returned: Set[int]): WorkflowState = {
    val failed = failedIn(before, t).filter(s => not(before.rep.get(s).toFix))
    val f = before.fix.get(t)
    val drained = f.st == "drain"
    val dest = groupReturn(before, t, returned)
    val cleared = if (drained) after.with("fix", after.fix.set(t, noFix)) else after
    val unhandled = failed.exists(s => {
      val r = before.rep.get(s)
      localReturn(before, s) == -1 and (r.failed == Set() or r.failed.contains(t))
    })
    val waiting = externalFailures(before, t).intersect(returned)
    if (failed != Set() and openFix(before, t)) {
      after.with("fix", after.fix.setBy(t, f => f.with("gotRep", true)))
        .with("rep", failed.fold(after.rep, (m, s) => m.setBy(s, r => r.with("toFix", true))))
    } else if (dest >= 0) {
      val rewound = rework(enter(cleared, t, dest), t, dest)
      if (failed.exists(s => before.rep.get(s).failed.contains(t)))
        tellFailure(rewound.with("repairing", rewound.repairing.union(Set(t))), t)
      else rewound
    } else if (unhandled or (failed != Set() and waiting == Set())) stopOne(cleared, t, "no-return")
    else if (waiting != Set()) cleared.with("paused", cleared.paused.union(Set(t)))
      .with("waitOn", cleared.waitOn.setBy(t, js => js.union(waiting))).with("probe", cleared.probe.set(t, Set()))
    else if (before.probe.get(t) != Set()) {
      // No return from this replay: restore where it found t. With rerun-failure-goes-on dropped, a failed replay
      // comes here too, and the same step can run again at the same head.
      val back = before.probeBack.get(t)
      cleared.with("phase", cleared.phase.set(t, back.phase)).with("pos", cleared.pos.set(t, back.pos))
        .with("base", cleared.base.set(t, back.base)).with("probe", cleared.probe.set(t, Set()))
    } else {
      val updated = enter(cleared, t, before.pos.get(t) + 1)
      if (current(before, t).contains(lastOf(before, t)))
        updated.with("repairing", updated.repairing.exclude(Set(t))) else updated
    }
  }
  action settle(t) = all {
    canSettle(state, t),
    {
      val w = state
      val batch = reportBatch(w, t)
      val bad = batch.map(u => externalFailures(w, u)).flatten()
      val returned = bad.filter(j => w.phase.get(j) != Wait and w.phase.get(j) != Stopped and
        rule(w, "preserve-done", w.phase.get(j) != Done))
      val advanced = batch.fold(w, (x, u) => settleGroup(w, x, u, returned))
      val reset = returned.fold(advanced, (x, j) => {
        val first = firstOf(w, j)
        // R7, R24, v3-return-together: combine this external return with the destination that j's own group
        // applied above, including a failed replay's next step. No step has run there yet. Reset the whole suffix
        // from the earliest destination, so that none is Ready before its earlier steps pass again.
        val own = if (v40Rule(w, "v3-return-together") and batch.contains(j)) groupReturn(w, j, returned) else -1
        // An already queued return shares its rework; a fix at the destination gets the report.
        val updated = if (w.repairing.contains(j)) x
          else if (first >= 0 and first == lastOf(w, j) and openFix(w, j))
            x.with("fix", x.fix.setBy(j, f => f.with("gotRep", true)))
              .with("repairing", x.repairing.union(Set(j)))
          else resetTarget(x, j, earliest(Set(implPos(w, lastOf(w, j)), own)))
        tellFailure(updated, j)
      })
      val updated = scheduleRechecks(w, reset, returned)
      val joined = batch.exists(u => current(w, u).size() > 1 and failedIn(w, u) != Set() and
        (updated.phase.get(u) != Run or updated.pos.get(u) != w.pos.get(u) or updated.paused.contains(u) or
          updated.fix.get(u).gotRep))
      recordStep(updated.with("joinedReturn", joined), "settle", arg(t))
    }
  }

  pure def rejoinGroup(w, t) = earliest(stepsOf(w, t)
    .filter(s => tgt(w, s).intersect(w.waitOn.get(t)) != Set()).map(s => position(w, s)))
  // R24: a failed attestation waits for the returned work before replay.
  pure def canRejoin(w, t) = started(w, t) and w.waitOn.get(t) != Set() and
    w.fix.get(t).st == "none" and
    (w.paused.contains(t) or w.phase.get(t) != Run or current(w, t).forall(s => w.sst.get(s) == Ready)) and
    rule(w, "rejoin-repaired", w.waitOn.get(t).forall(j => not(w.repairing.contains(j))))
  action rejoin(t) = all {
    canRejoin(state, t),
    {
      val w = state
      val h = w.head.get(t).union(w.waitOn.get(t).map(j => w.head.get(j)).flatten())
      val dest = minInt(w.pos.get(t), rejoinGroup(w, t))
      val updated = w.with("head", w.head.set(t, h))
        .with("paused", w.paused.exclude(Set(t))).with("waitOn", w.waitOn.set(t, Set()))
      recordStep(enter(updated, t, dest), "rejoin", arg(t))
    }
  }

  // A step that reads its task's own head: a step of the last group, or an attester of the default steps
  // (`barrier`: whether task t is at their barrier, `defaultBarrier`, read once for all of t's steps).
  pure def readsOwnHead(w, t, s, barrier) = position(w, s) == nGroups(w, t) - 1 or
    (barrier and w.info.attesting.contains(s))
  // The steps that hold a stale pass: a recorded pass on a target not done yet, at a read that does not hold
  // the target's head. Each caller of `staleStep` reads it once for the state and passes it down.
  pure def stepsWithStalePass(w: WorkflowState): Set[int] = w.passes
    .filter(v => w.phase.get(v.target) != Done and not(w.head.get(v.target).subseteq(v.rd))).map(v => v.step)
  // F-A (fixes.go stale/confirmations): a reported step s of task t that must run again: its pass is stale, or its
  // failure returned t to a later implementation step whose repair is done (v37's return, finding 1), or returned
  // nothing, before t's implementation steps (v3-return-together). A replayed step that a return sent back to its
  // report (v4-return-ends-replay, `resetTarget`) is one with a stale pass. `withStalePass` is
  // `stepsWithStalePass(w)` and `barrier` is `defaultBarrier(w, t)`.
  pure def staleStep(w, t, s, withStalePass, barrier) = {
    val r = w.rep.get(s)
    // model.go fixed: after an own return, an earlier attester rereads the repair. A failure that returned nothing
    // keeps t in `failed` and is `ok` (`doReportFailure`); in v37 an `ok` report fails nothing.
    val returnedEarlier = r.failed.contains(t) and
      position(w, s) < implPos(w, lastOf(w, t)) and not(w.repairing.contains(t))
    w.sst.get(s) == Reported and (returnedEarlier or (r.ok and (
      (readsOwnHead(w, t, s, barrier) and not(w.head.get(t).subseteq(r.rd))) or withStalePass.contains(s)
    )))
  }
  // F-A: replay only the affected step slots.
  pure def staleSteps(w, t) = {
    val withStalePass = stepsWithStalePass(w)
    val barrier = defaultBarrier(w, t)
    stepsOf(w, t).filter(s => staleStep(w, t, s, withStalePass, barrier))
  }
  pure def confirmGroups(w, t) = staleSteps(w, t).map(s => position(w, s))
  // Every condition of `confirm` but its group.
  pure def confirmReady(w, t) = v40Rule(w, "v-confirm-stale") and
    w.probe.get(t) == Set() and w.waitOn.get(t) == Set() and w.fix.get(t).st == "none" and
    (Set(Last, Merging).contains(w.phase.get(t)) or (
      w.phase.get(t) == Run and defaultBarrier(w, t) and reportedGroup(w, t) and failedIn(w, t) == Set()
    ))
  pure def canConfirm(w, t, g) = confirmReady(w, t) and confirmGroups(w, t).contains(g)
  action confirm(t, g) = all {
    canConfirm(state, t, g),
    {
      val w = state
      val selected = staleSteps(w, t).intersect(grp(w, t, g))
      val live = selected.map(s => tgt(w, s)).flatten().filter(j => w.phase.get(j) != Done)
      val h = live.map(j => w.head.get(j)).flatten().union(w.head.get(t))
      val readOnly = selected.filter(s => behavior(w, h.exclude(w.rep.get(s).rd)) == Set())
      val back = { phase: w.phase.get(t), pos: w.pos.get(t), base: w.base.get(t), readOnly: readOnly }
      val updated = w.with("head", w.head.set(t, h)).with("base", w.base.set(t, h))
        .with("phase", w.phase.set(t, Run)).with("pos", w.pos.set(t, g))
        .with("probe", w.probe.set(t, selected)).with("probeBack", w.probeBack.set(t, back))
        .with("sst", selected.fold(w.sst, (m, s) => m.set(s, Ready)))
      recordStep(updated, "confirm", arg(t).with("ret", g))
    }
  }

  // R24: the approved text tells every newly attested head (v-notify-head); in v37 only a repeat attestation triggers
  // an offer.
  pure def canTellAttested(w, j) = not(w.closed) and (
    if (v40Rule(w, "v-notify-head")) w.toTell.get(j).known
    else w.announce.contains(j) and not(w.repairing.contains(j)) and attestedAt(w, j, w.head.get(j))
  )
  action tellAttested(j) = all {
    canTellAttested(state, j),
    {
      val w = state
      val at = if (v40Rule(w, "v-notify-head")) w.toTell.get(j).head else w.head.get(j)
      val updated = w.with("offers", recipients(w, j).fold(w.offers, (m, u) => m.setBy(u, h => h.union(at))))
        .with("announce", w.announce.exclude(Set(j)))
        .with("sent", if (v40Rule(w, "v-notify-head")) w.sent.setBy(j, prev =>
          { known: true, head: prev.head.union(at) }) else w.sent)
        .with("toTell", w.toTell.set(j, noOffer))
      recordStep(updated, "tellAttested", arg(j))
    }
  }

  // R24: taking an offer is the agent's choice; it does not repin a running group.
  pure def canTakeHead(w, u) = rule(w, "take-offer", started(w, u) and w.offers.get(u) != Set())
  action doTakeHead(u) = all {
    canTakeHead(state, u),
    recordStep(state.with("head", state.head.setBy(u, h => h.union(state.offers.get(u))))
      .with("offers", state.offers.set(u, Set())), "takeHead", arg(u))
  }
  action takeHead(u) = all { othersMayAct(state), doTakeHead(u) }

  pure def targetsDone(w, t) = w.info.attestedBy.get(t).exclude(Set(t)).forall(j => w.phase.get(j) == Done)
  pure def finishChecks(w, t) = mergerStarts(w, t) and
    (if (v40(w)) rule(w, "v-adopt-head", earlySatisfied(w, t)) else earlySatisfied(w, t)) and
    (not(v40(w)) or rule(w, "v-confirm-stale", staleSteps(w, t) == Set())) and
    (not(v40(w)) or rule(w, "v-targets-done", targetsDone(w, t))) and
    rule(w, "no-open-fix", w.fix.get(t).st == "none") and rule(w, "current-ci", currentCi(w, t, "pass"))

  // R7, R12, R13, R24: the finished branch either is Done or starts merge and retro. The approved text's rule
  // merger-at-attested (R13): the last step of a task that merges by itself starts the merger and the retro once each
  // step that attests the task has a current pass at its head, and the merge waits for the finish (`canMerge`). Without
  // the rule, and for a task that merges with another, the move waits for the finish.
  pure def mergerStarts(w, t) = rule(w, "last-at-head", lastAtHead(w, t)) and
    rule(w, "all-attesters", attestedAt(w, t, w.head.get(t)))
  pure def canLastDone(w, t) = w.phase.get(t) == Last and w.waitOn.get(t) == Set() and
    (if (v40Rule(w, "merger-at-attested") and rule(w, "separate-merge", w.info.mergesBy.contains(t))) mergerStarts(w, t)
    else finishChecks(w, t))
  action lastDone(t) = all {
    canLastDone(state, t),
    {
      val w = state
      val merging = rule(w, "separate-merge", w.info.mergesBy.contains(t))
      // Finding 2 (README.md, "Findings") and the approved text's rule v2-retro-once (R13): a task's retro starts once,
      // so a later pass of its last step, after GitHub refused its merge, starts the merger alone.
      val retro = merging and not(rule(w, "merge-retro", false)) and
        (not(v40(w)) or rule(w, "v2-retro-once", w.retros.get(t) == 0))
      val updated = w.with("phase", w.phase.set(t, if (merging) Merging else Done))
        .with("retros", if (retro) w.retros.setBy(t, n => n + 1) else w.retros)
      recordStep(updated, "lastDone", arg(t))
    }
  }

  // R7, R12, R13: merge the checked branch, after its prerequisites are Done.
  pure def canMerge(w, t) = w.phase.get(t) == Merging and w.waitOn.get(t) == Set() and
    rule(w, "merge-needs", w.info.needs.get(t).forall(j => w.phase.get(j) == Done)) and finishChecks(w, t)
  action doMerge(t) = all {
    canMerge(state, t),
    recordStep(state.with("phase", state.phase.set(t, Done)).with("merges", state.merges.setBy(t, n => n + 1))
      .with("mainSet", state.mainSet.union(state.head.get(t))), "merge", arg(t))
  }
  action merge(t) = all { othersMayAct(state), doMerge(t) }

  // R13: a refusal by GitHub is not a defect reported by the retro.
  pure def canRefuseMerge(w, t) = w.phase.get(t) == Merging and w.left.mergeRefusals.get(t) > 0
  action doRefuseMerge(t) = all {
    canRefuseMerge(state, t),
    {
      val w = state
      val dest = implPos(w, firstOf(w, t))
      val budget = w.left.with("mergeRefusals", w.left.mergeRefusals.setBy(t, n => n - 1))
      val updated = resetTarget(w.with("left", budget), t, dest)
      recordStep(updated, "refuseMerge", arg(t))
    }
  }
  action refuseMerge(t) = all { othersMayAct(state), doRefuseMerge(t) }

  // R10: the sub-owner reports the union of the parts' work.
  pure def canSubReport(w, t) = actionOn(w, "action-subReport") and isSub(w, t) and w.phase.get(t) == Run and
    rule(w, "parts-done", w.info.parts.get(t).intersect(w.present).forall(u => w.phase.get(u) == Done))
  action doSubReport(t) = all {
    canSubReport(state, t),
    {
      val w = state
      val h = w.info.parts.get(t).intersect(w.present).map(u => w.head.get(u)).flatten().union(w.head.get(t))
      recordStep(w.with("head", w.head.set(t, h)).with("phase", w.phase.set(t, Last))
        .with("repairing", w.repairing.exclude(Set(t))), "subReport", arg(t))
    }
  }
  action subReport(t) = all { othersMayAct(state), doSubReport(t) }

  // R7, R7a: one environment result per head, except for the no-commit fix retry.
  pure def canCiReport(w, t, res) = started(w, t) and
    w.ci.get(t) == "none" and (res == "pass" or (res == "fail" and w.left.ciFails.get(t) > 0))
  action doCiReport(t, res) = all {
    canCiReport(state, t, res),
    {
      val w = state
      val updated = w.with("ci", w.ci.set(t, res))
        .with("left", if (res == "fail") w.left.with("ciFails", w.left.ciFails.setBy(t, n => n - 1)) else w.left)
      recordStep(updated, "ciReport", arg(t))
    }
  }
  action ciReport(t, res) = all { othersMayAct(state), doCiReport(t, res) }

  pure def pendingStep(w, s) = Set(Ready, Active).contains(w.sst.get(s))
  pure def fixEligible(w, t) = {
    val first = firstOf(w, t)
    if (first == -1) false else
      w.probe.get(t) == Set() and Set(Run, Last).contains(w.phase.get(t)) and
        (w.phase.get(t) == Last or stepsOf(w, t).exists(s => position(w, s) > position(w, first) and pendingStep(w, s)) or
          (w.pos.get(t) == nGroups(w, t) - 1 and reportedGroup(w, t) and failedIn(w, t) == Set())) and
        not(w.info.implOf.get(t).exists(s => pendingStep(w, s)))
  }
  // R6, R7a: reserve this failing check/head and tell the implementation agent.
  pure def canStartFix(w, t) = {
    val first = firstOf(w, t)
    if (first == -1) false else currentCi(w, t, "fail") and
      w.fix.get(t).st == "none" and w.writes.get(first) < MAX_RUNS and
      rule(w, "fix-eligible", fixEligible(w, t)) and rule(w, "fix-once", not(w.fixedAt.contains(t)))
  }
  action startFix(t) = all {
    canStartFix(state, t),
    {
      val w = state
      val at = w.head.get(t)
      recordStep(w.with("fix", w.fix.set(t, noFix.with("st", "wait").with("from", at)))
        .with("fixedAt", w.fixedAt.union(Set(t)))
        .with("notices", w.notices.union(Set((t, "told")))), "startFix", arg(t))
    }
  }

  // R6, R7a: a waiting fix uses the session of the first implementation step.
  pure def canRunFix(w, t) = w.fix.get(t).st == "wait" and
    rule(w, "agent-free", freeExcept(w, agent(w, firstOf(w, t)), Set()))
  action runFix(t) = all {
    canRunFix(state, t),
    recordStep(state.with("fix", state.fix.setBy(t, f => f.with("st", "run"))), "runFix", arg(t))
  }

  // R7a: a fix may write or ask CI to run once more with no write.
  pure def canEndFix(w, t, pushes) = w.fix.get(t).st == "run" and
    (not(pushes) or w.writes.get(firstOf(w, t)) < MAX_RUNS)
  action doEndFix(t, pushes) = all {
    canEndFix(state, t, pushes),
    {
      val w = state
      val first = firstOf(w, t)
      val written = addIf(pushes, commitOf(first, w.writes.get(first) + 1))
      val updated = w.with("fix", w.fix.setBy(t, f => f.with("st", "ended").with("pushed", pushes)))
        .with("head", w.head.setBy(t, h => h.union(written)))
        .with("writes", if (pushes) w.writes.setBy(first, n => n + 1) else w.writes)
        .with("ci", if (pushes) w.ci else w.ci.set(t, "none"))
      recordStep(updated, "endFix", arg(t).with("push", pushes))
    }
  }
  action endFix(t, pushes) = all { othersMayAct(state), doEndFix(t, pushes) }

  // R7a: drain active steps, then apply the first applicable return rule. A return that waits for the fix (the rule
  // return-waits-fix, `held`) is one of the first way's returns, and each act of the first or the second way is a
  // return of the task (the rule return-shares-rework, `rework`).
  pure def canAfterFix(w, t) = w.fix.get(t).st == "ended" and
    rule(w, "fix-drained", not(activeSteps(w).exists(s => task(w, s) == t)))
  action afterFix(t) = all {
    canAfterFix(state, t),
    {
      val w = state
      val f = w.fix.get(t)
      val first = firstOf(w, t)
      val after = implPos(w, first) + 1
      val failures = failedIn(w, t).filter(s => not(w.rep.get(s).toFix))
      val locals = failures.map(s => localReturn(w, s))
      val dest = earliest(locals.union(addIf(f.pushed or f.gotRep, after)).union(Set(f.held)))
      val cannotReturn = failures.exists(s => localReturn(w, s) < 0 and w.rep.get(s).failed == Set())
      val fixRead = f.from.union(addIf(f.pushed, commitOf(first, w.writes.get(first))))
      val resumed = w.with("fix", w.fix.set(t, noFix))
        .with("repairing", if (first == lastOf(w, t)) w.repairing.exclude(Set(t)) else w.repairing)
      val cleared = if (f.pushed or f.gotRep) resumed
        .with("rep", resumed.rep.set(first, noRep.with("ok", true).with("rd", fixRead))) else resumed
      val fixReturn = if (dest >= 0) rework(enter(cleared, t, dest), t, dest) else cleared
      val ownFailed = failures.exists(s => w.rep.get(s).failed.contains(t))
      val updated = if (cannotReturn and reportedGroup(w, t)) stopOne(cleared, t, "no-return")
        // External failures or incomplete groups still reach their report barrier.
        else if (externalFailures(w, t) != Set() or (failures != Set() and not(reportedGroup(w, t))))
          cleared.with("fix", w.fix.set(t, f.with("st", "drain")))
        else if (ownFailed) tellFailure(fixReturn.with("repairing", fixReturn.repairing.union(Set(t))), t)
        else fixReturn
      recordStep(updated, "afterFix", arg(t))
    }
  }

  // R7a: when no fix can start, tell the owner at most once per failing head.
  pure def canCiNotice(w, t) = started(w, t) and currentCi(w, t, "fail") and
    not(openFix(w, t)) and not(canStartFix(w, t)) and
    rule(w, "ci-notice-once", w.ci.get(t) != "fail-noticed")
  action ciNotice(t) = all {
    canCiNotice(state, t),
    {
      val w = state
      val told = w.with("notices", w.notices.union(Set((t, "told")))).with("ci", w.ci.set(t, "fail-noticed"))
      // Finding 6 (README.md, "Findings") and the approved text's rule v2-ci-stop (R7a): before the retro and the merge
      // (`atMerge`), where no fix can start because the task has no implementation step, no step can make the CI pass
      // it waits for, so Legion stops the task and tells its owner. During the retro and the merge the merger decides
      // (R13): GitHub's refusal and the merger's return (`refuseMerge`), and the owner's acts (`rerunCi`).
      val stops = v40Rule(w, "v2-ci-stop") and firstOf(w, t) == -1 and not(atMerge(w, t))
      recordStep(if (stops) stopOne(told, t, "no-return") else told, "ciNotice", arg(t))
    }
  }
  // Whether task t is at its merge: in Merging, or in a replay of a stale pass that the task's merge waits for.
  pure def atMerge(w, t) = w.phase.get(t) == Merging or
    (w.probe.get(t) != Set() and w.probeBack.get(t).phase == Merging)

  // R7a, R2, the decision of the root's architect (dispatch://INFRA-6542/comment/6c23f196-ba13-4712-8dfa-e57b02328147):
  // in the approved text, after R7a's notice of a failed check that no fix takes (`fail-noticed`), the told owner of
  // the task acts, as a fair agent: it runs that job again at the same head, or it returns the task to the last
  // implementation step it has reached. DROP = "action-owner-ci" takes both acts out. v37 keeps finding 6's wait.
  pure def ownerMayAct(w, t) = v40(w) and actionOn(w, "action-owner-ci") and started(w, t) and
    w.ci.get(t) == "fail-noticed" and w.fix.get(t).st == "none"
  // A new run of the job at the same head: a new CI result there, which counts against the CI failures of the run's
  // bounds as every CI result does.
  pure def canRerunCi(w, t, res) = ownerMayAct(w, t) and (res == "pass" or (res == "fail" and w.left.ciFails.get(t) > 0))
  action doRerunCi(t, res) = all {
    canRerunCi(state, t, res),
    {
      val w = state
      val updated = w.with("ci", w.ci.set(t, res))
        .with("left", if (res == "fail") w.left.with("ciFails", w.left.ciFails.setBy(t, n => n - 1)) else w.left)
      recordStep(updated, "rerunCi", arg(t).with("res", res))
    }
  }
  action rerunCi(t, res) = all { othersMayAct(state), doRerunCi(t, res) }
  // A return goes back, not forward: the last implementation step at or before the task's current position, as R24
  // returns a task for a failure of its own step. Until the task has reached an implementation step, this act is not
  // offered; the owner's new run of the job stays offered. The return counts once and shares any rework under way
  // (R7, R24). The owner has acted on this failure (`fail-returned`), until the task's head changes.
  pure def ownerReturn(w, t) = w.info.implOf.get(t).map(s => position(w, s))
    .filter(g => g <= w.pos.get(t)).fold(-1, (a, g) => maxInt(a, g))
  pure def canReturnByOwner(w, t) = ownerMayAct(w, t) and ownerReturn(w, t) != -1
  action doReturnByOwner(t) = all {
    canReturnByOwner(state, t),
    {
      val w = state
      val acted = w.with("ci", w.ci.set(t, "fail-returned"))
      val updated = if (w.repairing.contains(t)) acted else resetTarget(acted, t, ownerReturn(w, t))
      recordStep(updated, "returnByOwner", arg(t))
    }
  }
  action returnByOwner(t) = all { othersMayAct(state), doReturnByOwner(t) }

  // R16: stop a task and end its unfinished descendants' work without changing sessions.
  pure def canStop(w, t) = w.left.stops > 0 and w.present.contains(t) and
    w.phase.get(t) != Stopped and rule(w, "preserve-done", w.phase.get(t) != Done)
  action doStop(t) = all {
    canStop(state, t),
    {
      val w = state
      val affected = w.info.subtree.get(t).intersect(w.present).filter(u => u == t or w.phase.get(u) != Done)
      val updated = affected.fold(w, (x, u) => stopOne(x, u, "stopped"))
        .with("left", w.left.with("stops", w.left.stops - 1))
      recordStep(updated, "stop", arg(t))
    }
  }
  action stop(t) = all { othersMayAct(state), doStop(t) }

  // R14/R16: proposals edit the actual accepted plan and its presence, using one extra reserved slot. Candidates
  // must retain the parent of every retained descendant, including dormant R10 parts. A surviving task's dangling
  // needs or attests is refused at delivery, not silently trimmed. Text-only versions have no representation here.
  pure def canProposeVersion(w: WorkflowState): bool = {
    if (not(v40(w)) or w.left.versions == 0 or w.versions.length() <= 1) false
    else {
      val p = w.versions[1]
      val ts = taskIds(p.plan)
      w.present.exists(t => w.phase.get(t) != Wait) and versionShape(w.slots[0], p.plan) and
        p.present.subseteq(ts) and initialTasks(p.plan).subseteq(p.present) and
        w.present.intersect(ts).subseteq(p.present) and ts.exclude(taskIds(w.versions[0].plan)).subseteq(p.present)
    }
  }
  // A task's definition includes its steps, not only its task record. Compare both step membership and the
  // complete StepDef values so a newly reserved step, a removed step or a changed definition is authorized as
  // a change of that step's task. The same semantic diff observes actual accepted transitions in the monitors.
  pure def changedTasks(before: Plan, after: Plan): Set[int] = taskIds(before).filter(t => {
    if (not(taskIds(after).contains(t))) true
    else if (before.tasks.get(t) != after.tasks.get(t)) true
    else {
      val oldSteps = taskSteps(before, t)
      val newSteps = taskSteps(after, t)
      if (oldSteps != newSteps) true else oldSteps.exists(s => before.steps.get(s) != after.steps.get(s))
    }
  })
  pure def referencesPresent(p: Plan): bool = taskIds(p).forall(t => {
    val d = p.tasks.get(t)
    d.needs.subseteq(taskIds(p)) and (not(d.hasAttests) or d.attests.subseteq(taskIds(p))) and
      (if (d.parent == -1) true else if (not(taskIds(p).contains(d.parent))) false else p.tasks.get(d.parent).sub)
  })
  pure def parentsPresent(p: Plan, present: Set[int]): bool =
    present.forall(t => p.tasks.get(t).parent == -1 or present.contains(p.tasks.get(t).parent))
  pure def versionRefusals(w: WorkflowState): Set[str] = {
    val before = w.versions[0].plan
    val proposal = w.versions[1]
    val after = proposal.plan
    val changed = changedTasks(before, after)
    val additions = taskIds(after).exclude(taskIds(before)).union(proposal.present.exclude(w.present))
    val editable = changed.forall(t => Set(Wait, Stopped).contains(w.phase.get(t)))
    val owned = changed.forall(t => owner(before, t) == proposal.owner) and
      additions.forall(t => owner(w.slots[0], t) == proposal.owner)
    val doneTarget = stepIds(after).exists(s => {
      val previous = if (stepIds(before).contains(s)) targets(before, s) else Set()
      targets(after, s).exclude(previous).exists(t => w.phase.get(t) == Done)
    })
    val cycleFault = rule(w, "version-wait-cycle", false) or
      (taskIds(after).exclude(taskIds(before)) != Set() and rule(w, "version-add-wait-cycle", false))
    refusalsAt(after, w.info.text, proposal.present).exclude(if (cycleFault) Set("wait-cycle") else Set())
      .union(addIf(not(rule(w, "version-task-editable", editable)), "version-task"))
      .union(addIf(not(rule(w, "version-task-owner", owned)), "version-owner"))
      .union(addIf(not(rule(w, "version-references", referencesPresent(after) and parentsPresent(after, proposal.present))),
        "version-reference"))
      .union(addIf(doneTarget, "attests-done"))
  }
  // The restart effect shared by the unchanged-plan restart and an accepted edit of a stopped task. It does not
  // spend a second version or change an agent's session.
  pure def restartTasks(w: WorkflowState, roots: Set[int]): WorkflowState = {
    val affected = roots.map(t => w.info.subtree.get(t).intersect(w.present)
      .filter(u => u == t or w.phase.get(u) == Stopped)).flatten()
    val steps = affected.map(u => stepsOf(w, u)).flatten()
    w.with("phase", affected.fold(w.phase, (m, u) => m.set(u, Wait)))
      .with("pos", affected.fold(w.pos, (m, u) => m.set(u, -1)))
      .with("offers", affected.fold(w.offers, (m, u) => m.set(u, Set())))
      .with("passes", w.passes.filter(v => not(steps.contains(v.step)) or w.phase.get(v.target) == Done))
      .with("restarted", w.restarted.union(affected))
  }
  action doProposeVersion = all {
    canProposeVersion(state),
    {
      val w = state
      val proposal = w.versions[1]
      val refused = versionRefusals(w) != Set()
      val accepted = if (refused) w.versions[0] else proposal
      val delivered = w.with("versions", [accepted].concat(w.versions.tail().tail()))
        .with("left", w.left.with("versions", w.left.versions - 1))
      // A refusal changes only delivery bookkeeping, its budget, its measure and the proposing owner's notice.
      // Do not normalize or capture runtime state on this path: no accepted task or running agent changed.
      if (refused) applyStep(delivered.with("notices", w.notices.union(Set((proposal.owner, "version-refused")))),
        "proposeVersion", arg(proposal.owner))
      else {
        val r: Setup = {
          name: "", plan: proposal.plan, text: w.info.text, bounds: w.info.bounds,
          reduce: w.info.reduce, twins: w.info.twins, proposals: []
        }
        val stopped = changedTasks(w.versions[0].plan, proposal.plan).intersect(proposal.present)
          .union(taskIds(proposal.plan).exclude(taskIds(w.versions[0].plan)))
          .filter(t => w.phase.get(t) == Stopped)
        val applied = delivered.with("info", extendFacts(w.info, facts(r))).with("present", proposal.present)
          .with("versionChanged", w.versionChanged or (WITNESS_FLAGS and
            (changedTasks(w.versions[0].plan, proposal.plan) != Set() or
              taskIds(proposal.plan).exclude(taskIds(w.versions[0].plan)) != Set() or proposal.present != w.present)))
        recordStep(restartTasks(applied, stopped), "proposeVersion", arg(proposal.owner))
      }
    }
  }
  action proposeVersion = all { othersMayAct(state), doProposeVersion }

  // R16: a later plan version restarts a stopped task at its first group. DROP = "action-restart" turns the
  // restart off, the control of `restartable`.
  pure def canRestart(w, t) = actionOn(w, "action-restart") and w.left.versions > 0 and
    rule(w, "restart-stopped", w.phase.get(t) == Stopped)
  action doRestart(t) = all {
    canRestart(state, t),
    {
      val w = state
      val updated = restartTasks(w, Set(t)).with("left", w.left.with("versions", w.left.versions - 1))
      recordStep(updated, "restart", arg(t))
    }
  }
  action restart(t) = all { othersMayAct(state), doRestart(t) }

  // R22, R23: a merger or retro reports a defect without returning the task.
  pure def canReportDefect(w, t) = not(w.closed) and w.left.defects > 0 and
    rule(w, "defect-after-last", Set(Merging, Done).contains(w.phase.get(t)))
  action doReportDefect(t) = all {
    canReportDefect(state, t),
    recordStep(state.with("defects", state.defects + 1).with("left", state.left.with("defects", state.left.defects - 1))
      .with("notices", state.notices.union(Set((t, "told")))), "reportDefect", arg(t))
  }
  action reportDefect(t) = all { othersMayAct(state), doReportDefect(t) }

  pure def allDone(w) = w.present.forall(t => w.phase.get(t) == Done)
  pure def allCiPass(w) = w.present.forall(t => currentCi(w, t, "pass"))

  // R22: the next change consumes the waiting defect after all work is done.
  pure def canNextChange(w) = w.defects > 0 and rule(w, "next-change-done", allDone(w))
  action nextChange = all {
    canNextChange(state),
    recordStep(state.with("defects", state.defects - 1), "nextChange", arg(-1))
  }

  // R22: a merge closes a task, not the issue.
  pure def canClose(w) = not(w.closed) and rule(w, "close-done", allDone(w)) and
    rule(w, "close-ci", allCiPass(w)) and rule(w, "close-no-defect", w.defects == 0)
  action close = all { canClose(state), recordStep(state.with("closed", true), "close", arg(-1)) }

  // The move `name` with argument `id`, when `on` holds.
  pure def offerAction(name, id, on) = addIf(on, (name, arg(id)))
  // Enabled argument tuples, drawn from by `step`. Legion's actions: startTask,
  // acquire, settle, rejoin, tellAttested, confirm, lastDone, startFix, runFix,
  // afterFix, ciNotice, nextChange and close.
  pure def legionMoves(w: WorkflowState): Set[(str, Args)] = {
    val tasks = w.info.tasks.map(t => Set(
      offerAction("startTask", t, canStartTask(w, t)),
      offerAction("settle", t, canSettle(w, t)),
      offerAction("rejoin", t, canRejoin(w, t)),
      offerAction("tellAttested", t, canTellAttested(w, t)),
      offerAction("lastDone", t, canLastDone(w, t)),
      offerAction("startFix", t, canStartFix(w, t)),
      offerAction("runFix", t, canRunFix(w, t)),
      offerAction("afterFix", t, canAfterFix(w, t)),
      offerAction("ciNotice", t, canCiNotice(w, t)),
      if (confirmReady(w, t)) confirmGroups(w, t).map(g => ("confirm", arg(t).with("ret", g))) else Set()
    ).flatten()).flatten()
    val acquires = w.info.steps.filter(s => canAcquire(w, s)).map(s => ("acquire", arg(s)))
    tasks.union(acquires).union(offerAction("nextChange", -1, canNextChange(w)))
      .union(offerAction("close", -1, canClose(w)))
  }
  // The agents', the environment's and the owner's actions: pass, fail, takeHead, endFix, subReport, ciReport, merge,
  // refuseMerge, reportDefect, stop, restart, proposeVersion, rerunCi and returnByOwner.
  pure def otherMoves(w: WorkflowState): Set[(str, Args)] = {
    val tasks = w.info.tasks.map(t => Set(
      offerAction("takeHead", t, canTakeHead(w, t)),
      offerAction("merge", t, canMerge(w, t)),
      offerAction("refuseMerge", t, canRefuseMerge(w, t)),
      offerAction("subReport", t, canSubReport(w, t)),
      offerAction("stop", t, canStop(w, t)),
      offerAction("restart", t, canRestart(w, t)),
      offerAction("reportDefect", t, canReportDefect(w, t)),
      Set("pass", "fail").filter(res => canCiReport(w, t, res)).map(res => ("ciReport", arg(t).with("res", res))),
      Set(false, true).filter(b => canEndFix(w, t, b)).map(b => ("endFix", arg(t).with("push", b))),
      Set("pass", "fail").filter(res => canRerunCi(w, t, res)).map(res => ("rerunCi", arg(t).with("res", res))),
      offerAction("returnByOwner", t, canReturnByOwner(w, t))
    ).flatten()).flatten()
    val steps = w.info.steps.map(s => {
      val reports = if (w.sst.get(s) != Active) Set() else
        Set(false, true).filter(b => canPass(w, s, b)).map(b => ("pass", arg(s).with("push", b)))
      val failures = if (w.sst.get(s) != Active or w.nfail.get(s) >= w.info.bounds.k) Set() else
        failureTargets(w, s).map(js => returnChoices(w, s).filter(g => canFail(w, s, js, g))
          .map(g => ("fail", arg(s).with("targets", js).with("ret", g)))).flatten()
      reports.union(failures)
    }).flatten()
    tasks.union(steps).union(offerAction("proposeVersion", -1, canProposeVersion(w)))
  }
  // A CI pass of a task that the run's bounds give no CI failure is not reported while its task runs, unless
  // nothing else can happen: nothing reads it there, and a later write resets it. The pass that came while the
  // task ran is the one it holds when its last step passes (recordStep), or it comes later. This is the reduction
  // R1 (README.md, "Reductions"); DROP = "reduction-r1" turns it off, for its witness (gen/deadends.ts).
  pure def ciPassOnly(w: WorkflowState, t: int): bool = actionOn(w, "reduction-r1") and
    (w.info.bounds.ciFails == 0 or not(w.info.bounds.ciTasks.contains(t)))
  // With the reduction, Legion's moves outside REDUCE_OUTSIDE are offered alone while one is enabled, its moves in
  // REDUCE_OUTSIDE and the other actors' acts together only when none is, and such an early CI pass only when
  // nothing else can happen, so this set is empty exactly when no action at all is enabled.
  pure def enabledWork(w: WorkflowState): Set[(str, Args)] = {
    if (w.closed) Set() else {
      val legion = legionMoves(w)
      if (not(w.info.reduce)) legion.union(otherMoves(w))
      else {
        val first = inScope(legion)
        if (first != Set()) first
        else {
          val moves = legion.union(otherMoves(w))
          val early = moves.filter(m => m._1 == "ciReport" and w.phase.get(m._2.id) == Run and ciPassOnly(w, m._2.id))
          if (moves != early) moves.exclude(early) else moves
        }
      }
    }
  }
  pure def workEnabled(w) = enabledWork(w) != Set()
  pure def stoppedAndTold(w) = w.present.exists(t => w.phase.get(t) == Stopped and
    (w.notices.contains((t, "stopped")) or w.notices.contains((t, "no-return"))))

  action step = {
    val choices = enabledWork(state)
    all {
      choices != Set(),
      {
        nondet move = choices.oneOf()
        val a = move._2
        any {
          all { move._1 == "startTask", startTask(a.id) },
          all { move._1 == "acquire", acquire(a.id) },
          all { move._1 == "pass", doPass(a.id, a.push) },
          all { move._1 == "fail", doReportFailure(a.id, a.targets, a.ret) },
          all { move._1 == "settle", settle(a.id) },
          all { move._1 == "rejoin", rejoin(a.id) },
          all { move._1 == "tellAttested", tellAttested(a.id) },
          all { move._1 == "confirm", confirm(a.id, a.ret) },
          all { move._1 == "takeHead", doTakeHead(a.id) },
          all { move._1 == "lastDone", lastDone(a.id) },
          all { move._1 == "merge", doMerge(a.id) },
          all { move._1 == "refuseMerge", doRefuseMerge(a.id) },
          all { move._1 == "subReport", doSubReport(a.id) },
          all { move._1 == "ciReport", doCiReport(a.id, a.res) },
          all { move._1 == "startFix", startFix(a.id) },
          all { move._1 == "runFix", runFix(a.id) },
          all { move._1 == "endFix", doEndFix(a.id, a.push) },
          all { move._1 == "afterFix", afterFix(a.id) },
          all { move._1 == "ciNotice", ciNotice(a.id) },
          all { move._1 == "stop", doStop(a.id) },
          all { move._1 == "restart", doRestart(a.id) },
          all { move._1 == "proposeVersion", doProposeVersion },
          all { move._1 == "rerunCi", doRerunCi(a.id, a.res) },
          all { move._1 == "returnByOwner", doReturnByOwner(a.id) },
          all { move._1 == "reportDefect", doReportDefect(a.id) },
          all { move._1 == "nextChange", nextChange },
          all { move._1 == "close", close }
        }
      }
    }
  }

  // Issue R2 Attestation: audit the recorded passes, not the decision guard.
  pure def certificate(w, t, work) = {
    val covering = w.passes.filter(v => v.target == t and work.subseteq(v.rd))
    val own = behavior(w, work).filter(c => task(w, commitStep(c)) == t)
    w.info.attesters.get(t).forall(s => covering.exists(v => v.step == s)) and
      covering.exists(v => not(own.exists(c => agent(w, commitStep(c)) == v.agent)))
  }
  // Issue R2 Agents: count the actual occupied sessions, including fix attempts.
  pure def distinctAgents(w) = {
    val active = activeSteps(w)
    val fixes = tasksFixing(w)
    val agents = active.map(s => agent(w, s)).union(fixes.map(t => agent(w, firstOf(w, t))))
    agents.size() == active.size() + fixes.size()
  }
  // Issue R2 Order: what lets a task start: it is present, its parent runs, and what it needs allows it.
  pure def mayStart(w, t) = w.present.contains(t) and parentAllows(w, t) and needsAllow(w, t)
  pure def allowedReady(before: WorkflowState, after: WorkflowState, s: int): bool = {
    val t = task(after, s)
    val earlier = stepsOf(after, t).filter(u => position(after, u) < position(after, s))
    val fixStep = firstOf(after, t)
    after.phase.get(t) == Run and position(after, s) == after.pos.get(t) and
      (before.phase.get(t) != Wait or mayStart(before, t)) and
      (after.probe.get(t).contains(s) and before.sst.get(s) == Reported or
        (not(defaultBarrier(before, t)) or position(after, s) != before.pos.get(t) + 1 or
          grp(before, t, before.pos.get(t)).forall(u => before.rep.get(u).rd == before.head.get(t))) and
        earlier.forall(u => after.rep.get(u).ok or (u == fixStep and before.fix.get(t).st == "ended")))
  }
  // The completion measure: a list of naturals, compared in order (`lexLess`), that every step makes smaller.
  // Each entry is a budget or a count of work left; an act that moves work back (a return, a replay, a restart)
  // is paid by an entry above the ones it raises.
  pure def countIf(c: bool): int = if (c) 1 else 0
  pure def sumTasks(w: WorkflowState, f: int => int): int = w.info.tasks.fold(0, (n, t) => n + f(t))
  pure def sumSteps(w: WorkflowState, f: int => int): int = w.info.steps.fold(0, (n, s) => n + f(s))
  pure def sstRank(st: SState): int = match st { | Idle => 0 | Ready => 2 | Active => 1 | Reported => 0 }
  // Work left in a task: a later group is less work; a ready step is more than an active one, which is
  // more than an idle or a reported one. Every step of the task counts, not only those of its current
  // group: a return to a later group (one of a target, or one that ends a replay) can leave a step of an
  // earlier group ready or active, and its report is still to come.
  pure val GROUP_WEIGHT = 16
  pure def taskRank(w: WorkflowState, t: int): int = {
    val g = nGroups(w, t)
    val stepRank = stepsOf(w, t).fold(0, (n, s) => n + sstRank(w.sst.get(s)))
    val phaseRank = match w.phase.get(t) {
      | Done => 0
      | Stopped => 0
      | Merging => 1
      | Last => 2
      | Run => 3 + (g - 1 - w.pos.get(t)) * GROUP_WEIGHT
      | Wait => 4 + g * GROUP_WEIGHT
    }
    phaseRank + stepRank
  }
  // A failed report of the current group not acted on yet: 3 while it waits for its group's settle,
  // 2 once handed to a fix, 1 while its task pauses for a returned target. A failure of its own task that lets the
  // task go on (`doReportFailure`, `goesOn`) counts too: the settle of a replay's group returns the task with it (the
  // rule rerun-failure-goes-on).
  pure def pendingFailure(w: WorkflowState, s: int): int = {
    val r = w.rep.get(s)
    val t = task(w, s)
    if (w.sst.get(s) != Reported or (r.ok and not(r.failed.contains(t))) or not(current(w, t).contains(s))) 0
    else if (w.paused.contains(t)) 1
    else if (r.toFix) 2 else 3
  }
  pure def fixRank(st: str): int =
    if (st == "wait") 8 else if (st == "run") 6 else if (st == "ended") 4 else if (st == "drain") 2 else 0
  // A step whose pass is stale, or whose pass will be: it is still to report, on a base that does not
  // hold its task's head (a step of the last group or the default steps' attesters) or a live
  // target's head. A step that its task will still run (an idle step of a waiting task, or of a later
  // group of a running one) counts as it will once ready: its group's start reads its task's head, which
  // only grows, so a start or a group's advance does not raise the count. A step left ready or active
  // outside its task's current group (`taskRank`) reports on whatever base its task then holds, the empty
  // one past the last group: it counts as stale. Only the approved text runs a stale step again (`confirm`), so
  // only it counts it. Step s is of task t; `withStalePass`, `cur` and `barrier` are
  // `stepsWithStalePass(w)`, `current(w, t)` and `defaultBarrier(w, t)`, which `staleWork` reads once.
  pure def willBeStale(w: WorkflowState, t: int, s: int, withStalePass: Set[int], cur: Set[int],
      barrier: bool): bool = {
    val pending = pendingStep(w, s)
    val toRun = w.sst.get(s) == Idle and Set(Wait, Run).contains(w.phase.get(t))
    val leftBehind = pending and not(cur.contains(s))
    val base = if (toRun) w.head.get(t) else w.base.get(t)
    staleStep(w, t, s, withStalePass, barrier) or leftBehind or ((toRun or pending) and (
      // A step to run reads its task's head: its base holds its own head.
      (not(toRun) and readsOwnHead(w, t, s, barrier) and not(w.head.get(t).subseteq(base))) or
      tgt(w, s).exists(j => w.phase.get(j) != Done and not(w.head.get(j).subseteq(base)))))
  }
  // The approved text's count for the steps of task t (`measure`): 3 for each step whose pass is or will be stale,
  // and 1 for each other step that a replay (`confirm`) has still to report. What all of t's steps read is
  // read here, once.
  pure def staleWork(w: WorkflowState, t: int, withStalePass: Set[int]): int = {
    val cur = current(w, t)
    val barrier = defaultBarrier(w, t)
    val probe = w.probe.get(t)
    stepsOf(w, t).fold(0, (n, s) => n + (if (willBeStale(w, t, s, withStalePass, cur, barrier)) 3
      else countIf(probe.contains(s) and pendingStep(w, s))))
  }
  pure def measure(w: WorkflowState): List[int] = {
    // Every commit a run can make: at most MAX_RUNS for each step (`commitOf`).
    val nc = MAX_RUNS * w.info.steps.size()
    [
      w.left.versions,
      w.left.stops,
      sumTasks(w, t => w.left.mergeRefusals.get(t)),
      w.left.defects,
      sumTasks(w, t => w.left.ciFails.get(t)),
      // A failed CI result at a task's head, or a fix of it, that Legion or the owner has still to act on: only a
      // failed CI result raises it, and each return that a fix brings or the owner's acts (`rerunCi`,
      // `returnByOwner`) lower it.
      sumTasks(w, t => countIf(w.fix.get(t).st != "none" or currentCi(w, t, "fail"))),
      sumSteps(w, s => w.info.bounds.k - w.nfail.get(s)),
      sumSteps(w, s => pendingFailure(w, s)),
      w.repairing.size(),
      sumTasks(w, t => w.waitOn.get(t).size()),
      sumTasks(w, t => nc - w.head.get(t).size()) + nc - w.mainSet.size(),
      // Summed by task, each step once (`stepsOf`): what a task's steps read is read once for the task.
      if (not(v40(w))) 0 else {
        val withStalePass = stepsWithStalePass(w)
        sumTasks(w, t => staleWork(w, t, withStalePass) + countIf(w.probe.get(t) != Set()))
      },
      sumTasks(w, t => 10 * countIf(currentCi(w, t, "fail") and not(w.fixedAt.contains(t))) +
        countIf(w.ci.get(t) == "fail") + countIf(w.ci.get(t) == "none") +
        fixRank(w.fix.get(t).st)),
      sumTasks(w, t => taskRank(w, t)),
      w.defects,
      w.announce.size() + sumTasks(w, t => countIf(w.toTell.get(t).known)),
      sumTasks(w, t => countIf(w.offers.get(t) != Set())),
      countIf(not(w.closed))
    ]
  }
  pure def lexLess(a: List[int], b: List[int]): bool =
    a.indices().exists(i => a[i] < b[i] and a.indices().forall(j => j < i implies a[j] == b[j]))
  // Observe the accepted state after delivery, not the refusal guard or the pending proposal.
  pure def acceptedVersion(before: WorkflowState, after: WorkflowState, label: str): bool =
    if (label != "proposeVersion") false else before.versions[0] != after.versions[0]
  pure def deliveredEdits(before: WorkflowState, after: WorkflowState): Set[int] =
    changedTasks(before.versions[0].plan, after.versions[0].plan)
  pure def broken(before: WorkflowState, after: WorkflowState, label: str, args: Args): Set[str] = {
    val ts = after.info.tasks
    val ss = after.info.steps
    val finished = ts.filter(t => before.phase.get(t) != Done and after.phase.get(t) == Done)
    val merged = ts.filter(t => after.merges.get(t) > before.merges.get(t))
    val newMain = after.mainSet.exclude(before.mainSet)
    val mergedWork = behavior(after, newMain).map(c => task(after, commitStep(c)))
    val checks = Set(
      ("attestedDone", finished.exists(t => after.info.implTasks.contains(t) and not(certificate(after, t, after.head.get(t))))),
      ("attestedMerge", mergedWork.exists(t => {
        val work = after.mainSet.filter(c => task(after, commitStep(c)) == t)
        not(certificate(after, t, work))
      })),
      ("noOwnPass", after.passes.exclude(before.passes).exists(v => behavior(before, v.rd.exclude(before.mainSet))
        .exists(c => agent(before, commitStep(c)) == v.agent))),
      ("oneStepPerAgent", not(distinctAgents(after))),
      ("onlyAllowedStarts", (label == "startFix" and not(fixEligible(before, args.id))) or
        (label == "afterFix" and activeSteps(before).exists(s => task(before, s) == args.id)) or ss.exists(s => {
        val t = task(before, s)
        val acquired = before.sst.get(s) == Ready and after.sst.get(s) == Active
        val invalidFix = before.fix.get(t).st == "ended" or (openFix(before, t) and
          roleOf(before, s) == Impl and not(before.probe.get(t).contains(s)))
        (acquired and invalidFix) or (after.sst.get(s) == Ready and
          (before.sst.get(s) != Ready or label == "startTask") and not(allowedReady(before, after, s)))
      })),
      ("startOrder", ts.exists(t => before.phase.get(t) == Wait and after.phase.get(t) == Run and
        not(mayStart(before, t)))),
      ("mergeOrder", merged.exists(t => not(after.info.mergesBy.contains(t)) or
        not(after.info.needs.get(t).forall(j => before.phase.get(j) == Done)) or
        newMain != before.head.get(t).exclude(before.mainSet) or
        not(newMain.forall(c => after.info.subtree.get(t).union(after.info.upstream.get(t)).contains(task(after, commitStep(c)))))
      ) or finished.exists(t => after.info.mergesBy.contains(t) and not(merged.contains(t)))),
      ("doneStays", ts.exists(t => before.phase.get(t) == Done and after.phase.get(t) != Done)),
      // Removed steps retain their writes and role metadata. Closure must account for their work too.
      ("noLostWork", not(before.closed) and after.closed and after.writes.keys().exists(s =>
        roleOf(after, s) == Impl and after.writes.get(s) > 0 and
          not(after.mainSet.contains(commitOf(s, after.writes.get(s)))))),
      ("oneFixPerHead", label == "startFix" and before.fixedAt.contains(args.id)),
      ("fixAlone", label != "endFix" and ss.exists(s => after.writes.get(s) > before.writes.get(s) and
        before.fix.get(task(before, s)).st == "run")),
      ("oneRetroPerMerge", merged.exists(t => after.retros.get(t) != after.merges.get(t)) or
        (label == "reportDefect" and before.phase != after.phase)),
      ("closeOnlyWhenDone", not(before.closed) and after.closed and
        (not(allDone(after)) or not(allCiPass(after)) or after.defects != 0)),
      ("versionEditable", if (not(acceptedVersion(before, after, label))) false else
        deliveredEdits(before, after).exists(t => not(Set(Wait, Stopped).contains(before.phase.get(t))))),
      ("versionOwned", if (not(acceptedVersion(before, after, label))) false else {
        val old = before.versions[0].plan
        val now = after.versions[0]
        deliveredEdits(before, after).exists(t => owner(old, t) != now.owner) or
          taskIds(now.plan).exclude(taskIds(old)).union(after.present.exclude(before.present))
            .exists(t => owner(after.slots[0], t) != now.owner)
      }),
      ("versionReferences", if (not(acceptedVersion(before, after, label))) false else
        not(referencesPresent(after.versions[0].plan) and parentsPresent(after.versions[0].plan, after.present))),
      // Every step makes the completion measure smaller: each state stores its own (`measured`).
      ("measure", not(lexLess(after.measured, before.measured)))
    )
    checks.filter(c => c._2).map(c => c._1)
  }
  // A certificate is captured when it becomes current, not when its notice is
  // delivered. A later write can otherwise hide a certificate before tell runs.
  // R24: each time a task is attested at a new head, Legion tells that head, also while a fix of the task is open, it
  // waits or it is under rework.
  pure def captureCertificates(before: WorkflowState, updated: WorkflowState): WorkflowState = {
    if (not(v40Rule(updated, "v-notify-head")) or (before.passes == updated.passes and before.head == updated.head))
      updated
    else {
      val fresh = updated.info.tasks.filter(j =>
        Set(Run, Last, Merging, Done).contains(updated.phase.get(j)) and updated.info.attesters.get(j) != Set() and
        attestedAt(updated, j, updated.head.get(j)))
      updated.with("toTell", fresh.fold(updated.toTell, (m, j) => {
        val sent = updated.sent.get(j)
        val h = updated.head.get(j)
        if (sent.known and h.subseteq(sent.head)) m
        else m.setBy(j, queued => { known: true, head: queued.head.union(h) })
      }))
    }
  }
  // Superseded CI results and fix reservations cannot become current again:
  // each branch's commit set only grows. Retain snapshots only while a guard,
  // a repair, or a report can still read them.
  pure def normalize(before: WorkflowState, w: WorkflowState): WorkflowState = {
    val ts = w.info.tasks
    val ss = w.info.steps
    val liveGroup = ts.filter(t => w.phase.get(t) == Run and not(isSub(w, t)))
    val dormant = ts.filter(t => Set(Wait, Stopped).contains(w.phase.get(t)))
    val sameHead = ts.filter(t => before.head.get(t) == w.head.get(t))
    w.with("ci", ts.mapBy(t => if (sameHead.contains(t)) w.ci.get(t) else "none"))
      .with("fixedAt", w.fixedAt.intersect(sameHead))
      .with("base", ts.mapBy(t => if (liveGroup.contains(t)) w.base.get(t) else Set()))
      .with("probeBack", ts.mapBy(t => if (w.probe.get(t) == Set()) noProbe else w.probeBack.get(t)))
      .with("rep", ss.mapBy(s => {
        val t = task(w, s)
        val keepRead = position(w, s) == nGroups(w, t) - 1 or (w.info.attesting.contains(s) and
          (v40(w) or not(w.info.implTasks.contains(t)) or position(w, s) == w.pos.get(t)))
        if (dormant.contains(t)) noRep
        else if (keepRead) w.rep.get(s) else w.rep.get(s).with("rd", Set())
      }))
  }
  // normalize intentionally projects fixed-plan maps onto their domains. Version slots have a larger lifetime
  // domain: preserve inactive entries and fix reservations without changing normalization on accepted tasks.
  pure def retainSlots(candidate: WorkflowState, normalized: WorkflowState): WorkflowState =
    if (candidate.slots == [] or (candidate.info.tasks == candidate.phase.keys() and
        candidate.info.steps == candidate.rep.keys())) normalized else normalized
      .with("ci", overlay(candidate.ci, normalized.ci))
      .with("base", overlay(candidate.base, normalized.base))
      .with("probeBack", overlay(candidate.probeBack, normalized.probeBack))
      .with("rep", overlay(candidate.rep, normalized.rep))
      .with("fixedAt", normalized.fixedAt.union(candidate.fixedAt.exclude(candidate.info.tasks)))
  pure def stalePass(w) = w.passes.exists(v => not(w.head.get(v.target).subseteq(v.rd)))
  pure def agentWait(w) = w.info.steps.exists(s => w.sst.get(s) == Ready and
    not(w.paused.contains(task(w, s))) and not(freeExcept(w, proposedAgent(w, s), Set())))
  action recordStep(candidate, label, args) = {
    val captured = captureCertificates(state, candidate)
    val normal = retainSlots(captured, normalize(state, captured)).with("tookHead", WITNESS_FLAGS and label == "takeHead")
      .with("nextChanged", WITNESS_FLAGS and label == "nextChange")
      .with("joinedReturn", WITNESS_FLAGS and label == "settle" and captured.joinedReturn)
    // With the reduction, a task whose last step just passed, at an unchanged head, holds the CI pass that may
    // have come while it ran (ciPassOnly), or none.
    val arrived = if (not(normal.info.reduce)) Set() else normal.info.tasks
      .filter(t => normal.phase.get(t) == Last and state.phase.get(t) != Last and normal.ci.get(t) == "none" and
        normal.head.get(t) == state.head.get(t) and ciPassOnly(normal, t))
    // A step with no such task picks nothing at random, so that `quint test` runs each test once.
    if (arrived == Set()) applyStep(normal, label, args) else {
      nondet passed = arrived.powerset().oneOf()
      applyStep(normal.with("ci", passed.fold(normal.ci, (m, t) => m.set(t, "pass"))), label, args)
    }
  }
  // No act follows the close: `step` offers none (`enabledWork`), and a test's act after it is refused.
  // The state reached stores its own measure (`measured`), the one measure each step computes.
  action applyStep(updated, label, args) = {
    val after = updated.with("measured", measure(updated))
    all {
      not(state.closed),
      state' = after,
      viol' = viol.union(broken(state, after, label, args))
    }
  }

  // INFRA-6542 R2: Attestation
  invariant attestedDone = not(viol.contains("attestedDone"))
  invariant attestedMerge = not(viol.contains("attestedMerge"))
  invariant noOwnPass = not(viol.contains("noOwnPass"))
  // INFRA-6542 R2: Agents
  invariant oneStepPerAgent = not(viol.contains("oneStepPerAgent"))
  invariant onlyAllowedStarts = not(viol.contains("onlyAllowedStarts"))
  // INFRA-6542 R2: Order
  invariant startOrder = not(viol.contains("startOrder"))
  invariant mergeOrder = not(viol.contains("mergeOrder"))
  invariant doneStays = not(viol.contains("doneStays"))
  // INFRA-6542 R2: Work
  invariant noLostWork = not(viol.contains("noLostWork"))
  // INFRA-6542 R2: Fixes
  invariant oneFixPerHead = not(viol.contains("oneFixPerHead"))
  invariant fixAlone = not(viol.contains("fixAlone"))
  // INFRA-6542 R2: Retro and close
  invariant oneRetroPerMerge = not(viol.contains("oneRetroPerMerge"))
  invariant closeOnlyWhenDone = not(viol.contains("closeOnlyWhenDone"))
  // R14/R16: separate, consumer-visible checks of accepted versions, including changes and removals.
  invariant versionEditable = not(viol.contains("versionEditable"))
  invariant versionOwned = not(viol.contains("versionOwned"))
  invariant versionReferences = not(viol.contains("versionReferences"))
  // INFRA-6542 R2: Completion. State predicates, evaluated in every state including init.
  invariant completion = state.closed or stoppedAndTold(state) or workEnabled(state)
  invariant noSilentStuck = state.closed or state.notices != Set() or workEnabled(state)
  // The owner's restart of each stopped task is among the moves offered, before the reduction picks the ones
  // `step` may take now (`enabledWork`), so that a reduced run that defers it keeps the property.
  invariant restartable = not(state.closed) and state.left.versions > 0 implies
    state.present.filter(t => state.phase.get(t) == Stopped)
      .forall(t => otherMoves(state).contains(("restart", arg(t))))
  // The twins: a property that v37 breaks on some plan (README.md, "Findings"), checked only on the setups
  // that name it (examples.qnt, FIXTURES), where it holds. A fault that breaks the property breaks
  // its twin on its fixture.
  def onFixtures(name: str, holds: bool): bool = not(state.info.twins.contains(name)) or holds
  invariant completionOnFixtures = onFixtures("completion", completion)
  invariant onlyAllowedStartsOnFixtures = onFixtures("onlyAllowedStarts", onlyAllowedStarts)
  invariant oneRetroPerMergeOnFixtures = onFixtures("oneRetroPerMerge", oneRetroPerMerge)
  invariant attestedMergeOnFixtures = onFixtures("attestedMerge", attestedMerge)
  // INFRA-6542 R2: Completion, as a safety property. `broken` records "measure" when a step does not make
  // the completion measure smaller (`measure`): a cycle of steps, or a step that changes nothing, breaks
  // it. Where it holds every run is finite and ends where nothing is enabled, with no fairness assumption;
  // where `completion` holds too, a run that cannot go on ends closed or stopped with its owner told.
  invariant measureDecreases = not(viol.contains("measure"))

  // The witnesses are plain definitions. Check `not(<witness>)` as an invariant and require a violation.
  // An invariant-only run does not require a witness to be reached.
  val didMerge = state.info.tasks.exists(t => state.merges.get(t) > 0)
  val didReturnAfterAttestation = state.announce != Set()
  val didFix = state.info.tasks.exists(t => state.fix.get(t).st == "ended" and state.fix.get(t).pushed)
  val didFixNoCommit = state.info.tasks.exists(t => state.fix.get(t).st == "ended" and not(state.fix.get(t).pushed))
  val didStalePass = stalePass(state)
  val didSubReport = state.present.exists(t => isSub(state, t) and Set(Last, Merging, Done).contains(state.phase.get(t)))
  val didAddPart = state.present.exists(t => state.info.added.contains(t))
  val didStopAndRestart = state.restarted != Set()
  val didRestartedDone = state.restarted.exists(t => state.phase.get(t) == Done)
  val didClose = state.closed
  val didNoticeFailed = state.notices.exists(n => n._2 == "attestation-failed")
  val didTakeHead = state.tookHead
  val didAgentWait = agentWait(state)
  val didRetro = state.info.tasks.exists(t => state.retros.get(t) > 0)
  val didMergeRefused = state.info.tasks.exists(t => state.left.mergeRefusals.get(t) < state.info.bounds.mergeRefusals)
  val didDefect = state.left.defects < state.info.bounds.defects
  val didNextChange = state.nextChanged
  val didStopNoReturn = state.present.exists(t => state.phase.get(t) == Stopped and state.notices.contains((t, "no-return")))
  val didEarlyStart = state.present.exists(t => started(state, t) and state.early.get(t) != Set())
  val didJoinedReturn = state.joinedReturn
  val didSubstitute = state.info.steps.exists(s => state.subst.get(s) != -1)
  val didConfirm = state.info.tasks.exists(t => state.probe.get(t) != Set() and
    state.probe.get(t).forall(s => state.sst.get(s) == Reported and state.rep.get(s).ok))
  val didLateDefect = state.notices.exists(n => n._2 == "late-defect")
  val didVersion = state.versionChanged
}
