module workflow {
  import plan_form.* from "./plan_form"

  const PLANS: List[Plan]
  const TEXT: str
  const DROP: str
  const K: int
  const CI_FAILS: int
  const CLEANUPS: int
  const MERGE_REFUSALS: int
  const STOPS: int
  const VERSIONS: int
  const DEFECTS: int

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
    "repeat-attestation",// R24
    "take-offer",        // R24
    "last-at-head",      // R7
    "all-attesters",     // R7, R24, R26
    "early-inputs",      // R24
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
    "terminal-stutter"   // R7, R22 and issue R2 Completion
  )
  pure def rule(name, condition) = condition or name == DROP

  type Phase = Wait | Run | Last | Merging | Done | Stopped
  type SState = Idle | Ready | Active | Reported
  type Head = Set[int]
  type Rep = { ok: bool, failed: Set[int], ret: int, rd: Head, toFix: bool }
  type Pass = { step: int, target: int, rd: Head, agent: int }
  type Notice = { to: int, task: int, what: str, at: Head }
  type Ci = { at: Head, res: str }
  type Fix = { st: str, from: Head, gotRep: bool, pushed: bool }
  type Budget = {
    ciFails: int -> int, cleanups: int -> int, mergeRefusals: int -> int,
    stops: int, versions: int, defects: int
  }
  type WorkflowState = {
    plan: Plan, phase: int -> Phase, pos: int -> int, head: int -> Head,
    startHead: int -> Head, base: int -> Head, sst: int -> SState, rep: int -> Rep,
    att: int -> int, nfail: int -> int, passes: Set[Pass], mainSet: Head,
    retros: int -> int, merges: int -> int, notices: Set[Notice], offers: int -> Head,
    waitOn: int -> Set[int], early: int -> Set[int], ci: int -> Ci, fix: int -> Fix,
    fixedAt: Set[(int, Head)], left: Budget, defects: int, closed: bool,
    subst: int -> int, probe: int -> Set[int],
    present: Set[int], repairing: Set[int], announce: Set[int], paused: Set[int],
    restarted: Set[int], commits: Head
  }
  // The trace keeps labels and typed arguments apart; Quint has no integer-to-string operator.
  type Args = { id: int, push: bool, targets: Set[int], ret: int, res: str }
  var state: WorkflowState
  var viol: Set[str]
  var did: Set[str]
  var lastAction: str
  var lastArgs: Args

  pure val noRep: Rep = { ok: false, failed: Set(), ret: -1, rd: Set(), toFix: false }
  pure val noCi: Ci = { at: Set(), res: "none" }
  pure val noFix: Fix = { st: "none", from: Set(), gotRep: false, pushed: false }
  pure def arg(id: int): Args = { id: id, push: false, targets: Set(), ret: -1, res: "" }

  // R1, R14: no execution starts from a refused plan.
  val acceptedPlans = PLANS.indices().map(i => PLANS[i]).filter(q => refusals(q, TEXT) == Set())
  action init = {
    nondet p = acceptedPlans.oneOf()
    initPlan(p)
  }
  action initPlan(p) = {
    val ts = taskIds(p)
    val ss = stepIds(p)
    all {
      acceptedPlans.contains(p),
      state' = {
        plan: p, phase: ts.mapBy(_ => Wait), pos: ts.mapBy(_ => -1),
        head: ts.mapBy(_ => Set()), startHead: ts.mapBy(_ => Set()), base: ts.mapBy(_ => Set()),
        sst: ss.mapBy(_ => Idle), rep: ss.mapBy(_ => noRep), att: ss.mapBy(_ => 0),
        nfail: ss.mapBy(_ => 0), passes: Set(), mainSet: Set(),
        retros: ts.mapBy(_ => 0), merges: ts.mapBy(_ => 0), notices: Set(),
        offers: ts.mapBy(_ => Set()), waitOn: ts.mapBy(_ => Set()), early: ts.mapBy(_ => Set()),
        ci: ts.mapBy(_ => noCi), fix: ts.mapBy(_ => noFix), fixedAt: Set(),
        left: {
          ciFails: ts.mapBy(_ => CI_FAILS), cleanups: ss.mapBy(_ => CLEANUPS),
          mergeRefusals: ts.mapBy(_ => MERGE_REFUSALS), stops: STOPS, versions: VERSIONS,
          defects: DEFECTS
        },
        defects: 0, closed: false, subst: ss.mapBy(_ => -1), probe: ts.mapBy(_ => Set()),
        present: ts.filter(t => not(lineage(p, t).exists(j => p.tasks.get(j).added))),
        repairing: Set(), announce: Set(), paused: Set(), restarted: Set(), commits: Set()
      },
      lastAction' = "init", lastArgs' = arg(-1), viol' = Set(), did' = Set()
    }
  }

  pure def task(w: WorkflowState, s: int): int = w.plan.steps.get(s).task
  pure def agent(w: WorkflowState, s: int): int = w.plan.steps.get(s).agent
  pure def position(w: WorkflowState, s: int): int = w.plan.steps.get(s).pos
  pure def current(w, t) = group(w.plan, t, w.pos.get(t))
  pure def currentCi(w, t, res) = w.ci.get(t) == { at: w.head.get(t), res: res }
  pure def owner(p, t) = {
    val parent = p.tasks.get(t).parent
    if (parent == -1) 0 else p.tasks.get(parent).subAgent
  }
  pure def started(w, t) = Set(Run, Last, Merging).contains(w.phase.get(t))
  pure def openFix(w, t) = Set("wait", "run").contains(w.fix.get(t).st)
  pure def activeSteps(w) = stepIds(w.plan).filter(s => w.sst.get(s) == Active)
  pure def tasksFixing(w) = taskIds(w.plan).filter(t => w.fix.get(t).st == "run")
  pure def free(w, a) = not(activeSteps(w).exists(s => agent(w, s) == a)) and
    not(tasksFixing(w).exists(t => agent(w, firstImpl(w.plan, t)) == a))
  pure def addIf(c, value) = if (c) Set(value) else Set()
  pure def notice(_w: WorkflowState, a: int, t: int, what: str, at: Head): Notice = { to: a, task: t, what: what, at: at }
  pure def ownerNotice(w, t, what) = notice(w, owner(w.plan, t), t, what, w.head.get(t))
  pure def recipients(w, j) = taskIds(w.plan)
    .filter(t => t != j and started(w, t) and upstream(w.plan, t).contains(j))
  pure def taskAgents(w, t) = {
    if (w.plan.tasks.get(t).sub) Set(w.plan.tasks.get(t).subAgent)
    else if (w.phase.get(t) == Run) current(w, t).map(s => agent(w, s))
    else group(w.plan, t, groups(w.plan, t) - 1).map(s => agent(w, s))
  }
  pure def commitStep(c) = c / 10
  pure def behavior(p, h) = h.filter(c => p.steps.get(commitStep(c)).role == Impl)
  pure def authored(w, a, h) = behavior(w.plan, h.exclude(w.mainSet))
    .exists(c => agent(w, commitStep(c)) == a)
  pure def counted(w, j, h) = w.passes.filter(v => v.target == j and h.subseteq(v.rd)
    and not(authored(w, v.agent, v.rd)))
  pure def attestedAt(w, j, h) = attestersOf(w.plan, j).subseteq(counted(w, j, h).map(v => v.step))
  pure def certifiedHead(w, j) = counted(w, j, w.head.get(j))
    .map(v => v.rd).flatten().union(w.head.get(j))
  pure def earlySatisfied(w, t) = w.early.get(t).forall(j =>
    attestedAt(w, j, w.head.get(j)) and certifiedHead(w, j).subseteq(w.head.get(t)))
  pure def needsAllow(w, t) = needsOf(w.plan, t).forall(j =>
    Set(Last, Merging, Done).contains(w.phase.get(j)) and
    (not(mergesBy(w.plan, j)) or w.phase.get(j) == Done or taskAttests(w.plan, t, j)))
  pure def parentAllows(w, t) = {
    val parent = w.plan.tasks.get(t).parent
    if (parent == -1) true else w.phase.get(parent) == Run
  }
  pure def inputHead(w, j) = {
    // R24: an attesting-only prerequisite contributes its passed reads and pushes.
    if (implTask(w.plan, j)) w.head.get(j)
    else taskSteps(w.plan, j).filter(s => attestingStep(w.plan, s) and w.rep.get(s).ok)
      .map(s => w.rep.get(s).rd).flatten().union(w.head.get(j))
  }
  pure def lastAtHead(w, t) = w.plan.tasks.get(t).sub or
    group(w.plan, t, groups(w.plan, t) - 1).forall(s =>
      w.sst.get(s) == Reported and w.rep.get(s).ok and w.rep.get(s).rd == w.head.get(t))

  // Starting a group repins its base. Only that group and its successors are reset.
  pure def enter(w: WorkflowState, t: int, g: int): WorkflowState = {
    val suffix = taskSteps(w.plan, t).filter(s => position(w, s) >= g)
    val ready = group(w.plan, t, g)
    w.with("phase", w.phase.set(t, if (g == groups(w.plan, t)) Last else Run))
      .with("pos", w.pos.set(t, g)).with("base", w.base.set(t, w.head.get(t)))
      .with("sst", suffix.fold(w.sst, (m, s) => m.set(s, if (ready.contains(s)) Ready else Idle)))
      .with("rep", suffix.fold(w.rep, (m, s) => m.set(s, noRep)))
  }
  pure def leaveMerge(w: WorkflowState, t: int): WorkflowState =
    if (w.phase.get(t) == Merging) w.with("retros", w.retros.set(t, w.merges.get(t))) else w
  pure def stopOne(w: WorkflowState, t: int): WorkflowState = {
    val ss = taskSteps(w.plan, t)
    leaveMerge(w, t).with("phase", w.phase.set(t, Stopped))
      .with("sst", ss.fold(w.sst, (m, s) => m.set(s, Idle)))
      .with("fix", w.fix.set(t, noFix)).with("waitOn", w.waitOn.set(t, Set()))
      .with("paused", w.paused.exclude(Set(t)))
      .with("notices", w.notices.union(Set(ownerNotice(w, t, "stopped"))))
  }

  // R7, R8, R10, R24: start and pin the joined prerequisite head.
  pure def canStartTask(w, t) = w.phase.get(t) == Wait and
    rule("part-parent", parentAllows(w, t)) and rule("part-added", w.present.contains(t)) and
    rule("start-needs", needsAllow(w, t))
  action startTask(t) = all {
    canStartTask(state, t),
    {
      val w = state
      val parent = w.plan.tasks.get(t).parent
      val inherited = if (parent == -1) Set() else w.startHead.get(parent)
      val h = needsOf(w.plan, t).map(j => inputHead(w, j)).flatten()
        .union(w.mainSet).union(inherited).union(w.head.get(t))
      val early = upstream(w.plan, t).filter(j => implTask(w.plan, j) and not(attestedAt(w, j, w.head.get(j))))
      val seeded = w.with("head", w.head.set(t, h)).with("startHead", w.startHead.set(t, h))
        .with("early", w.early.set(t, early)).with("base", w.base.set(t, h))
      val updated = if (w.plan.tasks.get(t).sub) seeded.with("phase", w.phase.set(t, Run)) else enter(seeded, t, 0)
      recordStep(updated, "startTask", arg(t), addIf(early != Set(), "didEarlyStart"))
    }
  }

  // R6, R7a: acquisition uses the assigned session, including during fixes.
  pure def canAcquire(w, s) = {
    val t = task(w, s)
    w.sst.get(s) == Ready and w.phase.get(t) == Run and not(w.paused.contains(t)) and w.att.get(s) < 9 and
      rule("agent-free", free(w, agent(w, s))) and
      rule("fix-step-order", w.fix.get(t).st != "ended" and
        (not(openFix(w, t)) or w.plan.steps.get(s).role != Impl))
  }
  action acquire(s) = all {
    canAcquire(state, s),
    recordStep(state.with("sst", state.sst.set(s, Active)).with("att", state.att.setBy(s, n => n + 1)),
      "acquire", arg(s), Set())
  }

  // R7, R7a, R24, R26: report at the group's base plus this step's own push.
  pure def canPass(w: WorkflowState, s: int, pushes: bool): bool = {
    val t = task(w, s)
    val implementation = w.plan.steps.get(s).role == Impl
    val mayWrite = attestingStep(w.plan, s) and w.left.cleanups.get(s) > 0
    val live = targets(w.plan, s).filter(j => w.phase.get(j) != Done)
    and {
      w.sst.get(s) == Active,
      if (implementation) pushes else not(pushes) or mayWrite,
      rule("fix-only-push", not(pushes) or w.fix.get(t).st != "run"),
      rule("own-pass", live == Set() or not(authored(w, agent(w, s), w.base.get(t))))
    }
  }
  action pass(s, pushes) = all {
    canPass(state, s, pushes),
    {
      val w = state
      val t = task(w, s)
      val written = addIf(pushes, s * 10 + w.att.get(s))
      val rd = w.base.get(t).union(written)
      val live = targets(w.plan, s).filter(j => w.phase.get(j) != Done)
      val verdicts: Set[Pass] = live.map(j => { step: s, target: j, rd: rd, agent: agent(w, s) })
      val cleanup = pushes and attestingStep(w.plan, s)
      val updated = w.with("sst", w.sst.set(s, Reported)).with("rep", w.rep.set(s, noRep.with("ok", true).with("rd", rd)))
        .with("head", w.head.setBy(t, h => h.union(written))).with("commits", w.commits.union(written))
        .with("passes", w.passes.filter(v => v.step != s or not(live.contains(v.target))).union(verdicts))
        .with("left", if (cleanup) w.left.with("cleanups", w.left.cleanups.setBy(s, n => n - 1)) else w.left)
      recordStep(updated, "pass", arg(s).with("push", pushes), Set())
    }
  }

  // R7, R24: ordinary failures name earlier groups; attestation failures name targets.
  pure def failureTargets(w, s) = targets(w.plan, s).powerset()
  pure def returnChoices(w, s) = positions(w.plan, task(w, s)).union(Set(-1))
  pure def canFail(w, s, failedTargets, ret) =
    w.sst.get(s) == Active and w.nfail.get(s) < K and
    rule("return-destination", if (targets(w.plan, s) != Set())
      ret == -1 and failedTargets != Set() and failedTargets.subseteq(targets(w.plan, s))
    else failedTargets == Set() and (ret == -1 or (ret < position(w, s) and positions(w.plan, task(w, s)).contains(ret))))
  // `fail` is Quint's built-in test operator.
  action reportFailure(s, failedTargets, ret) = all {
    canFail(state, s, failedTargets, ret),
    recordStep(state.with("sst", state.sst.set(s, Reported))
      .with("rep", state.rep.set(s, { ok: false, failed: failedTargets, ret: ret,
        rd: state.base.get(task(state, s)), toFix: false }))
      .with("nfail", state.nfail.setBy(s, n => n + 1))
      .with("passes", state.passes.filter(v => v.step != s or not(failedTargets.contains(v.target)))),
      "fail", arg(s).with("targets", failedTargets).with("ret", ret), Set())
  }

  pure def implPos(p, s) = if (s == -1) -1 else p.steps.get(s).pos
  pure def localReturn(w, s) = {
    val t = task(w, s)
    val r = w.rep.get(s)
    val first = implPos(w.plan, firstImpl(w.plan, t))
    if (r.ok or r.toFix) -1
    else if (r.failed.contains(t)) implPos(w.plan, lastImpl(w.plan, t))
    else if (r.failed != Set()) -1
    else if (r.ret >= 0) r.ret
    else if (first < position(w, s)) first else -1
  }
  pure def earliest(gs) = gs.filter(g => g >= 0).fold(-1, (a, g) => if (a == -1) g else minInt(a, g))
  pure def failedIn(w, t) = current(w, t).filter(s => w.sst.get(s) == Reported and not(w.rep.get(s).ok))
  pure def externalFailures(w, t) = failedIn(w, t).map(s => w.rep.get(s).failed).flatten().exclude(Set(t))
  pure def reportedGroup(w, t) = current(w, t).forall(s => w.sst.get(s) == Reported)
  pure def defaultBarrier(w, t) = {
    val p = w.plan
    groups(p, t) == 4 and taskSteps(p, t).size() == 5 and w.pos.get(t) == 2 and
      group(p, t, 0).map(s => p.steps.get(s).role) == Set(Other) and
      group(p, t, 1).map(s => p.steps.get(s).role) == Set(Impl) and
      current(w, t).map(s => p.steps.get(s).role) == Set(Test, Review) and
      group(p, t, 3).forall(s => p.steps.get(s).role == Other and agent(w, s) == owner(p, t))
  }
  // R24/R25: concurrently open attesting groups at the same head share a return.
  pure def reportBatch(w, t) = {
    val ts = taskIds(w.plan)
    ts.fold(Set(t), (seen, _) => {
      val bad = seen.map(u => externalFailures(w, u)).flatten()
      seen.union(ts.filter(u => w.phase.get(u) == Run and not(w.paused.contains(u)) and
        w.base.get(u) == w.base.get(t) and current(w, u).exists(s => targets(w.plan, s).intersect(bad) != Set())))
    })
  }
  pure def resetTarget(w: WorkflowState, j: int, dest: int): WorkflowState = {
    val x = leaveMerge(w, j)
    val clean = x.with("waitOn", x.waitOn.set(j, Set())).with("paused", x.paused.exclude(Set(j)))
      .with("fix", x.fix.set(j, noFix)).with("repairing", x.repairing.union(Set(j)))
    if (w.plan.tasks.get(j).sub) {
      val nextPart = partsOf(w.plan, j).exclude(w.present).filter(u => w.plan.tasks.get(u).added)
        .fold(-1, (a, u) => if (a == -1) u else minInt(a, u))
      if (nextPart == -1) stopOne(clean, j)
      else {
        val branch = subtree(w.plan, nextPart)
        val activePart = branch.filter(u => lineage(w.plan, u).intersect(branch).exclude(Set(nextPart))
          .forall(v => not(w.plan.tasks.get(v).added)))
        clean.with("phase", clean.phase.set(j, Run))
          .with("present", clean.present.union(activePart))
      }
    } else if (dest == -1) stopOne(clean, j)
    else enter(clean, j, dest)
  }
  pure def tellFailure(w: WorkflowState, j: int, at: Head): WorkflowState = {
    val notices = recipients(w, j).map(u => taskAgents(w, u)
      .map(a => notice(w, a, j, "attestation-failed", at))).flatten()
    w.with("notices", w.notices.union(notices)).with("announce", w.announce.union(Set(j)))
  }
  pure def scheduleRechecks(before: WorkflowState, after: WorkflowState, returned: Set[int]): WorkflowState = {
    val ts = taskIds(before.plan)
    after.with("waitOn", ts.fold(after.waitOn, (m, u) => {
      val affected = returned.filter(j => j != u and currentOrEarlierAttester(before, u, j))
      if (started(after, u)) m.setBy(u, js => js.union(affected)) else m
    }))
  }
  pure def currentOrEarlierAttester(w, u, j) =
    taskSteps(w.plan, u).exists(s => targets(w.plan, s).contains(j) and position(w, s) <= w.pos.get(u))
  pure def acceptableSettlement(w, t) = {
    val failed = failedIn(w, t)
    val first = implPos(w.plan, firstImpl(w.plan, t))
    w.fix.get(t).st != "ended" and (not(openFix(w, t)) or failed == Set() or
      (first >= 0 and failed.forall(s => localReturn(w, s) == first))) and
      rule("default-common-head", not(defaultBarrier(w, t)) or failed != Set() or
        current(w, t).forall(s => w.rep.get(s).rd == w.head.get(t)))
  }

  // R7, R7a, R24, R25: act on all reports once, at the group barrier.
  pure def canSettle(w, t) = w.phase.get(t) == Run and not(w.plan.tasks.get(t).sub) and
    not(w.paused.contains(t)) and (not(openFix(w, t)) or not(w.fix.get(t).gotRep)) and
    rule("group-reported", reportBatch(w, t).forall(u => reportedGroup(w, u))) and
    reportBatch(w, t).forall(u => acceptableSettlement(w, u))
  pure def settleGroup(before: WorkflowState, after: WorkflowState, t: int, returned: Set[int]): WorkflowState = {
    val failed = failedIn(before, t).filter(s => not(before.rep.get(s).toFix))
    val f = before.fix.get(t)
    val drained = f.st == "drain"
    val resume = implPos(before.plan, firstImpl(before.plan, t)) + 1
    val dest = earliest(failed.map(s => localReturn(before, s)).union(addIf(drained and (f.pushed or f.gotRep), resume)))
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
      val rewound = enter(cleared, t, dest)
      if (failed.exists(s => before.rep.get(s).failed.contains(t)))
        tellFailure(rewound.with("repairing", rewound.repairing.union(Set(t))), t, before.base.get(t))
      else rewound
    } else if (unhandled or (failed != Set() and waiting == Set())) stopOne(cleared, t)
    else if (waiting != Set()) cleared.with("paused", cleared.paused.union(Set(t)))
      .with("waitOn", cleared.waitOn.setBy(t, js => js.union(waiting)))
    else {
      val updated = enter(cleared, t, before.pos.get(t) + 1)
      if (current(before, t).contains(lastImpl(before.plan, t)))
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
        rule("preserve-done", w.phase.get(j) != Done))
      val advanced = batch.fold(w, (x, u) => settleGroup(w, x, u, returned))
      val reset = returned.fold(advanced, (x, j) => {
        val at = batch.filter(u => externalFailures(w, u).contains(j)).map(u => w.base.get(u)).flatten()
        val first = firstImpl(w.plan, j)
        // An already queued return shares its rework; a fix at the destination gets the report.
        val updated = if (w.repairing.contains(j)) x
          else if (first >= 0 and first == lastImpl(w.plan, j) and openFix(w, j))
            x.with("fix", x.fix.setBy(j, f => f.with("gotRep", true)))
              .with("repairing", x.repairing.union(Set(j)))
          else resetTarget(x, j, implPos(w.plan, lastImpl(w.plan, j)))
        tellFailure(updated, j, at)
      })
      val updated = scheduleRechecks(w, reset, returned)
      val local = batch.exists(u => failedIn(w, u).exists(s => w.rep.get(s).failed.contains(u)))
      val events = addIf(returned != Set() or local, "didReturnAfterAttestation")
        .union(addIf(updated.present != w.present, "didAddPart"))
        .union(addIf(batch.exists(u => updated.phase.get(u) == Stopped), "didStopNoReturn"))
        .union(addIf(batch.exists(u => current(w, u).size() > 1 and failedIn(w, u) != Set() and
          (updated.phase.get(u) != Run or updated.pos.get(u) != w.pos.get(u) or updated.paused.contains(u) or
            updated.fix.get(u).gotRep)), "didJoinedReturn"))
      recordStep(updated, "settle", arg(t), events)
    }
  }

  pure def rejoinGroup(w, t) = earliest(taskSteps(w.plan, t)
    .filter(s => targets(w.plan, s).intersect(w.waitOn.get(t)) != Set()).map(s => position(w, s)))
  // R24: a failed attestation waits for the returned work before replay.
  pure def canRejoin(w, t) = started(w, t) and w.waitOn.get(t) != Set() and
    w.fix.get(t).st == "none" and
    (w.paused.contains(t) or w.phase.get(t) != Run or current(w, t).forall(s => w.sst.get(s) == Ready)) and
    rule("rejoin-repaired", w.waitOn.get(t).forall(j => not(w.repairing.contains(j))))
  action rejoin(t) = all {
    canRejoin(state, t),
    {
      val w = state
      val h = w.head.get(t).union(w.waitOn.get(t).map(j => w.head.get(j)).flatten())
      val dest = minInt(w.pos.get(t), rejoinGroup(w, t))
      val updated = leaveMerge(w, t).with("head", w.head.set(t, h))
        .with("paused", w.paused.exclude(Set(t))).with("waitOn", w.waitOn.set(t, Set()))
      recordStep(enter(updated, t, dest), "rejoin", arg(t), Set())
    }
  }

  // R24: only a repeat attestation triggers an offer in the approved text.
  pure def canTellAttested(w, j) = rule("repeat-attestation", w.announce.contains(j) and
    not(w.repairing.contains(j)) and attestedAt(w, j, w.head.get(j)))
  action tellAttested(j) = all {
    canTellAttested(state, j),
    {
      val w = state
      val at = certifiedHead(w, j)
      val updated = w.with("offers", recipients(w, j).fold(w.offers, (m, u) => m.setBy(u, h => h.union(at))))
        .with("announce", w.announce.exclude(Set(j)))
      recordStep(updated, "tellAttested", arg(j), Set())
    }
  }

  // R24: taking an offer is the agent's choice; it does not repin a running group.
  pure def canTakeHead(w, u) = rule("take-offer", started(w, u) and w.offers.get(u) != Set())
  action takeHead(u) = all {
    canTakeHead(state, u),
    recordStep(state.with("head", state.head.setBy(u, h => h.union(state.offers.get(u))))
      .with("offers", state.offers.set(u, Set())), "takeHead", arg(u), Set("didTakeHead"))
  }

  pure def finishChecks(w, t) = rule("last-at-head", lastAtHead(w, t)) and
    rule("all-attesters", attestedAt(w, t, w.head.get(t))) and rule("early-inputs", earlySatisfied(w, t)) and
    rule("no-open-fix", w.fix.get(t).st == "none") and rule("current-ci", currentCi(w, t, "pass"))
  pure def doneEvents(w, t) = addIf(w.restarted.contains(t), "didRestartedDone")

  // R7, R12, R13, R24: the finished branch either is Done or starts merge and retro.
  pure def canLastDone(w, t) = w.phase.get(t) == Last and w.waitOn.get(t) == Set() and
    finishChecks(w, t)
  action lastDone(t) = all {
    canLastDone(state, t),
    {
      val w = state
      val merging = rule("separate-merge", mergesBy(w.plan, t))
      val updated = w.with("phase", w.phase.set(t, if (merging) Merging else Done))
        .with("retros", if (merging and not(rule("merge-retro", false)))
          w.retros.setBy(t, n => n + 1) else w.retros)
      recordStep(updated, "lastDone", arg(t), if (merging) addIf(updated.retros != w.retros, "didRetro") else doneEvents(w, t))
    }
  }

  // R7, R12, R13: merge the checked branch, after its prerequisites are Done.
  pure def canMerge(w, t) = w.phase.get(t) == Merging and w.waitOn.get(t) == Set() and
    rule("merge-needs", needsOf(w.plan, t).forall(j => w.phase.get(j) == Done)) and finishChecks(w, t)
  action merge(t) = all {
    canMerge(state, t),
    recordStep(state.with("phase", state.phase.set(t, Done)).with("merges", state.merges.setBy(t, n => n + 1))
      .with("mainSet", state.mainSet.union(state.head.get(t))), "merge", arg(t), Set("didMerge").union(doneEvents(state, t)))
  }

  // R13: a refusal by GitHub is not a defect reported by the retro.
  pure def canRefuseMerge(w, t) = w.phase.get(t) == Merging and w.left.mergeRefusals.get(t) > 0
  action refuseMerge(t) = all {
    canRefuseMerge(state, t),
    {
      val w = state
      val dest = implPos(w.plan, firstImpl(w.plan, t))
      val budget = w.left.with("mergeRefusals", w.left.mergeRefusals.setBy(t, n => n - 1))
      val updated = resetTarget(w.with("left", budget), t, dest)
      recordStep(updated, "refuseMerge", arg(t), Set("didMergeRefused")
        .union(addIf(updated.present != w.present, "didAddPart"))
        .union(addIf(updated.phase.get(t) == Stopped, "didStopNoReturn")))
    }
  }

  // R10: the sub-owner reports the union of the parts' work.
  pure def canSubReport(w, t) = w.plan.tasks.get(t).sub and w.phase.get(t) == Run and
    rule("parts-done", partsOf(w.plan, t).intersect(w.present).forall(u => w.phase.get(u) == Done))
  action subReport(t) = all {
    canSubReport(state, t),
    {
      val w = state
      val h = partsOf(w.plan, t).intersect(w.present).map(u => w.head.get(u)).flatten().union(w.head.get(t))
      recordStep(w.with("head", w.head.set(t, h)).with("phase", w.phase.set(t, Last))
        .with("repairing", w.repairing.exclude(Set(t))), "subReport", arg(t), Set("didSubReport"))
    }
  }

  // R7, R7a: one environment result per head, except for the no-commit fix retry.
  pure def canCiReport(w, t, res) = started(w, t) and
    (w.ci.get(t).res == "none" or w.ci.get(t).at != w.head.get(t)) and
    (res == "pass" or (res == "fail" and w.left.ciFails.get(t) > 0))
  action ciReport(t, res) = all {
    canCiReport(state, t, res),
    {
      val w = state
      val updated = w.with("ci", w.ci.set(t, { at: w.head.get(t), res: res }))
        .with("left", if (res == "fail") w.left.with("ciFails", w.left.ciFails.setBy(t, n => n - 1)) else w.left)
      recordStep(updated, "ciReport", arg(t).with("res", res), Set())
    }
  }

  pure def pendingStep(w, s) = Set(Ready, Active).contains(w.sst.get(s))
  pure def fixEligible(w, t) = {
    val first = firstImpl(w.plan, t)
    if (first == -1) false else
      Set(Run, Last).contains(w.phase.get(t)) and
        (w.phase.get(t) == Last or taskSteps(w.plan, t).exists(s => position(w, s) > position(w, first) and pendingStep(w, s)) or
          (w.pos.get(t) == groups(w.plan, t) - 1 and reportedGroup(w, t) and failedIn(w, t) == Set())) and
        not(implSteps(w.plan, t).exists(s => pendingStep(w, s)))
  }
  // R6, R7a: reserve this failing check/head and tell the implementation agent.
  pure def canStartFix(w, t) = {
    val first = firstImpl(w.plan, t)
    if (first == -1) false else currentCi(w, t, "fail") and w.fix.get(t).st == "none" and w.att.get(first) < 9 and
      rule("fix-eligible", fixEligible(w, t)) and rule("fix-once", not(w.fixedAt.contains((t, w.head.get(t)))))
  }
  action startFix(t) = all {
    canStartFix(state, t),
    {
      val w = state
      val at = w.head.get(t)
      val a = agent(w, firstImpl(w.plan, t))
      recordStep(w.with("fix", w.fix.set(t, noFix.with("st", "wait").with("from", at)))
        .with("fixedAt", w.fixedAt.union(Set((t, at))))
        .with("notices", w.notices.union(Set(notice(w, a, t, "fix", at)))), "startFix", arg(t), Set())
    }
  }

  // R6, R7a: a waiting fix uses the session of the first implementation step.
  pure def canRunFix(w, t) = w.fix.get(t).st == "wait" and
    rule("agent-free", free(w, agent(w, firstImpl(w.plan, t))))
  action runFix(t) = all {
    canRunFix(state, t),
    {
      val first = firstImpl(state.plan, t)
      recordStep(state.with("fix", state.fix.setBy(t, f => f.with("st", "run")))
        .with("att", state.att.setBy(first, n => n + 1)), "runFix", arg(t), Set())
    }
  }

  // R7a: a fix may write or ask CI to run once more with no write.
  pure def canEndFix(w, t, _push) = w.fix.get(t).st == "run"
  action endFix(t, pushes) = all {
    canEndFix(state, t, pushes),
    {
      val w = state
      val first = firstImpl(w.plan, t)
      val written = addIf(pushes, first * 10 + w.att.get(first))
      val updated = w.with("fix", w.fix.setBy(t, f => f.with("st", "ended").with("pushed", pushes)))
        .with("head", w.head.setBy(t, h => h.union(written))).with("commits", w.commits.union(written))
        .with("ci", if (pushes) w.ci else w.ci.set(t, noCi))
      recordStep(updated, "endFix", arg(t).with("push", pushes), Set(if (pushes) "didFix" else "didFixNoCommit"))
    }
  }

  // R7a: drain active steps, then apply the first applicable return rule.
  pure def canAfterFix(w, t) = w.fix.get(t).st == "ended" and
    rule("fix-drained", not(activeSteps(w).exists(s => task(w, s) == t)))
  action afterFix(t) = all {
    canAfterFix(state, t),
    {
      val w = state
      val f = w.fix.get(t)
      val first = firstImpl(w.plan, t)
      val after = implPos(w.plan, first) + 1
      val failures = failedIn(w, t).filter(s => not(w.rep.get(s).toFix))
      val locals = failures.map(s => localReturn(w, s))
      val dest = earliest(locals.union(addIf(f.pushed or f.gotRep, after)))
      val cannotReturn = failures.exists(s => localReturn(w, s) < 0 and w.rep.get(s).failed == Set())
      val fixRead = f.from.union(addIf(f.pushed, first * 10 + w.att.get(first)))
      val resumed = w.with("fix", w.fix.set(t, noFix))
        .with("repairing", if (first == lastImpl(w.plan, t)) w.repairing.exclude(Set(t)) else w.repairing)
      val cleared = if (f.pushed or f.gotRep) resumed
        .with("rep", resumed.rep.set(first, noRep.with("ok", true).with("rd", fixRead))) else resumed
      val fixReturn = if (dest >= 0) enter(cleared, t, dest) else cleared
      val ownFailed = failures.exists(s => w.rep.get(s).failed.contains(t))
      val updated = if (cannotReturn and reportedGroup(w, t)) stopOne(cleared, t)
        // External failures or incomplete groups still reach their report barrier.
        else if (externalFailures(w, t) != Set() or (failures != Set() and not(reportedGroup(w, t))))
          cleared.with("fix", w.fix.set(t, f.with("st", "drain")))
        else if (ownFailed) tellFailure(fixReturn.with("repairing", fixReturn.repairing.union(Set(t))), t, w.base.get(t))
        else fixReturn
      recordStep(updated, "afterFix", arg(t), addIf(updated.phase.get(t) == Stopped, "didStopNoReturn")
        .union(addIf(ownFailed and updated.fix.get(t).st == "none" and updated.phase.get(t) == Run,
          "didReturnAfterAttestation")))
    }
  }

  // R7a: when no fix can start, tell the owner at most once per failing head.
  pure def canCiNotice(w, t) = started(w, t) and currentCi(w, t, "fail") and
    not(openFix(w, t)) and not(canStartFix(w, t)) and
    rule("ci-notice-once", not(w.notices.contains(ownerNotice(w, t, "ci-failed"))))
  action ciNotice(t) = all {
    canCiNotice(state, t),
    recordStep(state.with("notices", state.notices.union(Set(ownerNotice(state, t, "ci-failed")))),
      "ciNotice", arg(t), Set())
  }

  // R16: stop a task and end its unfinished descendants' work without changing sessions.
  pure def canStop(w, t) = w.left.stops > 0 and w.present.contains(t) and
    w.phase.get(t) != Stopped and rule("preserve-done", w.phase.get(t) != Done)
  action stop(t) = all {
    canStop(state, t),
    {
      val w = state
      val affected = subtree(w.plan, t).intersect(w.present).filter(u => w.phase.get(u) != Done)
      val updated = affected.fold(w, (x, u) => stopOne(x, u))
        .with("left", w.left.with("stops", w.left.stops - 1))
      recordStep(updated, "stop", arg(t), Set())
    }
  }

  // R16: a later plan version restarts a stopped task at its first group.
  pure def canRestart(w, t) = w.left.versions > 0 and rule("restart-stopped", w.phase.get(t) == Stopped)
  action restart(t) = all {
    canRestart(state, t),
    {
      val w = state
      val affected = subtree(w.plan, t).intersect(w.present).filter(u => w.phase.get(u) == Stopped)
      val steps = affected.map(u => taskSteps(w.plan, u)).flatten()
      val updated = w.with("phase", affected.fold(w.phase, (m, u) => m.set(u, Wait)))
        .with("pos", affected.fold(w.pos, (m, u) => m.set(u, -1)))
        .with("offers", affected.fold(w.offers, (m, u) => m.set(u, Set())))
        .with("passes", w.passes.filter(v => not(steps.contains(v.step)) or w.phase.get(v.target) == Done))
        .with("restarted", w.restarted.union(affected)).with("left", w.left.with("versions", w.left.versions - 1))
      recordStep(updated, "restart", arg(t), Set("didStopAndRestart"))
    }
  }

  // R22, R23: a merger or retro reports a defect without returning the task.
  pure def canReportDefect(w, t) = w.left.defects > 0 and
    rule("defect-after-last", Set(Merging, Done).contains(w.phase.get(t)))
  action reportDefect(t) = all {
    canReportDefect(state, t),
    recordStep(state.with("defects", state.defects + 1).with("left", state.left.with("defects", state.left.defects - 1))
      .with("notices", state.notices.union(Set(notice(state, 0, t, "defect", state.head.get(t))))),
      "reportDefect", arg(t), Set("didDefect"))
  }

  pure def allDone(w) = w.present.forall(t => w.phase.get(t) == Done)
  pure def allCiPass(w) = w.present.forall(t => currentCi(w, t, "pass"))

  // R22: the next change consumes the waiting defect after all work is done.
  pure def canNextChange(w) = w.defects > 0 and rule("next-change-done", allDone(w))
  action nextChange = all {
    canNextChange(state),
    recordStep(state.with("defects", state.defects - 1), "nextChange", arg(-1), Set("didNextChange"))
  }

  // R22: a merge closes a task, not the issue.
  pure def canClose(w) = not(w.closed) and rule("close-done", allDone(w)) and
    rule("close-ci", allCiPass(w)) and rule("close-no-defect", w.defects == 0)
  action close = all { canClose(state), recordStep(state.with("closed", true), "close", arg(-1), Set("didClose")) }

  // Enumerate enabled argument tuples before drawing one. Sampling an arbitrary
  // task for each branch can otherwise end a simulation while another task can run.
  pure def enabledWork(w: WorkflowState): Set[(str, Args)] = {
    if (w.closed) Set() else {
      val tasks = taskIds(w.plan).map(t => {
        pure def offerAction(name, c) = addIf(c, (name, arg(t)))
        Set(
          offerAction("startTask", canStartTask(w, t)),
          offerAction("settle", canSettle(w, t)),
          offerAction("rejoin", canRejoin(w, t)),
          offerAction("tellAttested", canTellAttested(w, t)),
          offerAction("takeHead", canTakeHead(w, t)),
          offerAction("lastDone", canLastDone(w, t)),
          offerAction("merge", canMerge(w, t)),
          offerAction("refuseMerge", canRefuseMerge(w, t)),
          offerAction("subReport", canSubReport(w, t)),
          offerAction("startFix", canStartFix(w, t)),
          offerAction("runFix", canRunFix(w, t)),
          offerAction("afterFix", canAfterFix(w, t)),
          offerAction("ciNotice", canCiNotice(w, t)),
          offerAction("stop", canStop(w, t)),
          offerAction("restart", canRestart(w, t)),
          offerAction("reportDefect", canReportDefect(w, t)),
          Set("pass", "fail").filter(res => canCiReport(w, t, res)).map(res => ("ciReport", arg(t).with("res", res))),
          Set(false, true).filter(b => canEndFix(w, t, b)).map(b => ("endFix", arg(t).with("push", b)))
        ).flatten()
      }).flatten()
      val steps = stepIds(w.plan).map(s => {
        val reports = if (w.sst.get(s) != Active) Set() else
          Set(false, true).filter(b => canPass(w, s, b)).map(b => ("pass", arg(s).with("push", b)))
        val failures = if (w.sst.get(s) != Active or w.nfail.get(s) >= K) Set() else
          failureTargets(w, s).map(js => returnChoices(w, s).filter(g => canFail(w, s, js, g))
            .map(g => ("fail", arg(s).with("targets", js).with("ret", g)))).flatten()
        reports.union(failures).union(addIf(canAcquire(w, s), ("acquire", arg(s))))
      }).flatten()
      tasks.union(steps).union(addIf(canNextChange(w), ("nextChange", arg(-1))))
        .union(addIf(canClose(w), ("close", arg(-1))))
    }
  }
  pure def workEnabled(w) = enabledWork(w) != Set()
  pure def stoppedAndTold(w) = w.present.exists(t => w.phase.get(t) == Stopped and
    w.notices.exists(n => n.task == t and n.to == owner(w.plan, t) and n.what == "stopped"))
  pure def notifiedStop(w) = stoppedAndTold(w) and not(workEnabled(w))

  // R7, R22 and issue R2 Completion: stutter only at an accepted end.
  pure def canStutter(w) = rule("terminal-stutter", w.closed or notifiedStop(w))
  action stutter = all {
    canStutter(state), state' = state, viol' = viol, did' = did,
    lastAction' = "stutter", lastArgs' = arg(-1)
  }
  pure def anyEnabled(w) = workEnabled(w) or canStutter(w)

  action step = any {
    {
      val choices = enabledWork(state)
      all {
        choices != Set(),
        {
        nondet move = choices.oneOf()
        val a = move._2
        any {
          all { move._1 == "startTask", startTask(a.id) },
          all { move._1 == "acquire", acquire(a.id) },
          all { move._1 == "pass", pass(a.id, a.push) },
          all { move._1 == "fail", reportFailure(a.id, a.targets, a.ret) },
          all { move._1 == "settle", settle(a.id) },
          all { move._1 == "rejoin", rejoin(a.id) },
          all { move._1 == "tellAttested", tellAttested(a.id) },
          all { move._1 == "takeHead", takeHead(a.id) },
          all { move._1 == "lastDone", lastDone(a.id) },
          all { move._1 == "merge", merge(a.id) },
          all { move._1 == "refuseMerge", refuseMerge(a.id) },
          all { move._1 == "subReport", subReport(a.id) },
          all { move._1 == "ciReport", ciReport(a.id, a.res) },
          all { move._1 == "startFix", startFix(a.id) },
          all { move._1 == "runFix", runFix(a.id) },
          all { move._1 == "endFix", endFix(a.id, a.push) },
          all { move._1 == "afterFix", afterFix(a.id) },
          all { move._1 == "ciNotice", ciNotice(a.id) },
          all { move._1 == "stop", stop(a.id) },
          all { move._1 == "restart", restart(a.id) },
          all { move._1 == "reportDefect", reportDefect(a.id) },
          all { move._1 == "nextChange", nextChange },
          all { move._1 == "close", close }
        }
        }
      }
    },
    stutter
  }

  // Issue R2 Attestation: audit the recorded passes, not the decision guard.
  pure def certificate(w, t, work) = {
    val covering = w.passes.filter(v => v.target == t and work.subseteq(v.rd))
    val own = behavior(w.plan, work).filter(c => task(w, commitStep(c)) == t)
    attestersOf(w.plan, t).forall(s => covering.exists(v => v.step == s)) and
      covering.exists(v => not(own.exists(c => agent(w, commitStep(c)) == v.agent)))
  }
  // Issue R2 Agents: count the actual occupied sessions, including fix attempts.
  pure def distinctAgents(w) = {
    val active = activeSteps(w)
    val fixes = tasksFixing(w)
    val agents = active.map(s => agent(w, s)).union(fixes.map(t => agent(w, firstImpl(w.plan, t))))
    agents.size() == active.size() + fixes.size()
  }
  pure def allowedReady(before: WorkflowState, after: WorkflowState, s: int): bool = {
    val t = task(after, s)
    val p = after.plan
    val earlier = taskSteps(p, t).filter(u => position(after, u) < position(after, s))
    val fixStep = firstImpl(p, t)
    after.phase.get(t) == Run and position(after, s) == after.pos.get(t) and
      (before.phase.get(t) != Wait or (before.present.contains(t) and parentAllows(before, t) and needsAllow(before, t))) and
      earlier.forall(u => after.rep.get(u).ok or (u == fixStep and before.fix.get(t).st == "ended"))
  }
  pure def broken(before: WorkflowState, after: WorkflowState, label: str, args: Args): Set[str] = {
    val ts = taskIds(after.plan)
    val ss = stepIds(after.plan)
    val finished = ts.filter(t => before.phase.get(t) != Done and after.phase.get(t) == Done)
    val merged = ts.filter(t => after.merges.get(t) > before.merges.get(t))
    val newMain = after.mainSet.exclude(before.mainSet)
    val mergedWork = behavior(after.plan, newMain).map(c => task(after, commitStep(c)))
    val checks = Set(
      ("attestedDone", finished.exists(t => implTask(after.plan, t) and not(certificate(after, t, after.head.get(t))))),
      ("attestedMerge", mergedWork.exists(t => {
        val work = after.mainSet.filter(c => task(after, commitStep(c)) == t)
        not(certificate(after, t, work))
      })),
      ("noOwnPass", after.passes.exclude(before.passes).exists(v => behavior(before.plan, v.rd.exclude(before.mainSet))
        .exists(c => before.plan.steps.get(commitStep(c)).agent == v.agent))),
      ("oneStepPerAgent", not(distinctAgents(after))),
      ("onlyAllowedStarts", ss.exists(s => after.sst.get(s) == Ready and
        (before.sst.get(s) != Ready or label == "startTask") and not(allowedReady(before, after, s)))),
      ("startOrder", ts.exists(t => before.phase.get(t) == Wait and after.phase.get(t) == Run and
        (not(before.present.contains(t)) or not(parentAllows(before, t)) or not(needsAllow(before, t))))),
      ("mergeOrder", merged.exists(t => not(mergesBy(after.plan, t)) or
        not(needsOf(after.plan, t).forall(j => before.phase.get(j) == Done)) or
        newMain != before.head.get(t).exclude(before.mainSet) or
        not(newMain.forall(c => subtree(after.plan, t).union(upstream(after.plan, t)).contains(task(after, commitStep(c)))))
      ) or finished.exists(t => mergesBy(after.plan, t) and not(merged.contains(t)))),
      ("doneStays", ts.exists(t => before.phase.get(t) == Done and after.phase.get(t) != Done)),
      ("noLostWork", not(before.closed) and after.closed and behavior(after.plan, after.commits).exists(c =>
        not(after.mainSet.exists(m => commitStep(m) == commitStep(c) and m >= c)))),
      ("oneFixPerHead", label == "startFix" and before.fixedAt.contains((args.id, before.head.get(args.id)))),
      ("fixAlone", label != "endFix" and after.commits.exclude(before.commits)
        .exists(c => before.fix.get(task(before, commitStep(c))).st == "run")),
      ("oneRetroPerMerge", merged.exists(t => after.retros.get(t) != after.merges.get(t)) or
        (label == "reportDefect" and before.phase != after.phase)),
      ("closeOnlyWhenDone", not(before.closed) and after.closed and
        (not(allDone(after)) or not(allCiPass(after)) or after.defects != 0))
    )
    checks.filter(c => c._2).map(c => c._1)
  }
  pure def stalePass(w) = w.passes.exists(v => not(w.head.get(v.target).subseteq(v.rd)))
  pure def agentWait(w) = stepIds(w.plan).exists(s => w.sst.get(s) == Ready and
    not(w.paused.contains(task(w, s))) and not(free(w, agent(w, s))))
  action recordStep(updated, label, args, events) = all {
    state' = updated, lastAction' = label, lastArgs' = args,
    viol' = viol.union(broken(state, updated, label, args)),
    did' = did.union(events).union(addIf(stalePass(updated), "didStalePass"))
      .union(addIf(agentWait(updated), "didAgentWait"))
      .union(addIf(updated.notices.exclude(state.notices).exists(n => n.what == "attestation-failed"), "didNoticeFailed"))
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
  // INFRA-6542 R2: Completion. Evaluate in the current state, including init.
  invariant completion = anyEnabled(state) or state.closed or notifiedStop(state)
  invariant noSilentStuck = anyEnabled(state) or state.notices != Set()
  invariant restartable = not(state.closed) and state.left.versions > 0 implies
    state.present.filter(t => state.phase.get(t) == Stopped).forall(t => canRestart(state, t))

  observation didMerge = did.contains("didMerge")
  observation didReturnAfterAttestation = did.contains("didReturnAfterAttestation")
  observation didFix = did.contains("didFix")
  observation didFixNoCommit = did.contains("didFixNoCommit")
  observation didStalePass = did.contains("didStalePass")
  observation didSubReport = did.contains("didSubReport")
  observation didAddPart = did.contains("didAddPart")
  observation didStopAndRestart = did.contains("didStopAndRestart")
  observation didRestartedDone = did.contains("didRestartedDone")
  observation didClose = did.contains("didClose")
  observation didNoticeFailed = did.contains("didNoticeFailed")
  observation didTakeHead = did.contains("didTakeHead")
  observation didAgentWait = did.contains("didAgentWait")
  observation didRetro = did.contains("didRetro")
  observation didMergeRefused = did.contains("didMergeRefused")
  observation didDefect = did.contains("didDefect")
  observation didNextChange = did.contains("didNextChange")
  observation didStopNoReturn = did.contains("didStopNoReturn")
  observation didEarlyStart = did.contains("didEarlyStart")
  observation didJoinedReturn = did.contains("didJoinedReturn")
}
