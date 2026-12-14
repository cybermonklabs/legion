// The capability floor's transitions, for this model and for the later reading-record model.
// CONFIGS gives the initial deployments and the environment's budgets; README.md says what each
// variable stands for in packages/envoy/internal/dispatch/processes.
module floor {
  type Budget = {
    writes: int,
    aborts: int,
    raises: int,
    raisers: Set[str],
    routes: int,
    crashes: int,
    lapses: int,
    failures: int,
    callerStops: int,
  }

  // s1 and s2 name the image each slot serves at the start, or "" for an unused slot.
  type Config = { s1: str, s2: str, budget: Budget }

  // phase: "off" (not run), "down" (stopped; the provider restarts it), "starting" (before
  // admission) or "running" (admitted). w is the open transaction of the process's backend:
  // "idle", "begun" (at the pause point before the gate) or "gated".
  type Proc = {
    image: str,
    phase: str,
    live: bool,
    ready: bool,
    w: str,
    inval: Set[str],
    drawn: int,
    arrived: bool,
  }

  type Standalone = { connected: bool, w: str, inval: Set[str], drawn: int, arrived: bool }
  type Row = { id: int, owner: str, caps: Set[str], gone: bool }
  type Raiser = { phase: str, key: str, cut: int, valid: bool, attempts: int }
  type Route = { phase: str, slot: str, target: str, original: str, read: Set[str] }
  type Op = { stage: str, slot: str, image: str }

  const CONFIGS: Set[Config]

  pure val KEYS = Set("a", "b")
  pure val SLOTS = Set("s1", "s2")
  pure val RAISERS = Set("r1", "r2")
  pure val TARGETS = Set("fa", "fab")
  pure val TOUCHES = Set(Set("a"), Set("b"), Set("a", "b"))
  pure val STANDALONE = "standalone"
  pure val STANDALONE_IMAGE = "fa"
  // The standalone writer always guards its own key, so every write it makes takes the gate.
  pure val STANDALONE_TOUCHES = Set(Set("a"), Set("a", "b"))
  pure val ATTEMPTS = 2

  // "old" stands for P0 and F0, which send no capabilities and never take the writer gate.
  pure def caps(image: str): Set[str] =
    if (image == "fab") Set("a", "b") else if (image == "fa") Set("a") else Set()

  pure def aware(image: str): bool = image == "fa" or image == "fab"

  pure val IDLE_RAISER: Raiser = { phase: "idle", key: "", cut: 0, valid: false, attempts: 0 }
  pure val IDLE_ROUTE: Route = { phase: "idle", slot: "", target: "", original: "", read: Set() }
  pure val NO_OP: Op = { stage: "none", slot: "", image: "" }

  pure def proc(image: str, phase: str, ready: bool): Proc = {
    image: image,
    phase: phase,
    live: phase == "running",
    ready: ready,
    w: "idle",
    inval: Set(),
    drawn: 0,
    arrived: false,
  }

  pure def initialProc(image: str): Proc =
    if (image == "") proc("", "off", false) else proc(image, "running", true)

  var raised: Set[str]
  var debt: str -> bool
  var capacityLost: bool
  var registryHolder: str
  var gateHolder: str
  var gateShared: Set[str]
  var procs: str -> Proc
  var standalone: Standalone
  var rows: Set[Row]
  var nextId: int
  var topId: int
  var raisers: str -> Raiser
  var route: Route
  var op: Op
  var resvOpen: bool
  var left: Budget

  val vars = (
    raised, debt, capacityLost, registryHolder, gateHolder, gateShared, procs, standalone, rows,
    nextId, topId, raisers, route, op, resvOpen, left,
  )

  // ---- What the database and the provider show ----

  def isLive(s: str): bool = procs.get(s).phase == "running" and procs.get(s).live

  def isReady(s: str): bool = isLive(s) and procs.get(s).ready

  def declares(s: str, ks: Set[str]): bool = ks.subseteq(caps(procs.get(s).image))

  // Positive exit evidence: the process has stopped. A lapsed registry row is not evidence.
  def exited(s: str): bool = not(procs.get(s).phase.in(Set("starting", "running")))

  def liveLacking(ks: Set[str]): bool = SLOTS.exists(s => isLive(s) and not(declares(s, ks)))

  def openObligation(ks: Set[str]): bool =
    SLOTS.exists(s => not(declares(s, ks)) and not(exited(s)))

  // An arrival reconciles when its backend declared the keys, or when it is gone: an exited
  // discovered instance's backend, or a standalone backend no longer connected.
  def unreconciled(ks: Set[str], rs: Set[Row]): bool =
    rs.exists(row => not(ks.subseteq(row.caps)) and not(row.gone))

  def gateBusy: bool = gateHolder != "" or gateShared != Set()

  // A write invalidates each key it touches that its build does not know, and each key it knows
  // that was not raised when it read the floor after the gate.
  def invalidated(image: str, touch: Set[str]): Set[str] =
    touch.filter(k => not(caps(image).contains(k)) or not(raised.contains(k)))

  // ---- Properties the model and the reading-record model check ----

  def everyRaisedKeyQualified: bool = KEYS.forall(k => raised.contains(k) implies not(debt.get(k)))

  def everyWriterDeclaresRaised: bool = and {
    SLOTS.forall(s => procs.get(s).phase == "running" implies declares(s, raised)),
    standalone.connected implies raised.subseteq(caps(STANDALONE_IMAGE)),
  }

  def everyDeploymentDeclaresRaised: bool =
    (resvOpen or op.stage != "none") implies and {
      raised.subseteq(caps(route.target)),
      raised.subseteq(caps(route.original)),
    }

  // Serving capacity for a key set: a Live, serving-ready process that declares every key in it.
  def servingReady(ks: Set[str]): bool = SLOTS.exists(s => isReady(s) and declares(s, ks))

  // A stop-first target failed before readiness, and its original image serves again while the
  // route still holds its reservation.
  def originalServesAgain: bool = and {
    resvOpen,
    route.target != route.original,
    op.image == route.original,
    isReady(route.slot),
  }

  // A qualified raise, with serving capacity, meets an open reservation whose target declares its
  // key: the reservation alone must refuse it.
  def qualifiedRaiseMeetsReservation: bool = and {
    resvOpen,
    RAISERS.exists(r => {
      val rr = raisers.get(r)
      and {
        rr.phase == "locking",
        rr.valid,
        caps(route.target).contains(rr.key),
        servingReady(raised.union(Set(rr.key))),
      }
    }),
  }

  // ---- Unchanged groups ----

  action keepFloor = all { raised' = raised, debt' = debt, capacityLost' = capacityLost }
  action keepLocks = all {
    registryHolder' = registryHolder,
    gateHolder' = gateHolder,
    gateShared' = gateShared,
  }
  action keepArrivals = all { rows' = rows, nextId' = nextId, topId' = topId }
  action keepRoute = all { route' = route, op' = op, resvOpen' = resvOpen }

  action init = {
    nondet c = CONFIGS.oneOf()
    all {
      raised' = Set(),
      debt' = KEYS.mapBy(k => false),
      capacityLost' = false,
      registryHolder' = "",
      gateHolder' = "",
      gateShared' = Set(),
      procs' = SLOTS.mapBy(s => initialProc(if (s == "s1") c.s1 else c.s2)),
      standalone' = { connected: false, w: "idle", inval: Set(), drawn: 0, arrived: false },
      rows' = Set(),
      nextId' = 1,
      topId' = 0,
      raisers' = RAISERS.mapBy(r => IDLE_RAISER),
      route' = IDLE_ROUTE,
      op' = NO_OP,
      resvOpen' = false,
      left' = c.budget,
    }
  }

  // A commit that invalidates keys: their predicates stop holding, and so does the qualification
  // of every prepared raise of one of them, which VerifyUnderLock's comparison of the completion
  // record would find.
  action invalidate(ks: Set[str]): bool = all {
    debt' = KEYS.mapBy(k => debt.get(k) or ks.contains(k)),
    raisers' = RAISERS.mapBy(r => {
      val rr = raisers.get(r)
      if (ks.contains(rr.key)) rr.with("valid", false) else rr
    }),
  }

  // A process stops: its backend goes, so its open transaction rolls back and its arrivals are gone.
  action stopProc(s: str, phase: str): bool = all {
    procs' = procs.set(s, proc(procs.get(s).image, phase, false)),
    gateShared' = gateShared.exclude(Set(s)),
    rows' = rows.map(row => if (row.owner == s) row.with("gone", true) else row),
  }

  // ---- Writers ----

  action writerBegin(s: str): bool = {
    val p = procs.get(s)
    all {
      p.phase == "running",
      aware(p.image),
      p.w == "idle",
      left.writes > 0,
      procs' = procs.set(s, p.with("w", "begun")),
      left' = left.with("writes", left.writes - 1),
      keepFloor,
      keepLocks,
      standalone' = standalone,
      keepArrivals,
      raisers' = raisers,
      keepRoute,
    }
  }

  // GuardWrite takes the shared gate, then reads the floor in a fresh statement; the arrival id is
  // drawn inside the gate's hold, the first time the backend writes.
  action writerGuard(s: str, touch: Set[str]): bool = {
    val p = procs.get(s)
    val drawn = if (p.arrived) 0 else nextId
    all {
      p.w == "begun",
      gateHolder == "",
      procs' = procs.set(s, { ...p, w: "gated", inval: invalidated(p.image, touch), drawn: drawn }),
      gateShared' = gateShared.union(Set(s)),
      nextId' = if (p.arrived) nextId else nextId + 1,
      keepFloor,
      registryHolder' = registryHolder,
      gateHolder' = gateHolder,
      standalone' = standalone,
      rows' = rows,
      topId' = topId,
      raisers' = raisers,
      keepRoute,
      left' = left,
    }
  }

  action writerCommit(s: str): bool = {
    val p = procs.get(s)
    all {
      p.w == "gated",
      procs' = procs.set(s, { ...p, w: "idle", inval: Set(), drawn: 0, arrived: p.arrived or p.drawn > 0 }),
      gateShared' = gateShared.exclude(Set(s)),
      rows' = if (p.drawn > 0 and not(KEYS.subseteq(caps(p.image))))
        rows.union(Set({ id: p.drawn, owner: s, caps: caps(p.image), gone: false }))
      else rows,
      topId' = if (p.drawn > topId) p.drawn else topId,
      invalidate(p.inval),
      raised' = raised,
      capacityLost' = capacityLost,
      registryHolder' = registryHolder,
      gateHolder' = gateHolder,
      standalone' = standalone,
      nextId' = nextId,
      keepRoute,
      left' = left,
    }
  }

  action writerAbort(s: str): bool = {
    val p = procs.get(s)
    all {
      p.w.in(Set("begun", "gated")),
      left.aborts > 0,
      procs' = procs.set(s, { ...p, w: "idle", inval: Set(), drawn: 0 }),
      gateShared' = gateShared.exclude(Set(s)),
      left' = left.with("aborts", left.aborts - 1),
      keepFloor,
      registryHolder' = registryHolder,
      gateHolder' = gateHolder,
      standalone' = standalone,
      keepArrivals,
      raisers' = raisers,
      keepRoute,
    }
  }

  // An older build writes with no gate and no arrival, and knows no key.
  action olderWrite(s: str, touch: Set[str]): bool = all {
    procs.get(s).phase == "running",
    not(aware(procs.get(s).image)),
    left.writes > 0,
    left' = left.with("writes", left.writes - 1),
    invalidate(touch),
    raised' = raised,
    capacityLost' = capacityLost,
    keepLocks,
    procs' = procs,
    standalone' = standalone,
    keepArrivals,
    keepRoute,
  }

  // A standalone process of build "fa" has no registry row and no discovered instance: the raise
  // sees it only through its arrivals. It connects with its first guarded write, which takes the
  // gate for its own key "a", stops after a failed write, and starts only while its build declares
  // every raised key (README.md, "Boundary").
  action standaloneGuard(touch: Set[str]): bool = {
    val drawn = if (standalone.arrived) 0 else nextId
    all {
      standalone.w == "idle",
      left.writes > 0,
      gateHolder == "",
      standalone.connected or raised.subseteq(caps(STANDALONE_IMAGE)),
      standalone' = {
        connected: true,
        w: "gated",
        inval: invalidated(STANDALONE_IMAGE, touch),
        drawn: drawn,
        arrived: standalone.arrived,
      },
      gateShared' = gateShared.union(Set(STANDALONE)),
      nextId' = if (standalone.arrived) nextId else nextId + 1,
      left' = left.with("writes", left.writes - 1),
      keepFloor,
      registryHolder' = registryHolder,
      gateHolder' = gateHolder,
      procs' = procs,
      rows' = rows,
      topId' = topId,
      raisers' = raisers,
      keepRoute,
    }
  }

  action standaloneCommit: bool = all {
    standalone.w == "gated",
    standalone' = {
      ...standalone,
      w: "idle",
      inval: Set(),
      drawn: 0,
      arrived: standalone.arrived or standalone.drawn > 0,
    },
    gateShared' = gateShared.exclude(Set(STANDALONE)),
    rows' = if (standalone.drawn > 0)
      rows.union(Set({ id: standalone.drawn, owner: STANDALONE, caps: caps(STANDALONE_IMAGE), gone: false }))
    else rows,
    topId' = if (standalone.drawn > topId) standalone.drawn else topId,
    invalidate(standalone.inval),
    raised' = raised,
    capacityLost' = capacityLost,
    registryHolder' = registryHolder,
    gateHolder' = gateHolder,
    procs' = procs,
    nextId' = nextId,
    keepRoute,
    left' = left,
  }

  action standaloneLeave(failed: bool): bool = all {
    standalone.connected,
    if (failed) standalone.w == "gated" and left.aborts > 0 else standalone.w == "idle",
    standalone' = { connected: false, w: "idle", inval: Set(), drawn: 0, arrived: false },
    gateShared' = gateShared.exclude(Set(STANDALONE)),
    rows' = rows.map(row => if (row.owner == STANDALONE) row.with("gone", true) else row),
    left' = if (failed) left.with("aborts", left.aborts - 1) else left,
    keepFloor,
    registryHolder' = registryHolder,
    gateHolder' = gateHolder,
    procs' = procs,
    nextId' = nextId,
    topId' = topId,
    raisers' = raisers,
    keepRoute,
  }

  // The consumer's own work restores a key's predicate, as a guarded write under the shared gate.
  action backfill(k: str): bool = all {
    debt.get(k),
    gateHolder == "",
    debt' = debt.set(k, false),
    raised' = raised,
    capacityLost' = capacityLost,
    keepLocks,
    procs' = procs,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
    keepRoute,
    left' = left,
  }

  // ---- Raisers ----

  // The commit-safe arrival cut: a try of the exclusive writer gate (busy spends an attempt) that
  // reads the largest committed arrival id; then, outside every lock, the reconciliation of the
  // arrivals at or below the cut, and Qualify.
  action cut(r: str, k: str, attempts: int): bool = {
    val post = raised.union(Set(k))
    val busy = gateBusy
    val retry = { phase: "cutting", key: k, cut: 0, valid: false, attempts: attempts - 1 }
    raisers' = raisers.set(r,
      if (busy) { if (attempts > 1) retry else IDLE_RAISER }
      else if (unreconciled(post, rows.filter(row => row.id <= topId)) or debt.get(k)) IDLE_RAISER
      else { phase: "locking", key: k, cut: topId, valid: true, attempts: attempts })
  }

  action raiseStart(r: str, k: str): bool = all {
    left.raisers.contains(r),
    raisers.get(r).phase == "idle",
    not(raised.contains(k)),
    left.raises > 0,
    cut(r, k, ATTEMPTS),
    left' = left.with("raises", left.raises - 1),
    keepFloor,
    keepLocks,
    procs' = procs,
    standalone' = standalone,
    keepArrivals,
    keepRoute,
  }

  action raiseRetry(r: str): bool = all {
    raisers.get(r).phase == "cutting",
    cut(r, raisers.get(r).key, raisers.get(r).attempts),
    keepFloor,
    keepLocks,
    procs' = procs,
    standalone' = standalone,
    keepArrivals,
    keepRoute,
    left' = left,
  }

  // The raise's fresh statements, run under registry_lock and the exclusive writer gate.
  def raiseAllowed(k: str, cut: int): bool = {
    val post = raised.union(Set(k))
    and {
      not(resvOpen),
      not(liveLacking(post)),
      SLOTS.exists(s => isReady(s) and declares(s, post)),
      not(unreconciled(post, rows.filter(row => row.id > cut))),
      not(openObligation(post)),
    }
  }

  // One READ COMMITTED transaction: try registry_lock, then try the exclusive writer gate; busy
  // rolls back and retries from the cut, rerunning Qualify. VerifyUnderLock then compares the
  // completion record Qualify returned; an invalid marker also rolls back and retries.
  action raiseCommit(r: str): bool = {
    val rr = raisers.get(r)
    val post = raised.union(Set(rr.key))
    val locksBusy = registryHolder != "" or gateBusy
    val markerValid = rr.valid
    val outcome =
      if (locksBusy) "busy"
      else if (not(markerValid)) "invalid"
      else if (raiseAllowed(rr.key, rr.cut)) "raised"
      else "refused"
    val retry = { phase: "cutting", key: rr.key, cut: 0, valid: false, attempts: rr.attempts - 1 }
    all {
      rr.phase == "locking",
      raised' = if (outcome == "raised") raised.union(Set(rr.key)) else raised,
      capacityLost' = (capacityLost or (outcome == "raised" and not(servingReady(post)))),
      raisers' = raisers.set(r,
        if (outcome.in(Set("busy", "invalid")) and rr.attempts > 1) retry else IDLE_RAISER),
      registryHolder' = registryHolder,
      gateHolder' = gateHolder,
      debt' = debt,
      gateShared' = gateShared,
      procs' = procs,
      standalone' = standalone,
      keepArrivals,
      keepRoute,
      left' = left,
    }
  }

  // ---- Processes ----

  // Admission under registry_lock; the trigger refuses an older build the same way.
  action admit(s: str): bool = {
    val p = procs.get(s)
    all {
      p.phase == "starting",
      registryHolder == "",
      procs' = procs.set(s, if (declares(s, raised)) proc(p.image, "running", false) else proc(p.image, "down", false)),
      keepFloor,
      keepLocks,
      standalone' = standalone,
      keepArrivals,
      raisers' = raisers,
      keepRoute,
      left' = left,
    }
  }

  // MarkServing binds readiness to the admitted process's serving incarnation.
  action markReady(s: str): bool = all {
    isLive(s),
    not(procs.get(s).ready),
    procs' = procs.set(s, procs.get(s).with("ready", true)),
    keepFloor,
    keepLocks,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
    keepRoute,
    left' = left,
  }

  action failReadiness(s: str): bool = all {
    procs.get(s).phase == "running",
    not(procs.get(s).ready),
    left.failures > 0,
    stopProc(s, "down"),
    left' = left.with("failures", left.failures - 1),
    keepFloor,
    registryHolder' = registryHolder,
    gateHolder' = gateHolder,
    standalone' = standalone,
    nextId' = nextId,
    topId' = topId,
    raisers' = raisers,
    keepRoute,
  }

  // The heartbeat times out while the process keeps running and writing.
  action lapse(s: str): bool = all {
    isLive(s),
    left.lapses > 0,
    procs' = procs.set(s, procs.get(s).with("live", false)),
    left' = left.with("lapses", left.lapses - 1),
    keepFloor,
    keepLocks,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
    keepRoute,
  }

  // A lapsed row's rejoin passes admission's check again; a refused process stops.
  action rejoin(s: str): bool = {
    val p = procs.get(s)
    all {
      p.phase == "running",
      not(p.live),
      registryHolder == "",
      if (declares(s, raised)) all {
        procs' = procs.set(s, p.with("live", true)),
        gateShared' = gateShared,
        rows' = rows,
      } else stopProc(s, "down"),
      keepFloor,
      registryHolder' = registryHolder,
      gateHolder' = gateHolder,
      standalone' = standalone,
      nextId' = nextId,
      topId' = topId,
      raisers' = raisers,
      keepRoute,
      left' = left,
    }
  }

  // A crash of a ready server: the protocol does not promise availability across it.
  action crash(s: str): bool = all {
    procs.get(s).phase == "running",
    left.crashes > 0,
    stopProc(s, "down"),
    left' = left.with("crashes", left.crashes - 1),
    keepFloor,
    registryHolder' = registryHolder,
    gateHolder' = gateHolder,
    standalone' = standalone,
    nextId' = nextId,
    topId' = topId,
    raisers' = raisers,
    keepRoute,
  }

  // The provider restarts a stopped process with the same image, outside any route.
  action restart(s: str): bool = all {
    procs.get(s).phase == "down",
    op.stage == "none" or op.slot != s,
    procs' = procs.set(s, proc(procs.get(s).image, "starting", false)),
    keepFloor,
    keepLocks,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
    keepRoute,
    left' = left,
  }

  // ---- Routes, reservations and the provider ----

  // Preflight, step 1: `floor check` of the exact target, outside every lock.
  action routeCheck(s: str, t: str): bool = all {
    route.phase == "idle",
    left.routes > 0,
    procs.get(s).phase == "running",
    route' = if (raised.subseteq(caps(t)))
      { phase: "checked", slot: s, target: t, original: procs.get(s).image, read: raised }
    else IDLE_ROUTE,
    left' = left.with("routes", left.routes - 1),
    keepFloor,
    keepLocks,
    procs' = procs,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
    op' = op,
    resvOpen' = resvOpen,
  }

  // Preflight, step 2: OpenReservation takes registry_lock and rereads the floor, so a raise that
  // committed after the check refuses the target here, before any capacity-removing side effect.
  action routeReserve: bool = {
    val allowed = raised.subseteq(caps(route.target))
    all {
      route.phase == "checked",
      registryHolder == "",
      route' = if (allowed) route.with("phase", "applying") else IDLE_ROUTE,
      resvOpen' = allowed,
      op' = if (allowed) { stage: "stop", slot: route.slot, image: route.target } else NO_OP,
      keepFloor,
      keepLocks,
      procs' = procs,
      standalone' = standalone,
      keepArrivals,
      raisers' = raisers,
      left' = left,
    }
  }

  // The provider's stop-first replacement, later than the route asks for it: RevokeServing and
  // the stop, then the start of the operation's image.
  action providerStop: bool = all {
    op.stage == "stop",
    stopProc(op.slot, "off"),
    op' = op.with("stage", "start"),
    keepFloor,
    registryHolder' = registryHolder,
    gateHolder' = gateHolder,
    standalone' = standalone,
    nextId' = nextId,
    topId' = topId,
    raisers' = raisers,
    route' = route,
    resvOpen' = resvOpen,
    left' = left,
  }

  action providerStart: bool = all {
    op.stage == "start",
    procs' = procs.set(op.slot, proc(op.image, "starting", false)),
    op' = op.with("stage", "started"),
    keepFloor,
    keepLocks,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
    route' = route,
    resvOpen' = resvOpen,
    left' = left,
  }

  // The route closes its reservation once the operation's image is admitted and serving-ready.
  action routeSettle: bool = all {
    route.phase == "applying",
    op.stage == "started",
    isReady(op.slot),
    procs.get(op.slot).image == op.image,
    route' = IDLE_ROUTE,
    op' = NO_OP,
    resvOpen' = false,
    keepFloor,
    keepLocks,
    procs' = procs,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
    left' = left,
  }

  // A stop-first target that fails before readiness: the route keeps its reservation and starts
  // the original image again under the unchanged floor.
  action routeRecover: bool = all {
    route.phase == "applying",
    op.stage == "started",
    procs.get(op.slot).phase == "down",
    op' = { stage: "start", slot: route.slot, image: route.original },
    route' = route,
    resvOpen' = resvOpen,
    keepFloor,
    keepLocks,
    procs' = procs,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
    left' = left,
  }

  // The route's caller stops; its provider operation goes on, and no timeout closes the reservation.
  action callerStops: bool = all {
    route.phase == "applying",
    left.callerStops > 0,
    route' = route.with("phase", "orphaned"),
    resvOpen' = resvOpen,
    op' = op,
    left' = left.with("callerStops", left.callerStops - 1),
    keepFloor,
    keepLocks,
    procs' = procs,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
  }

  // A rerun of the same provider operation: OpenReservation finds the reservation the failed run
  // left open, and the route resumes that operation.
  action routeRerun: bool = all {
    route.phase == "orphaned",
    resvOpen,
    registryHolder == "",
    route' = route.with("phase", "applying"),
    op' = op,
    resvOpen' = resvOpen,
    keepFloor,
    keepLocks,
    procs' = procs,
    standalone' = standalone,
    keepArrivals,
    raisers' = raisers,
    left' = left,
  }

  // ---- Steps ----

  action writerStep = {
    nondet s = SLOTS.oneOf()
    nondet touch = TOUCHES.oneOf()
    any { writerBegin(s), writerGuard(s, touch), writerCommit(s), writerAbort(s), olderWrite(s, touch) }
  }

  action standaloneStep = {
    nondet touch = STANDALONE_TOUCHES.oneOf()
    nondet failed = Set(false, true).oneOf()
    any { standaloneGuard(touch), standaloneCommit, standaloneLeave(failed) }
  }

  action consumerStep = {
    nondet k = KEYS.oneOf()
    backfill(k)
  }

  action raiserStep = {
    nondet r = RAISERS.oneOf()
    nondet k = KEYS.oneOf()
    any { raiseStart(r, k), raiseRetry(r), raiseCommit(r) }
  }

  action processStep = {
    nondet s = SLOTS.oneOf()
    any { admit(s), markReady(s), failReadiness(s), lapse(s), rejoin(s), crash(s), restart(s) }
  }

  action routeStep = {
    nondet s = SLOTS.oneOf()
    nondet t = TARGETS.oneOf()
    any {
      routeCheck(s, t), routeReserve, providerStop, providerStart, routeSettle, routeRecover,
      callerStops, routeRerun,
    }
  }

  action step = any { writerStep, standaloneStep, consumerStep, raiserStep, processStep, routeStep }

  // ---- Fairness ----

  // The steps weak fairness covers. Environment choices are not among them: a write, a raise or
  // a route starting, an abort, a crash, a lapse, a failed readiness and a caller stopping. Each of
  // those has a budget, so every behaviour becomes quiescent.
  action writerProgress(s: str): bool = {
    nondet touch = TOUCHES.oneOf()
    any { writerGuard(s, touch), writerCommit(s) }
  }

  action raiserProgress(r: str): bool = any { raiseRetry(r), raiseCommit(r) }

  action processProgress(s: str): bool = any { admit(s), markReady(s), rejoin(s), restart(s) }

  // Eventual provider resolution: the provider carries out each operation it was given, and a
  // route or its rerun follows it to settlement or recovery.
  action deploymentProgress: bool = any { providerStop, providerStart, routeSettle, routeRecover, routeRerun }

  temporal fairness = and {
    weakFair(writerProgress("s1"), vars),
    weakFair(writerProgress("s2"), vars),
    weakFair(standaloneCommit, vars),
    weakFair(raiserProgress("r1"), vars),
    weakFair(raiserProgress("r2"), vars),
    weakFair(processProgress("s1"), vars),
    weakFair(processProgress("s2"), vars),
    weakFair(deploymentProgress, vars),
  }

  def inTxn(s: str): bool = procs.get(s).w != "idle"

  def raising(r: str): bool = raisers.get(r).phase != "idle"

  // ---- Progress under fairness ----

  // A deadlocked path does not pass by committing no raise: its writers or its raise never end.
  temporal everyWriterFinishes = fairness implies and {
    SLOTS.forall(s => always(inTxn(s) implies eventually(not(inTxn(s))))),
    always(standalone.w != "idle" implies eventually(standalone.w == "idle")),
  }

  temporal everyRaiseEnds =
    fairness implies RAISERS.forall(r => always(raising(r) implies eventually(not(raising(r)))))

  temporal everyReservationCloses = fairness implies always(resvOpen implies eventually(not(resvOpen)))

  temporal servingKeepsResuming = fairness implies always(eventually(servingReady(raised)))
}
