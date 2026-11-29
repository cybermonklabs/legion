/// The models pipeline's deep exhaustive module (dispatch://INFRA-6551): TLC checks every reachable state of the
/// full environment, every action of R5 with its per-behavior bound and the one lost event, on three requests,
/// which R3 allows. It keeps every definition, action and property of `merge_window`, so the planted faults patch
/// the call it runs. Two reductions keep the state small, each losing no behavior a property reads (README,
/// "The deep module"):
/// - Instance: requests 1, 2 and 4 and heads 1 to 6. Heads 6, 7 and 8 are interchangeable (no request starts at
///   one, no approval or initial conflict names one, and each catalog answer treats them alike), and a behavior
///   pushes once, so head 6 stands for all three.
/// - Queue: GitHub's merge queue by its effects. With three requests every prefix group can be built, so a group
///   result and its merge or ejection is one step: the queue's first one or two requests land, or one request is
///   ejected for a failed or timed-out group, with the same budgets. The group bookkeeping that the full model
///   carries between those steps is read by no property.
module merge_window_deep {
  import merge_window(PRS = Set(1, 2, 4), HEADS = Set(1, 2, 3, 4, 5, 6)) as W from "./merge_window"

  var transitions: int

  // A passed group of count requests merges them, count at most MERGE_LIMIT.
  action land(count: int): bool = {
    nondet edges = W::CATALOG.oneOf()
    nondet delivered = Set(true, false).oneOf()
    all {
      W::state.queue.length() >= count, W::lossAllowed(delivered),
      W::state' = W::landing(W::state, W::front(W::state.queue, count), edges, delivered),
    }
  }
  // A failed or timed-out group ejects its final request, the one at index.
  action eject(index: int, result: str): bool = {
    val event = if (result == "failed") "group-failed" else "group-timed-out"
    nondet delivered = Set(true, false).oneOf()
    all {
      W::budget(event), W::state.queue.indices().contains(index), W::lossAllowed(delivered),
      W::state' = W::ejection(W::touched(W::state, event), Set(W::state.queue.nth(index)), event, delivered),
    }
  }
  action landAny = { nondet count = 1.to(W::MERGE_LIMIT).oneOf() land(count) }
  action ejectAny = { nondet index = W::state.queue.indices().oneOf() nondet result = Set("failed", "timed-out").oneOf() eject(index, result) }
  action queueResult = any { landAny, ejectAny }

  action init = all { W::init, transitions' = 0 }
  action step = all {
    any { W::environment, W::evaluate, W::reconcile, W::enterAny, queueResult, W::stutter },
    transitions' = if (transitions < 3) transitions + 1 else 3,
  }
  // The step's parts, so the inductive step can be checked one part at a time; `step` is their union.
  pure def nextTransitions(t: int): int = if (t < 3) t + 1 else 3
  action stepEnvironment = all { W::environment, transitions' = nextTransitions(transitions) }
  action stepEvaluate = all { W::evaluate, transitions' = nextTransitions(transitions) }
  action stepReconcile = all { W::reconcile, transitions' = nextTransitions(transitions) }
  action stepEnter = all { W::enterAny, transitions' = nextTransitions(transitions) }
  action stepQueue = all { queueResult, transitions' = nextTransitions(transitions) }
  action stepStutter = all { W::stutter, transitions' = nextTransitions(transitions) }
  // The environment events a behavior has had: each action of R5, a group's failure or time-out among them, and
  // not the loss, which is a property of an event. `step` has at most 13; `stepWithin(k)` at most k, for the
  // temporal check of a smaller environment (README, "TLC, the temporal properties").
  pure def envEvents(s: W::State): int = W::EVENTS.exclude(Set("lost")).fold(0, (sum, e) => sum + s.counts.get(e))
  action stepWithin(limit: int): bool = all {
    any {
      all { envEvents(W::state) < limit, W::environment },
      W::evaluate, W::reconcile, W::enterAny, landAny,
      all { envEvents(W::state) < limit, ejectAny },
      W::stutter,
    },
    transitions' = if (transitions < 3) transitions + 1 else 3,
  }
  action stepWithin1 = stepWithin(1)
  action stepWithin2 = stepWithin(2)
  action stepWithin3 = stepWithin(3)
  action stepWithin4 = stepWithin(4)

  val entryRespectsCurrent = W::entryRespectsCurrent
  val holdersReady = W::holdersReady
  val holdersHigher = W::holdersHigher
  val holdersConflict = W::holdersConflict
  val highestNeverHeld = W::highestNeverHeld
  val windowNeverDequeues = W::windowNeverDequeues
  val noRace = W::noRace
  val noRaceInOneTransition = transitions >= 2 or W::noRace
  val noRaceInTwoTransitions = transitions >= 3 or W::noRace
  val someEntered = W::someEntered
  val someHeld = W::someHeld
  val someFreed = W::someFreed
  val someLanded = W::someLanded
  // A state that no fair action leaves while a top ready request is outside the queue: evaluate, reconcile, every
  // request's entry and the queue are all disabled. The behavior that stutters there is fair and violates
  // topReachesQueue, so the simulator, which cannot check a temporal property, can find that violation as a
  // violation of noStuckTop. It is not a property of the spec; it reads the same definitions as topReachesQueue.
  val stuckTop = and {
    W::PRS.exists(n => W::top(n) and not(W::state.facts.prs.get(n).queued)),
    W::PRS.forall(n => not(W::admissible(n))), W::state.pending == Set(), W::state.queue == List(),
    W::state.recorded == W::state.facts, W::readGitHub(W::state.facts) == W::state.facts,
  }
  val noStuckTop = not(stuckTop)

  // The queue's fairness: a nonempty queue eventually lands or ejects a request, as the full model's fair build,
  // result, merge and ejection give.
  temporal fairQueue = weakFair(queueResult, W::state)
  temporal fair = and { W::fairEvaluate, W::fairReconcile, W::fairMerger, fairQueue }
  temporal staleBecomesCurrent = fair implies W::staleSettles
  temporal staleWithoutEvaluator = and { W::fairReconcile, W::fairMerger, fairQueue } implies W::staleSettles
  temporal staleWithoutReconcile = and { W::fairEvaluate, W::fairMerger, fairQueue } implies W::staleSettles
  temporal readyReachesQueue = fair implies W::readyEnters
  temporal readyWithoutMerger = and { W::fairEvaluate, W::fairReconcile, fairQueue } implies W::readyEnters
  temporal holderEventuallyReleased = fair implies W::holderReleased
  temporal holderWithoutEvaluator = and { W::fairReconcile, W::fairMerger, fairQueue } implies W::holderReleased
  temporal topReachesQueue = fair implies W::topEnters
  temporal topWithoutMerger = and { W::fairEvaluate, W::fairReconcile, fairQueue } implies W::topEnters

  // The inductive invariant of the six safety properties, for Apalache: it holds initially, every step keeps it,
  // and it implies each property, in every state of these types, whatever its distance from init.
  pure val STATUSES = Set("open", "closed", "landed")
  pure val RANK_UNREAD = Set("", "rank", "issue")
  pure val ISSUE_KEYS = Set("", "A", "B", "ACME-1", "ACME-2", "ACME-3", "EXAMPLE-1")
  pure val PROJECTS = Set("", "A", "B")
  pure val PRIORITIES = Set(0, 1, 5)
  pure val UNREAD = Set("reviews", "checks")
  pure val CAUSES = Set("none", "head-pushed", "closed", "landed", "group-failed", "group-timed-out", "person", "window")
  pure val ACTORS = Set("none", "github", "person", "window")
  pure val PAIRS = tuples(W::HEADS, W::HEADS)
  // Every field of a request ranges over the values the model writes; the ones no action writes keep their start.
  pure def prTyped(n: int, p: W::PullRequest): bool = and {
    p.number == n, W::HEADS.contains(p.head), W::HEADS.contains(p.factsHead),
    p.headRef == W::initialPR(n).headRef, p.baseRef == "main", not(p.draft), p.stack == 0, p.stackKnown,
    STATUSES.contains(p.status), p.approvals.subseteq(W::HEADS), p.carriedFrom.subseteq(W::HEADS),
    p.failedChecks.subseteq(W::REQUIRED), W::HEADS.contains(p.checksHead) or p.checksHead == 0,
    RANK_UNREAD.contains(p.rank.unread), ISSUE_KEYS.contains(p.rank.issueKey), PROJECTS.contains(p.rank.project),
    PRIORITIES.contains(p.rank.priority), W::BOARD.keys().contains(p.rank.boardRank), p.unread.subseteq(UNREAD),
  }
  pure def factsTyped(f: W::Facts): bool = and {
    f.prs.keys() == W::PRS, W::PRS.forall(n => prTyped(n, f.prs.get(n))),
    f.conflicts.subseteq(PAIRS), f.unreadConflicts.subseteq(PAIRS),
  }
  pure def absentPost(h: int): W::Posted = { present: false, head: h, facts: W::initialFacts, verdict: W::absentVerdict }
  // Lemma: the posts are those of one evaluator pass: every post is what `postAll` makes of that pass's facts, the
  // facts of any present post; with no present post, every post is the absent one. So a current post shows the
  // verdict that the definitions give for the current facts.
  pure def passFacts(posted: int -> W::Posted): W::Facts =
    W::HEADS.fold(W::initialFacts, (acc, h) => if (posted.get(h).present) posted.get(h).facts else acc)
  pure def postsOfOnePass(posted: int -> W::Posted): bool = and {
    posted.keys() == W::HEADS,
    or {
      and {
        W::HEADS.exists(h => posted.get(h).present), factsTyped(passFacts(posted)),
        W::HEADS.forall(h => posted.get(h) == W::postAt(passFacts(posted), h, W::evaluateHead(passFacts(posted), h))),
      },
      W::HEADS.forall(h => posted.get(h) == absentPost(h)),
    },
  }
  // Lemma: the queue holds distinct requests, exactly those GitHub marks queued, and the deep module builds no group.
  pure def queueConsistent(s: W::State): bool = and {
    s.queue.indices().forall(i => W::PRS.contains(s.queue.nth(i))),
    s.queue.indices().forall(i => s.queue.indices().forall(j => i != j implies s.queue.nth(i) != s.queue.nth(j))),
    W::PRS.forall(n => s.facts.prs.get(n).queued iff s.queue.indices().exists(i => s.queue.nth(i) == n)),
    s.groups == List(),
  }
  pure def bookkeepingTyped(s: W::State, t: int): bool = and {
    s.counts.keys() == W::EVENTS, W::EVENTS.forall(e => s.counts.get(e) == 0 or s.counts.get(e) == 1),
    s.pending == W::PRS or s.pending == Set(), s.ownPush.subseteq(W::PRS), s.wasHeld.subseteq(W::PRS),
    s.landed.subseteq(W::PRS), s.lastExit.members.subseteq(W::PRS), CAUSES.contains(s.lastExit.cause),
    ACTORS.contains(s.lastExit.actor), 0 <= t, t <= 3,
  }
  // Every lemma but the posts', which `inductiveInit` makes true by building the posts with `postAll`.
  pure def typedState(s: W::State, t: int): bool = and {
    factsTyped(s.facts), factsTyped(s.recorded), queueConsistent(s), bookkeepingTyped(s, t),
    not(s.badEntry), not(s.badWindowExit),
  }
  pure def strengthened(s: W::State, t: int): bool = and { typedState(s, t), postsOfOnePass(s.posted) }
  val inductiveInvariant = strengthened(W::state, transitions)
  // A second inductive invariant, for the four holder properties and windowNeverDequeues, that never recomputes a
  // verdict: each present post's verdict meets those properties against the facts it was computed from. A current
  // post's facts are the current facts, so the properties follow; an evaluator pass posts verdicts that meet them
  // for any typed facts; and no other step writes a post. It leaves badEntry free.
  pure def verdictSound(f: W::Facts, h: int, v: W::HeadVerdict): bool = and {
    v.members.keys() == W::subjectsAt(f, h),
    v.members.keys().forall(n => and {
      v.members.get(n).number == n, KINDS.contains(v.members.get(n).kind),
      v.members.get(n).holders.subseteq(W::PRS), v.members.get(n).unread.subseteq(REASONS),
    }),
    v.members.keys().forall(n => v.members.get(n).holders.forall(q => W::ready(f.prs.get(q)))),
    v.members.keys().forall(n => {
      val tops = W::topsAt(f, h)
      val judged = if (tops.size() > 0) tops else Set(n)
      v.members.get(n).holders.forall(q => judged.exists(m => W::compareRank(f.prs.get(q).rank, f.prs.get(m).rank) == -1))
    }),
    v.members.keys().forall(n => v.members.get(n).holders.forall(q => f.conflicts.contains((f.prs.get(n).head, f.prs.get(q).head)))),
    W::PRS.forall(n => {
      val p = f.prs.get(n)
      and { p.head == h, W::ready(p),
        W::PRS.forall(q => not(W::ready(f.prs.get(q))) or W::compareRank(f.prs.get(q).rank, p.rank) != -1) }
        implies v.members.get(n).kind != "held"
    }),
  }
  pure def postsSound(posted: int -> W::Posted): bool = and {
    posted.keys() == W::HEADS,
    W::HEADS.forall(h => if (posted.get(h).present) and {
      posted.get(h).head == h, factsTyped(posted.get(h).facts), verdictSound(posted.get(h).facts, h, posted.get(h).verdict),
    } else posted.get(h) == absentPost(h)),
  }
  pure def holdersSound(s: W::State, t: int): bool = and {
    factsTyped(s.facts), factsTyped(s.recorded), queueConsistent(s), bookkeepingTyped(s, t), not(s.badWindowExit),
    postsSound(s.posted),
  }
  val holdersInvariant = holdersSound(W::state, transitions)

  // Apalache's start for the step check: any state of these types that satisfies the inductive invariant. Each
  // field is chosen from a set that Apalache picks from without listing it (maps, subsets, integers), keyed by
  // the copy of the facts (0 GitHub's, 1 Dispatch's, 2 the posts') and the request.
  pure val COPIES = Set(0, 1, 2)
  pure val KEYS = tuples(COPIES, W::PRS)
  pure def mkFacts(k: int, heads: (int, int) -> int, factsHead: (int, int) -> int, queued: (int, int) -> bool,
      status: (int, int) -> str, approvals: (int, int) -> Set[int], carried: (int, int) -> Set[int],
      failed: (int, int) -> Set[str], checksHead: (int, int) -> int, known: (int, int) -> bool,
      rankUnread: (int, int) -> str, hasIssue: (int, int) -> bool, issueKey: (int, int) -> str,
      project: (int, int) -> str, priority: (int, int) -> int, board: (int, int) -> str,
      unread: (int, int) -> Set[str], conflicts: int -> Set[(int, int)], unreadConflicts: int -> Set[(int, int)],
      base: int -> int): W::Facts = {
    prs: W::PRS.mapBy(n => { ...W::initialPR(n),
      head: heads.get((k, n)), factsHead: factsHead.get((k, n)), queued: queued.get((k, n)), status: status.get((k, n)),
      approvals: approvals.get((k, n)), carriedFrom: carried.get((k, n)), failedChecks: failed.get((k, n)),
      checksHead: checksHead.get((k, n)),
      rank: { known: known.get((k, n)), unread: rankUnread.get((k, n)), hasIssue: hasIssue.get((k, n)),
        issueKey: issueKey.get((k, n)), project: project.get((k, n)), priority: priority.get((k, n)),
        boardRank: board.get((k, n)) },
      unread: unread.get((k, n)),
    }),
    conflicts: conflicts.get(k), unreadConflicts: unreadConflicts.get(k), base: base.get(k),
  }
  pure val QUEUES = Set(List()).union(W::PRS.map(a => List(a)))
    .union(tuples(W::PRS, W::PRS).filter(t => t._1 != t._2).map(t => List(t._1, t._2)))
    .union(tuples(W::PRS, W::PRS, W::PRS).filter(t => t._1 != t._2 and t._1 != t._3 and t._2 != t._3).map(t => List(t._1, t._2, t._3)))
  action inductiveInit = {
    nondet heads = KEYS.setOfMaps(W::HEADS).oneOf()
    nondet factsHead = KEYS.setOfMaps(W::HEADS).oneOf()
    nondet queued = KEYS.setOfMaps(Set(true, false)).oneOf()
    nondet status = KEYS.setOfMaps(STATUSES).oneOf()
    nondet approvals = KEYS.setOfMaps(W::HEADS.powerset()).oneOf()
    nondet carried = KEYS.setOfMaps(W::HEADS.powerset()).oneOf()
    nondet failed = KEYS.setOfMaps(W::REQUIRED.powerset()).oneOf()
    nondet checksHead = KEYS.setOfMaps(W::HEADS.union(Set(0))).oneOf()
    nondet known = KEYS.setOfMaps(Set(true, false)).oneOf()
    nondet rankUnread = KEYS.setOfMaps(RANK_UNREAD).oneOf()
    nondet hasIssue = KEYS.setOfMaps(Set(true, false)).oneOf()
    nondet issueKey = KEYS.setOfMaps(ISSUE_KEYS).oneOf()
    nondet project = KEYS.setOfMaps(PROJECTS).oneOf()
    nondet priority = KEYS.setOfMaps(PRIORITIES).oneOf()
    nondet board = KEYS.setOfMaps(W::BOARD.keys()).oneOf()
    nondet unread = KEYS.setOfMaps(UNREAD.powerset()).oneOf()
    nondet conflicts = COPIES.setOfMaps(PAIRS.powerset()).oneOf()
    nondet unreadConflicts = COPIES.setOfMaps(PAIRS.powerset()).oneOf()
    nondet base = COPIES.setOfMaps(Int).oneOf()
    nondet queue = QUEUES.oneOf()
    nondet counts = W::EVENTS.setOfMaps(Set(0, 1)).oneOf()
    nondet pending = Set(W::PRS, Set()).oneOf()
    nondet ownPush = W::PRS.powerset().oneOf()
    nondet wasHeld = W::PRS.powerset().oneOf()
    nondet landed = W::PRS.powerset().oneOf()
    nondet exitMembers = W::PRS.powerset().oneOf()
    nondet cause = CAUSES.oneOf()
    nondet actor = ACTORS.oneOf()
    nondet flags = Set(true, false).setOfMaps(Set(true, false)).oneOf()
    nondet raceEntry = Set(true, false).oneOf()
    nondet t = 0.to(3).oneOf()
    val f0 = mkFacts(0, heads, factsHead, queued, status, approvals, carried, failed, checksHead, known,
      rankUnread, hasIssue, issueKey, project, priority, board, unread, conflicts, unreadConflicts, base)
    val f1 = mkFacts(1, heads, factsHead, queued, status, approvals, carried, failed, checksHead, known,
      rankUnread, hasIssue, issueKey, project, priority, board, unread, conflicts, unreadConflicts, base)
    val f2 = mkFacts(2, heads, factsHead, queued, status, approvals, carried, failed, checksHead, known,
      rankUnread, hasIssue, issueKey, project, priority, board, unread, conflicts, unreadConflicts, base)
    val s: W::State = {
      facts: f0, recorded: f1, posted: W::postAll(f2), queue: queue, groups: List(),
      pending: pending, ownPush: ownPush, counts: counts,
      entered: flags.get(true), wasHeld: wasHeld, freed: flags.get(false), landed: landed,
      badEntry: false, raceEntry: raceEntry, badWindowExit: false,
      lastExit: { members: exitMembers, cause: cause, actor: actor },
    }
    // postAll of typed facts satisfies postsOfOnePass, and every posts map that satisfies it is postAll of some
    // typed facts, so this start is exactly the states of the inductive invariant.
    all { typedState(s, t), factsTyped(f2), W::state' = s, transitions' = t }
  }

  // Apalache's start for the holders invariant: any typed state with posts whose verdicts are chosen freely and
  // kept only when sound against their own facts (copy h + 1 of the facts for head h).
  pure val KINDS = Set("free", "held", "not-judged", "queued")
  pure val REASONS = Set("", "rank", "issue", "state", "conflict")
  pure val ALL_COPIES = 0.to(7)
  pure val ALL_KEYS = tuples(ALL_COPIES, W::PRS)
  pure val MEMBER_KEYS = tuples(W::HEADS, W::PRS)
  action holdersInit = {
    nondet heads = ALL_KEYS.setOfMaps(W::HEADS).oneOf()
    nondet factsHead = ALL_KEYS.setOfMaps(W::HEADS).oneOf()
    nondet queued = ALL_KEYS.setOfMaps(Set(true, false)).oneOf()
    nondet status = ALL_KEYS.setOfMaps(STATUSES).oneOf()
    nondet approvals = ALL_KEYS.setOfMaps(W::HEADS.powerset()).oneOf()
    nondet carried = ALL_KEYS.setOfMaps(W::HEADS.powerset()).oneOf()
    nondet failed = ALL_KEYS.setOfMaps(W::REQUIRED.powerset()).oneOf()
    nondet checksHead = ALL_KEYS.setOfMaps(W::HEADS.union(Set(0))).oneOf()
    nondet known = ALL_KEYS.setOfMaps(Set(true, false)).oneOf()
    nondet rankUnread = ALL_KEYS.setOfMaps(RANK_UNREAD).oneOf()
    nondet hasIssue = ALL_KEYS.setOfMaps(Set(true, false)).oneOf()
    nondet issueKey = ALL_KEYS.setOfMaps(ISSUE_KEYS).oneOf()
    nondet project = ALL_KEYS.setOfMaps(PROJECTS).oneOf()
    nondet priority = ALL_KEYS.setOfMaps(PRIORITIES).oneOf()
    nondet board = ALL_KEYS.setOfMaps(W::BOARD.keys()).oneOf()
    nondet unread = ALL_KEYS.setOfMaps(UNREAD.powerset()).oneOf()
    nondet conflicts = ALL_COPIES.setOfMaps(PAIRS.powerset()).oneOf()
    nondet unreadConflicts = ALL_COPIES.setOfMaps(PAIRS.powerset()).oneOf()
    nondet base = ALL_COPIES.setOfMaps(Int).oneOf()
    nondet present = W::HEADS.setOfMaps(Set(true, false)).oneOf()
    nondet passes = W::HEADS.setOfMaps(Set(true, false)).oneOf()
    nondet kind = MEMBER_KEYS.setOfMaps(KINDS).oneOf()
    nondet holders = MEMBER_KEYS.setOfMaps(W::PRS.powerset()).oneOf()
    nondet reasons = MEMBER_KEYS.setOfMaps(REASONS.powerset()).oneOf()
    nondet queue = QUEUES.oneOf()
    nondet counts = W::EVENTS.setOfMaps(Set(0, 1)).oneOf()
    nondet pending = Set(W::PRS, Set()).oneOf()
    nondet ownPush = W::PRS.powerset().oneOf()
    nondet wasHeld = W::PRS.powerset().oneOf()
    nondet landed = W::PRS.powerset().oneOf()
    nondet exitMembers = W::PRS.powerset().oneOf()
    nondet cause = CAUSES.oneOf()
    nondet actor = ACTORS.oneOf()
    nondet flags = Set(true, false).setOfMaps(Set(true, false)).oneOf()
    nondet entryFlags = Set(true, false).setOfMaps(Set(true, false)).oneOf()
    nondet t = 0.to(3).oneOf()
    val facts = W::HEADS.union(Set(0, -1)).mapBy(k => mkFacts(if (k == -1) 1 else if (k == 0) 0 else k + 1, heads,
      factsHead, queued, status, approvals, carried, failed, checksHead, known, rankUnread, hasIssue, issueKey,
      project, priority, board, unread, conflicts, unreadConflicts, base))
    val posted = W::HEADS.mapBy(h => if (present.get(h)) {
      present: true, head: h, facts: facts.get(h),
      verdict: {
        members: W::subjectsAt(facts.get(h), h).mapBy(n => {
          number: n, kind: kind.get((h, n)), holders: holders.get((h, n)), unread: reasons.get((h, n)),
        }),
        passes: passes.get(h),
      },
    } else absentPost(h))
    val s: W::State = {
      facts: facts.get(0), recorded: facts.get(-1), posted: posted, queue: queue, groups: List(),
      pending: pending, ownPush: ownPush, counts: counts,
      entered: flags.get(true), wasHeld: wasHeld, freed: flags.get(false), landed: landed,
      badEntry: entryFlags.get(true), raceEntry: entryFlags.get(false), badWindowExit: false,
      lastExit: { members: exitMembers, cause: cause, actor: actor },
    }
    all { holdersSound(s, t), W::state' = s, transitions' = t }
  }
}
