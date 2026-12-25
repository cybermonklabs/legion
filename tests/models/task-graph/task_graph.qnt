// -*- mode: Bluespec; -*-
/// INFRA-3570's engine design: issue I, whose plan is A and B (implement, in parallel), J (join,
/// needs A and B), T and R (test and review, each needs J), and M (merge, needs T and R); issue
/// X, whose plan is Y and its merge MX; and issue Z, whose plan is its merge Z1 alone. A in I waits
/// for task Y or for the whole issue X; Z may be X's child, so X is done only when Z is. The daemon
/// owns task status and its agents; agents report to Dispatch; the daemon reads the current plans
/// and reports from Dispatch and starts the agents that should exist. Rule 13 (brief version 28):
/// it learns of each change from Dispatch's events, decides from a snapshot that holds every change
/// it reads, and at boot subscribes, then lists each issue. Brief version 34: each issue has its own
/// worker and snapshot, and a change of an issue also makes each issue that waits for it read again
/// (WAKE); the receiver finds a gap from the stream's consecutive numbers (GAP), and acknowledges an
/// event only after it has applied it, so the stream delivers a lost event again (ACKAFTER, the
/// owner, 04:42Z, 25 December); an issue that becomes eligible after the boot is listed when its
/// event arrives (ELIGIBLE). Brief version 36: a change of a child that completes a parent another
/// issue waits for also makes each waiting issue read again (PARENTWAKE). README.md names each rule,
/// fault and property. RULES holds the rules in force: a mutant leaves one out.
module task_graph {
  const RULES: Set[str]
  const MAX_FAULTS: int

  def on(rule: str): bool = RULES.contains(rule)

  pure val TASK_LIST = ["Y", "MX", "Z1", "A", "B", "J", "T", "U", "R", "M"]
  pure val ALL_TASKS = Set("Y", "MX", "Z1", "A", "B", "J", "T", "U", "R", "M")
  pure val IMPLS = Set("A", "B")
  /// The checks of J's work, and the task attempts each attests: T attests A, U attests B, R both.
  pure val CHECKS = Set("T", "U", "R")
  /// "C" is A's CI: a CI failure on A's attempt a has the key ("C", a) and attests A.
  pure def attests(c: str): Set[str] =
    if (c == "T" or c == "C") Set("A") else if (c == "U") Set("B") else Set("A", "B")
  pure val NO_TASKS: Set[str] = Set()
  /// The issues, each named by itself in a need, and the merge task that finishes each.
  pure val ISSUES = Set("I", "X", "Z")
  pure def mergeOf(i: str): str = if (i == "I") "M" else if (i == "X") "MX" else "Z1"
  pure def issueOf(t: str): str = if (t == "Y" or t == "MX") "X" else if (t == "Z1") "Z" else "I"
  /// The task that names each issue's worker in the daemon's list, deliver and read moves: A names
  /// I, Y names X and Z1 names Z.
  pure val NAMES = Set("A", "Y", "Z1")

  /// Version 1 of the three plans, in one map from task to needs. ref is what A waits for: the task
  /// "Y" or the issue "X".
  pure def plan1(ref: str): str -> Set[str] = Map("Y" -> NO_TASKS, "MX" -> Set("Y"), "Z1" -> NO_TASKS,
    "A" -> Set(ref), "B" -> NO_TASKS, "J" -> Set("A", "B"), "T" -> Set("J"), "U" -> Set("J"),
    "R" -> Set("J"), "M" -> Set("T", "U", "R"))

  type Key = (str, int)
  /// R1: a report names its task and round.
  type Report = { task: str, round: int, pass: bool, names: Set[str] }
  type Proc = { task: str, round: int, id: int }
  /// Rule 13, boot: Dispatch's event of a change of issue i: the issue's own revision after the
  /// change, and the project-wide event number g. `reader` is the issue whose worker the receiver
  /// hands it to: i itself, and (WAKE) each issue that waits for i.
  type Event = { issue: str, rev: int, g: int, reader: str }

  type State = {
    // Dispatch
    needs: str -> Set[str],        // the current plan versions of I, X and Z: their tasks and needs
    version: int,
    reports: Set[Report],          // the reports Dispatch keeps readable
    voided: Set[Key],              // passes Dispatch says no longer count (R4)
    // daemon
    up: bool,
    round: str -> int,             // each task's current round
    saved: Key -> (str -> int),    // durable starts, with the rounds of the upstream tasks they began on
    inflight: Set[Key],            // R2 removed only: started, not saved yet (memory)
    settled: Set[Key],             // check rounds whose failure the daemon has handled
    waiting: Set[Set[Key]],        // R3: the sets of checks the daemon waits for, each fixed at a first failure
    ciOrig: int -> Set[Key],       // for a CI failure on A's attempt a, the set fixed at that moment
    briefs: Key -> Set[Report],    // the reports a task's reopened round has been given
    applied: Set[Report],          // reports the daemon has read into task status
    // processes
    procs: Set[Proc],
    nextId: int,
    // ghosts
    began: Key -> (str -> int),    // the true upstream rounds at each start
    sent: Set[Report],             // every report any agent sent
    accepted: Set[Report],         // reports Dispatch accepted for a current round of a planned task
    merged: bool,                  // I merged
    notices: Set[(str, str)],      // (waiting task, removed task) its architect was told of (R5)
    mergeOk: bool,                 // at the merge, R6 held in its true sense
    // rule 13: graph edits (needs, waits, blocked_by and parent links) and their per-issue checks
    blockedBy: Set[(str, str)],    // (i, j): issue i is blocked by issue j, so i waits for j
    parents: Set[(str, str)],      // (c, p): issue c's parent is p, so p waits for c
    pend: str -> int,              // per edit: the plan version its unlocked check read, or -1
    // rule 13, boot (SUBFIRST, OWNREV): Dispatch's per-issue revision and event numbers; the daemon's
    // subscription, its listing and the revision of its latest snapshot of each issue
    irev: str -> int,              // Dispatch: each issue's own revision, raised by each change of it
    gseq: int,                     // Dispatch: the project-wide number of the latest event
    inbox: Set[Event],             // events the daemon received and has not handled; handled in any order
    subscribed: bool,              // memory: the daemon's subscription is live
    listed: Set[str],              // memory: the issues it listed since it last subscribed
    known: str -> (str -> int),    // memory: for each issue's worker, the revision of each issue in its latest snapshot, or -1
    maxSeen: int,                  // memory, OWNREV removed: the highest event number it has seen
    // brief version 34, gaps (GAP): the stream can lose an event (fault `loseEvent`)
    dropNext: bool,                // the stream will lose its next event
    lostTail: bool,                // the stream lost an event, and the receiver has received no event after it
    unacked: Set[Event],           // ACKAFTER: lost events nobody acknowledged, which the stream delivers again
    // issues that become eligible after the boot (ELIGIBLE)
    eligible: Set[str],            // Dispatch: the issues the daemon runs
    bootSet: Set[str],             // memory: the eligible issues that its latest boot, reconnect or gap listing covers
    faults: int,
  }

  var s: State

  pure def getOr(m: a -> b, k: a, d: b): b = if (m.keys().contains(k)) m.get(k) else d
  pure def inPlan(st: State, t: str): bool = st.needs.keys().contains(t)
  pure def needsOf(st: State, t: str): Set[str] = getOr(st.needs, t, NO_TASKS)
  /// What t waits on, to depth 4 (M -> T,R -> J -> A,B -> Y or X).
  pure def ups(st: State, t: str): Set[str] = {
    val n1 = needsOf(st, t)
    val n2 = n1.union(n1.map(u => needsOf(st, u)).flatten())
    val n3 = n2.union(n2.map(u => needsOf(st, u)).flatten())
    n3.union(n3.map(u => needsOf(st, u)).flatten())
  }
  pure def rnd(st: State, t: str): int = getOr(st.round, t, 0)
  pure def cur(st: State, t: str): Key = (t, rnd(st, t))
  pure def snapshot(st: State, t: str): str -> int = ups(st, t).mapBy(u => rnd(st, u))
  pure def procsOf(st: State, t: str): Set[Proc] = st.procs.filter(p => p.task == t)
  pure def liveKey(st: State, k: Key): bool = st.procs.exists(p => p.task == k._1 and p.round == k._2)
  pure def pick(ps: Set[Proc]): Proc =
    ps.fold({ task: "", round: -1, id: -1 }, (a, p) => if (a.id < 0 or p.id < a.id) p else a)

  /// The issues whose state the decisions of issue w's worker read: w, and every issue that the
  /// decisions about w's tasks read.
  pure def readsOfIssue(st: State, w: str): Set[str] =
    Set(w).union(st.needs.keys().filter(t => issueOf(t) == w).map(t => readsOf(st, t)).flatten())
  /// The same without the children of the issues w's tasks wait for.
  pure def directReadsOfIssue(st: State, w: str): Set[str] =
    Set(w).union(st.needs.keys().filter(t => issueOf(t) == w).map(t => directReadsOf(st, t)).flatten())
  /// The other issues whose worker reads issue i: the issues whose tasks wait for a task of i or for
  /// i, or that are blocked by i (WAKE), and (PARENTWAKE, brief version 36) the issues that wait for
  /// i's parent. Without PARENTWAKE a change of a child reaches only the child's worker.
  def waitersOf(st: State, i: str): Set[str] =
    ISSUES.filter(w => w != i and
      (if (on("PARENTWAKE")) readsOfIssue(st, w) else directReadsOfIssue(st, w)).contains(i))
  /// Rule 13: a change of issue i that Dispatch commits raises i's own revision and the project's
  /// event number; a subscribed daemon receives the event and hands it to i's worker. WAKE (brief
  /// version 34): also to the worker of each issue that waits for i. Without WAKE only a change of
  /// parent makes another issue read again (`applyEdit` raises both issues of a parent edit).
  /// GAP (brief version 34): the stream's own numbers are consecutive, so the first event the
  /// receiver gets after a lost one shows the gap: it subscribes, then lists again. Without GAP it
  /// hands that event over and the lost one goes unseen.
  def bump(st: State, i: str): State = {
    val r = st.irev.get(i) + 1
    val g = st.gseq + 1
    val st1 = { ...st, irev: st.irev.set(i, r), gseq: g }
    val readers = Set(i).union(if (on("WAKE")) waitersOf(st1, i) else Set())
    val evs = readers.map(w => { issue: i, rev: r, g: g, reader: w })
    if (not(st.subscribed)) st1
    // ACKAFTER (the owner, 04:42Z, 25 December): the receiver acknowledges an event only after it has
    // applied it, so the stream keeps a lost event unacknowledged and delivers it again (`resend`).
    // ACKBEFORE (a control) acknowledges at the receipt: a lost event the receiver never got is still
    // delivered again.
    else if (st.dropNext)
      { ...st1, dropNext: false, lostTail: true, unacked: if (redelivers) st.unacked.union(evs) else st.unacked }
    else if (st.lostTail and on("GAP")) resynced(st1)
    else { ...st1, lostTail: false, inbox: st.inbox.union(evs) }
  }
  /// The receiver found a gap: it drops its subscription and the events on their way, keeps its
  /// snapshots, and subscribes and lists every eligible issue again.
  pure def resynced(st: State): State =
    { ...st, subscribed: false, listed: Set(), inbox: Set(), dropNext: false, lostTail: false, bootSet: st.eligible }
  /// The issues that t waits for as a whole: the issues t needs, and the issues t's issue is blocked by.
  pure def waitedOf(st: State, t: str): Set[str] =
    getOr(st.needs, t, NO_TASKS).filter(n => ISSUES.contains(n))
      .union(st.blockedBy.filter(b => b._1 == issueOf(t)).map(b => b._2))
  /// t's own issue, the issue of each task t needs, and the issues t waits for as a whole.
  pure def directReadsOf(st: State, t: str): Set[str] =
    Set(issueOf(t)).union(getOr(st.needs, t, NO_TASKS).map(n => if (ISSUES.contains(n)) n else issueOf(n)))
      .union(waitedOf(st, t))
  /// The issues whose state the daemon's decision about t reads: those above, and the children of
  /// each issue t waits for as a whole (an issue is done only when its children are).
  pure def readsOf(st: State, t: str): Set[str] =
    directReadsOf(st, t).union(st.parents.filter(p => waitedOf(st, t).contains(p._2)).map(p => p._1))
  /// Rule 7 and 13: the worker of t's issue decides about t only from a snapshot that holds every
  /// change of the issues it reads. A change it never learns of leaves it waiting for good (P3 fails).
  pure def currentFor(st: State, t: str): bool =
    readsOf(st, t).forall(j => st.known.get(issueOf(t)).get(j) == st.irev.get(j))
  pure def currentIssue(st: State, i: str): bool = st.known.get(i).get(i) == st.irev.get(i)
  /// Issue w's worker reads its current snapshot: the current revision of every issue it reads.
  pure def readSnap(st: State, w: str): State =
    { ...st, known: st.known.set(w, ISSUES.mapBy(j => st.irev.get(j))) }

  // ---- the daemon's reading of Dispatch ----

  /// R1: the daemon counts only reports for the task's current round. Without R1 a report carries
  /// no round, Dispatch keeps the latest per task, and the daemon reads it as current.
  def seen(st: State, t: str): Set[Report] =
    st.reports.filter(r => r.task == t and (not(on("R1")) or r.round == rnd(st, t)))
  def reported(st: State, t: str): bool = seen(st, t) != Set()
  /// Whether the agent the daemon started under key k has reported. The daemon knows which start
  /// each of its processes ran, so this reads the round even without R1.
  def finishedKey(st: State, k: Key): bool =
    st.sent.exists(r => r.task == k._1 and r.round == k._2)
  def voidedNow(st: State, t: str): bool = st.voided.contains(cur(st, t))
  /// R4: a pass Dispatch has voided does not count.
  def passedD(st: State, t: str): bool =
    seen(st, t).exists(r => r.pass) and not(on("R4") and voidedNow(st, t))
  def staleD(st: State, t: str): bool =
    st.saved.keys().contains(cur(st, t)) and
    ups(st, t).exists(u => getOr(st.saved.get(cur(st, t)), u, -1) != rnd(st, u))
  def doneD(st: State, t: str): bool = passedD(st, t) and not(staleD(st, t))
  /// An issue is done when its merge task merged, and (parent links) its child issues are done.
  def baseDone(st: State, i: str): bool = if (i == "I") st.merged else passedD(st, mergeOf(i))
  def issueDone(st: State, i: str): bool =
    baseDone(st, i) and st.parents.forall(p => p._2 != i or baseDone(st, p._1))
  /// A need is met by a done task of a plan or a done issue; a need on a task another issue's plan
  /// dropped waits (TOLD). A task of an issue blocked by another (blocked_by) waits for that issue.
  /// R6: M starts only on fresh passes of T and R (each began on the current rounds upstream);
  /// without R6 a pass of the latest round suffices.
  def readyD(st: State, t: str): bool =
    needsOf(st, t).forall(n =>
      if (ISSUES.contains(n)) issueDone(st, n)
      else inPlan(st, n) and (if (not(on("R6")) and t == "M") passedD(st, n) else doneD(st, n))) and
    st.blockedBy.forall(b => b._1 != issueOf(t) or issueDone(st, b._2))

  // ---- truth ----

  pure def truePass(st: State, t: str): bool =
    st.sent.exists(r => r.task == t and r.round == rnd(st, t) and r.pass) and
    not(st.voided.contains(cur(st, t)))
  pure def trueFresh(st: State, t: str): bool =
    st.began.keys().contains(cur(st, t)) and
    ups(st, t).forall(u => getOr(st.began.get(cur(st, t)), u, -1) == rnd(st, u))
  /// R6 in its true sense: every task M needs, directly or not, passed its current round, which
  /// began after the current rounds upstream ended.
  pure def mergeIsSound(st: State): bool =
    ups(st, "M").filter(t => inPlan(st, t)).forall(t => truePass(st, t) and trueFresh(st, t))

  /// Dispatch stores a report. Without R1 it keeps one per task, the latest.
  def store(rs: Set[Report], r: Report): Set[Report] =
    if (on("R1")) rs.union(Set(r)) else rs.filter(x => x.task != r.task).union(Set(r))

  /// MC, Dispatch's before-merge check: at the moment of merging, every pass that M's round started
  /// on still counts. A refused merge leaves M open: M's round ends without a merge, and M runs again
  /// once the voided check has passed again. Without MC, Dispatch merges whatever M's agent asks.
  def mergeAllowed(st: State, p: Proc): bool = {
    val base = getOr(st.began, (p.task, p.round), Map())
    not(on("MC")) or base.keys().forall(u => not(st.voided.contains((u, base.get(u)))))
  }

  def finish(st: State, p: Proc, pass: bool, names: Set[str]): State = {
    val counts = inPlan(st, p.task) and p.round == rnd(st, p.task)
    val attempt = p.task == "M" and pass and counts and not(st.merged)
    val merging = attempt and mergeAllowed(st, p)
    val r = { task: p.task, round: p.round, pass: pass and (merging or not(attempt)), names: names }
    bump({ ...st,
      procs: st.procs.exclude(Set(p)),
      reports: store(st.reports, r),
      sent: st.sent.union(Set(r)),
      accepted: if (counts) st.accepted.union(Set(r)) else st.accepted,
      merged: st.merged or merging,
      mergeOk: if (merging) mergeIsSound(st) else st.mergeOk,
    }, issueOf(p.task))
  }

  // ---- the daemon's and agents' own steps (no fault) ----

  type Move = { kind: str, task: str }
  pure val KINDS = Set("boot", "read", "settle", "open", "close", "save", "saveAfter", "launch", "pass", "advance",
    "architect", "subscribe", "list", "deliver", "admit", "tail", "resend")

  def startable(st: State, t: str): bool =
    st.up and inPlan(st, t) and st.eligible.contains(issueOf(t)) and not(t == "M" and st.merged) and readyD(st, t) and currentFor(st, t) and
    not(st.saved.keys().contains(cur(st, t))) and not(st.inflight.contains(cur(st, t))) and
    not(blocked(st, t))

  def fresh(st: State): Set[Report] =
    st.reports.filter(r => inPlan(st, r.task) and r.round == rnd(st, r.task)).exclude(st.applied)
  /// Rule 13: the daemon reads one issue at a time; the fresh reports of issue i.
  def freshOf(st: State, i: str): Set[Report] = fresh(st).filter(r => issueOf(r.task) == i)

  /// The failures of check c's current round the daemon has not handled yet.
  def failsOf(st: State, c: str): Set[Report] = seen(st, c).filter(r => not(r.pass))

  def canMove(st: State, mv: Move): bool = {
    val t = mv.task
    if (mv.kind == "boot") not(st.up) and t == "A"
    // Rule 13, boot. SUBFIRST: the daemon subscribes, then lists each issue; without SUBFIRST it
    // lists each issue first and subscribes after. A crash, a reconnect or a gap starts it again.
    else if (mv.kind == "subscribe")
      st.up and t == "A" and not(st.subscribed) and (on("SUBFIRST") or st.bootSet.subseteq(st.listed))
    // The daemon lists the eligible issues its boot (or reconnect, or gap) covers. ELIGIBLE (brief
    // version 34, rule 13: "also for issues that have only now become eligible"): it also lists an
    // eligible issue whose event arrives later. Without ELIGIBLE it lists only at the boot.
    else if (mv.kind == "list")
      st.up and NAMES.contains(t) and not(st.listed.contains(issueOf(t))) and st.eligible.contains(issueOf(t)) and
      (st.bootSet.contains(issueOf(t)) or (on("ELIGIBLE") and st.inbox.exists(e => e.reader == issueOf(t)))) and
      (if (on("SUBFIRST")) st.subscribed else not(st.subscribed))
    // The events that arrive while the daemon lists an issue wait until that issue is listed.
    else if (mv.kind == "deliver")
      st.up and NAMES.contains(t) and st.listed.contains(issueOf(t)) and st.inbox.exists(e => e.reader == issueOf(t))
    // Rule 13: one read per issue; A names issue I, Y names issue X and Z1 names issue Z.
    else if (mv.kind == "read")
      st.up and NAMES.contains(t) and currentIssue(st, issueOf(t)) and freshOf(st, issueOf(t)) != Set()
    else if (mv.kind == "settle")
      st.up and not(on("R3")) and CHECKS.contains(t) and inPlan(st, t) and currentFor(st, t) and
      not(st.settled.contains(cur(st, t))) and failsOf(st, t) != Set()
    else if (mv.kind == "open")
      st.up and on("R3") and CHECKS.contains(t) and inPlan(st, t) and failsOf(st, t) != Set() and currentFor(st, t) and
      not(st.settled.contains(cur(st, t))) and not(st.waiting.exists(w => w.contains(cur(st, t))))
    else if (mv.kind == "close") st.up and on("R3") and currentFor(st, t) and readySets(st, t) != Set()
    else if (mv.kind == "save") startable(st, t)
    else if (mv.kind == "saveAfter") st.up and not(on("R2")) and st.inflight.contains(cur(st, t))
    else if (mv.kind == "launch")
      // R2: a saved start with no live process and no report is started (again).
      st.up and on("R2") and inPlan(st, t) and st.saved.keys().contains(cur(st, t)) and
      not(liveKey(st, cur(st, t))) and not(finishedKey(st, cur(st, t)))
    // CIOPEN: the CI fix stays open until every check of its set has reported, so its agent cannot
    // finish before then. Without CIOPEN it can.
    else if (mv.kind == "pass") procsOf(st, t) != Set() and not(on("CIOPEN") and ciOpen(st, t))
    else if (mv.kind == "advance")
      st.up and inPlan(st, t) and not(t == "M" and st.merged) and reported(st, t) and currentFor(st, t) and
      (staleD(st, t) or (on("R4") and voidedNow(st, t)))
    // R5: an architect told of a removed task its tasks wait for writes a new version without that wait.
    else if (mv.kind == "architect") t == "A" and st.notices != Set()
    // A person admits issue X after the daemon's boot: a change of X.
    else if (mv.kind == "admit") t == "Y" and not(st.eligible.contains("X"))
    // TAIL (proposed, not chosen): the receiver also finds a lost last event, without a later event,
    // by comparing its last number with the stream's last number.
    else if (mv.kind == "tail") on("TAIL") and st.up and t == "A" and st.subscribed and st.lostTail
    // ACKAFTER: the stream delivers an unacknowledged event again (the broker's existing redelivery);
    // it carries its old number, so it fills the gap.
    else if (mv.kind == "resend") redelivers and st.up and t == "A" and st.subscribed and st.unacked != Set()
    else false
  }

  /// The checks of the current plan: T, U, and R unless an edit removed it.
  pure def roundChecks(st: State): Set[str] = CHECKS.filter(c => inPlan(st, c))
  /// The rounds a check began on; CI's key ("C", a) checks A's attempt a.
  pure def keyBase(st: State, k: Key): str -> int = if (k._1 == "C") Map("A" -> k._2) else getOr(st.saved, k, Map())
  /// Whether t is A in a CI fix of attempt a while a waiting set still checks attempt a.
  pure def ciOpen(st: State, t: str): bool = {
    val a = rnd(st, "A") - 1
    t == "A" and st.ciOrig.keys().contains(a) and st.waiting.exists(w => w.exists(k =>
      attests(k._1).contains("A") and getOr(keyBase(st, k), "A", -1) == a))
  }
  pure def runningKey(st: State, k: Key): bool =
    st.saved.keys().contains(k) and not(st.sent.exists(r => r.task == k._1 and r.round == k._2))
  /// Whether check rounds k and d attest at least one of the same task attempts.
  pure def shares(st: State, k: Key, d: Key): bool =
    attests(k._1).intersect(attests(d._1)).exists(x => getOr(keyBase(st, k), x, -1) == getOr(keyBase(st, d), x, -2))
  /// R3: while a set waits, the daemon starts no new check on the attempts it attests.
  pure def blocked(st: State, d: str): bool =
    CHECKS.contains(d) and st.waiting.exists(w => w.exists(k =>
      attests(k._1).intersect(attests(d)).exists(x => getOr(keyBase(st, k), x, -1) == rnd(st, x))))
  /// The waiting sets holding t's current round (for t = "C", any CI key) whose checks have all
  /// reported (or left the plan).
  pure def readySets(st: State, t: str): Set[Set[Key]] =
    st.waiting.filter(w => (if (t == "C") w.exists(k => k._1 == "C") else w.contains(cur(st, t))) and
      w.forall(k => not(inPlan(st, k._1)) or st.sent.exists(r => r.task == k._1 and r.round == k._2)))

  /// R3, at the first failure: the daemon fixes the set of checks to wait for, the failed check and
  /// those running that attest at least one of the same task attempts. Two sets that share a check
  /// become one (MERGE); without MERGE they stay apart.
  def openSet(st: State, c: str): State = {
    val k = cur(st, c)
    val w = Set(k).union(roundChecks(st).map(d => cur(st, d)).filter(d =>
      d != k and runningKey(st, d) and shares(st, k, d)))
    val overlap = st.waiting.filter(v => v.intersect(w) != Set())
    { ...st, waiting:
        if (on("MERGE")) st.waiting.exclude(overlap).union(Set(overlap.flatten().union(w)))
        else st.waiting.union(Set(w)) }
  }

  /// The attempt of x that report r checked: CI's report names its attempt as its round.
  pure def attemptOf(st: State, r: Report, x: str): int =
    if (r.task == "C") r.round else getOr(keyBase(st, (r.task, r.round)), x, -1)

  /// R3, when every check of a set has reported: the daemon reopens each task the set's failures
  /// name once and gives its new round every report of the set. A task whose attempt is already
  /// being fixed, after a CI failure, is not reopened again: its fixing round gets the reports
  /// (brief rule 5, CIFOLD). When the set holding the CI fix merged with another set, the fix is
  /// shared (brief rule 4, CISHARE). Without either rule, the task is reopened a second time.
  def closeSet(st: State, t: str): State = {
    val w = readySets(st, t).fold(Set(), (a, v) => if (a == Set()) v else a)
    val rs = st.reports.filter(r => w.contains((r.task, r.round)))
    val fails = rs.filter(r => not(r.pass))
    val named = fails.map(f => f.names).flatten()
    val att = named.mapBy(x => fails.filter(f => f.names.contains(x)).fold(-1, (a, f) => attemptOf(st, f, x)))
    val folded = named.filter(x => x == "A" and st.ciOrig.keys().contains(att.get(x)) and
      rnd(st, x) == att.get(x) + 1 and on("CIFOLD") and
      (if (w.contains(("C", att.get(x))) and not(w.subseteq(getOr(st.ciOrig, att.get(x), Set()))))
         on("CISHARE") else true))
    val reopen = named.exclude(folded)
    tellRunning({ ...st,
      round: reopen.fold(st.round, (m, x) => m.set(x, m.get(x) + 1)),
      briefs: folded.fold(reopen.fold(st.briefs, (m, x) => m.put((x, rnd(st, x) + 1), rs)),
        (m, x) => m.put((x, att.get(x) + 1), getOr(m, (x, att.get(x) + 1), Set()).union(rs))),
      settled: st.settled.union(w),
      waiting: st.waiting.exclude(Set(w)) })
  }

  /// Without R3: the first failure reopens what it names at once, and a later failure of the same
  /// round naming the same task goes to that task's reopened round without reopening it again.
  def settle(st: State, c: str): State = {
    val fs = failsOf(st, c)
    val base = getOr(st.saved, cur(st, c), Map())
    val named = fs.map(f => f.names).flatten()
    val reopen = named.filter(x => rnd(st, x) == getOr(base, x, -1))
    val told = named.exclude(reopen)
    val briefs1 = reopen.fold(st.briefs, (m, x) => m.put((x, rnd(st, x) + 1), fs))
    tellRunning({ ...st,
      round: reopen.fold(st.round, (m, x) => m.set(x, m.get(x) + 1)),
      briefs: told.fold(briefs1, (m, x) => {
        val k = (x, getOr(base, x, -1) + 1)
        m.put(k, getOr(m, k, Set()).union(fs))
      }),
      settled: st.settled.union(Set(cur(st, c))) })
  }

  /// R7: a dependent already started when its input reopens keeps running; it runs again later
  /// because its saved start no longer matches the upstream rounds. Without R7 the daemon tells it
  /// of the new round by moving its saved start onto the new rounds.
  def tellRunning(st1: State): State =
    if (on("R7")) st1
    else {
      ...st1,
      saved: st1.needs.keys().fold(st1.saved, (m, t) =>
        if (m.keys().contains(cur(st1, t)) and not(reported(st1, t)))
          m.set(cur(st1, t), snapshot(st1, t))
        else m),
    }

  def applyMove(st: State, mv: Move): State = {
    val t = mv.task
    if (mv.kind == "boot") { ...st, up: true, bootSet: st.eligible }
    else if (mv.kind == "subscribe") { ...st, subscribed: true, bootSet: st.eligible }
    // The listing reads issue j's current snapshot. Without OWNREV the daemon also keeps the
    // listing's project-wide event number as the highest it has seen.
    else if (mv.kind == "list") {
      val j = issueOf(t)
      { ...readSnap(st, j), listed: st.listed.union(Set(j)),
        maxSeen: if (st.gseq > st.maxSeen) st.gseq else st.maxSeen }
    }
    // Issue j's worker takes every event handed to it (rule 13: notices that only say "read again"
    // are merged) and reads its current snapshot if any of them is newer than what it holds.
    // OWNREV: newer means a higher revision of the changed issue than in the worker's snapshot;
    // without OWNREV, a higher event number than any the daemon has seen.
    else if (mv.kind == "deliver") {
      val j = issueOf(t)
      val es = st.inbox.filter(e => e.reader == j)
      val top = es.fold(st.maxSeen, (m, e) => if (e.g > m) e.g else m)
      val st1 = if (es.exists(e => isNewEv(st, e))) readSnap(st, j) else st
      { ...st1, inbox: st.inbox.exclude(es), maxSeen: top }
    }
    else if (mv.kind == "read") { ...st, applied: st.applied.union(freshOf(st, issueOf(t))) }
    else if (mv.kind == "settle") settle(st, t)
    else if (mv.kind == "open") openSet(st, t)
    else if (mv.kind == "close") closeSet(st, t)
    else if (mv.kind == "save")
      if (on("R2"))
        { ...st, saved: st.saved.put(cur(st, t), snapshot(st, t)), began: st.began.put(cur(st, t), snapshot(st, t)) }
      else
        // R2 removed: the process starts before its start is saved.
        { ...st, procs: st.procs.union(Set({ task: t, round: rnd(st, t), id: st.nextId })),
          nextId: st.nextId + 1, inflight: st.inflight.union(Set(cur(st, t))) }
    else if (mv.kind == "saveAfter")
      { ...st, saved: st.saved.put(cur(st, t), snapshot(st, t)), began: st.began.put(cur(st, t), snapshot(st, t)),
        inflight: st.inflight.exclude(Set(cur(st, t))) }
    else if (mv.kind == "launch")
      { ...st, procs: st.procs.union(Set({ task: t, round: rnd(st, t), id: st.nextId })), nextId: st.nextId + 1 }
    else if (mv.kind == "pass") finish(st, pick(procsOf(st, t)), true, NO_TASKS)
    else if (mv.kind == "advance") { ...st, round: st.round.set(t, rnd(st, t) + 1) }
    else if (mv.kind == "architect") architectEdit(st)
    else if (mv.kind == "admit") bump({ ...st, eligible: st.eligible.union(Set("X")) }, "X")
    else if (mv.kind == "tail") resynced(st)
    else if (mv.kind == "resend") { ...st, inbox: st.inbox.union(st.unacked), unacked: Set(), lostTail: false }
    else st
  }

  /// The architect's new version: each told-of wait on a removed task is dropped (M needs T alone).
  def architectEdit(st: State): State = {
    val needs2 = st.needs.keys().mapBy(t =>
      needsOf(st, t).exclude(st.notices.filter(w => w._1 == t).map(w => w._2)))
    st.notices.map(w => issueOf(w._1)).fold({ ...st, needs: needs2, version: st.version + 1, notices: Set() },
      (x, i) => bump(x, i))
  }
  /// Whether handling event e makes its worker read again, by the comparison the daemon uses.
  def isNewEv(st: State, e: Event): bool =
    if (on("OWNREV")) e.rev > st.known.get(e.reader).get(e.issue) else e.g > st.maxSeen

  /// For the scripted runs written before rule 13's boot: each worker takes the events handed to it
  /// at once.
  def drained(st: State): State =
    ["A", "Y", "Z1"].foldl(st, (x, t) => if (canMove(x, { kind: "deliver", task: t })) applyMove(x, { kind: "deliver", task: t }) else x)
  action drain: bool = s' = drained(s)

  // ---- P3: a pure bounded run with no more faults ----

  pure val MOVE_LIST: List[Move] =
    [{ kind: "architect", task: "A" }, { kind: "admit", task: "Y" }, { kind: "boot", task: "A" }, { kind: "subscribe", task: "A" },
     { kind: "list", task: "A" }, { kind: "list", task: "Y" }, { kind: "list", task: "Z1" },
     { kind: "deliver", task: "A" }, { kind: "deliver", task: "Y" }, { kind: "deliver", task: "Z1" },
     { kind: "tail", task: "A" }, { kind: "resend", task: "A" },
     { kind: "read", task: "A" }, { kind: "read", task: "Y" }, { kind: "read", task: "Z1" },
     { kind: "settle", task: "T" }, { kind: "settle", task: "U" }, { kind: "settle", task: "R" },
     { kind: "open", task: "T" }, { kind: "open", task: "U" }, { kind: "open", task: "R" },
     { kind: "close", task: "T" }, { kind: "close", task: "U" }, { kind: "close", task: "R" },
     { kind: "close", task: "C" }]
      .concat(TASK_LIST.foldl([], (acc, t) => acc.concat([
        { kind: "advance", task: t }, { kind: "saveAfter", task: t }, { kind: "save", task: t },
        { kind: "launch", task: t }, { kind: "pass", task: t }])))
  /// The fault-free run from the start takes 50 steps with every rule of brief version 36 (54 when
  /// X becomes eligible only after the boot, 55 when Z is also X's child); the bound is 1.8 times
  /// the longest.
  pure val FINISH_STEPS = 100

  /// The first enabled move of MOVE_LIST; the state unchanged when none is.
  def nextNoFault(st: State): State =
    MOVE_LIST.foldl((false, st), (acc, mv) =>
      if (acc._1) acc else if (canMove(st, mv)) (true, applyMove(st, mv)) else acc)._2
  def finishes(st: State): bool =
    range(0, FINISH_STEPS).foldl(st, (x, i) => nextNoFault(x)).merged

  // ---- faults ----

  pure def oldest(rs: Set[Report]): Report =
    rs.fold({ task: "", round: -1, pass: false, names: NO_TASKS },
      (a, r) => if (a.round < 0 or r.round < a.round) r else a)

  /// The daemon crashes: it loses its memory, also its subscription, its listing and its snapshots.
  pure def crashedD(st: State): State =
    { ...st, up: false, inflight: Set(), subscribed: false, listed: Set(), inbox: Set(), dropNext: false, lostTail: false,
      known: ISSUES.mapBy(i => ISSUES.mapBy(j => -1)), maxSeen: -1, faults: st.faults + 1 }
  action crashDaemon = all { s.up, s' = crashedD(s) }

  /// Rule 13: the daemon's connection to Dispatch's events drops (a reconnect): the events on the
  /// way are lost, and it subscribes and lists again.
  pure def reconnected(st: State): State = { ...resynced(st), faults: st.faults + 1 }
  action reconnect = all { s.up, s.subscribed, s' = reconnected(s) }

  /// The stream loses the next event it would hand to the receiver, which does not see the loss
  /// until a later event arrives (GAP), or until the stream delivers it again (ACKAFTER).
  action loseEvent = all { s.up, s.subscribed, not(s.dropNext), not(s.lostTail), s' = { ...s, dropNext: true, faults: s.faults + 1 } }
  /// Whether the stream delivers an unacknowledged event again (ACKAFTER, or the control ACKBEFORE).
  val redelivers: bool = on("ACKAFTER") or on("ACKBEFORE")
  /// Issue j's worker fails after the receiver handed it events and before it applied them; the
  /// daemon stays up, so nothing lists again. ACKAFTER: those events were not acknowledged, and the
  /// stream delivers them again. ACKBEFORE: the receiver acknowledged them at the receipt; they are lost.
  pure def workerCrashed(st: State, j: str, ackAfter: bool): State = {
    val es = st.inbox.filter(e => e.reader == j)
    { ...st, inbox: st.inbox.exclude(es), unacked: if (ackAfter) st.unacked.union(es) else st.unacked, faults: st.faults + 1 }
  }
  action crashWorker = {
    nondet j = ISSUES.oneOf()
    all { s.up, s.inbox.exists(e => e.reader == j), s' = workerCrashed(s, j, on("ACKAFTER")) }
  }

  action crashAgent = {
    nondet t = ALL_TASKS.oneOf()
    all { procsOf(s, t) != Set(), s' = { ...s, procs: s.procs.exclude(Set(pick(procsOf(s, t)))), faults: s.faults + 1 } }
  }

  /// T or R fails, naming A, B or both.
  action failCheck = {
    nondet c = CHECKS.oneOf()
    nondet names = Set(Set("A"), Set("B"), Set("A", "B")).filter(n => n.subseteq(attests(c))).oneOf()
    all { procsOf(s, c) != Set(), s' = { ...finish(s, pick(procsOf(s, c)), false, names), faults: s.faults + 1 } }
  }

  /// Dispatch voids a pass of T or R before the merge: while M waits, or after M has started.
  action voidPass = {
    nondet c = CHECKS.oneOf()
    voidAs(c)
  }

  /// A report arrives again: a duplicate, or late from a replaced agent (the oldest one sent). A
  /// duplicate changes nothing, so Dispatch sends no event for it.
  def redelivered(st: State, t: str): State = {
    val rs = st.sent.filter(r => r.task == t)
    val st2 = { ...st, reports: store(st.reports, oldest(rs)), faults: st.faults + 1 }
    if (st2.reports != st.reports) bump(st2, issueOf(t)) else st2
  }
  action redeliver = {
    nondet t = ALL_TASKS.oneOf()
    all { s.sent.exists(r => r.task == t), s' = redelivered(s, t) }
  }

  /// R5, inside one plan: an edit of I's plan removes R, which M waits for. The valid version
  /// states M's new needs (M needs T alone); a version in which M still needs R names no task of its
  /// plan and is rejected. Without R5 it is accepted. The removed task's agent ends, and its report
  /// counts for nothing.
  action editPlan = {
    nondet valid = Set(false, true).oneOf()
    all {
      inPlan(s, "R"), not(s.merged), valid or not(on("R5")),
      s' = bump({ ...s,
        needs: s.needs.keys().exclude(Set("R")).mapBy(t =>
          if (valid and t == "M") Set("T", "U") else s.needs.get(t)),
        version: s.version + 1,
        procs: s.procs.filter(p => p.task != "R"),
        faults: s.faults + 1 }, "I"),
    }
  }

  /// TOLD, across issues: an edit of X's plan drops Y (MX now needs nothing), and A in I waits for
  /// Y. Dispatch accepts it: A keeps waiting, Y's agent ends, Y's report counts for nothing, and I's
  /// architect is told. Without TOLD no one is told.
  action dropCross = all {
    inPlan(s, "Y"), not(s.merged),
    s' = bump({ ...s,
      needs: s.needs.keys().exclude(Set("Y")).mapBy(t => if (t == "MX") NO_TASKS else s.needs.get(t)),
      version: s.version + 1,
      procs: s.procs.filter(p => p.task != "Y"),
      notices: if (on("TOLD")) s.notices.union(crossWaitsOn(s, "Y")) else s.notices,
      faults: s.faults + 1 }, "X"),
  }

  /// The tasks of the other issue that wait on task n: (waiter, n).
  pure def crossWaitsOn(st: State, n: str): Set[(str, str)] =
    st.needs.keys().filter(t => issueOf(t) != issueOf(n) and needsOf(st, t).contains(n)).map(t => (t, n))

  /// What n waits on: a task waits on its needs and on the issues its issue is blocked by (as
  /// readyD reads them); an issue waits on its merge task and its child issues.
  pure def depsG(needs: str -> Set[str], bl: Set[(str, str)], par: Set[(str, str)], n: str): Set[str] =
    if (ISSUES.contains(n)) Set(mergeOf(n)).union(par.filter(p => p._2 == n).map(p => p._1))
    else getOr(needs, n, NO_TASKS).union(bl.filter(b => b._1 == issueOf(n)).map(b => b._2))
  /// Whether the waits and links form a loop (paths up to 12 waits long).
  pure def loopIn(needs: str -> Set[str], bl: Set[(str, str)], par: Set[(str, str)]): bool =
    needs.keys().union(ISSUES).exists(t => {
      val reach = range(0, 12).foldl(depsG(needs, bl, par, t), (acc, i) =>
        acc.union(acc.map(u => depsG(needs, bl, par, u)).flatten()))
      reach.contains(t)
    })

  /// LOOP: an edit of X's plan makes Y wait for the whole issue I, whose A waits for Y or X: a loop.
  /// Dispatch refuses it and the plans stay as they were. Without LOOP Dispatch accepts it.
  action addLoop = {
    val needs2 = s.needs.set("Y", needsOf(s, "Y").union(Set("I")))
    all {
      inPlan(s, "Y"), not(s.merged), not(needsOf(s, "Y").contains("I")),
      s' = if (on("LOOP") and loopIn(needs2, s.blockedBy, s.parents)) { ...s, faults: s.faults + 1 }
           else bump({ ...s, needs: needs2, version: s.version + 1, faults: s.faults + 1 }, "X"),
    }
  }

  /// Rule 13 (brief version 26): issues run at the same time, so nothing serializes two issues'
  /// transactions except a shared lock. Five graph edits; with A waiting for task Y, none forms a
  /// loop alone, and these pairs do: wI and wX (B -> X -> MX -> Y -> B); bIX and wX (Y -> B -> X ->
  /// MX -> Y); wI and pIX (B -> X -> I -> M -> ... -> J -> B); nI and wX (A -> Y -> B -> A).
  ///   wI: I's plan, B waits for the whole issue X.   wX: X's plan, Y waits for task B.
  ///   nI: I's plan, B needs A (a need inside one issue).
  ///   bIX: I is blocked by X (I's tasks wait for X). pIX: I's parent becomes X (X waits for I).
  pure val EDITS = Set("wI", "wX", "nI", "bIX", "pIX")
  /// A wait that names another issue, or a blocked_by or parent link.
  pure def crossEdit(e: str): bool = e != "nI"
  pure def present(st: State, e: str): bool =
    if (e == "wI") needsOf(st, "B").contains("X") else if (e == "wX") needsOf(st, "Y").contains("B")
    else if (e == "nI") needsOf(st, "B").contains("A") else if (e == "bIX") st.blockedBy.contains(("I", "X"))
    else st.parents.contains(("I", "X"))
  pure def addTo(st: State, t: str, n: str): str -> Set[str] =
    if (st.needs.keys().contains(t)) st.needs.set(t, st.needs.get(t).union(Set(n))) else st.needs
  /// Each edit is a change of the issues it names: a link to a parent changes the child and the
  /// parent (rule 13: both read again).
  def applyEdit(st: State, e: str): State =
    if (e == "wI") bump({ ...st, needs: addTo(st, "B", "X"), version: st.version + 1 }, "I")
    else if (e == "wX") bump({ ...st, needs: addTo(st, "Y", "B"), version: st.version + 1 }, "X")
    else if (e == "nI") bump({ ...st, needs: addTo(st, "B", "A"), version: st.version + 1 }, "I")
    else if (e == "bIX") bump({ ...st, blockedBy: st.blockedBy.union(Set(("I", "X"))), version: st.version + 1 }, "I")
    else bump(bump({ ...st, parents: st.parents.union(Set(("I", "X"))), version: st.version + 1 }, "I"), "X")
  def loopAfter(st: State, e: str): bool = {
    val st2 = applyEdit(st, e)
    loopIn(st2.needs, st2.blockedBy, st2.parents)
  }
  /// LOCK (owner, 23:53Z; brief version 26 rule 13): every edit that adds or changes a need, a wait
  /// or a merge mark, and every blocked_by and parent edit, takes the lock first; then the read of
  /// the plans and links, the loop check (LOOP) and the write are one transaction. LOCKCROSS (the
  /// control): only waits that name another issue, and the links, take it. Without the lock an
  /// edit's own issue's transaction checks the plans as it sees them and writes later.
  def locked(e: str): bool = on("LOCK") or (on("LOCKCROSS") and crossEdit(e))
  def canEdit(st: State, e: str): bool =
    EDITS.contains(e) and not(present(st, e)) and st.pend.get(e) < 0 and not(st.merged) and
    (e == "wX" or e == "bIX" or inPlan(st, "B")) and (e != "wX" or inPlan(st, "Y"))
  def editLockedOf(st: State, e: str): State =
    if (on("LOOP") and loopAfter(st, e)) { ...st, faults: st.faults + 1 } else { ...applyEdit(st, e), faults: st.faults + 1 }
  def editCheckOf(st: State, e: str): State =
    if (on("LOOP") and loopAfter(st, e)) { ...st, faults: st.faults + 1 } else { ...st, pend: st.pend.set(e, st.version), faults: st.faults + 1 }
  def editWriteOf(st: State, e: str): State = { ...applyEdit(st, e), pend: st.pend.set(e, -1) }
  def canEditLocked(st: State, e: str): bool = canEdit(st, e) and locked(e)
  def canEditCheck(st: State, e: str): bool = canEdit(st, e) and not(locked(e))
  def canEditWrite(st: State, e: str): bool = EDITS.contains(e) and st.pend.get(e) >= 0
  action graphEdit = {
    nondet e = EDITS.oneOf()
    any {
      all { canEditLocked(s, e), s' = editLockedOf(s, e) },
      all { canEditCheck(s, e), s' = editCheckOf(s, e) },
    }
  }
  action editWrite = { nondet e = EDITS.oneOf() all { canEditWrite(s, e), s' = editWriteOf(s, e) } }

  pure def initState(ref: str): State = {
    needs: plan1(ref), version: 1, reports: Set(), voided: Set(),
    up: true, round: ALL_TASKS.mapBy(t => 0), saved: Map(), inflight: Set(), settled: Set(),
    waiting: Set(), ciOrig: Map(), briefs: Map(), applied: Set(), procs: Set(), nextId: 0,
    began: Map(), sent: Set(), accepted: Set(), merged: false, notices: Set(), mergeOk: true,
    blockedBy: Set(), parents: Set(), pend: EDITS.mapBy(e => -1),
    irev: ISSUES.mapBy(i => 0), gseq: 0, inbox: Set(), subscribed: true, listed: ISSUES,
    known: ISSUES.mapBy(i => ISSUES.mapBy(j => 0)),
    maxSeen: 0, dropNext: false, lostTail: false, unacked: Set(), eligible: ISSUES, bootSet: ISSUES, faults: 0,
  }
  /// ELIGIBLE: issue X becomes eligible only after the boot. The daemon has listed I and Z; X's
  /// worker has no snapshot.
  pure def initLate(ref: str): State = {
    val st = initState(ref)
    val early = ISSUES.exclude(Set("X"))
    { ...st, eligible: early, bootSet: early, listed: early, known: st.known.set("X", ISSUES.mapBy(j => -1)) }
  }
  /// PARENTWAKE: Z is X's child, so X is done only when Z1 has passed.
  pure def withChild(st: State): State = { ...st, parents: Set(("Z", "X")) }

  /// A waits for task Y of issue X, or for the whole issue X; X is eligible from the start or only
  /// after the boot; Z is X's child or a separate issue.
  action init = {
    nondet ref = Set("Y", "X").oneOf()
    nondet late = Set(false, true).oneOf()
    nondet child = Set(false, true).oneOf()
    val st = if (late) initLate(ref) else initState(ref)
    s' = if (child) withChild(st) else st
  }

  action step = any {
    {
      nondet k = KINDS.oneOf()
      nondet t = ALL_TASKS.union(Set("C")).oneOf()
      all { canMove(s, { kind: k, task: t }), s' = applyMove(s, { kind: k, task: t }) }
    },
    {
      // Sampling weight only: a fault is tried on about one step in eight, so the simulator
      // reaches faults late in a run. The reachable states are the same.
      nondet coin = 0.to(7).oneOf()
      all { coin == 0, s.faults < MAX_FAULTS,
            any { crashDaemon, reconnect, loseEvent, crashWorker, crashAgent, failCheck, voidPass, redeliver, editPlan, dropCross, addLoop,
                  ciFail, graphEdit } }
    },
    editWrite,
  }

  // ---- named steps for the scripted runs in task_graph_test.qnt ----

  action crashWorkerAs(j: str): bool = all { s.up, s.inbox.exists(e => e.reader == j), s' = workerCrashed(s, j, on("ACKAFTER")) }
  action crashAs(t: str): bool = all {
    procsOf(s, t) != Set(), s' = { ...s, procs: s.procs.exclude(Set(pick(procsOf(s, t)))), faults: s.faults + 1 },
  }
  action initWith(ref: str): bool = s' = initState(ref)
  action initLateWith(ref: str): bool = s' = initLate(ref)
  action initWithChild(ref: str): bool = s' = withChild(initState(ref))

  /// Brief rule 5: A's CI fails on A's finished attempt a. The failure goes to the implementing
  /// agent at once: A reopens (the CI fix), with the CI finding. The checks running on attempt a go
  /// on; the daemon fixes them as the CI fix's waiting set, merged with any set it shares a check
  /// with (MERGE).
  action ciFail = {
    val a = rnd(s, "A")
    val ci = { task: "C", round: a, pass: false, names: Set("A") }
    val w = Set(("C", a)).union(roundChecks(s).map(d => cur(s, d)).filter(d =>
      runningKey(s, d) and shares(s, ("C", a), d)))
    val overlap = s.waiting.filter(v => v.intersect(w) != Set())
    all {
      inPlan(s, "A"), not(s.merged), s.sent.exists(r => r.task == "A" and r.round == a and r.pass),
      not(s.sent.contains(ci)),
      s' = bump(tellRunning({ ...s,
        round: s.round.set("A", a + 1),
        briefs: s.briefs.put(("A", a + 1), Set(ci)),
        reports: store(s.reports, ci), sent: s.sent.union(Set(ci)),
        ciOrig: s.ciOrig.put(a, w),
        waiting: if (on("MERGE")) s.waiting.exclude(overlap).union(Set(overlap.flatten().union(w)))
                 else s.waiting.union(Set(w)),
        faults: s.faults + 1 }), "I"),
    }
  }
  action mv(k: str, t: str): bool = all { canMove(s, { kind: k, task: t }), s' = applyMove(s, { kind: k, task: t }) }
  action failAs(c: str, names: Set[str]): bool = all {
    procsOf(s, c) != Set(), s' = { ...finish(s, pick(procsOf(s, c)), false, names), faults: s.faults + 1 },
  }
  action voidAs(c: str): bool = all {
    inPlan(s, c), s.sent.exists(r => r.task == c and r.round == rnd(s, c) and r.pass),
    not(s.voided.contains(cur(s, c))), not(s.merged),
    s' = bump({ ...s, voided: s.voided.union(Set(cur(s, c))), faults: s.faults + 1 }, "I"),
  }
  action redeliverAs(t: str): bool = all { s.sent.exists(r => r.task == t), s' = redelivered(s, t) }
  action editAs(e: str): bool = all { canEditLocked(s, e), s' = editLockedOf(s, e) }
  action editCheckAs(e: str): bool = all { canEditCheck(s, e), s' = editCheckOf(s, e) }
  action editWriteAs(e: str): bool = all { canEditWrite(s, e), s' = editWriteOf(s, e) }

  // ---- properties ----

  /// P1: no (task, round) ever has two live agents.
  val p1 = s.procs.forall(p => s.procs.forall(q =>
    (p.task == q.task and p.round == q.round) implies p.id == q.id))

  /// P2: M never merges work whose current rounds have not all passed in R6's sense.
  val p2 = s.mergeOk

  /// P3: from this state, the fixed fault-free schedule MOVE_LIST, in which architects act on their
  /// notices, reaches I's merge within FINISH_STEPS steps.
  val p3 = finishes(s)

  /// P4: (a) a report Dispatch accepted for a current round stays readable or is in task status;
  /// (b) every counted failure that reopened, or would have reopened, a task reaches the round that
  /// reopen made.
  val p4 =
    s.accepted.forall(r => (inPlan(s, r.task) and r.round == rnd(s, r.task)) implies
      (s.reports.contains(r) or s.applied.contains(r))) and
    s.accepted.forall(f => not(f.pass) implies f.names.forall(x => {
      val b = getOr(getOr(s.began, (f.task, f.round), Map()), x, -1)
      rnd(s, x) > b implies getOr(s.briefs, (x, b + 1), Set()).contains(f)
    }))

  /// P5: every task that waits on a task another issue's plan dropped has its architect told.
  val p5 = s.needs.keys().forall(t => needsOf(s, t).forall(n =>
    (ALL_TASKS.contains(n) and issueOf(n) != issueOf(t) and not(inPlan(s, n))) implies
      s.notices.contains((t, n))))

  /// The J round the check report r's round began on.
  pure def jRound(st: State, r: Report): int = getOr(getOr(st.began, (r.task, r.round), Map()), "J", -1)

  /// P6: a reopened round of A or B, once started, holds every counted failure that names it and
  /// checked the same J round, and a task reopens at most once for the check reports of one J round.
  val p6 =
    s.saved.keys().forall(k => (IMPLS.contains(k._1) and k._2 > 0) implies {
      val b = getOr(s.briefs, k, Set())
      val js = b.map(r => jRound(s, r))
      s.accepted.forall(f => (not(f.pass) and f.names.contains(k._1) and js.contains(jRound(s, f))) implies b.contains(f))
    }) and
    s.briefs.keys().forall(k1 => s.briefs.keys().forall(k2 =>
      (k1._1 == k2._1 and k1._2 < k2._2) implies
        s.briefs.get(k1).map(r => jRound(s, r)).intersect(s.briefs.get(k2).map(r => jRound(s, r))) == Set()))

  /// P7 (brief rule 5): a CI fix of A's attempt a does not finish while a check that was running on
  /// attempt a at the CI failure has not reported, so no finding is lost; and every report a
  /// reopened round (x, n) holds checked x's attempt n - 1, so no attempt is reopened twice.
  val p7 =
    s.ciOrig.keys().forall(a =>
      s.ciOrig.get(a).exists(k => k._1 != "C" and not(s.sent.exists(r => r.task == k._1 and r.round == k._2)))
        implies not(s.sent.exists(r => r.task == "A" and r.round == a + 1))) and
    s.briefs.keys().forall(k => s.briefs.get(k).forall(r => attemptOf(s, r, k._1) == k._2 - 1))

  /// P8 (rule 13): the plans' waits and the issues' blocked_by and parent links never form a loop.
  val p8 = not(loopIn(s.needs, s.blockedBy, s.parents))

  /// P9 (rule 13, boot): once the daemon is up, subscribed and has listed issue i, every change of i
  /// is in its snapshot of i or still on its way: some event of i it has not handled would make it
  /// read i again (by the comparison the daemon uses).
  val p9 = ISSUES.forall(i => not(s.up and s.subscribed and s.listed.contains(i)) or currentIssue(s, i) or
    s.inbox.union(s.unacked).exists(e => e.reader == i and isNewEv(s, e)) or s.lostTail)

  /// P10 (WAKE, brief version 34): once the daemon is up, subscribed and has listed issue i, every
  /// change of each issue that i's decisions read (i itself, and the issues its tasks wait for or it
  /// is blocked by) is in i's snapshot or still on its way to i's worker (also as an event the stream
  /// will deliver again).
  val p10 = ISSUES.forall(i => not(s.up and s.subscribed and s.listed.contains(i)) or
    readsOfIssue(s, i).forall(j => s.known.get(i).get(j) == s.irev.get(j)) or
    s.inbox.union(s.unacked).exists(e => e.reader == i and isNewEv(s, e)) or s.lostTail)

  /// A witness that the model can merge at all.
  val mergedWitness = not(s.merged)
}
