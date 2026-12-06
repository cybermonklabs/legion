/// The models pipeline's deep exhaustive module: TLC checks every reachable state of the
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
///   carries between those steps is not carried, so here GitHub builds no group and the one tail removal, which
///   reads the groups (`tailBehindBuilds`), takes every entry. The removal behind a group GitHub builds, where only
///   the entries behind it leave, is checked on the full environment by the simulator (`merge_window_full`), on the
///   fixtures' `cap-tail` start by TLC, and at `ci` by `tailRemovalTest` (README, "The deep module").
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
  // A failed or timed-out group ejects the request at index, and the layers above it with it.
  action eject(index: int, result: str): bool = {
    val event = if (result == "failed") "group-failed" else "group-timed-out"
    nondet delivered = Set(true, false).oneOf()
    all {
      W::budget(event), W::state.queue.indices().contains(index), W::lossAllowed(delivered),
      W::state' = W::ejection(W::touched(W::state, event),
        W::withLayersAbove(W::state.facts, Set(W::state.queue.nth(index))), event, delivered),
    }
  }
  action landAny = { nondet count = 1.to(W::MERGE_LIMIT).oneOf() land(count) }
  action ejectAny = { nondet index = W::state.queue.indices().oneOf() nondet result = Set("failed", "timed-out").oneOf() eject(index, result) }
  action queueResult = any { landAny, ejectAny }

  // The full environment starts under either rank setting (R19), which no event changes.
  action init = all { W::settingsInit, transitions' = 0 }
  action step = all {
    any { W::environment, W::evaluate, W::reconcile, W::enterAny, queueResult, W::removeTail, W::stutter },
    transitions' = if (transitions < 3) transitions + 1 else 3,
  }
  // The step's parts, so the inductive step can be checked one part at a time; `step` is their union.
  pure def nextTransitions(t: int): int = if (t < 3) t + 1 else 3
  action stepEnvironment = all { W::environment, transitions' = nextTransitions(transitions) }
  action stepEvaluate = all { W::evaluate, transitions' = nextTransitions(transitions) }
  action stepReconcile = all { W::reconcile, transitions' = nextTransitions(transitions) }
  action stepEnter = all { W::enterAny, transitions' = nextTransitions(transitions) }
  action stepQueue = all { queueResult, transitions' = nextTransitions(transitions) }
  action stepRemoveTail = all { W::removeTail, transitions' = nextTransitions(transitions) }
  action stepStutter = all { W::stutter, transitions' = nextTransitions(transitions) }
  // The environment events a behavior has had: each action of R5, a group's failure or time-out among them, the
  // queue cap's setting and each read gap, and not the loss, which is a property of an event. `stepWithin(k)` allows
  // at most k, for the temporal check of a smaller environment (README, "TLC, the temporal properties").
  pure def envEvents(s: W::State): int = W::EVENTS.exclude(Set("lost")).fold(0, (sum, e) => sum + s.counts.get(e))
  action stepWithin(limit: int): bool = all {
    any {
      all { envEvents(W::state) < limit, W::environment },
      W::evaluate, W::reconcile, W::enterAny, landAny,
      all { envEvents(W::state) < limit, ejectAny },
      W::removeTail, W::stutter,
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
  val stackNeverHoldsItself = W::stackNeverHoldsItself
  val queuedConflictNeverFree = W::queuedConflictNeverFree
  val orderEntrySafe = W::orderEntrySafe
  val orderConflictAcyclic = W::orderConflictAcyclic
  val queuedWorkPreserved = W::queuedWorkPreserved
  val capRespected = W::capRespected
  val capByRank = W::capByRank
  val giveWayOnlyPastReadGap = W::giveWayOnlyPastReadGap
  val noRace = W::noRace
  val noRaceInOneTransition = transitions >= 2 or W::noRace
  val noRaceInTwoTransitions = transitions >= 3 or W::noRace
  val someEntered = W::someEntered
  val someHeld = W::someHeld
  val someFreed = W::someFreed
  val someLanded = W::someLanded
  val someStackLanded = W::someStackLanded
  val someStackHeld = W::someStackHeld
  val someOrderHeld = W::someOrderHeld
  val someOrderReleased = W::someOrderReleased
  val someGaveWay = W::someGaveWay
  // A state that no fair action leaves while a top ready request is outside the queue: evaluate, reconcile, every
  // request's entry and the queue are all disabled. The behavior that stutters there is fair and violates
  // topReachesQueue, so the simulator, which cannot check a temporal property, can find that violation as a
  // violation of noStuckTop. It is not a property of the spec; it reads the same definitions as topReachesQueue.
  val stuckTop = and {
    W::PRS.exists(n => W::topReady(n) and not(W::state.facts.prs.get(n).queued)),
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
  temporal orderHolderEventuallyReleased = fair implies W::orderHolderReleased
  temporal orderHolderWithoutEvaluator = and { W::fairReconcile, W::fairMerger, fairQueue } implies W::orderHolderReleased

  // The candidate inductive invariant for the safety properties, for Apalache: the checks ask whether it holds
  // initially, every step keeps it, and it implies each property, whatever a typed state's distance from init.
  pure val STATUSES = Set("open", "closed", "landed")
  pure val RANK_UNREAD = Set("", "rank", "issue")
  pure val ISSUE_KEYS = Set("", "A", "B", "ACME-1", "ACME-2", "ACME-3", "EXAMPLE-1")
  pure val PROJECTS = Set("", "A", "B")
  pure val PRIORITIES = Set(0, 1, 5)
  pure val UNREAD = Set("reviews", "checks")
  pure val CAUSES = Set("none", "head-pushed", "closed", "landed", "group-failed", "group-timed-out", "person", "window", "window-tail")
  pure val ACTORS = Set("none", "github", "person", "window")
  pure val PAIRS = tuples(W::HEADS, W::HEADS)
  // The explicit orders, completions and order holders the model writes (README, "Explicit merge order").
  pure val ORDER_PAIRS = tuples(W::ORDER_ISSUES, W::ORDER_ISSUES).filter(e => e._1 != e._2)
  pure val ORDER_REASONS = Set("order_pending", "separate_entry", "unenforceable")
  pure val ORDER_HOLDERS = tuples(W::ORDER_ISSUES, ORDER_REASONS)
  // Every field of a request ranges over the values the model writes; the ones no action writes keep their start.
  pure val BASE_REFS = Set("main", "p1", "p2", "p3", "p4")
  pure def prTyped(n: int, p: W::PullRequest): bool = and {
    p.number == n, W::HEADS.contains(p.head), W::HEADS.contains(p.factsHead),
    p.headRef == W::initialPR(n).headRef, BASE_REFS.contains(p.baseRef), not(p.draft),
    p.stack == 0 or p.stack == 1,
    STATUSES.contains(p.status), p.approvals.subseteq(W::HEADS), p.carriedFrom.subseteq(W::HEADS), p.resolvedFrom.subseteq(W::HEADS),
    p.failedChecks.subseteq(W::REQUIRED), W::HEADS.contains(p.checksHead) or p.checksHead == 0,
    RANK_UNREAD.contains(p.rank.unread), ISSUE_KEYS.contains(p.rank.issueKey), PROJECTS.contains(p.rank.project),
    PRIORITIES.contains(p.rank.priority), W::BOARD.keys().contains(p.rank.boardRank), p.unread.subseteq(UNREAD),
  }
  pure def factsTyped(f: W::Facts): bool = and {
    f.prs.keys() == W::PRS, W::PRS.forall(n => prTyped(n, f.prs.get(n))),
    f.conflicts.subseteq(PAIRS), f.unreadConflicts.subseteq(PAIRS),
    f.mergeAfter.subseteq(ORDER_PAIRS), f.complete.subseteq(W::ORDER_ISSUES), f.completionUnread.subseteq(W::ORDER_ISSUES),
    f.queueCap == 0 or W::CAPS.contains(f.queueCap), W::READ_AGES.contains(f.readAge), W::RANK_ORDERS.contains(f.rankOrder),
  }
  // Lemma: the rank setting is one fact the environment fixed at the start (R19), so GitHub's facts, Dispatch's
  // records and every present post carry the same setting.
  pure def settingFixed(s: W::State): bool = and {
    s.recorded.rankOrder == s.facts.rankOrder,
    W::HEADS.forall(h => s.posted.get(h).present implies s.posted.get(h).facts.rankOrder == s.facts.rankOrder),
  }
  pure def absentPost(h: int): W::Posted = { present: false, head: h, facts: W::initialFacts, verdict: W::absentVerdict }
  // Lemma: the posts are those of one evaluator pass: every post is what `postAll` makes of that pass's facts, the
  // facts of any present post; with no present post, every post is the absent one. So a current post shows the
  // verdict that the definitions give for the current facts, the queue cap's and the read gap's included.
  pure def passFacts(posted: int -> W::Posted): W::Facts =
    W::HEADS.fold(W::initialFacts, (acc, h) => if (posted.get(h).present) posted.get(h).facts else acc)
  pure def postsOfOnePass(posted: int -> W::Posted): bool = and {
    posted.keys() == W::HEADS,
    or {
      and { W::HEADS.exists(h => posted.get(h).present), factsTyped(passFacts(posted)), posted == W::postAll(passFacts(posted)) },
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
  // Each event at most once, but READ_GAP + 1 gaps and BASE_CONFLICT_CHANGES base-conflict changes.
  pure def bookkeepingTyped(s: W::State, t: int): bool = and {
    s.counts.keys() == W::EVENTS,
    W::EVENTS.forall(e => s.counts.get(e) >= 0 and s.counts.get(e) <=
      (if (e == "gap") W::READ_GAP + 1 else if (e == "base-conflict") W::BASE_CONFLICT_CHANGES else 1)),
    s.pending == W::PRS or s.pending == Set(), s.ownPush.subseteq(W::PRS), s.wasHeld.subseteq(W::PRS),
    s.landed.subseteq(W::PRS), s.lastExit.members.subseteq(W::PRS), CAUSES.contains(s.lastExit.cause),
    ACTORS.contains(s.lastExit.actor), 0 <= t, t <= 3,
  }
  // Every lemma but the posts', which `inductiveInit` makes true by building the posts with `postAll`.
  // Exclude all three sticky violations: unsafe entry, unsafe order entry and a window-caused queue exit.
  pure def typedState(s: W::State, t: int): bool = and {
    factsTyped(s.facts), factsTyped(s.recorded), queueConsistent(s), bookkeepingTyped(s, t), settingFixed(s),
    not(s.badEntry), not(s.badOrderEntry), not(s.badWindowExit),
  }
  pure def strengthened(s: W::State, t: int): bool = and { typedState(s, t), postsOfOnePass(s.posted) }
  val inductiveInvariant = strengthened(W::state, transitions)
  // A second inductive invariant, for the holder properties, queuedConflictNeverFree and windowNeverDequeues, that
  // never recomputes a verdict: each present post's verdict meets those properties against the facts it was
  // computed from. A current post's facts are the current facts, so the properties follow; an evaluator pass posts
  // verdicts that meet them for any typed facts; and no other step writes a post. It leaves badEntry and
  // badOrderEntry free. Each clause calls the predicate its property in `merge_window` calls, so the two cannot differ.
  pure def verdictSound(f: W::Facts, h: int, v: W::HeadVerdict): bool = and {
    v.members.keys() == W::subjectsAt(f, h),
    v.members.keys().forall(n => and {
      v.members.get(n).number == n, KINDS.contains(v.members.get(n).kind),
      v.members.get(n).holders.subseteq(W::PRS), v.members.get(n).unread.subseteq(REASONS),
      v.members.get(n).orderHolders.subseteq(ORDER_HOLDERS), v.members.get(n).unenforced.subseteq(W::ORDER_ISSUES),
      WAITS.contains(v.members.get(n).wait), W::PRS.union(Set(0)).contains(v.members.get(n).lowerLayer),
    }),
    v.members.keys().forall(n => v.members.get(n).holders.forall(q => and {
      W::ready(f.prs.get(q)), W::holderHigher(f, h, n, q), W::holderConflicts(f, h, n, q), W::holderOutsideStacks(f, h, n, q),
    })),
    W::PRS.forall(n => and { f.prs.get(n).head == h, W::topIn(f, n) }
      implies and { v.members.keys().contains(n), v.members.get(n).holders.forall(q => W::inQueue(f, q)) }),
    W::queuedConflictFreeIn(f, W::ctxOf(f), h, v),
  }
  pure def postsSound(posted: int -> W::Posted): bool = and {
    posted.keys() == W::HEADS,
    W::HEADS.forall(h => if (posted.get(h).present) and {
      posted.get(h).head == h, factsTyped(posted.get(h).facts), verdictSound(posted.get(h).facts, h, posted.get(h).verdict),
    } else posted.get(h) == absentPost(h)),
  }
  pure def holdersSound(s: W::State, t: int): bool = and {
    factsTyped(s.facts), factsTyped(s.recorded), queueConsistent(s), bookkeepingTyped(s, t), settingFixed(s),
    not(s.badWindowExit), postsSound(s.posted),
  }
  val holdersInvariant = holdersSound(W::state, transitions)

  // Apalache's start for the step check: any state of these types that satisfies the inductive invariant. Each
  // field is chosen from a set that Apalache picks from without listing it (maps, subsets, integers), keyed by
  // the copy of the facts (0 GitHub's, 1 Dispatch's, 2 the posts') and the request; the rank setting is one for every
  // copy (settingFixed).
  pure val COPIES = Set(0, 1, 2)
  pure val KEYS = tuples(COPIES, W::PRS)
  pure def mkFacts(k: int, heads: (int, int) -> int, factsHead: (int, int) -> int, queued: (int, int) -> bool,
      status: (int, int) -> str, approvals: (int, int) -> Set[int], carried: (int, int) -> Set[int],
      resolved: (int, int) -> Set[int], baseConflict: (int, int) -> bool,
      failed: (int, int) -> Set[str], checksHead: (int, int) -> int, known: (int, int) -> bool,
      rankUnread: (int, int) -> str, hasIssue: (int, int) -> bool, issueKey: (int, int) -> str,
      project: (int, int) -> str, priority: (int, int) -> int, board: (int, int) -> str,
      unread: (int, int) -> Set[str], baseRef: (int, int) -> str, stack: (int, int) -> int,
      stackKnown: (int, int) -> bool, conflicts: int -> Set[(int, int)], unreadConflicts: int -> Set[(int, int)],
      base: int -> int, mergeAfter: int -> Set[(str, str)], ordersKnown: int -> bool, complete: int -> Set[str],
      completionUnread: int -> Set[str], queueCap: int -> int, readAge: int -> int, everRead: int -> bool,
      rankOrder: str): W::Facts = {
    prs: W::PRS.mapBy(n => { ...W::initialPR(n),
      head: heads.get((k, n)), factsHead: factsHead.get((k, n)), queued: queued.get((k, n)), status: status.get((k, n)),
      approvals: approvals.get((k, n)), carriedFrom: carried.get((k, n)), failedChecks: failed.get((k, n)),
      resolvedFrom: resolved.get((k, n)), baseConflict: baseConflict.get((k, n)),
      checksHead: checksHead.get((k, n)),
      baseRef: baseRef.get((k, n)), stack: stack.get((k, n)), stackKnown: stackKnown.get((k, n)),
      rank: { known: known.get((k, n)), unread: rankUnread.get((k, n)), hasIssue: hasIssue.get((k, n)),
        issueKey: issueKey.get((k, n)), project: project.get((k, n)), priority: priority.get((k, n)),
        boardRank: board.get((k, n)) },
      unread: unread.get((k, n)),
    }),
    conflicts: conflicts.get(k), unreadConflicts: unreadConflicts.get(k), base: base.get(k),
    mergeAfter: mergeAfter.get(k), ordersKnown: ordersKnown.get(k), complete: complete.get(k),
    completionUnread: completionUnread.get(k), queueCap: queueCap.get(k), readAge: readAge.get(k),
    everRead: everRead.get(k), rankOrder: rankOrder,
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
    nondet resolved = KEYS.setOfMaps(W::HEADS.powerset()).oneOf()
    nondet baseConflict = KEYS.setOfMaps(Set(true, false)).oneOf()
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
    nondet baseRef = KEYS.setOfMaps(BASE_REFS).oneOf()
    nondet stack = KEYS.setOfMaps(Set(0, 1)).oneOf()
    nondet stackKnown = KEYS.setOfMaps(Set(true, false)).oneOf()
    nondet conflicts = COPIES.setOfMaps(PAIRS.powerset()).oneOf()
    nondet unreadConflicts = COPIES.setOfMaps(PAIRS.powerset()).oneOf()
    nondet base = COPIES.setOfMaps(Int).oneOf()
    nondet mergeAfter = COPIES.setOfMaps(ORDER_PAIRS.powerset()).oneOf()
    nondet ordersKnown = COPIES.setOfMaps(Set(true, false)).oneOf()
    nondet complete = COPIES.setOfMaps(W::ORDER_ISSUES.powerset()).oneOf()
    nondet completionUnread = COPIES.setOfMaps(W::ORDER_ISSUES.powerset()).oneOf()
    nondet queueCap = COPIES.setOfMaps(W::CAPS.union(Set(0))).oneOf()
    nondet readAge = COPIES.setOfMaps(W::READ_AGES).oneOf()
    nondet everRead = COPIES.setOfMaps(Set(true, false)).oneOf()
    nondet rankOrder = W::RANK_ORDERS.oneOf()
    nondet queue = QUEUES.oneOf()
    nondet counts = W::EVENTS.setOfMaps(0.to(W::READ_GAP + 1)).oneOf()
    nondet pending = Set(W::PRS, Set()).oneOf()
    nondet ownPush = W::PRS.powerset().oneOf()
    nondet wasHeld = W::PRS.powerset().oneOf()
    nondet landed = W::PRS.powerset().oneOf()
    nondet exitMembers = W::PRS.powerset().oneOf()
    nondet cause = CAUSES.oneOf()
    nondet actor = ACTORS.oneOf()
    nondet flags = Set(true, false).setOfMaps(Set(true, false)).oneOf()
    nondet raceEntry = Set(true, false).oneOf()
    nondet stackLanded = Set(true, false).oneOf()
    nondet tailPending = Set(true, false).oneOf()
    nondet t = 0.to(3).oneOf()
    val f0 = mkFacts(0, heads, factsHead, queued, status, approvals, carried, resolved, baseConflict, failed, checksHead, known,
      rankUnread, hasIssue, issueKey, project, priority, board, unread, baseRef, stack, stackKnown,
      conflicts, unreadConflicts, base, mergeAfter, ordersKnown, complete, completionUnread, queueCap, readAge, everRead,
      rankOrder)
    val f1 = mkFacts(1, heads, factsHead, queued, status, approvals, carried, resolved, baseConflict, failed, checksHead, known,
      rankUnread, hasIssue, issueKey, project, priority, board, unread, baseRef, stack, stackKnown,
      conflicts, unreadConflicts, base, mergeAfter, ordersKnown, complete, completionUnread, queueCap, readAge, everRead,
      rankOrder)
    val f2 = mkFacts(2, heads, factsHead, queued, status, approvals, carried, resolved, baseConflict, failed, checksHead, known,
      rankUnread, hasIssue, issueKey, project, priority, board, unread, baseRef, stack, stackKnown,
      conflicts, unreadConflicts, base, mergeAfter, ordersKnown, complete, completionUnread, queueCap, readAge, everRead,
      rankOrder)
    val s: W::State = {
      facts: f0, recorded: f1, posted: W::postAll(f2), queue: queue, groups: List(),
      pending: pending, ownPush: ownPush, counts: counts,
      entered: flags.get(true), wasHeld: wasHeld, freed: flags.get(false), landed: landed, stackLanded: stackLanded,
      badEntry: false, badOrderEntry: false, raceEntry: raceEntry, badWindowExit: false,
      lastExit: { members: exitMembers, cause: cause, actor: actor }, tailPending: tailPending,
    }
    // postAll of typed facts satisfies postsOfOnePass, and every posts map that satisfies it is postAll of some
    // typed facts, so this start is exactly the states of the inductive invariant.
    all { typedState(s, t), factsTyped(f2), W::state' = s, transitions' = t }
  }

  // Apalache's start for the holders invariant: any typed state with posts whose verdicts are chosen freely and
  // kept only when sound against their own facts (copy h + 1 of the facts for head h), under one rank setting.
  pure val KINDS = Set("free", "held", "not-judged", "queued", "waits-for-cap", "waits-for-layer", "gives-way")
  pure val REASONS = Set("", "rank", "issue", "state", "conflict", "stack", "order", "repository")
  // The waits a verdict can name: the queue's length and how many wait above, each at most the instance's requests,
  // and a cap of the instance, or none.
  pure val WAITS = tuples(0.to(W::PRS.size()), W::CAPS.union(Set(0)), 0.to(W::PRS.size()))
    .map(t => { length: t._1, cap: t._2, above: t._3 })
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
    nondet resolved = ALL_KEYS.setOfMaps(W::HEADS.powerset()).oneOf()
    nondet baseConflict = ALL_KEYS.setOfMaps(Set(true, false)).oneOf()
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
    nondet baseRef = ALL_KEYS.setOfMaps(BASE_REFS).oneOf()
    nondet stack = ALL_KEYS.setOfMaps(Set(0, 1)).oneOf()
    nondet stackKnown = ALL_KEYS.setOfMaps(Set(true, false)).oneOf()
    nondet conflicts = ALL_COPIES.setOfMaps(PAIRS.powerset()).oneOf()
    nondet unreadConflicts = ALL_COPIES.setOfMaps(PAIRS.powerset()).oneOf()
    nondet base = ALL_COPIES.setOfMaps(Int).oneOf()
    nondet mergeAfter = ALL_COPIES.setOfMaps(ORDER_PAIRS.powerset()).oneOf()
    nondet ordersKnown = ALL_COPIES.setOfMaps(Set(true, false)).oneOf()
    nondet complete = ALL_COPIES.setOfMaps(W::ORDER_ISSUES.powerset()).oneOf()
    nondet completionUnread = ALL_COPIES.setOfMaps(W::ORDER_ISSUES.powerset()).oneOf()
    nondet queueCap = ALL_COPIES.setOfMaps(W::CAPS.union(Set(0))).oneOf()
    nondet readAge = ALL_COPIES.setOfMaps(W::READ_AGES).oneOf()
    nondet everRead = ALL_COPIES.setOfMaps(Set(true, false)).oneOf()
    nondet rankOrder = W::RANK_ORDERS.oneOf()
    nondet present = W::HEADS.setOfMaps(Set(true, false)).oneOf()
    nondet passes = W::HEADS.setOfMaps(Set(true, false)).oneOf()
    nondet kind = MEMBER_KEYS.setOfMaps(KINDS).oneOf()
    nondet holders = MEMBER_KEYS.setOfMaps(W::PRS.powerset()).oneOf()
    nondet orderHolders = MEMBER_KEYS.setOfMaps(ORDER_HOLDERS.powerset()).oneOf()
    nondet reasons = MEMBER_KEYS.setOfMaps(REASONS.powerset()).oneOf()
    nondet unenforced = MEMBER_KEYS.setOfMaps(W::ORDER_ISSUES.powerset()).oneOf()
    nondet waits = MEMBER_KEYS.setOfMaps(WAITS).oneOf()
    nondet lowerLayers = MEMBER_KEYS.setOfMaps(W::PRS.union(Set(0))).oneOf()
    nondet queue = QUEUES.oneOf()
    nondet counts = W::EVENTS.setOfMaps(0.to(W::READ_GAP + 1)).oneOf()
    nondet pending = Set(W::PRS, Set()).oneOf()
    nondet ownPush = W::PRS.powerset().oneOf()
    nondet wasHeld = W::PRS.powerset().oneOf()
    nondet landed = W::PRS.powerset().oneOf()
    nondet exitMembers = W::PRS.powerset().oneOf()
    nondet cause = CAUSES.oneOf()
    nondet actor = ACTORS.oneOf()
    nondet flags = Set(true, false).setOfMaps(Set(true, false)).oneOf()
    nondet entryFlags = Set(true, false).setOfMaps(Set(true, false)).oneOf()
    nondet orderEntry = Set(true, false).oneOf()
    nondet stackLanded = Set(true, false).oneOf()
    nondet tailPending = Set(true, false).oneOf()
    nondet t = 0.to(3).oneOf()
    val facts = W::HEADS.union(Set(0, -1)).mapBy(k => mkFacts(if (k == -1) 1 else if (k == 0) 0 else k + 1, heads,
      factsHead, queued, status, approvals, carried, resolved, baseConflict, failed, checksHead, known, rankUnread, hasIssue, issueKey,
      project, priority, board, unread, baseRef, stack, stackKnown, conflicts, unreadConflicts, base,
      mergeAfter, ordersKnown, complete, completionUnread, queueCap, readAge, everRead, rankOrder))
    val posted = W::HEADS.mapBy(h => if (present.get(h)) {
      present: true, head: h, facts: facts.get(h),
      verdict: {
        members: W::subjectsAt(facts.get(h), h).mapBy(n => {
          number: n, kind: kind.get((h, n)), holders: holders.get((h, n)), orderHolders: orderHolders.get((h, n)),
          unread: reasons.get((h, n)), unenforced: unenforced.get((h, n)), wait: waits.get((h, n)),
          lowerLayer: lowerLayers.get((h, n)),
        }),
        passes: passes.get(h),
      },
    } else absentPost(h))
    val s: W::State = {
      facts: facts.get(0), recorded: facts.get(-1), posted: posted, queue: queue, groups: List(),
      pending: pending, ownPush: ownPush, counts: counts,
      entered: flags.get(true), wasHeld: wasHeld, freed: flags.get(false), landed: landed, stackLanded: stackLanded,
      badEntry: entryFlags.get(true), badOrderEntry: orderEntry, raceEntry: entryFlags.get(false), badWindowExit: false,
      lastExit: { members: exitMembers, cause: cause, actor: actor }, tailPending: tailPending,
    }
    all { holdersSound(s, t), W::state' = s, transitions' = t }
  }

  // Model-local aliases for the shared runner (README, "Every original check and where it runs"). Each equals the
  // definition it names, so that a manifest property, whose name is unique across the model, can check that
  // definition again under the init, step and backend of an original check of this module. None changes a property.
  // The full environment with `init` and `step`, which the `ci` depth checks here beside its fixtures.
  val entryRespectsCurrentDeep = entryRespectsCurrent
  val holdersReadyDeep = holdersReady
  val holdersHigherDeep = holdersHigher
  val holdersConflictDeep = holdersConflict
  val highestNeverHeldDeep = highestNeverHeld
  val windowNeverDequeuesDeep = windowNeverDequeues
  val noRaceInOneTransitionDeep = noRaceInOneTransition
  val stackNeverHoldsItselfDeep = stackNeverHoldsItself
  val queuedConflictNeverFreeDeep = queuedConflictNeverFree
  val orderEntrySafeDeep = orderEntrySafe
  val orderConflictAcyclicDeep = orderConflictAcyclic
  val queuedWorkPreservedDeep = queuedWorkPreserved
  // The queue cap and the read gap (R26, R4, R8) on the full environment: new rows at `deep`.
  val capRespectedDeep = capRespected
  val capByRankDeep = capByRank
  val giveWayOnlyPastReadGapDeep = giveWayOnlyPastReadGap
  temporal staleBecomesCurrentDeep = staleBecomesCurrent
  temporal holderEventuallyReleasedDeep = holderEventuallyReleased
  temporal readyReachesQueueDeep = readyReachesQueue
  temporal topReachesQueueDeep = topReachesQueue
  temporal orderHolderEventuallyReleasedDeep = orderHolderEventuallyReleased
  temporal staleWithoutEvaluatorDeep = staleWithoutEvaluator
  temporal staleWithoutReconcileDeep = staleWithoutReconcile
  temporal holderWithoutEvaluatorDeep = holderWithoutEvaluator
  temporal readyWithoutMergerDeep = readyWithoutMerger
  temporal topWithoutMergerDeep = topWithoutMerger
  temporal orderHolderWithoutEvaluatorDeep = orderHolderWithoutEvaluator
  val noRaceDeep = noRace
  val noRaceInTwoTransitionsDeep = noRaceInTwoTransitions
  val someEnteredDeep = someEntered
  val someHeldDeep = someHeld
  val someFreedDeep = someFreed
  val someLandedDeep = someLanded
  val someGaveWayDeep = someGaveWay
  // `stepWithin1` to `stepWithin4`: the temporal properties with at most K environment events per behavior.
  temporal staleBecomesCurrentWithinOne = staleBecomesCurrent
  temporal holderEventuallyReleasedWithinOne = holderEventuallyReleased
  temporal readyReachesQueueWithinOne = readyReachesQueue
  temporal topReachesQueueWithinOne = topReachesQueue
  temporal orderHolderEventuallyReleasedWithinOne = orderHolderEventuallyReleased
  temporal staleBecomesCurrentWithinTwo = staleBecomesCurrent
  temporal holderEventuallyReleasedWithinTwo = holderEventuallyReleased
  temporal readyReachesQueueWithinTwo = readyReachesQueue
  temporal topReachesQueueWithinTwo = topReachesQueue
  temporal orderHolderEventuallyReleasedWithinTwo = orderHolderEventuallyReleased
  temporal topReachesQueueWithinThree = topReachesQueue
  temporal topReachesQueueWithinFour = topReachesQueue
  // Apalache, `inductiveInvariant`: its start, its implication of the properties from `inductiveInit`, its step
  // and each of the step's seven parts (the tail removal, R4, the seventh), and the start control that
  // `inductiveInit` admits a state.
  val inductiveInvariantAtInit = inductiveInvariant
  val inductiveInvariantStep = inductiveInvariant
  val inductiveInvariantStepEnvironment = inductiveInvariant
  val inductiveInvariantStepEvaluate = inductiveInvariant
  val inductiveInvariantStepReconcile = inductiveInvariant
  val inductiveInvariantStepEnter = inductiveInvariant
  val inductiveInvariantStepQueue = inductiveInvariant
  val inductiveInvariantStepRemoveTail = inductiveInvariant
  val inductiveInvariantStepStutter = inductiveInvariant
  val entryRespectsCurrentFromInductiveStart = entryRespectsCurrent
  val holdersReadyFromInductiveStart = holdersReady
  val holdersHigherFromInductiveStart = holdersHigher
  val holdersConflictFromInductiveStart = holdersConflict
  val highestNeverHeldFromInductiveStart = highestNeverHeld
  val windowNeverDequeuesFromInductiveStart = windowNeverDequeues
  val stackNeverHoldsItselfFromInductiveStart = stackNeverHoldsItself
  val queuedConflictNeverFreeFromInductiveStart = queuedConflictNeverFree
  val orderEntrySafeFromInductiveStart = orderEntrySafe
  val orderConflictAcyclicFromInductiveStart = orderConflictAcyclic
  val queuedWorkPreservedFromInductiveStart = queuedWorkPreserved
  val noRaceFromInductiveStart = noRace
  // Apalache, `holdersInvariant`: its start, its implication of the properties from `holdersInit`, and each of
  // the step's seven parts.
  val holdersInvariantAtInit = holdersInvariant
  val holdersInvariantStepEnvironment = holdersInvariant
  val holdersInvariantStepEvaluate = holdersInvariant
  val holdersInvariantStepReconcile = holdersInvariant
  val holdersInvariantStepEnter = holdersInvariant
  val holdersInvariantStepQueue = holdersInvariant
  val holdersInvariantStepRemoveTail = holdersInvariant
  val holdersInvariantStepStutter = holdersInvariant
  val holdersReadyFromHoldersStart = holdersReady
  val holdersHigherFromHoldersStart = holdersHigher
  val holdersConflictFromHoldersStart = holdersConflict
  val highestNeverHeldFromHoldersStart = highestNeverHeld
  val windowNeverDequeuesFromHoldersStart = windowNeverDequeues
  val queuedConflictNeverFreeFromHoldersStart = queuedConflictNeverFree
  // The start control of `holdersInit`: every state violates this predicate, so a zero-step check from
  // `holdersInit` finds a counterexample exactly when that start admits a state, and an empty start fails it.
  val holdersStartIsEmpty = false
}
