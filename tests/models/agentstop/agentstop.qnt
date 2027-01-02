module agentstop {
  pure val SESSIONS = Set("P", "C1", "C2", "G")
  pure val REQUESTS = Set("P1", "P2", "C1")
  pure def parent(s: str): str = if (s == "G") "C1" else if (s == "C1" or s == "C2") "P" else ""
  pure def origin(r: str): str = if (r == "C1") "C1" else "P"
  pure def below(s: str, a: str): bool = s == a or parent(s) == a or (s == "G" and a == "P")
  pure def ancestors(s: str): Set[str] = SESSIONS.filter(a => a != s and below(s, a))

  var created: Set[str]
  var active: Set[str]
  var requested: Set[str]
  var pending: str -> Set[str]
  var holds: str -> Set[str]
  var scope: str -> Set[str]
  var completed: str -> Set[str]
  var acknowledged: str -> Set[str]
  var treeAtRequest: str -> Set[str]
  var delegated: str -> (str -> str)
  var acknowledgedRequest: str -> (str -> str)
  var holdRead: str -> Set[str]
  var holdReadSet: Set[str]
  var waiting: Set[str]
  var working: Set[str]
  var drivers: Set[str]
  var badStart: bool
  var badCreate: bool
  var continued: bool

  action keepTree = all { created' = created, active' = active, requested' = requested, pending' = pending, holds' = holds, scope' = scope, completed' = completed, acknowledged' = acknowledged, treeAtRequest' = treeAtRequest, delegated' = delegated, acknowledgedRequest' = acknowledgedRequest, holdRead' = holdRead, holdReadSet' = holdReadSet }
  action keepWork = all { waiting' = waiting, working' = working, drivers' = drivers, badStart' = badStart, badCreate' = badCreate, continued' = continued }
  def blocked(s: str): bool = pending.get(s) != Set() or holds.get(s) != Set() or ancestors(s).exists(a => pending.get(a) != Set())
  def stoppingOrigins(s: str): Set[str] = ancestors(s).filter(a => pending.get(a).exists(r => origin(r) == a))
  def childRequest(s: str, r: str): str =
    if (s == origin(r)) r
    else if (pending.get(s).contains("C1")) "C1"
    else if (pending.get(s).contains("P1")) "P1"
    else if (pending.get(s).contains("P2")) "P2"
    else r

  action init = all {
    created' = Set("P"), active' = Set("P"), requested' = Set(),
    pending' = SESSIONS.mapBy(_ => Set()), holds' = SESSIONS.mapBy(_ => Set()),
    scope' = REQUESTS.mapBy(_ => Set()), completed' = REQUESTS.mapBy(_ => Set()),
    acknowledged' = REQUESTS.mapBy(_ => Set()), treeAtRequest' = REQUESTS.mapBy(_ => Set()),
    delegated' = REQUESTS.mapBy(_ => SESSIONS.mapBy(_ => "")),
    acknowledgedRequest' = REQUESTS.mapBy(_ => SESSIONS.mapBy(_ => "")),
    holdRead' = SESSIONS.mapBy(_ => Set()), holdReadSet' = Set(),
    waiting' = Set(), working' = Set(), drivers' = Set(),
    badStart' = false, badCreate' = false, continued' = false,
  }

  action create(s: str): bool = all {
    s != "P", not(created.contains(s)), created.contains(parent(s)),
    not(blocked(parent(s))),
    created' = created.union(Set(s)), active' = active.union(Set(s)).union(ancestors(s)),
    badCreate' = (badCreate or blocked(parent(s))),
    requested' = requested, pending' = pending, holds' = holds, scope' = scope,
    completed' = completed, acknowledged' = acknowledged, treeAtRequest' = treeAtRequest, delegated' = delegated, acknowledgedRequest' = acknowledgedRequest,
    holdRead' = holdRead, holdReadSet' = holdReadSet,
    waiting' = waiting, working' = working, drivers' = drivers,
    badStart' = badStart, continued' = continued,
  }

  action request(r: str): bool = all {
    not(requested.contains(r)), created.contains(origin(r)),
    r == "P2" implies requested.contains("P1"),
    val tree = active.union(Set(origin(r))).filter(s => below(s, origin(r)))
    val asks = SESSIONS.mapBy(s => if (tree.contains(s)) childRequest(s, r) else "")
    all {
      requested' = requested.union(Set(r)), scope' = scope.set(r, tree),
      treeAtRequest' = treeAtRequest.set(r, active.union(Set(origin(r))).filter(s => below(s, origin(r)))),
      delegated' = delegated.set(r, asks),
      pending' = SESSIONS.mapBy(s => if (tree.contains(s)) pending.get(s).union(Set(asks.get(s))) else pending.get(s)),
      holds' = SESSIONS.mapBy(s => if (tree.contains(s)) holds.get(s).union(Set(origin(r))) else holds.get(s)),
    },
    created' = created, active' = active, completed' = completed, acknowledged' = acknowledged, acknowledgedRequest' = acknowledgedRequest,
    holdRead' = holdRead, holdReadSet' = holdReadSet,
    keepWork,
  }

  action wake(s: str): bool = all {
    created.contains(s), not(working.contains(s)),
    not(waiting.contains(s)),
    waiting' = waiting.union(Set(s)),
    holds' = holds.set(s, holds.get(s).union(stoppingOrigins(s))),
    created' = created, active' = active.union(Set(s)).union(ancestors(s)), requested' = requested, pending' = pending, scope' = scope,
    completed' = completed, acknowledged' = acknowledged, treeAtRequest' = treeAtRequest, delegated' = delegated, acknowledgedRequest' = acknowledgedRequest,
    holdRead' = holdRead, holdReadSet' = holdReadSet,
    working' = working, drivers' = drivers, badStart' = badStart, badCreate' = badCreate, continued' = continued,
  }

  action start(s: str): bool = all {
    created.contains(s), waiting.contains(s), not(working.contains(s)), not(blocked(s)),
    waiting' = waiting.exclude(Set(s)), working' = working.union(Set(s)), drivers' = drivers.union(Set(s)),
    badStart' = (badStart or blocked(s)),
    continued' = (continued or (s == "P" and completed.get("P1").contains("P"))),
    badCreate' = badCreate, keepTree,
  }

  action endWork(s: str): bool = all {
    working.contains(s),
    working' = working.exclude(Set(s)), drivers' = drivers.exclude(Set(s)),
    waiting' = waiting, badStart' = badStart, badCreate' = badCreate, continued' = continued,
    keepTree,
  }

  action driverCrash(s: str): bool = all {
    drivers.contains(s), drivers' = drivers.exclude(Set(s)),
    waiting' = waiting, working' = working, badStart' = badStart, badCreate' = badCreate, continued' = continued,
    keepTree,
  }

  action driverResume(s: str): bool = all {
    working.contains(s), not(drivers.contains(s)), drivers' = drivers.union(Set(s)),
    waiting' = waiting, working' = working, badStart' = badStart, badCreate' = badCreate, continued' = continued,
    keepTree,
  }

  action complete(s: str, r: str): bool = all {
    requested.contains(r), scope.get(r).contains(s), pending.get(s).contains(r),
    not(working.contains(s)),
    REQUESTS.forall(q => (requested.contains(q) and delegated.get(q).get(s) == r) implies
      scope.get(q).filter(c => parent(c) == s).subseteq(acknowledged.get(q))),
    val remaining = pending.get(s).exclude(Set(r))
    val release = s == origin(r) and remaining.filter(q => origin(q) == s) == Set()
    all {
      pending' = pending.set(s, remaining),
      completed' = REQUESTS.mapBy(q => if (requested.contains(q) and delegated.get(q).get(s) == r) completed.get(q).union(Set(s)) else completed.get(q)),
      acknowledged' = REQUESTS.mapBy(q => if (requested.contains(q) and delegated.get(q).get(s) == r and s != origin(q)) acknowledged.get(q).union(Set(s)) else acknowledged.get(q)),
      acknowledgedRequest' = REQUESTS.mapBy(q => SESSIONS.mapBy(c =>
        if (c == s and requested.contains(q) and delegated.get(q).get(s) == r and s != origin(q)) r
        else acknowledgedRequest.get(q).get(c))),
      holds' = if (release) SESSIONS.mapBy(x => holds.get(x).exclude(Set(s))) else holds,
    },
    created' = created, active' = active, requested' = requested, scope' = scope, treeAtRequest' = treeAtRequest, delegated' = delegated,
    holdRead' = holdRead, holdReadSet' = holdReadSet, keepWork,
  }

  action observeHolds(s: str): bool = all {
    created.contains(s), not(holdReadSet.contains(s)),
    holdRead' = holdRead.set(s, stoppingOrigins(s)), holdReadSet' = holdReadSet.union(Set(s)),
    created' = created, active' = active, requested' = requested, pending' = pending, holds' = holds, scope' = scope,
    completed' = completed, acknowledged' = acknowledged, treeAtRequest' = treeAtRequest, delegated' = delegated, acknowledgedRequest' = acknowledgedRequest, keepWork,
  }

  action becomeIdle(s: str): bool = all {
    s != "P", active.contains(s), not(working.contains(s)), not(waiting.contains(s)),
    pending.get(s) == Set(), holds.get(s) == Set(),
    active.filter(c => parent(c) == s) == Set(),
    active' = active.exclude(Set(s)),
    created' = created, requested' = requested, pending' = pending, holds' = holds, scope' = scope,
    completed' = completed, acknowledged' = acknowledged, treeAtRequest' = treeAtRequest, delegated' = delegated, acknowledgedRequest' = acknowledgedRequest,
    holdRead' = holdRead, holdReadSet' = holdReadSet, keepWork,
  }

  action step = any {
    nondet s = SESSIONS.oneOf()
    nondet r = REQUESTS.oneOf()
    any { create(s), request(r), wake(s), start(s), endWork(s), driverCrash(s), driverResume(s), complete(s, r), observeHolds(s), becomeIdle(s) }
  }

  val RootCompletesAfterTree = REQUESTS.forall(r => completed.get(r).contains(origin(r)) implies treeAtRequest.get(r).subseteq(completed.get(r)))
  val NoNewWorkWhileHeld = not(badStart) and SESSIONS.forall(s =>
    pending.get(s).forall(r => holds.get(s).contains(origin(r))))
  val NoChildAfterRequest = not(badCreate)
  val AckNamesItsRequest = REQUESTS.forall(r =>
    acknowledged.get(r).subseteq(completed.get(r)) and not(acknowledged.get(r).contains(origin(r))) and
    acknowledged.get(r).forall(s => acknowledgedRequest.get(r).get(s) == delegated.get(r).get(s)))
  val NoCompleteBeforeRecord = REQUESTS.forall(r => completed.get(r).subseteq(scope.get(r)) and (completed.get(r) != Set() implies requested.contains(r)))
  val NoHoldWithoutStop = SESSIONS.forall(s => holds.get(s).forall(o => pending.get(o) != Set()))

  val treeStoppedThenContinued = continued and completed.get("P1").contains("P")
  val secondStopKeptTheHold = completed.get("P1").contains("P") and pending.get("P").contains("P2") and created.contains("C1") and holds.get("C1").contains("P")
  val idleRootWaitedForChild = pending.get("P") != Set() and not(working.contains("P")) and working.exists(s => s != "P")

  run overlappingStopsThenContinueTest =
    init
      .then(create("C1"))
      .then(create("C2"))
      .then(create("G"))
      .then(wake("G"))
      .then(start("G"))
      .then(request("P1"))
      .expect(idleRootWaitedForChild)
      .then(request("P2"))
      .expect(delegated.get("P2").get("C1") == "P1" and delegated.get("P2").get("G") == "P1" and pending.get("C1") == Set("P1"))
      .then(endWork("G"))
      .then(complete("G", "P1"))
      .then(complete("C1", "P1"))
      .then(complete("C2", "P1"))
      .then(complete("P", "P1"))
      .expect(secondStopKeptTheHold and NoHoldWithoutStop)
      .then(complete("P", "P2"))
      .then(wake("P"))
      .then(start("P"))
      .expect(treeStoppedThenContinued and RootCompletesAfterTree and NoNewWorkWhileHeld and NoHoldWithoutStop)

  run childAndParentStopsTest =
    init
      .then(create("C1"))
      .then(create("G"))
      .then(request("P1"))
      .then(request("C1"))
      .then(complete("G", "P1"))
      .then(complete("C1", "C1"))
      .expect(holds.get("G") == Set("P") and pending.get("P").contains("P1"))
      .then(complete("C1", "P1"))
      .then(complete("P", "P1"))
      .expect(RootCompletesAfterTree and AckNamesItsRequest and NoCompleteBeforeRecord and NoHoldWithoutStop)

  run inheritedRequestIsNotAnOriginTest =
    init
      .then(create("C1"))
      .then(create("G"))
      .then(request("P1"))
      .then(wake("G"))
      .then(complete("G", "P1"))
      .then(complete("C1", "P1"))
      .expect(holds.get("G") == Set("P") and NoHoldWithoutStop)
      .then(complete("P", "P1"))
      .expect(NoHoldWithoutStop)

  run idleGrandchildWakeIsHeldAndReleasedTest =
    init
      .then(create("C1"))
      .then(create("G"))
      .then(becomeIdle("G"))
      .then(becomeIdle("C1"))
      .then(request("P1"))
      .then(wake("G"))
      .expect(scope.get("P1") == Set("P") and holds.get("G") == Set("P") and blocked("G"))
      .then(complete("P", "P1"))
      .expect(holds.get("G") == Set() and NoHoldWithoutStop)
      .then(start("G"))
      .expect(NoNewWorkWhileHeld)

  run holdDecisionRacesReleaseTest =
    init
      .then(create("C1"))
      .then(create("G"))
      .then(becomeIdle("G"))
      .then(becomeIdle("C1"))
      .then(request("P1"))
      .then(observeHolds("G"))
      .then(complete("P", "P1"))
      .then(wake("G"))
      .expect(holds.get("G") == Set() and NoHoldWithoutStop)

  run reusedChildMustWaitForNewDescendantTest =
    init
      .then(create("C1"))
      .then(create("G"))
      .then(request("C1"))
      .then(complete("G", "C1"))
      .then(request("P1"))
      .expect(delegated.get("P1").get("C1") == "C1" and pending.get("G").contains("P1"))
      .then(complete("G", "P1"))
      .then(complete("C1", "C1"))
      .then(complete("P", "P1"))
      .expect(RootCompletesAfterTree and AckNamesItsRequest)
}

module agentstopSim {
  import agentstop as P

  action init = P::init
  action step = P::step

  val RootCompletesAfterTree = P::RootCompletesAfterTree
  val NoNewWorkWhileHeld = P::NoNewWorkWhileHeld
  val NoChildAfterRequest = P::NoChildAfterRequest
  val AckNamesItsRequest = P::AckNamesItsRequest
  val NoCompleteBeforeRecord = P::NoCompleteBeforeRecord
  val NoHoldWithoutStop = P::NoHoldWithoutStop
  val treeStoppedThenContinued = P::treeStoppedThenContinued
  val secondStopKeptTheHold = P::secondStopKeptTheHold
  val idleRootWaitedForChild = P::idleRootWaitedForChild
}
