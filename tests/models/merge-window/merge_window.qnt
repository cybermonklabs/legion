/// The entry window; stacks and implementation conformance are separate models/tests.
module merge_window {
  pure val PRS = Set(1, 2, 3, 4)
  pure val HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)
  pure val REQUIRED = Set("ci-ok")
  pure val BUILD_LIMIT = 2
  pure val MERGE_LIMIT = 2
  pure val ENV_LIMIT = 78
  pure val EVENTS = Set("push", "approve", "dismiss", "checks", "rank", "issue", "close", "reopen", "unread", "group-passed", "group-failed", "group-timed-out", "person", "lost", "main")

  type DeliveryRank = { known: bool, unread: str, hasIssue: bool, issueKey: str, project: str, priority: int, boardRank: str }
  type PullRequest = {
    number: int, head: int, factsHead: int, headRef: str, baseRef: str,
    draft: bool, queued: bool, status: str, approvals: Set[int], carriedFrom: Set[int],
    failedChecks: Set[str], checksHead: int, stack: int, stackKnown: bool,
    rank: DeliveryRank, unread: Set[str],
  }
  type Facts = { prs: int -> PullRequest, conflicts: Set[(int, int)], unreadConflicts: Set[(int, int)], base: int }
  type PullRequestVerdict = { number: int, kind: str, holders: Set[int], unread: Set[str] }
  type HeadVerdict = { members: int -> PullRequestVerdict, passes: bool }
  type Posted = { present: bool, head: int, facts: Facts, verdict: HeadVerdict }
  type Exit = { members: Set[int], cause: str, actor: str }
  type Group = { members: List[int], result: str }
  type State = {
    facts: Facts, posted: int -> Posted, queue: List[int], groups: List[Group],
    pending: Set[int], lost: Set[int], ownPush: Set[int], counts: str -> int, envCount: int,
    entered: Set[int], wasHeld: Set[int], freed: Set[int], landed: Set[int],
    badEntry: bool, raceEntry: bool, badWindowExit: bool, lastExit: Exit,
  }
  var state: State

  pure def rank(priority: int, project: str, board: str): DeliveryRank = {
    known: true, unread: "", hasIssue: true, issueKey: project, project: project, priority: priority, boardRank: board,
  }
  pure val noPriority = rank(5, "A", "U")
  pure val noIssue = { ...noPriority, hasIssue: false, issueKey: "", project: "", boardRank: "" }
  // These finite strings retain the production byte order, including B before a.
  pure val BOARD = Map("" -> 0, "B" -> 1, "U" -> 2, "V" -> 3, "a" -> 4)
  pure def compareRank(a: DeliveryRank, b: DeliveryRank): int =
    if (not(a.hasIssue) and not(b.hasIssue)) 0
    else if (not(a.hasIssue)) 1
    else if (not(b.hasIssue)) -1
    else if (a.priority < b.priority) -1
    else if (a.priority > b.priority) 1
    else if (a.project != b.project) 0
    else if (BOARD.get(a.boardRank) < BOARD.get(b.boardRank)) -1
    else if (BOARD.get(a.boardRank) > BOARD.get(b.boardRank)) 1
    else 0

  pure def ready(p: PullRequest): bool = and {
    p.status == "open",
    or { p.queued, and {
      p.factsHead == p.head, p.checksHead == p.head, p.unread.size() == 0,
      p.approvals.exists(h => h == p.head or p.carriedFrom.contains(h)),
      p.failedChecks.intersect(REQUIRED).size() == 0,
    } },
  }
  pure def subject(p: PullRequest): bool = and {
    p.status == "open", not(p.draft), p.baseRef == "main", p.queued or p.approvals.size() > 0,
  }
  pure def initialPR(n: int): PullRequest = {
    number: n, head: n, factsHead: n, headRef: Map(1 -> "p1", 2 -> "p2", 3 -> "p3", 4 -> "p4").get(n), baseRef: "main", draft: false,
    queued: false, status: "open", approvals: if (n == 2 or n == 3) Set(n) else Set(5),
    carriedFrom: Set(), failedChecks: Set(), checksHead: n, stack: 0, stackKnown: true,
    rank: { ...rank(if (n == 1) 0 else 1, if (n == 3) "B" else "A", if (n == 4) "a" else "U"), issueKey: Map(1 -> "ACME-1", 2 -> "ACME-2", 3 -> "EXAMPLE-1", 4 -> "ACME-3").get(n) },
    unread: Set(),
  }
  pure val initialFacts: Facts = {
    prs: PRS.mapBy(initialPR), conflicts: Set((2, 1), (4, 1), (4, 2), (3, 2)), unreadConflicts: Set(), base: 0,
  }
  pure def readUnknown(p: PullRequest): bool = or {
    p.unread.size() > 0, p.factsHead != p.head, p.checksHead != p.head,
  }
  pure def judge(f: Facts, n: int): PullRequestVerdict = {
    val p = f.prs.get(n)
    val relevant = PRS.filter(q => {
      val other = f.prs.get(q)
      and { q != n, other.status == "open", ready(other) or readUnknown(other),
        not(p.rank.known) or not(other.rank.known) or compareRank(other.rank, p.rank) == -1 }
    })
    val holders = relevant.filter(q => {
      val other = f.prs.get(q)
      and { ready(other), p.rank.known, other.rank.known,
        compareRank(other.rank, p.rank) == -1, f.conflicts.contains((p.head, other.head)),
        not(f.unreadConflicts.contains((p.head, other.head))) }
    })
    val unread = relevant.fold(Set(), (out, q) => {
      val other = f.prs.get(q)
      val pair = (p.head, other.head)
      if (f.unreadConflicts.contains(pair)) out.union(Set("conflict"))
      else if (not(f.conflicts.contains(pair))) out
      else out.union(
        (if (not(p.rank.known)) Set(p.rank.unread) else Set())
          .union(if (not(other.rank.known)) Set(other.rank.unread) else Set())
          .union(if (readUnknown(other)) Set("state") else Set()))
    })
    if (p.queued) { number: n, kind: "queued", holders: Set(), unread: Set() }
    else { number: n, kind: if (holders.size() > 0) "held" else if (unread.size() > 0) "not-judged" else "free", holders: holders, unread: unread }
  }
  pure def evaluateHead(f: Facts, h: int): HeadVerdict = {
    val members = PRS.filter(n => f.prs.get(n).head == h and subject(f.prs.get(n))).mapBy(n => judge(f, n))
    { members: members, passes: members.keys().forall(n => {
      val k = members.get(n).kind
      k == "free" or k == "queued"
    }) }
  }
  pure def postAll(f: Facts): int -> Posted = HEADS.mapBy(h => {
    present: PRS.exists(n => f.prs.get(n).head == h and subject(f.prs.get(n))),
    head: h, facts: f, verdict: evaluateHead(f, h),
  })
  pure val emptyExit: Exit = { members: Set(), cause: "none", actor: "none" }
  pure def heldMembers(posted: int -> Posted): Set[int] = PRS.filter(n => HEADS.exists(h => {
    val v = posted.get(h)
    and { v.present, v.verdict.members.keys().contains(n), v.verdict.members.get(n).kind == "held" }
  }))
  pure def touched(s: State, f: Facts, event: str): State = {
    ...s, facts: f, pending: PRS, envCount: s.envCount + 1,
    counts: s.counts.setBy(event, n => n + 1), lastExit: emptyExit,
  }
  pure def dropQueued(s: State, removed: Set[int], cause: str, actor: str): State = {
    val actual = removed.intersect(PRS.filter(n => s.queue.indices().exists(i => s.queue.nth(i) == n)))
    { ...s,
      facts: { ...s.facts, prs: s.facts.prs.keys().mapBy(n => {
        val p = s.facts.prs.get(n)
        { ...p, queued: if (actual.contains(n)) false else p.queued }
      }) },
      queue: s.queue.select(n => not(actual.contains(n))), groups: if (actual.size() > 0) List() else s.groups,
      lastExit: { members: actual, cause: cause, actor: actor },
    }
  }
  action budget(event: str): bool = all { state.envCount < ENV_LIMIT, state.counts.get(event) < (if (event == "group-passed") 64 else 1) }
  action init = all { state' = {
    facts: initialFacts, posted: postAll(initialFacts), queue: List(), groups: List(),
    pending: PRS, lost: Set(), ownPush: Set(), counts: EVENTS.mapBy(_ => 0), envCount: 0,
    entered: Set(), wasHeld: Set(), freed: Set(), landed: Set(), badEntry: false, raceEntry: false,
    badWindowExit: false, lastExit: emptyExit,
  } }
  action inspect(condition: bool): bool = all { assert(condition), state' = state }

  action approve(n: int): bool = all {
    budget("approve"), state.facts.prs.get(n).status == "open",
    state' = touched(state, { ...state.facts, prs: state.facts.prs.setBy(n, p => { ...p, approvals: p.approvals.union(Set(p.head)) }) }, "approve"),
  }
  action dismiss(n: int): bool = all {
    budget("dismiss"), state.facts.prs.get(n).approvals.size() > 0,
    state' = touched(state, { ...state.facts, prs: state.facts.prs.setBy(n, p => { ...p, approvals: Set(), carriedFrom: Set() }) }, "dismiss"),
  }
  action checks(n: int, failed: bool): bool = all {
    budget("checks"),
    state' = touched(state, { ...state.facts, prs: state.facts.prs.setBy(n, p => {
      ...p, failedChecks: if (failed) Set("ci-ok") else Set(), checksHead: p.head, unread: p.unread.exclude(Set("checks")),
    }) }, "checks"),
  }
  action push(n: int, forward: bool, h: int): bool = all {
    budget("push"), state.facts.prs.get(n).status == "open", h != state.facts.prs.get(n).head,
    nondet edges = Set(initialFacts.conflicts, Set(), tuples(HEADS, HEADS)).oneOf()
    val s = dropQueued(state, Set(n), "head-pushed", "github")
    val conflicts = if (PRS.exists(q => s.facts.prs.get(q).head == h)) s.facts.conflicts
      else s.facts.conflicts.filter(pair => pair._1 != h and pair._2 != h)
        .union(edges.filter(pair => pair._1 == h or pair._2 == h))
    val f = { ...s.facts, conflicts: conflicts, prs: s.facts.prs.setBy(n, p => {
      ...p, head: h, factsHead: h, checksHead: h, failedChecks: Set(),
      carriedFrom: if (forward) p.carriedFrom.union(Set(p.head)) else Set(),
    }) }
    state' = { ...touched(s, f, "push"), ownPush: Set(n), lastExit: s.lastExit },
  }
  action changeRank(n: int, priority: int, board: str): bool = all {
    budget("rank"),
    state' = touched(state, { ...state.facts, prs: state.facts.prs.setBy(n, p => { ...p, rank: { ...p.rank, known: true, priority: priority, boardRank: board } }) }, "rank"),
  }
  action changeIssue(n: int, hasIssue: bool, project: str): bool = all {
    budget("issue"),
    state' = touched(state, { ...state.facts, prs: state.facts.prs.setBy(n, p => {
      ...p, rank: if (hasIssue) rank(1, project, "U") else noIssue,
    }) }, "issue"),
  }
  action closePR(n: int): bool = all {
    budget("close"), state.facts.prs.get(n).status == "open",
    val s = dropQueued(state, Set(n), "closed", "github")
    state' = { ...touched(s, { ...s.facts, prs: s.facts.prs.setBy(n, p => { ...p, status: "closed" }) }, "close"), lastExit: s.lastExit },
  }
  action reopen(n: int): bool = all {
    budget("reopen"), state.facts.prs.get(n).status == "closed",
    state' = touched(state, { ...state.facts, prs: state.facts.prs.setBy(n, p => { ...p, status: "open" }) }, "reopen"),
  }
  action failedRead(n: int, kind: str): bool = all {
    budget("unread"),
    val f = state.facts
    val p = f.prs.get(n)
    state' = touched(state,
      if (kind == "rank" or kind == "issue") { ...f, prs: f.prs.set(n, { ...p, rank: { ...p.rank, known: false, unread: kind } }) }
      else if (kind == "state") { ...f, prs: f.prs.set(n, { ...p, unread: Set("checks") }) }
      else { ...f, unreadConflicts: f.unreadConflicts.union(Set((2, 1))) }, "unread"),
  }
  action loseEvent: bool = all {
    budget("lost"), state.pending.size() > 0,
    state' = { ...touched(state, state.facts, "lost"), pending: Set(), lost: state.pending },
  }
  action mainMoves: bool = all {
    budget("main"), nondet edges = Set(initialFacts.conflicts, Set(), tuples(HEADS, HEADS)).oneOf()
    state' = touched(state, { ...state.facts, base: state.facts.base + 1, conflicts: edges }, "main"),
  }

  // Only this call site is changed by planted faults. The properties never read its altered input.
  action evaluate = evaluateWith(true, false, false, false, false)
  action evaluateWith(allEvents: bool, approvalOnly: bool, unreadAsNone: bool, ignoreConflicts: bool, dequeue: bool): bool = all {
    state.pending.size() > 0, allEvents or state.ownPush.size() > 0,
    val f = state.facts
    val input = { ...f,
      prs: PRS.mapBy(n => {
        val p = f.prs.get(n)
        { ...p,
          failedChecks: if (approvalOnly) Set() else p.failedChecks,
          rank: if (unreadAsNone and p.rank.unread == "issue") noIssue else p.rank,
        }
      }),
      conflicts: if (ignoreConflicts) tuples(HEADS, HEADS) else f.conflicts,
    }
    val posted = HEADS.mapBy(h =>
      if (allEvents or state.ownPush.exists(n => f.prs.get(n).head == h)) {
        present: PRS.exists(n => f.prs.get(n).head == h and subject(f.prs.get(n))),
        head: h, facts: f, verdict: evaluateHead(input, h),
      } else state.posted.get(h))
    val held = heldMembers(posted)
    val s = if (dequeue) dropQueued(state, PRS, "window", "window") else { ...state, lastExit: emptyExit }
    state' = {
      ...s, posted: posted, pending: Set(), lost: Set(), ownPush: Set(),
      wasHeld: state.wasHeld.union(held), freed: state.freed.union(state.wasHeld.exclude(held)),
      badWindowExit: state.badWindowExit or state.queue.indices().exists(i => not(s.queue.indices().exists(j => s.queue.nth(j) == state.queue.nth(i)))),
    },
  }
  action reconcile: bool = all {
    state.pending.size() == 0,
    HEADS.exists(h => state.posted.get(h).facts != state.facts) or state.lost.size() > 0,
    state' = { ...state, pending: PRS, lost: Set(), lastExit: emptyExit },
  }
  def stale: bool = HEADS.exists(h => state.posted.get(h).present and state.posted.get(h).facts != state.facts)
  pure def current(s: State, h: int): bool = s.posted.get(h).present and s.posted.get(h).facts == s.facts
  def admissible(n: int): bool = {
    val p = state.facts.prs.get(n)
    and { subject(p), not(p.queued), p.failedChecks.intersect(REQUIRED).size() == 0,
      state.posted.get(p.head).present, state.posted.get(p.head).verdict.passes }
  }
  def eligible(n: int): bool = admissible(n) and ready(state.facts.prs.get(n))
  action enter(n: int): bool = all {
    admissible(n),
    val p = state.facts.prs.get(n)
    val truth = evaluateHead(state.facts, p.head).passes
    state' = {
      ...state, facts: { ...state.facts, prs: state.facts.prs.set(n, { ...p, queued: true }) },
      queue: state.queue.append(n), pending: PRS, entered: state.entered.union(Set(n)), lastExit: emptyExit,
      badEntry: state.badEntry or (current(state, p.head) and not(truth)),
      raceEntry: state.raceEntry or not(truth),
    },
  }
  action enter1 = enter(1)
  action enter2 = enter(2)
  action enter3 = enter(3)
  action enter4 = enter(4)
  // Groups are consecutive prefixes, each extending the queued changes already under it.
  action build: bool = all {
    state.queue.length() > 0, state.groups.length() < BUILD_LIMIT,
    state.groups.length() < state.queue.length(),
    val prefixSize = state.groups.length() + 1
    state' = { ...state, groups: state.groups.append({ members: state.queue.slice(0, prefixSize), result: "building" }), lastExit: emptyExit },
  }
  action groupResult(result: str): bool = {
    val event = if (result == "passed") "group-passed" else if (result == "failed") "group-failed" else "group-timed-out"
    nondet index = state.groups.indices().oneOf()
    all {
      budget(event), state.groups.nth(index).result == "building",
      state' = { ...touched(state, state.facts, event), groups: state.groups.replaceAt(index, { ...state.groups.nth(index), result: result }) },
    }
  }
  action resolveGroup = any { groupResult("passed"), groupResult("failed"), groupResult("timed-out") }
  action mergeGroup: bool = {
    nondet index = state.groups.indices().filter(i => state.groups.nth(i).result == "passed" and state.groups.nth(i).members.length() <= MERGE_LIMIT).oneOf()
    val members = state.groups.nth(index).members
    val group = PRS.filter(n => members.indices().exists(i => members.nth(i) == n))
    nondet edges = Set(initialFacts.conflicts, Set(), tuples(HEADS, HEADS)).oneOf()
    val s = dropQueued(state, group, "landed", "github")
    all { state' = { ...s,
      facts: { ...s.facts, base: s.facts.base + 1, conflicts: edges, prs: PRS.mapBy(n => {
        val p = s.facts.prs.get(n)
        { ...p, status: if (group.contains(n)) "landed" else p.status }
      }) },
      pending: PRS, landed: state.landed.union(group),
    } }
  }
  action ejectGroup: bool = {
    nondet index = state.groups.indices().filter(i => state.groups.nth(i).result == "failed" or state.groups.nth(i).result == "timed-out").oneOf()
    val group = state.groups.nth(index)
    val removed = Set(group.members.nth(group.members.length() - 1))
    all { state' = { ...dropQueued(state, removed, if (group.result == "failed") "group-failed" else "group-timed-out", "github"), pending: PRS } }
  }
  action removeByPerson(n: int): bool = all {
    budget("person"), state.queue.indices().exists(i => state.queue.nth(i) == n),
    val s = dropQueued(state, Set(n), "person", "person")
    state' = { ...touched(s, s.facts, "person"), lastExit: s.lastExit },
  }
  action environment: bool = any {
    { nondet n = PRS.oneOf() approve(n) },
    { nondet n = PRS.oneOf() dismiss(n) },
    { nondet n = PRS.oneOf() nondet failed = Set(true, false).oneOf() checks(n, failed) },
    { nondet n = PRS.oneOf() nondet forward = Set(true, false).oneOf()
      nondet nextHead = HEADS.oneOf() push(n, forward, nextHead) },
    { nondet n = PRS.oneOf() nondet priority = Set(0, 1, 5).oneOf()
      nondet board = Set("B", "U", "V", "a").oneOf() changeRank(n, priority, board) },
    { nondet n = PRS.oneOf() nondet hasIssue = Set(true, false).oneOf()
      nondet project = Set("A", "B").oneOf() changeIssue(n, hasIssue, project) },
    { nondet n = PRS.oneOf() closePR(n) },
    { nondet n = PRS.oneOf() reopen(n) },
    { nondet n = PRS.oneOf() nondet kind = Set("rank", "issue", "state", "conflict").oneOf() failedRead(n, kind) },
    { nondet n = PRS.oneOf() removeByPerson(n) },
    loseEvent, mainMoves,
  }
  action stutter = all { state' = state }
  action step = any { environment, evaluate, reconcile, enter1, enter2, enter3, enter4, build, resolveGroup, mergeGroup, ejectGroup, stutter }

  // History flags are captured on the firing step, not checked against an exit label that can lag.
  val entryRespectsCurrent = not(state.badEntry)
  val windowNeverDequeues = not(state.badWindowExit)
  val holdersReady = HEADS.forall(h => current(state, h) implies state.posted.get(h).verdict.members.keys().forall(n =>
    state.posted.get(h).verdict.members.get(n).holders.forall(q => ready(state.facts.prs.get(q)))))
  val holdersHigher = HEADS.forall(h => current(state, h) implies state.posted.get(h).verdict.members.keys().forall(n =>
    state.posted.get(h).verdict.members.get(n).holders.forall(q => compareRank(state.facts.prs.get(q).rank, state.facts.prs.get(n).rank) == -1)))
  val holdersConflict = HEADS.forall(h => current(state, h) implies state.posted.get(h).verdict.members.keys().forall(n =>
    state.posted.get(h).verdict.members.get(n).holders.forall(q => state.facts.conflicts.contains((state.facts.prs.get(n).head, state.facts.prs.get(q).head)))))
  val highestNeverHeld = PRS.forall(n => {
    val p = state.facts.prs.get(n)
    and { ready(p), current(state, p.head),
      PRS.forall(q => not(ready(state.facts.prs.get(q))) or compareRank(state.facts.prs.get(q).rank, p.rank) != -1) }
      implies state.posted.get(p.head).verdict.members.get(n).kind != "held"
  })
  val safety = and { entryRespectsCurrent, holdersReady, holdersHigher, holdersConflict, highestNeverHeld, windowNeverDequeues }
  val noRace = not(state.raceEntry)
  val neverEntered = state.entered.size() == 0
  val neverHeld = state.wasHeld.size() == 0
  val neverFreed = state.freed.size() == 0
  val neverLanded = state.landed.size() == 0

  temporal fairEvaluate = weakFair(evaluate, state)
  temporal fairReconcile = weakFair(reconcile, state)
  temporal fairMerger = and { weakFair(enter1, state), weakFair(enter2, state), weakFair(enter3, state), weakFair(enter4, state) }
  temporal fairQueue = and { weakFair(build, state), weakFair(resolveGroup, state), weakFair(mergeGroup, state), weakFair(ejectGroup, state) }
  temporal fair = and { fairEvaluate, fairReconcile, fairMerger, fairQueue }
  temporal staleBecomesCurrent = fair implies leadsTo(stale, not(stale))
  temporal staleWithoutEvaluator = and { fairReconcile, fairMerger, fairQueue } implies leadsTo(stale, not(stale))
  temporal staleWithoutReconcile = and { fairEvaluate, fairMerger, fairQueue } implies leadsTo(stale, not(stale))
  temporal readyReachesQueue = fair implies and {
    always(always(eligible(1)) implies eventually(state.facts.prs.get(1).queued)),
    always(always(eligible(2)) implies eventually(state.facts.prs.get(2).queued)),
    always(always(eligible(3)) implies eventually(state.facts.prs.get(3).queued)),
    always(always(eligible(4)) implies eventually(state.facts.prs.get(4).queued)),
  }
  temporal readyWithoutMerger = and { fairEvaluate, fairReconcile, fairQueue } implies and {
    always(always(eligible(1)) implies eventually(state.facts.prs.get(1).queued)),
    always(always(eligible(2)) implies eventually(state.facts.prs.get(2).queued)),
    always(always(eligible(3)) implies eventually(state.facts.prs.get(3).queued)),
    always(always(eligible(4)) implies eventually(state.facts.prs.get(4).queued)),
  }
  def namesHolder(p: int, q: int): bool = HEADS.exists(h => {
    val v = state.posted.get(h)
    and { v.present, v.verdict.members.keys().contains(p), v.verdict.members.get(p).holders.contains(q) }
  })
  temporal holderEventuallyReleased = fair implies leadsTo(and { namesHolder(4, 2), not(ready(state.facts.prs.get(2))) }, not(namesHolder(4, 2)))
  temporal holderWithoutEvaluator = and { fairReconcile, fairMerger, fairQueue } implies leadsTo(and { namesHolder(4, 2), not(ready(state.facts.prs.get(2))) }, not(namesHolder(4, 2)))
}
