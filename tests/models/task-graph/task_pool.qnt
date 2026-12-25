// -*- mode: Bluespec; -*-
/// INFRA-3570's brief (tasks-replace-steps-brief-md version 34), rule 13: "The receiver only hands
/// over. ... A fixed number of workers reads and decides, one worker for one issue at a time, and one
/// busy issue cannot take all of them. ... the receiver never waits for an issue's decision", and
/// "Admission alone orders rank changes, slot grants, its pending work and controller notices";
/// version 36: "A worker takes the run that has waited longest; rank orders only slot grants". Three
/// issues P, Q and R, two workers (fewer than the issues that can be runnable at once). The receiver
/// hands each event over as a run of its issue: one turn of that issue's worker, a read and its
/// decisions. Agent slots are not modelled. README.md names each rule and property. RULES holds the
/// rules in force: a mutant leaves one out.
module task_pool {
  const RULES: Set[str]
  def on(rule: str): bool = RULES.contains(rule)

  pure val ISSUES = Set("P", "Q", "R")
  /// Admission's rank order: the order in which the boot hands the issues over.
  pure val RANK = ["P", "Q", "R"]
  pure val WORKERS = Set(0, 1)

  /// A run: one turn of issue `issue`'s worker for one event.
  type Run = { issue: str, id: int }
  pure val NO_RUN: Run = { issue: "", id: -1 }

  type State = {
    queue: List[Run],              // runs handed over and not started, in the order the receiver handed them over
    running: int -> Run,           // each worker's run, or NO_RUN when it is free
    last: int -> str,              // the issue of each worker's last finished run, or ""
    nextId: int,
  }

  var s: State

  pure def free(st: State, w: int): bool = st.running.get(w).id < 0
  /// The issues a worker runs now.
  pure def busyIssues(st: State): Set[str] = WORKERS.filter(w => not(free(st, w))).map(w => st.running.get(w).issue)
  /// The issues with a run waiting for a worker.
  pure def waitingIssues(st: State): Set[str] = st.queue.foldl(Set(), (a, r) => a.union(Set(r.issue)))
  pure def asSet(l: List[Run]): Set[Run] = l.foldl(Set(), (a, r) => a.union(Set(r)))

  /// ONEWORKER: a run of an issue that a worker runs now waits (one worker for one issue at a time).
  def startable(st: State): List[Run] =
    st.queue.select(r => not(on("ONEWORKER")) or not(busyIssues(st).contains(r.issue)))
  /// TURN: after a run, the worker leaves the issue; the issue's next run waits behind the runs
  /// handed over before it. Without TURN (the mutant) a worker stays with the issue it ran last while
  /// that issue has runs waiting.
  def candidates(st: State, w: int): List[Run] = {
    val mine = startable(st).select(r => r.issue == st.last.get(w))
    if (not(on("TURN")) and mine.length() > 0) mine else startable(st)
  }
  /// ORDERED: one order decides which run a free worker starts; the workers do not race for issues.
  /// Without ORDERED any candidate can start.
  /// OLDEST (brief version 36, "Workers and rank"): that order is the time a run has waited: a worker
  /// takes the run that has waited longest, and rank orders only slot grants. Without OLDEST (the
  /// mutant) rank orders the worker queue: the oldest run of the highest-ranked issue first.
  pure def rankOf(i: str): int = RANK.indices().fold(-1, (a, k) => if (RANK[k] == i) k else a)
  def pickFirst(c: List[Run]): Run =
    if (c.length() == 0) NO_RUN
    else if (on("OLDEST")) c[0]
    else c.foldl(NO_RUN, (a, r) => if (a.id < 0 or rankOf(r.issue) < rankOf(a.issue)) r else a)
  def orderedPick(st: State, w: int): Run = pickFirst(candidates(st, w))

  pure def startRun(st: State, w: int, r: Run): State =
    { ...st, queue: st.queue.select(x => x != r), running: st.running.set(w, r) }
  pure def finishRun(st: State, w: int): State =
    { ...st, running: st.running.set(w, NO_RUN), last: st.last.set(w, st.running.get(w).issue) }
  /// The receiver hands an event of issue i over; it never waits for a worker.
  pure def arrived(st: State, i: str): State =
    { ...st, queue: st.queue.append({ issue: i, id: st.nextId }), nextId: st.nextId + 1 }

  action arrive = { nondet i = ISSUES.oneOf() s' = arrived(s, i) }
  action start = {
    nondet w = WORKERS.oneOf()
    val c = asSet(candidates(s, w))
    nondet chosen = (if (c == Set()) Set(NO_RUN) else c).oneOf()
    val r = if (on("ORDERED")) orderedPick(s, w) else chosen
    all { free(s, w), r.id >= 0, s' = startRun(s, w, r) }
  }
  action finish = { nondet w = WORKERS.oneOf() all { not(free(s, w)), s' = finishRun(s, w) } }

  /// The boot hands each issue over once, in admission's rank order.
  pure val INIT: State = {
    queue: RANK.foldl([], (l, i) => l.append({ issue: i, id: l.length() })),
    running: WORKERS.mapBy(w => NO_RUN), last: WORKERS.mapBy(w => ""), nextId: RANK.length(),
  }
  action init = s' = INIT
  action step = any { arrive, start, finish }

  // ---- named steps for the scripted runs in task_pool_test.qnt ----

  action arriveAs(i: str): bool = s' = arrived(s, i)
  /// The run worker w starts if it is to start a run of issue i: the run the policy gives it
  /// (ORDERED), or, without ORDERED, the first waiting run of issue i among its candidates; NO_RUN if
  /// that is not a run of i.
  def pickFor(st: State, w: int, i: str): Run = {
    val c = candidates(st, w).select(r => r.issue == i)
    val r = if (on("ORDERED")) orderedPick(st, w) else if (c.length() > 0) c[0] else NO_RUN
    if (free(st, w) and r.issue == i) r else NO_RUN
  }
  action startAs(w: int, i: str): bool = all { pickFor(s, w, i).id >= 0, s' = startRun(s, w, pickFor(s, w, i)) }
  action finishAs(w: int): bool = all { not(free(s, w)), s' = finishRun(s, w) }

  // ---- P2: a pure bounded run against a busy adversary ----

  /// One step of the pool against the adversary. If a worker is free and can start a run, the lowest
  /// free worker starts the run the policy gives it; with ORDERED off, the adversary chooses the newest
  /// candidate. Otherwise the worker with the oldest run finishes it. Then each issue that a worker
  /// runs gets a new event (busy issues stay busy). Returns the state and the issue started, or "".
  def poolNext(st: State): (State, str) = {
    val fw = WORKERS.filter(w => free(st, w))
    val w = fw.fold(-1, (a, x) => if (a < 0 or x < a) x else a)
    val c = if (w >= 0) candidates(st, w) else []
    val r = if (c.length() == 0) NO_RUN else if (on("ORDERED")) pickFirst(c) else c[c.length() - 1]
    val busyW = WORKERS.filter(x => not(free(st, x)))
    val oldest = busyW.fold(-1, (a, x) => if (a < 0 or st.running.get(x).id < st.running.get(a).id) x else a)
    val st1 = if (r.id >= 0) startRun(st, w, r) else if (oldest >= 0) finishRun(st, oldest) else st
    (busyIssues(st1).fold(st1, (x, i) => arrived(x, i)), if (r.id >= 0) r.issue else "")
  }
  /// Every issue with a run waiting in st has a run started within the bound, while busy issues keep
  /// getting events. The bound allows each run waiting now, and each running one, two steps.
  def servesAll(st: State): bool = {
    val bound = 2 * (st.queue.length() + WORKERS.size()) + 2
    val res = range(0, bound).foldl((st, Set()), (acc, k) => {
      val n = poolNext(acc._1)
      (n._1, if (n._2 != "") acc._2.union(Set(n._2)) else acc._2)
    })
    waitingIssues(st).subseteq(res._2)
  }

  // ---- properties ----

  /// P1: no issue has two runs at once (one worker for one issue at a time).
  val p1 = WORKERS.forall(a => WORKERS.forall(b =>
    (a != b and not(free(s, a)) and not(free(s, b))) implies s.running.get(a).issue != s.running.get(b).issue))
  /// P2: from this state, against an adversary that gives every issue a worker runs a new event after
  /// each step, every issue with a run waiting now has a run started within the bound. A bounded
  /// witness from each state, as task_graph's P3: not a check of fairness over infinite runs.
  val p2 = servesAll(s)
  /// A witness that a third issue gets a worker while two issues are busy.
  val servedWitness = not(s.last.keys().exists(w => s.last.get(w) == "R"))
}
