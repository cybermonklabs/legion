/// The entry window, with native stacks; implementation conformance is a separate test.
/// `plan-window:N` cites line N of the window plan at version 6 (README).
module merge_window {
  // The instance's pull requests and heads. merge_window_full, the fixtures and the tests take requests 1 to 4
  // and heads 1 to 8; merge_window_deep takes three requests and the heads they can reach.
  const PRS: Set[int]
  const HEADS: Set[int]
  pure val REQUIRED = Set("ci-ok")
  // GitHub builds at most BUILD_LIMIT groups at once and merges at most MERGE_LIMIT requests from a passed group.
  pure val BUILD_LIMIT = 3
  pure val MERGE_LIMIT = 2
  // One of each environment event per behavior, but READ_GAP + 1 read gaps (enough to pass the gap once)
  // and BASE_CONFLICT_CHANGES base-conflict changes (enough to set and clear it). A passed group result
  // is not counted: a group passes at most once, and groups are built again only after a queue change,
  // of which a behavior has finitely many. "order" and "complete" are Dispatch's explicit merge order
  // and an issue's merge completion; "cap" is its queue-cap setting and "gap" a read gap.
  pure val EVENTS = Set("push", "approve", "dismiss", "checks", "rank", "issue", "close", "reopen", "unread", "group-failed", "group-timed-out", "person", "lost", "main", "stack", "order", "complete", "cap", "gap", "base-conflict")
  // Two changes let one behavior both set and clear a head's conflict with the base.
  pure val BASE_CONFLICT_CHANGES = 2
  // The window's spec, R26: the queue caps a repository's setting can name in this instance. 0 is no cap, the rule
  // before R26.
  pure val CAPS = Set(1, 2)
  // R8: the read age counts read gaps since the repository's last complete read of its queue and approvals (or since
  // the window began to watch a repository it never read). READ_GAP gaps stand for the 15 minutes: an age of READ_GAP
  // is at the bound and gives no way, and an age past it gives way, as `now - ReadAt > GitHubReadBound` does.
  pure val READ_GAP = 1
  pure val READ_AGES = 0.to(READ_GAP + 1)
  // The one repository's default branch, which is every stack's trunk here (README, "Stacks").
  pure val TRUNK = "main"
  // The window's spec at version 37, R19 (INFRA-6534, #r-one-rank), and the model's spec at version 31, R2: one
  // setting of the deployment ranks the issues of every project, by resolved priority, then the issue's own board
  // rank in one order across projects (PRIORITY_FIRST, R1, the default), or by board rank alone (BOARD_ALONE). The
  // environment fixes it at the start (settingsInit), and no event changes it.
  pure val PRIORITY_FIRST = "priority-first"
  pure val BOARD_ALONE = "board-alone"
  pure val RANK_ORDERS = Set(PRIORITY_FIRST, BOARD_ALONE)
  // No setting of R19: priority first, then board rank within one project only, two projects' issues of one priority
  // equal. It is the rule before R1 at version 37, which the window's code keeps (`CompareRank`, mergewindow/rank.go)
  // until INFRA-6648's change. No start and no event sets it; the Go replays read it alone, as the rank control that
  // tells a known failure of the rank from any other difference (Verification v28, c-conformance and c-sequence;
  // perProjectAt).
  pure val PER_PROJECT = "per-project"

  type DeliveryRank = { known: bool, unread: str, hasIssue: bool, issueKey: str, project: str, priority: int, boardRank: str }
  // checksHead 0 is the code's ChecksHead "": no checks fact. unread holds "reviews" and "checks" (plan-window:96).
  // baseConflict is the head's conflict with the base branch. carriedFrom keeps forward-merge ancestors;
  // resolvedFrom marks those separated from this head by a conflict-resolving merge. Keeping both lets
  // the evaluator-call fault restore the old carry rule without changing an event or a property.
  type PullRequest = {
    number: int, head: int, factsHead: int, headRef: str, baseRef: str,
    draft: bool, queued: bool, status: str, baseConflict: bool, approvals: Set[int], carriedFrom: Set[int], resolvedFrom: Set[int],
    failedChecks: Set[str], checksHead: int, stack: int, stackKnown: bool,
    rank: DeliveryRank, unread: Set[str],
  }
  // conflicts: the conflict worker's answers at base, for every pair (change head, protected head).
  // unreadConflicts: the pairs whose answer failed in the evaluator's pass.
  // Explicit merge order, Dispatch's records keyed by issue key (the merge-order plan, "Snapshot
  // input and transitive rank inheritance"): mergeAfter holds each edge (dependent, predecessor) of `MergeOrders`;
  // ordersKnown is false after a failed read of the order relations; complete holds each issue whose merge work
  // completed (`IssueMergeCompletion.Complete`), and completionUnread each issue whose completion read failed. The
  // members using one check are the open pull requests at its head and the layers their runs land, read from prs.
  // R26 and R8, Dispatch's own records: queueCap is the repository's queue cap (0 for none); readAge counts the read
  // gaps since its last complete read (READ_AGES); everRead is false for a repository the window never read
  // completely, whose age counts from when the window began to watch it.
  // R19: rankOrder is the deployment's rank setting, one of RANK_ORDERS, fixed at the start.
  type Facts = {
    prs: int -> PullRequest, conflicts: Set[(int, int)], unreadConflicts: Set[(int, int)], base: int,
    mergeAfter: Set[(str, str)], ordersKnown: bool, complete: Set[str], completionUnread: Set[str],
    queueCap: int, readAge: int, everRead: bool, rankOrder: str,
  }
  // A pull request's landing run: the layers its merge lands, bottom first; every layer the walk
  // reached, a broken walk's included; and whether the walk broke.
  type Chain = { layers: List[int], reach: Set[int], broken: bool }
  type Readiness = { ready: bool, unread: str }
  // holders are conflict holders (pull requests); orderHolders are order holders, each an explicit predecessor's issue
  // key with its reason ("order_pending", "separate_entry" or "unenforceable"); unenforced names each predecessor whose
  // order this check cannot enforce while a queued request at the same head stays queued (queued_alias). R26: wait is
  // what a request that waits for the queue cap ("waits-for-cap") waits on, and lowerLayer the layer below it that a
  // request waits for under the cap ("waits-for-layer"), 0 for every other verdict. R8: "gives-way" is the success of
  // a repository read past the read gap.
  type CapWait = { length: int, cap: int, above: int }
  type PullRequestVerdict = {
    number: int, kind: str, holders: Set[int], orderHolders: Set[(str, str)], unread: Set[str], unenforced: Set[str],
    wait: CapWait, lowerLayer: int,
  }
  type HeadVerdict = { members: int -> PullRequestVerdict, passes: bool }
  type Posted = { present: bool, head: int, facts: Facts, verdict: HeadVerdict }
  // The Go replays' rank control of the posts on facts (perProjectAt): the model's verdict at each head a subject is at,
  // under PER_PROJECT. present is false where a state records none (perProjectOf).
  type PerProject = { present: bool, facts: Facts, verdicts: int -> HeadVerdict }
  type Exit = { members: Set[int], cause: str, actor: str }
  type Group = { members: List[int], result: str }
  // facts: the window's inputs as they are: GitHub's facts, Dispatch's ranks, issue links, explicit orders and merge
  // completions, its queue cap and read age, and failed reads.
  // recorded: the facts Dispatch holds and the evaluator reads. A lost GitHub event is missing from them
  // until the reconcile reads GitHub. The properties compare posted verdicts with facts.
  // tailPending: the cap has just applied to a repository that had none (R26), and no entry, no give-way and no tail
  // removal has come since, so the one removal of the queue's tail (R4, R26) may still run.
  type State = {
    facts: Facts, recorded: Facts, posted: int -> Posted, queue: List[int], groups: List[Group],
    pending: Set[int], ownPush: Set[int], counts: str -> int,
    entered: bool, wasHeld: Set[int], freed: bool, landed: Set[int], stackLanded: bool,
    badEntry: bool, badOrderEntry: bool, raceEntry: bool, badWindowExit: bool, lastExit: Exit, tailPending: bool,
  }
  var state: State

  pure def rank(priority: int, project: str, board: str): DeliveryRank = {
    known: true, unread: "", hasIssue: true, issueKey: project, project: project, priority: priority, boardRank: board,
  }
  pure val noPriority = rank(5, "A", "U")
  pure val noIssue = { ...noPriority, hasIssue: false, issueKey: "", project: "", boardRank: "" }
  // These finite strings retain the production byte order, including B before a.
  pure val BOARD = Map("" -> 0, "B" -> 1, "U" -> 2, "V" -> 3, "a" -> 4)
  // How rank a stands against rank b under the rank setting order: -1 above, 1 below, 0 equal. The window's spec at
  // version 37: a pull request with no issue ranks lowest under every setting (R1). PRIORITY_FIRST (R1): the issue's
  // resolved priority, P0 above P1 above P2 above P3 above none (5), then its own board rank, one order across all
  // projects, so two issues of one priority and one board place rank equal, whatever their projects. BOARD_ALONE
  // (R19): the issue's own board rank alone, in the same one order. PER_PROJECT, the window's code's order and no
  // setting: priority first, then board rank within one project, and two projects' issues of one priority equal.
  // Known is not read here: a rank not read has no order, so callers ask known first (counts, ranksAbove).
  pure def compareRankIn(order: str, a: DeliveryRank, b: DeliveryRank): int =
    if (not(a.hasIssue) and not(b.hasIssue)) 0
    else if (not(a.hasIssue)) 1
    else if (not(b.hasIssue)) -1
    else if (order != BOARD_ALONE and a.priority < b.priority) -1
    else if (order != BOARD_ALONE and a.priority > b.priority) 1
    else if (order == PER_PROJECT and a.project != b.project) 0
    else if (BOARD.get(a.boardRank) < BOARD.get(b.boardRank)) -1
    else if (BOARD.get(a.boardRank) > BOARD.get(b.boardRank)) 1
    else 0

  // Root R2: queued requests stay ready; an unqueued head conflicting with the base is not ready,
  // with nothing unread. An approval at the head or carried through conflict-free forward merges
  // needs no failed required check at that head. A resolving merge requires a new approval.
  // The other rows follow TestReadyPullRequest (plan-window:311-325): no standing approval needs
  // no checks fact; checks read at an older head show no failure at this head (plan-window:314).
  pure def readiness(p: PullRequest): Readiness =
    if (p.status != "open") { ready: false, unread: "" }
    else if (p.queued) { ready: true, unread: "" }
    else if (p.baseConflict) { ready: false, unread: "" }
    else if (p.factsHead != p.head) { ready: false, unread: "state" }
    else if (p.unread.contains("reviews")) { ready: false, unread: "reviews" }
    else if (not(p.approvals.exists(h => h == p.head or (p.carriedFrom.contains(h) and not(p.resolvedFrom.contains(h)))))) { ready: false, unread: "" }
    else if (p.checksHead == 0 or p.unread.contains("checks")) { ready: false, unread: "checks" }
    else { ready: p.checksHead != p.head or p.failedChecks.intersect(REQUIRED).size() == 0, unread: "" }
  pure def ready(p: PullRequest): bool = readiness(p).ready
  pure def unreadState(p: PullRequest): bool = readiness(p).unread != ""
  // plan-window:401, `Evaluate` step 3: a Q holds lower pull requests when it is ready and lands
  // on the default branch; it is unread when a fact its readiness needs was not read, or it is
  // ready on a trunk that was not read. A pull request with no approval, no queue place and no
  // unread review cannot be ready, whatever else is unread.
  pure def mayHold(p: PullRequest): bool = p.queued or p.approvals.size() > 0 or p.unread.contains("reviews")
  pure def holds(p: PullRequest): bool = ready(p) and trunkKnown(p) and trunkOf(p) == TRUNK
  // The window's spec, R25: an entry already in the merge queue that lands on the default branch holds a request
  // whose head conflicts with it, at any rank, for its stay. A queued request is ready, so it holds others too.
  pure def queueHolds(p: PullRequest): bool = p.queued and holds(p)
  pure def unreadHolder(p: PullRequest): bool =
    mayHold(p) and (unreadState(p) or (ready(p) and not(trunkKnown(p))))
  // plan-window:399 and Decision 4: a subject is open, not a draft, approved at some commit or
  // queued, and lands on the default branch or on a trunk that was not read.
  pure def subject(p: PullRequest): bool = and {
    p.status == "open", not(p.draft), p.queued or p.approvals.size() > 0,
    not(trunkKnown(p)) or trunkOf(p) == TRUNK,
  }
  // plan-window:399, `Evaluate` step 1: the branch a pull request lands on. A stack read at its
  // head and base gives its trunk, here always the default branch; a read that found no stack
  // gives the pull request's own base; a stack that was not read leaves the trunk unknown, unless
  // the base is the default branch.
  pure def trunkKnown(p: PullRequest): bool = p.stackKnown or p.baseRef == TRUNK
  pure def trunkOf(p: PullRequest): str = if (p.stackKnown and p.stack != 0) TRUNK else p.baseRef
  // The open pull request a chain steps onto for a branch: the one open pull request whose head branch it
  // is, or 0 when there is none or more than one, since the code steps onto no ambiguous branch. The window
  // reads open rows (plan-window:138), so a closed layer is no step and leaves the chain of the layers above
  // it broken.
  pure def layerOn(f: Facts, ref: str): int = {
    val onRef = PRS.filter(q => f.prs.get(q).status == "open" and f.prs.get(q).headRef == ref)
    if (onRef.size() == 1) onRef.fold(0, (_, q) => q) else 0
  }
  // plan-window:400, `Evaluate` step 2: n's landing run, the layers one merge of n lands, bottom
  // first. The walk steps down by base branch to n's trunk (the default branch while that trunk
  // was not read) and breaks where a step finds no open pull request or returns to a layer it
  // already walked. PRS bounds the walk, so a chain longer than the instance stands for the code's
  // cap of 30 layers (README, "Stacks").
  pure def chainOf(f: Facts, n: int): Chain = {
    val target = if (trunkKnown(f.prs.get(n))) trunkOf(f.prs.get(n)) else TRUNK
    val walk = PRS.fold(
      { at: n, layers: List(n), reach: Set(n), done: f.prs.get(n).baseRef == target, broken: false },
      (acc, _) =>
        if (acc.done or acc.broken) acc
        else {
          val below = layerOn(f, f.prs.get(acc.at).baseRef)
          if (below == 0 or acc.reach.contains(below)) { ...acc, broken: true }
          else { at: below, layers: List(below).concat(acc.layers), reach: acc.reach.union(Set(below)),
            done: f.prs.get(below).baseRef == target, broken: false }
        })
    { layers: walk.layers, reach: walk.reach, broken: not(walk.done) }
  }
  pure def chainsOf(f: Facts): int -> Chain = PRS.mapBy(n => chainOf(f, n))
  pure def layersOf(layers: List[int]): Set[int] = layers.indices().map(i => layers.nth(i))
  // Two pull requests are in one stack when they share a stack read at both their heads, or one's
  // chain reaches the other, so a lower layer needs no stack fact of its own (Decision 16).
  pure def oneStack(f: Facts, cs: int -> Chain, i: int, j: int): bool = {
    val a = f.prs.get(i)
    val b = f.prs.get(j)
    or { a.stackKnown and b.stackKnown and a.stack != 0 and a.stack == b.stack,
      cs.get(i).reach.contains(j), cs.get(j).reach.contains(i) }
  }
  pure def sameStack(f: Facts, i: int, j: int): bool = oneStack(f, chainsOf(f), i, j)
  // The run u's stack validates (the code's stackRun): u's chain when it is u alone; else u's chain only when
  // it is whole, u's stack was read at its head and base, and no layer of it was read in another stack. A run
  // that is not valid supplies no rank and no stack mate (the window's spec, R7, and R8: a fact that
  // was not read gives no new success). The model's stacks are 0 and 1, so a layer in another stack is reached
  // only by the tests.
  pure def stackRunValid(f: Facts, cs: int -> Chain, u: int): bool = {
    val p = f.prs.get(u)
    val c = cs.get(u)
    not(c.broken) and (c.layers.length() == 1 or and {
      p.stackKnown, p.stack != 0,
      layersOf(c.layers).forall(x => not(and { f.prs.get(x).stackKnown, f.prs.get(x).stack != 0, f.prs.get(x).stack != p.stack })),
    })
  }
  // Two pull requests are layers of one stack by facts read now: one stack read at both heads, or one's valid
  // run lands the other. A stack that was not read and a broken chain give no stack mate, where `oneStack`
  // still keeps the layers of a subject's own stack apart.
  pure def stackMates(f: Facts, cs: int -> Chain, i: int, j: int): bool = {
    val a = f.prs.get(i)
    val b = f.prs.get(j)
    or { a.stackKnown and b.stackKnown and a.stack != 0 and a.stack == b.stack,
      stackRunValid(f, cs, i) and layersOf(cs.get(i).layers).contains(j),
      stackRunValid(f, cs, j) and layersOf(cs.get(j).layers).contains(i) }
  }
  // The open pull requests at head h, subjects or not: GitHub reads the head's one check run for each of them.
  pure def openAt(f: Facts, h: int): Set[int] = PRS.filter(m => f.prs.get(m).status == "open" and f.prs.get(m).head == h)
  pure def initialPR(n: int): PullRequest = {
    number: n, head: n, factsHead: n, headRef: Map(1 -> "p1", 2 -> "p2", 3 -> "p3", 4 -> "p4").get(n), baseRef: "main", draft: false,
    queued: false, status: "open", baseConflict: false, approvals: if (n == 2 or n == 3) Set(n) else Set(5),
    carriedFrom: Set(), resolvedFrom: Set(), failedChecks: Set(), checksHead: n, stack: 0, stackKnown: true,
    rank: { ...rank(if (n == 1) 0 else 1, if (n == 3) "B" else "A", if (n == 4) "a" else "U"), issueKey: Map(1 -> "ACME-1", 2 -> "ACME-2", 3 -> "EXAMPLE-1", 4 -> "ACME-3").get(n) },
    unread: Set(),
  }
  // No explicit order at the start, every order relation read, and no issue's merge completed; no queue cap, and the
  // repository read completely just now.
  pure val initialFacts: Facts = {
    prs: PRS.mapBy(initialPR), conflicts: Set((2, 1), (4, 1), (4, 2), (3, 2)), unreadConflicts: Set(), base: 0,
    mergeAfter: Set(), ordersKnown: true, complete: Set(), completionUnread: Set(),
    queueCap: 0, readAge: 0, everRead: true, rankOrder: PRIORITY_FIRST,
  }
  // The conflict worker's possible answers at a new base: the initial edges, none, or every pair of distinct heads.
  // A commit never conflicts with itself: git's merge-tree of two identical commits finds no conflict.
  pure val CATALOG = Set(initialFacts.conflicts, Set(), tuples(HEADS, HEADS).filter(e => e._1 != e._2))
  // The planted faults, each a change of one field at the evaluator's call and nowhere else
  // (README, "Planted faults"). `SOUND` is the model's rule.
  type Faults = {
    ownPushOnly: bool, approvalOnly: bool, unreadAsNone: bool, ignoreConflicts: bool, dequeue: bool, noQueueHold: bool,
    perMember: bool, perLayerRank: bool, noStacks: bool, topLayerOnly: bool, noInheritance: bool, sameStackAlias: bool,
    noOrderHold: bool, noOrderInheritance: bool, orderAfterEntry: bool, noOrderRelease: bool,
    noCap: bool, capLowestFirst: bool, earlyGiveWay: bool,
    baseConflictReady: bool, carryAcrossResolution: bool,
  }
  pure val SOUND: Faults = {
    ownPushOnly: false, approvalOnly: false, unreadAsNone: false, ignoreConflicts: false, dequeue: false, noQueueHold: false,
    perMember: false, perLayerRank: false, noStacks: false, topLayerOnly: false, noInheritance: false, sameStackAlias: false,
    noOrderHold: false, noOrderInheritance: false, orderAfterEntry: false, noOrderRelease: false,
    noCap: false, capLowestFirst: false, earlyGiveWay: false,
    baseConflictReady: false, carryAcrossResolution: false,
  }
  // The window's spec, stacks (R7, version 19), and the native-stack inheritance
  // decision: a ready upper layer lends its rank
  // to every open lower layer it still needs, also to a request for the lower layer alone. An upper
  // layer lends only through the run its stack validates (`stackRunValid`): it holds others (ready, and
  // landing on the default branch), its stack was read at its head and base, its chain is whole, no
  // layer of it was read in another stack, and the lower layer is in it. A lower layer needs no stack
  // read of its own (Decision 16). A closed or landed layer is in no chain, so it lends and inherits nothing.
  pure def lendersOf(f: Facts, cs: int -> Chain, x: int): Set[int] =
    PRS.filter(u => and { u != x, holds(f.prs.get(u)), stackRunValid(f, cs, u), layersOf(cs.get(u).layers).contains(x) })

  // ## Explicit merge order
  //
  // The window's spec, R16 to R18 (version 20), in the form of the evaluator's contract,
  // the merge-order plan, "Snapshot input and transitive rank inheritance" (its steps 1 to 7) and
  // "Approved queued-work rule and its limit" (README, "Explicit merge order").
  // The issues an explicit order can name: the instance's four issue keys.
  pure val ORDER_ISSUES = Set("ACME-1", "ACME-2", "EXAMPLE-1", "ACME-3")
  // A received rank's shortest path visits each of the four issues at most once, one round each, so five rounds
  // reach the least fixpoint of orderRecv; orderFixpointTest checks that one more round changes nothing.
  pure val ORDER_ROUNDS = 1.to(5)
  // p's issue as it is, or "" for a pull request with no issue.
  pure def issueOf(p: PullRequest): str = if (p.rank.hasIssue) p.rank.issueKey else ""
  // p's issue as Dispatch read it: also "" when its issue link was not read.
  pure def readIssueOf(p: PullRequest): str = if (p.rank.unread == "issue") "" else issueOf(p)
  // The predecessors m's issue must merge after, as they are.
  pure def orderOf(f: Facts, m: int): Set[str] = {
    val k = issueOf(f.prs.get(m))
    if (k == "") Set() else f.mergeAfter.filter(e => e._1 == k).map(e => e._2)
  }
  // Dispatch read m's order: the order relations, and m's issue link, without which m's `MergeOrders` entry is
  // not known (contract step 6).
  pure def orderKnown(f: Facts, m: int): bool = f.ordersKnown and f.prs.get(m).rank.unread != "issue"
  pure def readOrderOf(f: Facts, m: int): Set[str] = if (orderKnown(f, m)) orderOf(f, m) else Set()
  // The check unit at head h (contract step 1): every open request at h and, for each, the landing run its merge
  // lands. A broken chain is its request alone, whose verdict is Not judged on its stack.
  pure def unitAt(f: Facts, cs: int -> Chain, h: int): Set[int] =
    openAt(f, h).map(m => if (cs.get(m).broken) Set(m) else layersOf(cs.get(m).layers)).flatten()
  // The predecessors of the check at h: the orders of every request of its unit, as they are and as Dispatch read them.
  pure def unitOrders(f: Facts, cs: int -> Chain, h: int): Set[str] = unitAt(f, cs, h).map(m => orderOf(f, m)).flatten()
  pure def readUnitOrders(f: Facts, cs: int -> Chain, h: int): Set[str] =
    unitAt(f, cs, h).map(m => readOrderOf(f, m)).flatten()
  // A link to x may be pending (contract step 2): its completion was read and is incomplete, or, in the pessimistic
  // computation (pess), it was not read.
  pure def mayPend(f: Facts, x: str, pess: bool): bool =
    if (f.completionUnread.contains(x)) pess else not(f.complete.contains(x))
  // The ranks that the pairs r give issue k.
  pure def recvOf(r: Set[(str, DeliveryRank)], k: str): Set[DeliveryRank] = r.filter(e => e._1 == k).map(e => e._2)
  // Contract step 4: discard only a known rank strictly dominated by another known member, under the rank setting
  // order. Equal ranks, such as two projects' issues of one priority at one board place, remain separate; an unread
  // rank is never pruned.
  pure def maximalRanks(order: str, rs: Set[DeliveryRank]): Set[DeliveryRank] =
    rs.filter(r => not(rs.exists(q => r.known and q.known and compareRankIn(order, q, r) == -1)))
  // x's effective ranks when issues receive r: the maximal own and received ranks of x and each upper layer
  // that lends to it (R7: a lower layer takes a lending upper layer's effective rank).
  pure def effFrom(f: Facts, lenders: int -> Set[int], r: Set[(str, DeliveryRank)], x: int): Set[DeliveryRank] =
    maximalRanks(f.rankOrder, Set(x).union(lenders.get(x))
      .map(v => Set(f.prs.get(v).rank).union(recvOf(r, readIssueOf(f.prs.get(v))))).flatten())
  // A request lends through its check while it is ready; in the pessimistic computation a request whose readiness
  // a fact it could not read decides counts as ready too (contract step 6).
  pure def readyFor(p: PullRequest, pess: bool): bool = ready(p) or (pess and unreadState(p))
  // One round of the contract's two rules of step 4, applied to the pairs r.
  pure def orderRound(f: Facts, cs: int -> Chain, lenders: int -> Set[int], pess: bool,
      r: Set[(str, DeliveryRank)]): Set[(str, DeliveryRank)] = {
    // Each waiting check unit (one of its requests ready, none of them queued) lends the effective ranks of its
    // ready requests to each predecessor of its check that may still be pending.
    val lent = HEADS.map(h => {
      val u = unitAt(f, cs, h)
      val readyHere = u.filter(m => readyFor(f.prs.get(m), pess))
      if (readyHere.size() == 0 or u.exists(m => f.prs.get(m).queued)) Set()
      else tuples(readUnitOrders(f, cs, h).filter(x => mayPend(f, x, pess)),
        readyHere.map(m => effFrom(f, lenders, r, m)).flatten())
    }).flatten()
    // Each issue passes what it receives to each predecessor that may still be pending among its own links and
    // among the orders of every check its own open requests use: their heads, and for a stack member the landing
    // run its own merge lands, never a longer run above it.
    val passed = ORDER_ISSUES.map(y => {
      val own = if (f.ordersKnown) f.mergeAfter.filter(e => e._1 == y).map(e => e._2) else Set()
      val viaChecks = PRS.filter(m => f.prs.get(m).status == "open" and readIssueOf(f.prs.get(m)) == y)
        .map(m => readUnitOrders(f, cs, f.prs.get(m).head)).flatten()
      tuples(own.union(viaChecks).filter(x => mayPend(f, x, pess)), recvOf(r, y))
    }).flatten()
    // Every propagated rank is native to f; keep the same pairs on their existing finite carrier.
    val received = r.union(lent).union(passed)
    tuples(ORDER_ISSUES, PRS.map(n => f.prs.get(n).rank)).filter(e => received.contains(e))
  }
  // recv, contract step 4, as (issue, rank) pairs: the least fixpoint of orderRound, which ORDER_ROUNDS rounds reach.
  pure def orderRecv(f: Facts, cs: int -> Chain, lenders: int -> Set[int], pess: bool): Set[(str, DeliveryRank)] =
    ORDER_ROUNDS.fold(Set(), (r, _) => orderRound(f, cs, lenders, pess, r))
  // Each pull request's effective ranks (contract steps 4 to 6): its native effective rank and the ranks its issue and
  // its lending upper layers' issues receive, normalized before the optimistic/pessimistic comparison.
  // Only a difference in these maximal sets adds an unread "order" rank; a lower dominated lender does not
  // invent uncertainty. A lent rank no read rank is above, of another issue at one priority and board place, is no
  // dominated lender: as INFRA-7889's `covers` reads it (mergewindow/rank.go:96-102), it leaves the unread rank
  // (dispatch://INFRA-6540/comment/b08666b6-19ec-41a5-88db-4f9e34255870). Equal ranks of separate issues stay separate.
  // ownOnly reads no native inheritance (perLayerRank, noInheritance); noOrder reads no order inheritance
  // (noOrderInheritance).
  pure def effectiveRanksWith(f: Facts, cs: int -> Chain, ownOnly: bool, noOrder: bool): int -> Set[DeliveryRank] = {
    val lenders = PRS.mapBy(x => if (ownOnly) Set() else lendersOf(f, cs, x))
    if (noOrder or f.mergeAfter == Set()) PRS.mapBy(x => effFrom(f, lenders, Set(), x))
    else {
      val low = orderRecv(f, cs, lenders, false)
      val high = orderRecv(f, cs, lenders, true)
      PRS.mapBy(x => {
        val ranks = effFrom(f, lenders, low, x)
        if (ranks == effFrom(f, lenders, high, x)) ranks
        else ranks.union(Set({ ...f.prs.get(x).rank, known: false, unread: "order" }))
      })
    }
  }
  pure def effectiveRanks(f: Facts, cs: int -> Chain): int -> Set[DeliveryRank] = effectiveRanksWith(f, cs, false, false)
  // Contract step 6: a failed read of the order relations, or a waiting unit (one with a request that holds others
  // and none queued) with a request whose order was not read, leaves the ranks it lends unbounded, so every nonqueued
  // verdict of the pass is Not judged on "order". With the relations read and empty, no request has an order, so an
  // unread issue link hides none and the pass reads the ranks of the rule before this step.
  pure def orderBlind(f: Facts, cs: int -> Chain): bool = or {
    not(f.ordersKnown),
    f.mergeAfter != Set() and HEADS.exists(h => {
      val u = unitAt(f, cs, h)
      and { u.exists(m => holds(f.prs.get(m))), u.forall(m => not(f.prs.get(m).queued)), u.exists(m => not(orderKnown(f, m))) }
    }),
  }
  // One pass's derived facts: the landing runs, the effective ranks, and whether an unknown order blinds the pass.
  type Ctx = { cs: int -> Chain, er: int -> Set[DeliveryRank], blind: bool }
  pure def ctxFrom(f: Facts, cs: int -> Chain, faults: Faults): Ctx = {
    cs: cs, er: effectiveRanksWith(f, cs, faults.perLayerRank or faults.noInheritance, faults.noOrderInheritance),
    blind: orderBlind(f, cs),
  }
  pure def ctxWith(f: Facts, faults: Faults): Ctx = ctxFrom(f, chainsOf(f), faults)
  pure def ctxOf(f: Facts): Ctx = ctxWith(f, SOUND)
  // The order part of the verdict at head h: its order holders, its unread facts and the orders it cannot enforce.
  type OrderPart = { holders: Set[(str, str)], unread: Set[str], unenforced: Set[str] }
  pure val noOrderPart: OrderPart = { holders: Set(), unread: Set(), unenforced: Set() }
  // Why the check at h names predecessor x (contract, "Approved queued-work rule and its limit"): an open request of x
  // shares the head, so the requests cannot enter separately; or it is a lower layer of a run the check lands, whose
  // shorter run can enter first and which the same entry cannot satisfy; or it waits elsewhere.
  pure def orderReason(f: Facts, cs: int -> Chain, h: int, x: str): str =
    if (openAt(f, h).exists(m => readIssueOf(f.prs.get(m)) == x)) "unenforceable"
    else if (unitAt(f, cs, h).exists(m => readIssueOf(f.prs.get(m)) == x)) "separate_entry"
    else "order_pending"
  // The order part of the check at h (R16 and R18; contract, "Approved queued-work rule and its limit"): with the
  // relations read and no order recorded, no check carries one. Else each predecessor of the unit that has not
  // completed its merge holds every nonqueued member, with the reason the check names; a predecessor whose
  // completion was not read, a request of the unit whose order was not read, and a pass the unknown orders blind
  // give the unread fact "order" instead. While a request at h stays queued the check cannot enforce a new order:
  // it withdraws nothing and reports each unfinished predecessor in unenforced. Unknown order facts remain
  // diagnostic on the unqueued alias; the shared conclusion preserves the queued stay's success separately.
  // noOrderHold drops the hold; orderAfterEntry applies it after entry. Each is a planted fault.
  pure def orderPartWith(f: Facts, cx: Ctx, h: int, faults: Faults): OrderPart =
    if (faults.noOrderHold or (f.ordersKnown and f.mergeAfter == Set())) noOrderPart
    else {
      val preds = readUnitOrders(f, cx.cs, h)
      val pending = preds.filter(x => f.completionUnread.contains(x) or not(f.complete.contains(x)))
      val unreadPreds = preds.filter(x => f.completionUnread.contains(x))
      val queuedHere = openAt(f, h).exists(m => f.prs.get(m).queued) and not(faults.orderAfterEntry)
      val unknownHere = unitAt(f, cx.cs, h).exists(m => not(orderKnown(f, m)))
      val unread = if (cx.blind or unknownHere or (unreadPreds.size() > 0 and not(queuedHere))) Set("order") else Set()
      if (queuedHere) { holders: Set(), unread: unread, unenforced: pending }
      else { holders: pending.exclude(unreadPreds).map(x => (x, orderReason(f, cx.cs, h, x))),
        unread: unread, unenforced: Set() }
    }
  pure val noWait: CapWait = { length: 0, cap: 0, above: 0 }
  pure def verdict(n: int, kind: str, holders: Set[int], unread: Set[str]): PullRequestVerdict =
    { number: n, kind: kind, holders: holders, orderHolders: Set(), unread: unread, unenforced: Set(), wait: noWait, lowerLayer: 0 }

  // ## The read gap (R8)
  //
  // The window's spec, R8: when the window has read nothing of a repository's queue and approvals for 15 minutes, every
  // request not queued there gets a success that says the window could not judge it, and no hold of the window applies,
  // the cap's included. A repository the window never read completely is Not judged within the gap. Only a complete
  // read (the reconcile, `readGitHub`) renews the read age; a partial failed read renews nothing and gives no way.
  // This is `givesWay`, which the properties read; the evaluator's call reads `wholeRepoKind`.
  pure def givesWay(f: Facts): bool = f.readAge > READ_GAP
  // The verdict every request not queued gets while the repository as a whole cannot be judged: "gives-way" past the
  // read gap (R8), "not-judged" for a repository never read completely within it, "" otherwise. earlyGiveWay, a
  // planted fault, gives way at the bound, before the gap has passed.
  pure def wholeRepoKind(f: Facts, faults: Faults): str =
    if (givesWay(f) or (faults.earlyGiveWay and f.readAge >= READ_GAP)) "gives-way"
    else if (not(f.everRead)) "not-judged"
    else ""
  // A verdict kind that lets its request into the queue: free, queued (its stay), or a give-way success.
  pure def passing(kind: str): bool = kind == "free" or kind == "queued" or kind == "gives-way"

  // The ranks n's run is judged at: the maximal ranks of every ready layer, inherited ones included, because
  // a stack merge lands the whole run at once at the rank it enters (R7). None when no layer is ready.
  pure def runRanksIn(f: Facts, cx: Ctx, n: int): Set[DeliveryRank] =
    maximalRanks(f.rankOrder, layersOf(cx.cs.get(n).layers).filter(x => ready(f.prs.get(x))).map(x => cx.er.get(x)).flatten())
  pure def runRanksWith(f: Facts, cs: int -> Chain, n: int, ownOnly: bool): Set[DeliveryRank] =
    runRanksIn(f, ctxFrom(f, cs, { ...SOUND, noInheritance: ownOnly }), n)
  // Q counts against a change compared at rank r: it ranks above r, or either rank was not read.
  pure def counts(order: str, q: DeliveryRank, r: DeliveryRank): bool =
    not(q.known) or not(r.known) or compareRankIn(order, q, r) == -1
  // Q, with ranks qs, counts against a change compared at ranks rs: one rank of Q counts against
  // every rank of rs.
  pure def countsAgainst(order: str, qs: Set[DeliveryRank], rs: Set[DeliveryRank]): bool =
    qs.exists(s => rs.forall(r => counts(order, s, r)))
  // Q, with ranks qs, holds against ranks rs: every rank of rs was read, and one rank of Q that was read
  // ranks strictly above every rank of rs. A holder is compared with every rank the change is judged at,
  // never with one picked from them by number or by map order.
  pure def ranksAbove(order: str, qs: Set[DeliveryRank], rs: Set[DeliveryRank]): bool =
    rs.forall(r => r.known) and qs.exists(s => s.known and rs.forall(r => compareRankIn(order, s, r) == -1))
  // The unread facts of the ranks rs.
  pure def unreadRanks(rs: Set[DeliveryRank]): Set[str] = rs.filter(r => not(r.known)).map(r => r.unread)
  // R8 (spec b-r-unknown): a pull request's own unread facts, its delivery rank (its issue link or rank read failed)
  // and the fact its readiness could not read. They are its own uncertainty, so they give it no new success.
  pure def ownUnread(p: PullRequest): Set[str] =
    (if (not(p.rank.known)) Set(p.rank.unread) else Set())
      .union(if (unreadState(p)) Set(readiness(p).unread) else Set()).filter(r => r != "")
  // Subject n's own stack (its trunk not read, or its chain broken), delivery rank or readiness fact is unread: the
  // code's subjectUnread (window.go, judge). Such a subject is Not judged on its own fact unless a holder names it
  // (judgeIn, judgeRun), and at a shared head it keeps that verdict (evaluateHeadIn).
  pure def subjectUnread(f: Facts, cs: int -> Chain, n: int): bool =
    not(trunkKnown(f.prs.get(n))) or cs.get(n).broken or ownUnread(f.prs.get(n)) != Set()
  // plan-window:402-405, `Evaluate`'s steps 4 and 5, and R25: subject n's conflict verdict read from its run, with
  // the change of each layer x compared at the ranks at.get(x), and each Q at its own effective ranks. A Q at the
  // subject's head or at the layer's head lands in the same commit, and a Q in the subject's stack lands with it,
  // so neither counts; nor does a Q in excluded. A Q counts when it ranks above, or a rank is unknown, or, with
  // queueHold, when it is an entry already in the merge queue, whatever its rank and whether or not its trunk was
  // read (R25). A conflict answer names a holder (a ready Q strictly above every rank the layer is judged at, or
  // with queueHold a queued Q whose trunk is known); else, when the conflict holds, the state of a queued or unread
  // Q whose trunk was not read, and, only for a by-rank question (byRank, countsAgainst), the unread ranks; a
  // queued-only question adds no unread rank. A clean answer names nothing. queueHold false is the rule before R25,
  // the planted fault no-queue-hold.
  pure def judgeRun(f: Facts, cx: Ctx, n: int, layers: List[int], at: int -> Set[DeliveryRank],
      excluded: Set[int], queueHold: bool): PullRequestVerdict = {
    val p = f.prs.get(n)
    val asked = tuples(layersOf(layers), PRS).filter(e => {
      val x = f.prs.get(e._1)
      val other = f.prs.get(e._2)
      and { e._2 != n, other.head != p.head, other.head != x.head, not(oneStack(f, cx.cs, n, e._2)),
        not(excluded.contains(e._2)), holds(other) or unreadHolder(other),
        countsAgainst(f.rankOrder, cx.er.get(e._2), at.get(e._1)) or (queueHold and other.queued) }
    })
    val held = asked.filter(e => {
      val x = f.prs.get(e._1)
      val other = f.prs.get(e._2)
      and { or { queueHold and queueHolds(other), holds(other) and ranksAbove(f.rankOrder, cx.er.get(e._2), at.get(e._1)) },
        f.conflicts.contains((x.head, other.head)), not(f.unreadConflicts.contains((x.head, other.head))) }
    })
    val unread = asked.exclude(held).map(e => {
      val x = f.prs.get(e._1)
      val other = f.prs.get(e._2)
      val pair = (x.head, other.head)
      val byRank = countsAgainst(f.rankOrder, cx.er.get(e._2), at.get(e._1))
      if (f.unreadConflicts.contains(pair)) Set(if (unreadHolder(other)) "state" else "conflict")
      else if (not(f.conflicts.contains(pair))) Set()
      else (if (byRank) unreadRanks(at.get(e._1)).union(unreadRanks(cx.er.get(e._2))) else Set())
        .union(if (unreadHolder(other)) Set("state") else Set())
    }).flatten()
    val holders = held.map(e => e._2)
    // R8 (spec b-r-unknown): the subject's own unread facts (ownUnread) appear in its unread facts and leave it Not
    // judged when no holder names it, as the code's judge does (window.go, judge).
    val allUnread = unread.union(ownUnread(p))
    verdict(n, if (holders.size() > 0) "held" else if (allUnread.size() > 0) "not-judged" else "free", holders, allUnread)
  }
  // A nonqueued subject's conflict verdict v with the order part of its head: held while a conflict or an order
  // holds it, else Not judged while a fact either needs is unread.
  pure def withOrder(v: PullRequestVerdict, order: OrderPart): PullRequestVerdict = {
    val unread = v.unread.union(order.unread)
    { ...v, kind: if (v.holders.size() > 0 or order.holders.size() > 0) "held" else if (unread.size() > 0) "not-judged" else "free",
      orderHolders: order.holders, unread: unread, unenforced: order.unenforced }
  }
  // A subject's verdict: a queued pull request first, then a trunk or a chain that was not read, then
  // its run. R7: with a ready layer in the run, every layer's change is compared at the run's ranks;
  // with no ready layer in it, each change counts at its own layer's effective ranks. perLayerRank is
  // the rule before the run-rank decision and
  // noInheritance the rule before the native-stack inheritance decision, each
  // kept as the control that must fail; neither rule had native inheritance. R7 (version 19): no stack mate of
  // another open pull request at n's head holds n, since a merge of that head lands the other pull request,
  // which its stack lands as one of its layers; a stack that was not read and a broken chain take no holder
  // out (stackMates). sameStackAlias is the rule before that decision, kept as the control that must fail
  // (faults/same-stack-alias.patch). R16 to R18: the order part of n's head, applied before conflicts; a queued
  // request keeps Queued for its stay, which orderAfterEntry, the planted fault, takes away.
  pure def judgeIn(f: Facts, cx: Ctx, order: OrderPart, n: int, faults: Faults): PullRequestVerdict = {
    val p = f.prs.get(n)
    val chain = cx.cs.get(n)
    val runRanks = runRanksIn(f, cx, n)
    val excluded = if (faults.sameStackAlias) Set()
      else PRS.filter(q => openAt(f, p.head).exists(m => m != n and stackMates(f, cx.cs, m, q)))
    if (p.queued and not(faults.orderAfterEntry and order.holders.size() > 0)) verdict(n, "queued", Set(), Set())
    else if (p.queued) { ...verdict(n, "held", Set(), Set()), orderHolders: order.holders }
    // R8: past the read gap every request not queued gives way, before any rule that holds it is read; a repository
    // never read completely is Not judged within the gap (window.go, judge).
    else if (wholeRepoKind(f, faults) != "") verdict(n, wholeRepoKind(f, faults), Set(), Set("repository"))
    else if (not(trunkKnown(p)) or chain.broken) withOrder(verdict(n, "not-judged", Set(), Set("stack")), order)
    else withOrder(judgeRun(f, cx, n, chain.layers,
      layersOf(chain.layers).mapBy(x => if (faults.perLayerRank or runRanks.size() == 0) cx.er.get(x) else runRanks),
      excluded, not(faults.noQueueHold)), order)
  }
  pure def judgeWith(f: Facts, cs: int -> Chain, n: int, faults: Faults): PullRequestVerdict = {
    val cx = ctxFrom(f, cs, faults)
    judgeIn(f, cx, orderPartWith(f, cx, f.prs.get(n).head, faults), n, faults)
  }
  pure def judge(f: Facts, n: int): PullRequestVerdict = judgeWith(f, chainsOf(f), n, SOUND)
  pure def judgeAtOwnRanks(f: Facts, n: int): PullRequestVerdict = judgeWith(f, chainsOf(f), n, { ...SOUND, perLayerRank: true })
  pure def subjectsAt(f: Facts, h: int): Set[int] = PRS.filter(n => f.prs.get(n).head == h and subject(f.prs.get(n)))
  // The ready requests at head h that no ready request at h ranks strictly above by effective rank: the
  // ranks the head is judged at. A rank not read is above none and below none.
  pure def topsIn(f: Facts, cx: Ctx, h: int): Set[int] = {
    val readyAt = subjectsAt(f, h).filter(n => ready(f.prs.get(n)))
    readyAt.filter(m => not(readyAt.exists(o => ranksAbove(f.rankOrder, cx.er.get(o), cx.er.get(m)))))
  }
  pure def topsAt(f: Facts, h: int): Set[int] = topsIn(f, ctxOf(f), h)
  pure def verdictScore(v: PullRequestVerdict): int = if (v.kind == "held") 2 else if (v.kind == "not-judged") 1 else 0
  // The window's spec, R6 (version 15): a head that several pull requests share is judged once, at the
  // rank of the highest-ranked ready pull request at it; it is held only by a ready pull request ranked above
  // that one, and every pull request at the head shows that verdict. When none at the head is ready, each keeps
  // its own verdict and the head fails when one is held or Not judged. With tied top requests (equal rank: one
  // priority and one board place) the head is judged at each: it is held only when every top request is held, which
  // the decided property "the top ready pull request reaches the queue" (topReachesQueue) requires. perMember is the
  // rule before that decision, kept as the control that must deadlock (faults/shared-head-per-member.patch).
  // R7 (version 19): each subject's own verdict already holds nothing by a stack mate of another pull request
  // at h (judgeIn), so neither does the verdict the head shares. R18: one order part serves every request at h. It
  // joins each nonqueued member's verdict after the conflict verdicts are shared. A queued member preserves the
  // one check's success for its stay, even when an unqueued alias is Held or Not judged; its diagnostic stays.
  // R8 (spec b-r-unknown): a nonqueued member whose own stack, delivery rank or readiness fact is unread
  // (subjectUnread) keeps its own verdict, Not judged unless a holder names it, so the head fails: a passing check
  // would let that member enter the queue too (window.go, judgeHead). While the repository as a whole cannot be
  // judged (R8, wholeRepoKind), every member keeps its own verdict: queued, or given way, or Not judged.
  pure def evaluateHeadIn(f: Facts, cx: Ctx, h: int, faults: Faults): HeadVerdict = {
    val order = orderPartWith(f, cx, h, faults)
    val own = subjectsAt(f, h).mapBy(n => judgeIn(f, cx, noOrderPart, n, faults))
    val tops = topsIn(f, cx, h)
    val best = tops.fold(2, (s, m) => if (verdictScore(own.get(m)) < s) verdictScore(own.get(m)) else s)
    val atBest = tops.filter(m => verdictScore(own.get(m)) == best)
    val headKind = if (best == 2) "held" else if (best == 1) "not-judged" else "free"
    val headHolders = if (best == 2) atBest.map(m => own.get(m).holders).flatten() else Set()
    val headUnread = if (best == 1) atBest.map(m => own.get(m).unread).flatten() else Set()
    val shared = if (faults.perMember or tops.size() == 0) own
      else own.keys().mapBy(n => if (f.prs.get(n).queued or subjectUnread(f, cx.cs, n)) own.get(n)
        else { ...own.get(n), kind: headKind, holders: headHolders, unread: headUnread })
    val members = if (wholeRepoKind(f, faults) != "") own.keys().mapBy(n => judgeIn(f, cx, order, n, faults))
      else shared.keys().mapBy(n =>
        if (f.prs.get(n).queued) judgeIn(f, cx, order, n, faults) else withOrder(shared.get(n), order))
    val queuedHere = openAt(f, h).exists(n => f.prs.get(n).queued) and
      not(faults.orderAfterEntry and (order.holders.size() > 0 or order.unread.size() > 0))
    { members: members, passes: queuedHere or members.keys().forall(n => passing(members.get(n).kind)) }
  }

  // ## The queue cap (R26) and the one tail removal (R4)
  //
  // The window's spec, R26: the window lets a ready request into the queue only while the queue holds fewer entries
  // than the repository's cap, highest effective rank first. The cap is the window's last rule: it judges only the
  // heads every other rule passes, and only outside a give-way (R8). A repository with no cap keeps the rule before
  // R26. The record shapes are the window's code's (`CapWait`, `WaitsForCap`, `WaitsForLayer`, `PullRequestVerdict.Wait`
  // and `LowerLayer`); the rule is the spec's (README, "The queue cap and the read gap").
  // The queue's length: every entry counts, one a client put in against the window's verdict too.
  pure def queueLength(f: Facts): int = PRS.filter(n => f.prs.get(n).queued).size()
  // A request at head h is queued, so h's check stays a success for that stay (R4, R18).
  pure def queuedAt(f: Facts, h: int): bool = openAt(f, h).exists(m => f.prs.get(m).queued)
  // A head the cap judges, given the head verdicts v of every other rule: no request at it is queued, and every other
  // rule frees each subject at it. Each subject at it takes a place, since the head's one check frees them all.
  pure def capCandidate(f: Facts, v: int -> HeadVerdict, h: int): bool = and {
    not(queuedAt(f, h)), subjectsAt(f, h).size() > 0, subjectsAt(f, h).forall(n => v.get(h).members.get(n).kind == "free"),
  }
  // A head whose places go first: a ready request is at it.
  pure def capReadyAt(f: Facts, h: int): bool = subjectsAt(f, h).exists(n => ready(f.prs.get(n)))
  // The effective ranks head h takes places at: the run ranks of its ready requests (R6 judges a shared head at its
  // top ready request, R7 a run at its highest ready layer), or, with none ready, each request's effective ranks.
  pure def capRanksAt(f: Facts, cx: Ctx, h: int): Set[DeliveryRank] =
    if (capReadyAt(f, h)) maximalRanks(f.rankOrder, subjectsAt(f, h).filter(n => ready(f.prs.get(n))).map(n => runRanksIn(f, cx, n)).flatten())
    else maximalRanks(f.rankOrder, subjectsAt(f, h).map(n => cx.er.get(n)).flatten())
  // The rank facts the cap could not read at head h: the rank or the issue link of a source of its effective ranks, as
  // the code sets aside a candidate with a source whose Rank is not Known (queuecap.go, admit). An unread order
  // completion is not among them: the order part of a head judges it before the cap (withOrder), and the rank it leaves
  // unread, lent to a predecessor, ranks that head below no other (ranksAbove reads only ranks that were read).
  pure def capUnreadAt(f: Facts, cx: Ctx, h: int): Set[str] = unreadRanks(capRanksAt(f, cx, h)).exclude(Set("order"))
  // The layers below the requests at h that their runs land, at another head and not queued: GitHub queues a layer
  // with every layer below it, so the places a head takes are its run's.
  pure def capBelow(f: Facts, cx: Ctx, h: int): Set[int] =
    subjectsAt(f, h).map(n => layersOf(cx.cs.get(n).layers)).flatten()
      .filter(x => f.prs.get(x).head != h and not(f.prs.get(x).queued))
  // The lowest-numbered subject at h, which orders heads of one rank, as the code orders them when no time of
  // readiness is recorded (queuecap.go, readyBefore).
  pure def headNumber(f: Facts, h: int): int = subjectsAt(f, h).fold(100, (m, n) => if (n < m) n else m)
  // Head a takes its places before head b at the ranks given: a's ranks are above b's. capLowestFirst, a planted
  // fault, gives places to the lowest ranks first.
  pure def capBefore(order: str, ranks: int -> Set[DeliveryRank], faults: Faults, a: int, b: int): bool =
    if (faults.capLowestFirst) ranksAbove(order, ranks.get(b), ranks.get(a)) else ranksAbove(order, ranks.get(a), ranks.get(b))
  // The places the heads hs take: one for each subject at them.
  pure def capPlaces(f: Facts, hs: Set[int]): int = hs.map(x => subjectsAt(f, x)).flatten().size()
  // The order the cap gives the heads hs places: ready heads first; among them, each head before every head whose
  // ranks its own are above; among the heads none is above, the lowest number first.
  pure def capOrder(f: Facts, hs: Set[int], ranks: int -> Set[DeliveryRank], faults: Faults): List[int] =
    hs.fold({ left: hs, order: List() }, (acc, _) => {
      val readyLeft = acc.left.filter(h => capReadyAt(f, h))
      val pool = if (readyLeft.size() > 0) readyLeft else acc.left
      val firsts = pool.filter(h => not(pool.exists(o => capBefore(f.rankOrder, ranks, faults, o, h))))
      val pick = firsts.fold(0, (best, h) => if (best == 0 or headNumber(f, h) < headNumber(f, best)) h else best)
      { left: acc.left.exclude(Set(pick)), order: acc.order.append(pick) }
    }).order
  // The candidates among cands that wait for a layer below them: a layer at a head that is neither a candidate, nor
  // one whose check a queued request keeps a success, nor free of such a wait itself. A fixed point over the heads.
  pure def capBlocked(f: Facts, cands: Set[int], below: int -> Set[int]): Set[int] =
    HEADS.fold(Set(), (b, _) => cands.filter(h => below.get(h).exists(x => {
      val hx = f.prs.get(x).head
      not(queuedAt(f, hx)) and (not(cands.contains(hx)) or b.contains(hx))
    })))
  // The lowest-numbered layer below head h that keeps it waiting.
  pure def capLowerLayer(f: Facts, cands: Set[int], blocked: Set[int], below: Set[int]): int =
    below.filter(x => {
      val hx = f.prs.get(x).head
      not(queuedAt(f, hx)) and (not(cands.contains(hx)) or blocked.contains(hx))
    }).fold(100, (m, x) => if (x < m) x else m)
  // The cap's part of one pass over the head verdicts v of every other rule (R26). Every request at a queued head that
  // is not itself queued takes a place first, since that head's check stays a success. With a place for every request
  // the cap judges, every head that waits for no layer is freed and no rank is compared. Otherwise a head with a rank
  // source not read (capUnreadAt) is Not judged, naming it, and takes no place; the others take places in capOrder,
  // each for the requests of its run not yet freed, until one finds too few: it and every head after it wait for the
  // cap, naming the queue's length, its cap and how many wait above it. A run that takes more places than the cap
  // takes them when it is first and the queue is empty. A head freed with an earlier run takes no place again.
  pure def capIn(f: Facts, cx: Ctx, v: int -> HeadVerdict, faults: Faults): int -> HeadVerdict = {
    val qlen = queueLength(f)
    val taken = HEADS.filter(h => queuedAt(f, h)).map(h => subjectsAt(f, h).filter(n => not(f.prs.get(n).queued))).flatten().size()
    val free0 = f.queueCap - qlen - taken
    val cands = HEADS.filter(h => capCandidate(f, v, h))
    val below = cands.mapBy(h => capBelow(f, cx, h))
    val needs = cands.mapBy(h => Set(h).union(below.get(h).map(x => f.prs.get(x).head).filter(x => not(queuedAt(f, x)))))
    // The same closure rounds, with every next set drawn from the existing head carrier.
    val runOf = cands.mapBy(h => HEADS.fold(needs.get(h), (acc, _) =>
      HEADS.filter(y => acc.contains(y) or cands.exists(x => acc.contains(x) and needs.get(x).contains(y)))))
    val blockedAll = capBlocked(f, cands, below)
    val roomy = capPlaces(f, cands.exclude(blockedAll)) <= free0
    val unreadHeads = if (roomy) Set() else cands.filter(h => capUnreadAt(f, cx, h) != Set())
    val ranked = cands.exclude(unreadHeads)
    val blocked = if (roomy) blockedAll else capBlocked(f, ranked, below)
    val ranks = ranked.mapBy(h => capRanksAt(f, cx, h))
    val walk = if (roomy) { free: free0, stopped: false, settled: ranked.exclude(blocked), above: 0, waits: Map() }
      else capOrder(f, ranked.exclude(blocked), ranks, faults).foldl(
        { free: free0, stopped: false, settled: Set(), above: 0, waits: Map() }, (acc, h) =>
          if (acc.settled.contains(h)) acc
          else {
            val runHeads = runOf.get(h).exclude(acc.settled)
            val n = capPlaces(f, runHeads)
            if (not(acc.stopped) and (n <= acc.free or acc.free == f.queueCap))
              { ...acc, free: acc.free - n, settled: acc.settled.union(runHeads) }
            else { ...acc, stopped: true, waits: acc.waits.put(h, { length: qlen, cap: f.queueCap, above: acc.above }),
              above: acc.above + subjectsAt(f, h).size() }
          })
    v.keys().mapBy(h =>
      if (not(cands.contains(h)) or walk.settled.contains(h)) v.get(h)
      else {
        val members = v.get(h).members
        { passes: false, members: members.keys().mapBy(n =>
          if (blocked.contains(h)) { ...members.get(n), kind: "waits-for-layer", lowerLayer: capLowerLayer(f, ranked, blocked, below.get(h)) }
          else if (unreadHeads.contains(h)) { ...members.get(n), kind: "not-judged", unread: capUnreadAt(f, cx, h) }
          else { ...members.get(n), kind: "waits-for-cap", wait: walk.waits.get(h) }) }
      })
  }
  // Every head's verdict in one pass: each head by every other rule, then the cap where the repository has one, and
  // only while the repository as a whole can be judged (R8). noCap, a planted fault, never applies the cap.
  pure def verdictsIn(f: Facts, cx: Ctx, faults: Faults): int -> HeadVerdict = {
    val heads = HEADS.mapBy(h => evaluateHeadIn(f, cx, h, faults))
    if (f.queueCap == 0 or faults.noCap or wholeRepoKind(f, faults) != "") heads else capIn(f, cx, heads, faults)
  }
  pure def verdictsOf(f: Facts): int -> HeadVerdict = verdictsIn(f, ctxOf(f), SOUND)
  // Whether the verdicts of facts f change when two projects' issues of one priority rank equal (PER_PROJECT, the
  // window's code's order until INFRA-6648's change to CompareRank): tiesChangeVerdictsTest pins which facts do. The Go
  // replays read the verdicts themselves (perProjectAt), not this answer.
  pure def tiesChangeVerdicts(f: Facts): bool = {
    val ties = verdictsOf({ ...f, rankOrder: PER_PROJECT })
    val v = verdictsOf(f)
    HEADS.exists(h => subjectsAt(f, h).size() > 0 and v.get(h) != ties.get(h))
  }
  pure def evaluateHeadWith(f: Facts, h: int, faults: Faults): HeadVerdict = verdictsIn(f, ctxWith(f, faults), faults).get(h)
  pure def evaluateHead(f: Facts, h: int): HeadVerdict = evaluateHeadWith(f, h, SOUND)
  // A post for a head with no subject is never read (every reader asks `present` first), so it is kept in one
  // canonical form: otherwise each pass would leave a different copy of the facts there and multiply the states.
  pure val absentVerdict: HeadVerdict = { members: Map(), passes: true }
  pure def postAt(f: Facts, h: int, v: HeadVerdict): Posted =
    if (subjectsAt(f, h).size() > 0) { present: true, head: h, facts: f, verdict: v }
    else { present: false, head: h, facts: initialFacts, verdict: absentVerdict }
  pure def postAll(f: Facts): int -> Posted = {
    val v = verdictsOf(f)
    HEADS.mapBy(h => postAt(f, h, v.get(h)))
  }
  pure val emptyExit: Exit = { members: Set(), cause: "none", actor: "none" }
  pure def heldMembers(posted: int -> Posted): Set[int] = PRS.filter(n => HEADS.exists(h => {
    val v = posted.get(h)
    and { v.present, v.verdict.members.keys().contains(n), v.verdict.members.get(n).kind == "held" }
  }))

  // Each event's write to one pull request, applied to GitHub's facts and, when delivered, to Dispatch's.
  // An event clears the unread entry for the fact it carries (plan-window:113).
  pure def approved(p: PullRequest, commit: int): PullRequest = { ...p, approvals: p.approvals.union(Set(commit)), unread: p.unread.exclude(Set("reviews")) }
  pure def dismissed(p: PullRequest): PullRequest = { ...p, approvals: Set(), carriedFrom: Set(), resolvedFrom: Set(), unread: p.unread.exclude(Set("reviews")) }
  pure def settled(p: PullRequest, failed: bool, sha: int): PullRequest = {
    ...p, failedChecks: if (failed) Set("ci-ok") else Set(), checksHead: sha, unread: p.unread.exclude(Set("checks")),
  }
  pure def reranked(p: PullRequest, priority: int, board: str): PullRequest = { ...p, rank: { ...p.rank, known: true, priority: priority, boardRank: board } }
  pure def relinked(p: PullRequest, hasIssue: bool, project: str): PullRequest = { ...p, rank: if (hasIssue) rank(1, project, "U") else noIssue }
  pure def dequeued(prs: int -> PullRequest, removed: Set[int]): int -> PullRequest = prs.keys().mapBy(n => {
    val p = prs.get(n)
    { ...p, queued: if (removed.contains(n)) false else p.queued }
  })
  // A failed read is Dispatch's own write, so no transport loses it: Dispatch's facts and the inputs change together.
  // A refused stack read leaves the membership unread (plan-window:307), here the stack fact itself.
  pure def unreadIn(f: Facts, n: int, kind: str, pair: (int, int)): Facts =
    if (kind == "rank" or kind == "issue") { ...f, prs: f.prs.setBy(n, p => { ...p, rank: { ...p.rank, known: false, unread: kind } }) }
    else if (kind == "conflict") { ...f, unreadConflicts: f.unreadConflicts.union(Set(pair)) }
    else if (kind == "stack") { ...f, prs: f.prs.setBy(n, p => { ...p, stackKnown: false }) }
    else { ...f, prs: f.prs.setBy(n, p => { ...p, unread: p.unread.union(Set(kind)) }) }

  // The window's inputs become f. Dispatch records r and its trigger wakes the evaluator (plan-window:113),
  // unless the event is lost: then nothing is recorded or woken. A later event of another kind carries no lost
  // fact. An authoritative whole-queue read carries membership only; the reconcile reads every GitHub fact.
  pure def record(s: State, f: Facts, r: Facts, delivered: bool): State = {
    ...s, facts: f, recorded: if (delivered) r else s.recorded,
    pending: if (delivered) PRS else s.pending,
    counts: if (delivered) s.counts else s.counts.setBy("lost", n => n + 1),
  }
  // A successful read triggered by a queue move replaces every membership bit, not just the moved request's.
  // It carries no review, head, check, rank, stack, order or completion fact missing from Dispatch's records.
  pure def readQueueMembership(f: Facts, r: Facts): Facts = { ...r, prs: r.prs.keys().mapBy(n =>
    { ...r.prs.get(n), queued: f.prs.get(n).queued }) }
  pure def touched(s: State, event: str): State = {
    ...s, counts: s.counts.setBy(event, n => n + 1), lastExit: emptyExit,
  }
  // GitHub's queue loses the queued members of removed, and the inputs with it; the caller's event records it.
  pure def dropQueued(s: State, removed: Set[int], cause: str, actor: str): State = {
    val actual = removed.intersect(PRS.filter(n => s.queue.indices().exists(i => s.queue.nth(i) == n)))
    { ...s,
      facts: { ...s.facts, prs: dequeued(s.facts.prs, actual) },
      queue: s.queue.select(n => not(actual.contains(n))), groups: if (actual.size() > 0) List() else s.groups,
      lastExit: { members: actual, cause: cause, actor: actor },
    }
  }
  // A pull request that leaves the queue other than by landing takes every layer above it out, since
  // the stack above it can no longer merge (docs.github.com/en/pull-requests/reference/stacked-pull-requests,
  // "Merging through a merge queue").
  pure def withLayersAbove(f: Facts, removed: Set[int]): Set[int] =
    PRS.filter(n => chainOf(f, n).reach.intersect(removed).size() > 0)
  def budget(event: str): bool = state.counts.get(event) < 1
  def lossAllowed(delivered: bool): bool = delivered or state.counts.get("lost") < 1
  // The state before any step: posts computed from f, Dispatch's records equal to f, and an evaluation pending.
  pure def startState(f: Facts, queue: List[int]): State = {
    facts: f, recorded: f, posted: postAll(f), queue: queue, groups: List(),
    pending: PRS, ownPush: Set(), counts: EVENTS.mapBy(_ => 0),
    entered: false, wasHeld: Set(), freed: false, landed: Set(), stackLanded: false,
    badEntry: false, badOrderEntry: false, raceEntry: false, badWindowExit: false, lastExit: emptyExit, tailPending: false,
  }
  // The model's start under the default rank setting, PRIORITY_FIRST.
  action init = all { state' = startState(initialFacts, List()) }
  // The model's start under either rank setting of R19, which the environment fixes here and no event changes.
  action settingsInit = { nondet order = RANK_ORDERS.oneOf() state' = startState({ ...initialFacts, rankOrder: order }, List()) }
  action inspect(condition: bool): bool = all { assert(condition), state' = state }

  // A `pr.<n>.review` envelope (plan-window:282) carries the review at GitHub's head.
  action approve(n: int, delivered: bool): bool = all {
    budget("approve"), lossAllowed(delivered), state.facts.prs.get(n).status == "open",
    val commit = state.facts.prs.get(n).head
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => approved(p, commit)) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => approved(p, commit)) }
    state' = record(touched(state, "approve"), f, r, delivered),
  }
  action dismiss(n: int, delivered: bool): bool = all {
    budget("dismiss"), lossAllowed(delivered), state.facts.prs.get(n).approvals.size() > 0,
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => dismissed(p)) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => dismissed(p)) }
    state' = record(touched(state, "dismiss"), f, r, delivered),
  }
  // A `pr.<n>.checks` settlement at GitHub's head (plan-window:283).
  action checks(n: int, failed: bool, delivered: bool): bool = all {
    budget("checks"), lossAllowed(delivered),
    val sha = state.facts.prs.get(n).head
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => settled(p, failed, sha)) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => settled(p, failed, sha)) }
    state' = record(touched(state, "checks"), f, r, delivered),
  }
  // GitHub's base-conflict fact belongs to a head, so every alias at that head gets the same answer.
  // A delivered observation updates only rows still recorded at that head, not a head lost with a push.
  pure def baseConflictAt(f: Facts, h: int): bool = PRS.exists(n => f.prs.get(n).head == h and f.prs.get(n).baseConflict)
  pure def withBaseConflict(f: Facts, h: int, conflicted: bool): Facts = {
    ...f, prs: f.prs.keys().mapBy(n => {
      val p = f.prs.get(n)
      if (p.head == h) { ...p, baseConflict: conflicted } else p
    }),
  }
  action changeBaseConflict(n: int, conflicted: bool, delivered: bool): bool = all {
    state.counts.get("base-conflict") < BASE_CONFLICT_CHANGES, lossAllowed(delivered),
    state.facts.prs.get(n).status == "open", state.facts.prs.get(n).baseConflict != conflicted,
    val h = state.facts.prs.get(n).head
    val f = withBaseConflict(state.facts, h, conflicted)
    val r = withBaseConflict(state.recorded, h, conflicted)
    state' = record(touched(state, "base-conflict"), f, r, delivered),
  }
  // On GitHub the new head's checks run and none has failed. The `synchronize` envelope writes the head and
  // takes the request out of the queue (plan-window:285); its checks wait for a settlement or the reconcile.
  // resolved records whether this forward merge of the base resolved a conflict. A clean merge
  // preserves earlier resolution barriers; a rewrite carries no approval ancestry.
  action push(n: int, forward: bool, resolved: bool, h: int, delivered: bool): bool = all {
    budget("push"), lossAllowed(delivered), state.facts.prs.get(n).status == "open", h != state.facts.prs.get(n).head,
    forward or not(resolved),
    nondet edges = CATALOG.oneOf()
    val s = dropQueued(state, withLayersAbove(state.facts, Set(n)), "head-pushed", "github")
    val conflicts = if (PRS.exists(q => s.facts.prs.get(q).head == h)) s.facts.conflicts
      else s.facts.conflicts.filter(pair => pair._1 != h and pair._2 != h)
        .union(edges.filter(pair => pair._1 == h or pair._2 == h))
    val old = s.facts.prs.get(n)
    val carried = if (forward) old.carriedFrom.union(Set(old.head)) else Set()
    val stopped = if (forward) (if (resolved) old.resolvedFrom.union(carried) else old.resolvedFrom) else Set()
    val f = { ...s.facts, conflicts: conflicts, prs: s.facts.prs.setBy(n, p => {
      ...p, head: h, factsHead: h, checksHead: h, failedChecks: Set(), carriedFrom: carried, resolvedFrom: stopped,
      baseConflict: baseConflictAt(s.facts, h),
    }) }
    // The worker answers for commits: at the base Dispatch holds, its answers follow GitHub's when that base is GitHub's.
    val answers = if (state.recorded.base == state.facts.base) conflicts else state.recorded.conflicts
    val answered = { ...state.recorded, conflicts: answers }
    val r = { ...answered, prs: answered.prs.setBy(n, p => {
      ...p, head: h, factsHead: h, queued: false, carriedFrom: carried, resolvedFrom: stopped,
      baseConflict: baseConflictAt(answered, h),
    }) }
    state' = { ...record({ ...touched(s, "push"), recorded: answered }, f, r, delivered),
      ownPush: if (delivered) Set(n) else state.ownPush, lastExit: s.lastExit },
  }
  // Rank and issue link are Dispatch's own records: api.EventsChannel wakes the evaluator (plan-window:44).
  action changeRank(n: int, priority: int, board: str): bool = all {
    budget("rank"),
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => reranked(p, priority, board)) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => reranked(p, priority, board)) }
    state' = record(touched(state, "rank"), f, r, true),
  }
  action changeIssue(n: int, hasIssue: bool, project: str): bool = all {
    budget("issue"),
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => relinked(p, hasIssue, project)) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => relinked(p, hasIssue, project)) }
    state' = record(touched(state, "issue"), f, r, true),
  }
  action closePR(n: int, delivered: bool): bool = all {
    budget("close"), lossAllowed(delivered), state.facts.prs.get(n).status == "open",
    val s = dropQueued(state, withLayersAbove(state.facts, Set(n)), "closed", "github")
    val f = { ...s.facts, prs: s.facts.prs.setBy(n, p => { ...p, status: "closed" }) }
    val r = { ...state.recorded, prs: dequeued(state.recorded.prs, s.lastExit.members).setBy(n, p => { ...p, status: "closed", queued: false }) }
    state' = { ...record(touched(s, "close"), f, r, delivered), lastExit: s.lastExit },
  }
  action reopen(n: int, delivered: bool): bool = all {
    budget("reopen"), lossAllowed(delivered), state.facts.prs.get(n).status == "closed",
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => { ...p, status: "open" }) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => { ...p, status: "open" }) }
    state' = record(touched(state, "reopen"), f, r, delivered),
  }
  // A failed read of n's rank or issue link, of its reviews or checks, or of the conflict answer for the pair
  // the evaluator asks about n and q: the heads Dispatch holds for them.
  action failedRead(n: int, kind: str, q: int): bool = all {
    budget("unread"),
    kind != "conflict" or state.recorded.prs.get(n).head != state.recorded.prs.get(q).head,
    val pair = (state.recorded.prs.get(n).head, state.recorded.prs.get(q).head)
    state' = record(touched(state, "unread"), unreadIn(state.facts, n, kind, pair), unreadIn(state.recorded, n, kind, pair), true),
  }
  // A push to the default branch writes base_sha (plan-window:287), and the worker answers at that base.
  action mainMoves(delivered: bool): bool = all {
    budget("main"), lossAllowed(delivered),
    nondet edges = CATALOG.oneOf()
    val f = { ...state.facts, base: state.facts.base + 1, conflicts: edges }
    val r = { ...state.recorded, base: f.base, conflicts: edges }
    state' = record(touched(state, "main"), f, r, delivered),
  }
  // A change of a base branch or of a stack: GitHub's `pr edited` and the `stack` object every
  // `pr` envelope of a stacked pull request carries (plan-window:285-286). A queued pull request
  // keeps its base here (README, "Stacks").
  action restack(n: int, base: str, stack: int, delivered: bool): bool = all {
    budget("stack"), lossAllowed(delivered),
    state.facts.prs.get(n).status == "open", not(state.facts.prs.get(n).queued),
    base != state.facts.prs.get(n).baseRef or stack != state.facts.prs.get(n).stack,
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => { ...p, baseRef: base, stack: stack, stackKnown: true }) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => { ...p, baseRef: base, stack: stack, stackKnown: true }) }
    state' = record(touched(state, "stack"), f, r, delivered),
  }
  // Every edge that the explicit orders e imply, the transitive ones included.
  pure def orderClosure(e: Set[(str, str)]): Set[(str, str)] = ORDER_ISSUES.fold(e, (acc, _) =>
    acc.union(tuples(acc, e).filter(t => t._1._2 == t._2._1).map(t => (t._1._1, t._2._2))))
  // Dispatch records that issue d merges after issue x (`merge_after`, the merge-order spec, R1). It is
  // Dispatch's own record, so no transport loses it, and its event wakes the evaluator. Dispatch's storage
  // refuses an order on the issue itself and one that closes a cycle (the merge-order plan, "Lifecycle cycles and
  // folds").
  action addOrder(d: str, x: str): bool = all {
    budget("order"), d != x, not(state.facts.mergeAfter.contains((d, x))),
    not(orderClosure(state.facts.mergeAfter).contains((x, d))),
    val f = { ...state.facts, mergeAfter: state.facts.mergeAfter.union(Set((d, x))) }
    val r = { ...state.recorded, mergeAfter: state.recorded.mergeAfter.union(Set((d, x))) }
    state' = record(touched(state, "order"), f, r, true),
  }
  // Dispatch's attribution records that issue k completed its merge work (contract, "Completion source"). The
  // environment chooses when: a landing, a close or a lost readiness completes nothing by itself, and an issue may
  // complete while a pull request of it is still open.
  action completeIssue(k: str): bool = all {
    budget("complete"), not(state.facts.complete.contains(k)),
    val f = { ...state.facts, complete: state.facts.complete.union(Set(k)) }
    val r = { ...state.recorded, complete: state.recorded.complete.union(Set(k)) }
    state' = record(touched(state, "complete"), f, r, true),
  }
  // A failed read of the order relations (`LoadMergeOrderInputs` returns an error, never a partial result), or of
  // issue k's completion. Each is the behavior's one failed read, and the reconcile reads it again.
  action failedOrdersRead: bool = all {
    budget("unread"),
    state' = record(touched(state, "unread"), { ...state.facts, ordersKnown: false }, { ...state.recorded, ordersKnown: false }, true),
  }
  action failedCompletionRead(k: str): bool = all {
    budget("unread"),
    val f = { ...state.facts, completionUnread: state.facts.completionUnread.union(Set(k)) }
    val r = { ...state.recorded, completionUnread: state.recorded.completionUnread.union(Set(k)) }
    state' = record(touched(state, "unread"), f, r, true),
  }
  // R26: a repository named to the window gets a queue cap, a setting changed without a code change. It is Dispatch's
  // own record, so no transport loses it, and it wakes the evaluator. The model sets a cap once, on a repository with
  // none; a change or a removal of a cap is a gap (README, "The queue cap and the read gap"). The cap first applies
  // now, so the one tail removal may run until an entry, a give-way or the removal itself (tailPending); during a
  // give-way the cap does not apply, and when the reads come back the window removes no queued entry (R8).
  action configureCap(c: int): bool = all {
    budget("cap"), state.facts.queueCap == 0, CAPS.contains(c),
    state' = { ...record(touched(state, "cap"), { ...state.facts, queueCap: c }, { ...state.recorded, queueCap: c }, true),
      tailPending: not(givesWay(state.facts)) },
  }
  // R8: a read gap passes with no complete read of the repository's queue and approvals. Dispatch's own clock ages its
  // records and GitHub's facts alike, and its periodic pass wakes the evaluator. A behavior passes at most READ_GAP + 1
  // gaps, enough to pass the bound once; the reconcile's complete read renews the age. A gap past the bound gives way,
  // which ends the time the one tail removal may run.
  action readGap: bool = all {
    state.counts.get("gap") <= READ_GAP, state.facts.readAge <= READ_GAP,
    val f = { ...state.facts, readAge: state.facts.readAge + 1 }
    val r = { ...state.recorded, readAge: state.recorded.readAge + 1 }
    state' = { ...record(touched(state, "gap"), f, r, true), tailPending: state.tailPending and not(givesWay(f)) },
  }
  // The facts an evaluation of state s judges and posts: Dispatch's records. A pass asks every needed conflict
  // question again (plan-window:409): an answer that failed in the last pass is read again now; one that failed since
  // that pass is this pass's failure, and asked again next.
  pure def evaluationFacts(s: State): Facts = {
    val asked = HEADS.map(h => s.posted.get(h).facts.unreadConflicts).flatten()
    { ...s.recorded, unreadConflicts: s.recorded.unreadConflicts.exclude(asked) }
  }
  // The Go replays' rank control (Verification v28, c-conformance and c-sequence): the verdict the model's own rule gives
  // on facts f under PER_PROJECT, the window's code's rank until INFRA-6648's change to CompareRank, at each head a subject
  // of f is at. A replay counts a difference between the code and a post on f as a known failure of the rank only where
  // the code gives this verdict there; any other difference fails it. The replays' modules record it beside the model's
  // state (packages/envoy/internal/dispatch/mergewindow/testdata). No property, action or start reads it.
  pure def perProjectAt(f: Facts): PerProject = {
    val v = verdictsOf({ ...f, rankOrder: PER_PROJECT })
    { present: true, facts: f, verdicts: HEADS.filter(h => subjectsAt(f, h).size() > 0).mapBy(h => v.get(h)) }
  }
  // The rank control of the facts an evaluation of state s posts (evaluationFacts), or none where s owes no evaluation:
  // a state's posts are the last evaluation's, so a replay keeps their control until the posts change.
  pure def perProjectOf(s: State): PerProject =
    if (s.pending.size() > 0) perProjectAt(evaluationFacts(s))
    else { present: false, facts: initialFacts, verdicts: Map() }

  // Only this call site is changed by planted faults. The properties never read its altered input.
  action evaluate = evaluateWith(SOUND)
  action evaluateWith(faults: Faults): bool = all {
    state.pending.size() > 0, not(faults.ownPushOnly) or state.ownPush.size() > 0,
    val f = evaluationFacts(state)
    val input = { ...f,
      prs: PRS.mapBy(n => {
        val p = f.prs.get(n)
        { ...p,
          failedChecks: if (faults.approvalOnly) Set() else p.failedChecks,
          rank: if (faults.unreadAsNone and p.rank.unread == "issue") noIssue else p.rank,
          baseConflict: p.baseConflict and not(faults.baseConflictReady),
          resolvedFrom: if (faults.carryAcrossResolution) Set() else p.resolvedFrom,
          // topLayerOnly reads every base as the trunk, so every landing run is the subject alone;
          // noStacks reads no stack at all, so the layers of one stack count against each other.
          baseRef: if (faults.topLayerOnly or faults.noStacks) TRUNK else p.baseRef,
          stack: if (faults.noStacks) 0 else p.stack,
        }
      }),
      conflicts: if (faults.ignoreConflicts) tuples(HEADS, HEADS) else f.conflicts,
      // noOrderRelease reads no predecessor's merge as completed, so a hold the completion should release stays,
      // and the rank it lends stays with it.
      complete: if (faults.noOrderRelease) Set() else f.complete,
    }
    val cx = ctxWith(input, faults)
    val verdicts = verdictsIn(input, cx, faults)
    val posted = HEADS.mapBy(h =>
      if (not(faults.ownPushOnly) or state.ownPush.exists(n => f.prs.get(n).head == h)) postAt(f, h, verdicts.get(h))
      else state.posted.get(h))
    val held = heldMembers(posted)
    val freed = state.freed or state.wasHeld.exclude(held).size() > 0
    val s = if (faults.dequeue) dropQueued(state, PRS, "window", "window") else { ...state, lastExit: emptyExit }
    state' = {
      ...s, posted: posted,
      facts: { ...s.facts, unreadConflicts: f.unreadConflicts },
      recorded: { ...f, prs: dequeued(f.prs, s.lastExit.members) },
      pending: if (f.unreadConflicts.size() > 0) PRS else Set(), ownPush: Set(),
      // Once a held member is freed, the witness someFreed holds for good and the held members are no longer
      // needed, so they are dropped: a behavior's past holds no longer tell apart states that are otherwise equal.
      wasHeld: if (freed) Set() else state.wasHeld.union(held), freed: freed,
      badWindowExit: state.badWindowExit or not(windowExitAllowed(state, s, false)),
    },
  }
  // The window reconcile (plan-window:300-307) and the delivery reconcile's head pass (delivery/reconcile.go,
  // reconcilePullRequestHeads) read GitHub every 5 minutes, and Dispatch's own records with them. A read records
  // GitHub's facts and clears the unread entries it covers; a read that fails is failedRead, failedOrdersRead or
  // failedCompletionRead. A complete read renews the repository's read age (R8), which no partial read renews.
  pure def readGitHub(f: Facts): Facts = { ...f, ordersKnown: true, completionUnread: Set(), readAge: 0, everRead: true,
    prs: f.prs.keys().mapBy(n => {
      val p = f.prs.get(n)
      { ...p, unread: Set(), stackKnown: true, rank: { ...p.rank, known: true, unread: "" } }
    }) }
  action reconcile: bool = all {
    state.recorded != state.facts or readGitHub(state.facts) != state.facts,
    val f = readGitHub(state.facts)
    state' = { ...state, facts: f, recorded: f, pending: PRS, lastExit: emptyExit },
  }
  def stale: bool = HEADS.exists(h => state.posted.get(h).present and state.posted.get(h).facts != state.facts)
  pure def current(s: State, h: int): bool = s.posted.get(h).present and s.posted.get(h).facts == s.facts
  // The layers of n's run meet the stack base's rules, the window's own check apart: GitHub merges
  // a layer only when it and every layer below it are open, not drafts, approved or queued, with
  // no failed required check, on a chain that is linear
  // (docs.github.com/en/pull-requests/reference/stacked-pull-requests, "Merge requirements", read
  // 2026-11-30). REQUIRED never holds the window's own check (plan-window Decision 5), so a hold
  // of the window cannot make this false.
  pure def layerMergeable(f: Facts, x: int): bool = {
    val p = f.prs.get(x)
    and { p.status == "open", not(p.draft), p.queued or p.approvals.size() > 0,
      p.failedChecks.intersect(REQUIRED).size() == 0 }
  }
  pure def runMergeable(f: Facts, n: int): bool = {
    val chain = chainOf(f, n)
    and { trunkKnown(f.prs.get(n)), not(chain.broken), layersOf(chain.layers).forall(x => layerMergeable(f, x)) }
  }
  // GitHub admits n to the queue: a subject that is not queued, with no failed required check,
  // whose run it would merge, and whose every layer's head carries a passing check, the window's
  // among them once that check is required (plan-window Decision 15). Other GitHub requirements
  // are assumed satisfied at that entry.
  def admissible(n: int): bool = {
    val p = state.facts.prs.get(n)
    and { subject(p), not(p.queued), p.failedChecks.intersect(REQUIRED).size() == 0,
      runMergeable(state.facts, n),
      layersOf(chainOf(state.facts, n).layers).forall(x => {
        val h = state.facts.prs.get(x).head
        state.posted.get(h).present and state.posted.get(h).verdict.passes }) }
  }
  def eligible(n: int): bool = admissible(n) and ready(state.facts.prs.get(n))
  // Entry at head h breaks the explicit order (R16): h's post is current, no request at h is queued, so the order
  // is enforceable there (R18), a predecessor of h's check, as the facts are, has not completed its merge, and the
  // window does not give way (R8: during a give-way no hold applies, the order's included).
  pure def orderEntryUnsafe(s: State, cs: int -> Chain, h: int): bool = and {
    current(s, h), not(givesWay(s.facts)), not(openAt(s.facts, h).exists(m => s.facts.prs.get(m).queued)),
    unitOrders(s.facts, cs, h).exists(k => not(s.facts.complete.contains(k))),
  }
  // GitHub adds every layer of the run to the queue in order ("Merging through a merge queue").
  // A delivered `enqueued` envelope wakes a successful whole-queue read. Admission and race classification
  // use the pre-entry snapshot, before that read; it cannot undo a race GitHub already admitted.
  action enter(n: int, delivered: bool): bool = all {
    admissible(n), lossAllowed(delivered),
    val cx = ctxOf(state.facts)
    val chain = cx.cs.get(n)
    val layers = layersOf(chain.layers)
    val entering = layers.filter(x => not(state.facts.prs.get(x).queued))
    val verdicts = verdictsIn(state.facts, cx, SOUND)
    val truth = layers.forall(x => verdicts.get(state.facts.prs.get(x).head).passes)
    val f = { ...state.facts, prs: state.facts.prs.keys().mapBy(m =>
      { ...state.facts.prs.get(m), queued: state.facts.prs.get(m).queued or entering.contains(m) }) }
    val r = readQueueMembership(f, state.recorded)
    state' = {
      ...record(state, f, r, delivered),
      queue: state.queue.concat(chain.layers.select(x => entering.contains(x))), entered: true, lastExit: emptyExit,
      // An entry ends the time the one tail removal may run: entries made under the cap never leave by it (R26).
      tailPending: false,
      badEntry: state.badEntry or layers.exists(x => {
        val h = state.facts.prs.get(x).head
        current(state, h) and not(verdicts.get(h).passes) }),
      badOrderEntry: state.badOrderEntry or entering.exists(x => orderEntryUnsafe(state, cx.cs, state.facts.prs.get(x).head)),
      raceEntry: state.raceEntry or not(truth),
    },
  }
  // A merger's entry of request n, whose `enqueued` event is delivered or lost. Each request has its own fair entry.
  action enterN(n: int): bool = { nondet delivered = Set(true, false).oneOf() enter(n, delivered) }
  action enterAny = { nondet n = PRS.oneOf() enterN(n) }
  // Groups are consecutive prefixes, each extending the queued changes already under it.
  action build: bool = all {
    state.queue.length() > 0, state.groups.length() < BUILD_LIMIT,
    state.groups.length() < state.queue.length(),
    val prefixSize = state.groups.length() + 1
    state' = { ...state, groups: state.groups.append({ members: state.queue.slice(0, prefixSize), result: "building" }), lastExit: emptyExit },
  }
  // A group result writes merge_window_merge_groups, whose trigger wakes the evaluator (plan-window:113).
  action groupResult(index: int, result: str): bool = {
    val event = if (result == "failed") "group-failed" else "group-timed-out"
    all {
      result == "passed" or budget(event), state.groups.indices().contains(index), state.groups.nth(index).result == "building",
      val s = if (result == "passed") { ...state, lastExit: emptyExit } else touched(state, event)
      state' = { ...s, pending: PRS, groups: state.groups.replaceAt(index, { ...state.groups.nth(index), result: result }) },
    }
  }
  action resolveGroup = {
    nondet index = state.groups.indices().oneOf()
    any { groupResult(index, "passed"), groupResult(index, "failed"), groupResult(index, "timed-out") }
  }
  // The requests among the first k of the queue.
  pure def front(queue: List[int], k: int): Set[int] = {
    val firsts = queue.slice(0, if (queue.length() < k) queue.length() else k)
    PRS.filter(n => firsts.indices().exists(i => firsts.nth(i) == n))
  }
  // GitHub lands the requests of group, each landed request's close and the push to the default branch being
  // its events; the worker answers at the new base with edges. A layer that lands rebases the layer above it
  // onto the trunk, which keeps that layer's approval, since its diff did not change
  // (docs.github.com/en/pull-requests/reference/stacked-pull-requests, "Rebasing"); the model keeps its head.
  pure def landing(s: State, group: Set[int], edges: Set[(int, int)], delivered: bool): State = {
    val d = dropQueued(s, group, "landed", "github")
    val landedRefs = group.map(n => s.facts.prs.get(n).headRef)
    val f = { ...d.facts, base: d.facts.base + 1, conflicts: edges, prs: d.facts.prs.keys().mapBy(n => {
      val p = d.facts.prs.get(n)
      if (group.contains(n)) { ...p, status: "landed" }
      else if (landedRefs.contains(p.baseRef)) { ...p, baseRef: TRUNK }
      else p
    }) }
    val r = { ...s.recorded, base: f.base, conflicts: edges, prs: s.recorded.prs.keys().mapBy(n => {
      val p = s.recorded.prs.get(n)
      if (group.contains(n)) { ...p, status: "landed", queued: false }
      else if (landedRefs.contains(p.baseRef)) { ...p, baseRef: TRUNK }
      else p
    }) }
    { ...record(d, f, readQueueMembership(f, r), delivered), landed: s.landed.union(group),
      // A run of layers that landed as one: the witness that a stack lands.
      stackLanded: s.stackLanded or group.exists(a => group.exists(b =>
        a != b and s.facts.prs.get(a).baseRef == s.facts.prs.get(b).headRef)) }
  }
  // GitHub ejects the requests of removed from the queue for cause.
  pure def ejection(s: State, removed: Set[int], cause: str, delivered: bool): State = {
    val d = dropQueued(s, removed, cause, "github")
    record(d, d.facts, readQueueMembership(d.facts, s.recorded), delivered)
  }
  // GitHub merges the front of a passed group, at most MERGE_LIMIT requests.
  action mergeGroup: bool = {
    nondet index = state.groups.indices().filter(i => state.groups.nth(i).result == "passed").oneOf()
    nondet edges = CATALOG.oneOf()
    nondet delivered = Set(true, false).oneOf()
    all { lossAllowed(delivered), state' = landing(state, front(state.groups.nth(index).members, MERGE_LIMIT), edges, delivered) }
  }
  // A failed or timed-out group ejects its final request, and the layers above it with it.
  action ejectGroup: bool = {
    nondet index = state.groups.indices().filter(i => state.groups.nth(i).result == "failed" or state.groups.nth(i).result == "timed-out").oneOf()
    nondet delivered = Set(true, false).oneOf()
    val group = state.groups.nth(index)
    val removed = withLayersAbove(state.facts, Set(group.members.nth(group.members.length() - 1)))
    all { lossAllowed(delivered), state' = ejection(state, removed, if (group.result == "failed") "group-failed" else "group-timed-out", delivered) }
  }
  action removeByPerson(n: int, delivered: bool): bool = all {
    budget("person"), lossAllowed(delivered), state.queue.indices().exists(i => state.queue.nth(i) == n),
    val s = dropQueued(state, withLayersAbove(state.facts, Set(n)), "person", "person")
    state' = { ...record(touched(s, "person"), s.facts, readQueueMembership(s.facts, state.recorded), delivered),
      lastExit: s.lastExit },
  }
  // R4 and R26: the one removal of the queue's tail when the cap first applies to a repository. The entries behind
  // every merge group GitHub is building leave the queue, tail first, and wait outside by rank; the groups GitHub
  // builds stay, since the removal restarts no build. An entry is built from when GitHub builds a group with it, so
  // the built entries are the first `groups.length()`; with no group, every entry leaves (tail.go, TailRemovals).
  // It runs only while the cap first applies (tailPending): from the cap's setting until an entry, a give-way or the
  // removal itself, so no entry admitted under the cap leaves by it, and nothing leaves when the reads come back after
  // a give-way (R8). Nothing leaves while the repository gives way or was never read completely, as the code's plan
  // lists nothing while the repository's facts are not read. The model takes the plan from GitHub's queue itself; the
  // code's plan reads Dispatch's last read of the queue, which it refuses while that read is old or torn (a gap).
  pure def tailRemovalAllowed(s: State): bool =
    and { s.recorded.queueCap > 0, s.tailPending, s.recorded.everRead, not(givesWay(s.recorded)) }
  pure def tailBehindBuilds(s: State): Set[int] =
    PRS.filter(n => s.queue.indices().exists(i => i >= s.groups.length() and s.queue.nth(i) == n))
  // The queue entries of pre that post no longer holds.
  pure def removedBy(pre: State, post: State): Set[int] = PRS.filter(n => and {
    pre.queue.indices().exists(i => pre.queue.nth(i) == n), not(post.queue.indices().exists(j => post.queue.nth(j) == n)) })
  // A window step from pre to post removes no queue entry, but the one tail removal (tailStep), which removes exactly
  // the entries behind every group GitHub builds, when the cap first applies: checked on the step itself, from the
  // queues before and after it, whatever exit cause the step records.
  pure def windowExitAllowed(pre: State, post: State, tailStep: bool): bool =
    removedBy(pre, post) == Set() or and { tailStep, tailRemovalAllowed(pre), removedBy(pre, post) == tailBehindBuilds(pre) }
  action removeTail: bool = all {
    tailRemovalAllowed(state),
    val removed = tailBehindBuilds(state)
    val s = { ...state, facts: { ...state.facts, prs: dequeued(state.facts.prs, removed) },
      queue: state.queue.select(n => not(removed.contains(n))),
      lastExit: { members: removed, cause: "window-tail", actor: "window" } }
    state' = { ...record(s, s.facts, readQueueMembership(s.facts, state.recorded), true), tailPending: false,
      badWindowExit: state.badWindowExit or not(windowExitAllowed(state, s, true)) },
  }
  // The environment's actions. With orders false it leaves out the four explicit merge order events (addOrder,
  // completeIssue, failedOrdersRead, failedCompletionRead): the projection the window's conflict-only replay samples
  // (packages/envoy/internal/dispatch/mergewindow, conflictOnlyWindow). Every other branch is in both, the queue
  // cap's setting and the read gap among them.
  action environmentWith(orders: bool): bool = {
    nondet delivered = Set(true, false).oneOf()
    any {
      { nondet n = PRS.oneOf() approve(n, delivered) },
      { nondet n = PRS.oneOf() dismiss(n, delivered) },
      { nondet n = PRS.oneOf() nondet failed = Set(true, false).oneOf() checks(n, failed, delivered) },
      { nondet n = PRS.oneOf() nondet forward = Set(true, false).oneOf()
        nondet resolved = (if (forward) Set(true, false) else Set(false)).oneOf()
        nondet nextHead = HEADS.oneOf() push(n, forward, resolved, nextHead, delivered) },
      { nondet n = PRS.oneOf() nondet priority = Set(0, 1, 5).oneOf()
        nondet board = Set("B", "U", "V", "a").oneOf() changeRank(n, priority, board) },
      { nondet n = PRS.oneOf() nondet hasIssue = Set(true, false).oneOf()
        nondet project = Set("A", "B").oneOf() changeIssue(n, hasIssue, project) },
      { nondet n = PRS.oneOf() closePR(n, delivered) },
      { nondet n = PRS.oneOf() reopen(n, delivered) },
      { nondet n = PRS.oneOf() nondet q = PRS.oneOf()
        nondet kind = Set("rank", "issue", "reviews", "checks", "conflict", "stack").oneOf() failedRead(n, kind, q) },
      { nondet n = PRS.oneOf() nondet base = Set("main", "p1", "p2", "p3", "p4").oneOf()
        nondet stack = Set(0, 1).oneOf() restack(n, base, stack, delivered) },
      { nondet n = PRS.oneOf() removeByPerson(n, delivered) },
      { nondet n = PRS.oneOf() nondet conflicted = Set(true, false).oneOf() changeBaseConflict(n, conflicted, delivered) },
      mainMoves(delivered),
      { nondet c = CAPS.oneOf() configureCap(c) },
      readGap,
      all { orders, { nondet d = ORDER_ISSUES.oneOf() nondet x = ORDER_ISSUES.oneOf() addOrder(d, x) } },
      all { orders, { nondet k = ORDER_ISSUES.oneOf() completeIssue(k) } },
      all { orders, failedOrdersRead },
      all { orders, { nondet k = ORDER_ISSUES.oneOf() failedCompletionRead(k) } },
    }
  }
  action environment = environmentWith(true)
  action stutter = all { state' = state }
  // One step of the model, its environment with or without explicit merge order. `step` is the full model.
  action stepWith(orders: bool): bool =
    any { environmentWith(orders), evaluate, reconcile, enterAny, build, resolveGroup, mergeGroup, ejectGroup, removeTail, stutter }
  action step = stepWith(true)

  // History flags are captured on the firing step, not checked against an exit label that can lag. A window step
  // removes no queue entry but the one tail removal (windowExitAllowed), during a give-way too.
  val entryRespectsCurrent = not(state.badEntry)
  val windowNeverDequeues = not(state.badWindowExit)
  // R8: the properties of the holds that keep a request out of the queue read a current post outside a give-way, since
  // none of those holds applies during one.
  pure def holdChecked(s: State, h: int): bool = current(s, h) and not(givesWay(s.facts))
  // The conflict holders: an order holder is an issue, which the explicit order properties check (R3).
  val holdersReady = HEADS.forall(h => holdChecked(state, h) implies state.posted.get(h).verdict.members.keys().forall(n =>
    state.posted.get(h).verdict.members.get(n).holders.forall(q => ready(state.facts.prs.get(q)))))
  // The rank sets a verdict of n compares changes against: the ranks of its run when a layer of the run is
  // ready, or, with no ready layer in the run, each layer's own effective ranks (R7).
  pure def judgedRankSets(f: Facts, cx: Ctx, n: int): Set[Set[DeliveryRank]] = {
    val runRanks = runRanksIn(f, cx, n)
    if (runRanks.size() > 0) Set(runRanks) else layersOf(cx.cs.get(n).layers).map(x => cx.er.get(x))
  }
  // The pull requests a verdict of member n at head h was judged for: the head's top ready requests when one
  // is ready (the window's spec, R6, version 15), else the member itself.
  pure def judgedFor(f: Facts, cx: Ctx, h: int, n: int): Set[int] = {
    val tops = topsIn(f, cx, h)
    if (tops.size() > 0) tops else Set(n)
  }
  // q ranks strictly above ranks rs by effective rank: one of q's ranks ranks above every rank of rs.
  pure def rankedAboveAll(order: str, cx: Ctx, q: int, rs: Set[DeliveryRank]): bool =
    cx.er.get(q).exists(s => rs.forall(r => compareRankIn(order, s, r) == -1))
  // q ranks strictly above n by effective rank.
  pure def rankedAbove(order: str, cx: Ctx, q: int, n: int): bool = rankedAboveAll(order, cx, q, cx.er.get(n))
  // q is an entry already in the merge queue, as the facts are: R25's holder, of any rank, for its stay.
  pure def inQueue(f: Facts, q: int): bool = f.prs.get(q).queued
  // Holder q of member n at head h is an entry already in the merge queue (R25), or ranks strictly above, by
  // effective rank, every rank of a set that the verdict was judged at: of one top ready request at the head
  // (with tied tops each is held, each by a holder above it), else of the member, and for a stack the ranks of its
  // run (R7).
  pure def holderHigherIn(f: Facts, cx: Ctx, h: int, n: int, q: int): bool = or {
    inQueue(f, q),
    judgedFor(f, cx, h, n).exists(m => judgedRankSets(f, cx, m).exists(rs => rankedAboveAll(f.rankOrder, cx, q, rs))),
  }
  pure def holderHigher(f: Facts, h: int, n: int, q: int): bool = holderHigherIn(f, ctxOf(f), h, n, q)
  // Holder q of member n at head h receives the conflict from a layer that the merge of a pull request the
  // verdict was judged for lands: its landing run (R7), its own head outside a stack.
  pure def holderConflictsIn(f: Facts, cx: Ctx, h: int, n: int, q: int): bool =
    judgedFor(f, cx, h, n).exists(m => layersOf(cx.cs.get(m).layers).exists(x =>
      f.conflicts.contains((f.prs.get(x).head, f.prs.get(q).head))))
  pure def holderConflicts(f: Facts, h: int, n: int, q: int): bool = holderConflictsIn(f, ctxOf(f), h, n, q)
  // R7: holder q of member n at head h is outside the stack of a pull request the verdict was judged for, so the
  // layers of one stack hold nothing against each other; and (version 19) q is a stack mate, by facts read now,
  // of no open pull request at h, so another pull request at a layer's head imports no holder from that layer's
  // stack. A stack that was not read gives no such exclusion, so it is not asked of one here.
  pure def holderOutsideStacksIn(f: Facts, cx: Ctx, h: int, n: int, q: int): bool =
    and { judgedFor(f, cx, h, n).exists(m => not(oneStack(f, cx.cs, m, q))), openAt(f, h).forall(m => not(stackMates(f, cx.cs, m, q))) }
  pure def holderOutsideStacks(f: Facts, h: int, n: int, q: int): bool = holderOutsideStacksIn(f, ctxOf(f), h, n, q)
  // n holds others (ready, and landing on the default branch, so a subject with a posted verdict) and no pull
  // request that holds others ranks strictly above it by effective rank. A ready pull request on another
  // trunk holds nobody and gets no verdict, so it is on neither side of this.
  pure def isTop(f: Facts, cx: Ctx, n: int): bool =
    holds(f.prs.get(n)) and PRS.forall(q => not(holds(f.prs.get(q))) or not(rankedAbove(f.rankOrder, cx, q, n)))
  pure def topIn(f: Facts, n: int): bool = isTop(f, ctxOf(f), n)
  val holdersHigher = {
    val cx = ctxOf(state.facts)
    HEADS.forall(h => holdChecked(state, h) implies state.posted.get(h).verdict.members.keys().forall(n =>
      state.posted.get(h).verdict.members.get(n).holders.forall(q => holderHigherIn(state.facts, cx, h, n, q))))
  }
  val holdersConflict = {
    val cx = ctxOf(state.facts)
    HEADS.forall(h => holdChecked(state, h) implies state.posted.get(h).verdict.members.keys().forall(n =>
      state.posted.get(h).verdict.members.get(n).holders.forall(q => holderConflictsIn(state.facts, cx, h, n, q))))
  }
  val stackNeverHoldsItself = {
    val cx = ctxOf(state.facts)
    HEADS.forall(h => holdChecked(state, h) implies state.posted.get(h).verdict.members.keys().forall(n =>
      state.posted.get(h).verdict.members.get(n).holders.forall(q => holderOutsideStacksIn(state.facts, cx, h, n, q))))
  }
  // A top pull request (topIn) has no conflict holder other than an entry already in the merge queue (R25), which
  // holds it at any rank for its stay. An unfinished explicit predecessor can still hold it (the window's spec, R6,
  // version 20); the explicit order properties check that hold (R3).
  val highestNeverHeld = {
    val cx = ctxOf(state.facts)
    PRS.forall(n => {
      val p = state.facts.prs.get(n)
      and { isTop(state.facts, cx, n), holdChecked(state, p.head) }
        implies and {
          state.posted.get(p.head).verdict.members.keys().contains(n),
          state.posted.get(p.head).verdict.members.get(n).holders.forall(q => inQueue(state.facts, q)),
        }
    })
  }
  // R25 as the facts are: q is an entry already in the merge queue that lands on the default branch, or one whose
  // trunk read failed (an unread holder, R8), at another head than h, the change at h conflicts with q's head, no
  // request the verdict of member n at h was judged for is in q's stack, and q is a stack mate of no open request at
  // h (R7). The conflict is the worker's answer at the base, whether or not the evaluator could read it.
  pure def queuedConflictIn(f: Facts, cx: Ctx, h: int, n: int, q: int): bool = and {
    f.prs.get(q).queued, holds(f.prs.get(q)) or unreadHolder(f.prs.get(q)), f.prs.get(q).head != h, f.conflicts.contains((h, f.prs.get(q).head)),
    judgedFor(f, cx, h, n).forall(m => not(oneStack(f, cx.cs, m, q))),
    openAt(f, h).forall(m => not(stackMates(f, cx.cs, m, q))),
  }
  // R25: the verdict v at head h frees no request whose head conflicts with an entry while that entry stays queued.
  // The exemption is per member, only for a member whose judged top is itself queued (judgedFor .. inQueue): the
  // queued stay of R4 and R18, where the one check stays successful whatever its aliases show (queuedWorkPreserved),
  // and the alias's Free kind is the diagnostic of the head's queued top ready request, not a new success
  // (`queuedAliasAtAConflictingHeadTest`). A member whose judged top is not queued is still held by a queued entry,
  // so freeing it there (`queuedTopAliasAboveQueuedConflictCaughtTest`) breaks the rule.
  pure def queuedConflictFreeIn(f: Facts, cx: Ctx, h: int, v: HeadVerdict): bool =
    v.members.keys().forall(n => (v.members.get(n).kind == "free"
      and not(judgedFor(f, cx, h, n).exists(m => inQueue(f, m))))
      implies PRS.forall(q => not(queuedConflictIn(f, cx, h, n, q))))
  val queuedConflictNeverFree = {
    val cx = ctxOf(state.facts)
    HEADS.forall(h => holdChecked(state, h) implies queuedConflictFreeIn(state.facts, cx, h, state.posted.get(h).verdict))
  }
  // R13 and the window's spec, R16: no request enters at a current post where its explicit order is
  // enforceable while a predecessor of its check has not completed its merge (orderEntryUnsafe, on the entry step).
  val orderEntrySafe = not(state.badOrderEntry)
  // The waits of one current snapshot (R13, with an enforceable explicit order): a ready pull request waits for each
  // conflict holder its current post names, and any subject waits for each open pull request of each predecessor
  // its current post holds it for, unless the check names that order as one it cannot enforce: an `unenforceable`
  // holder is the check's report that no entry can meet the order (R18), a diagnostic and not a wait. A subject that
  // is not ready waits for no conflict holder, since it cannot enter whatever its verdict.
  pure def waitsOf(s: State): Set[(int, int)] = HEADS.filter(h => current(s, h)).map(h => {
    val v = s.posted.get(h).verdict
    v.members.keys().map(n => {
      val m = v.members.get(n)
      val conflict = if (holds(s.facts.prs.get(n))) m.holders.map(q => (n, q)) else Set()
      val order = m.orderHolders.filter(o => o._2 != "unenforceable").map(o => PRS.filter(x =>
        s.facts.prs.get(x).status == "open" and issueOf(s.facts.prs.get(x)) == o._1)).flatten().map(x => (n, x))
      conflict.union(order)
    }).flatten()
  }).flatten()
  // Every wait that the waits e imply, the transitive ones included.
  pure def waitClosure(e: Set[(int, int)]): Set[(int, int)] = PRS.fold(e, (acc, _) =>
    acc.union(tuples(acc, e).filter(t => t._1._2 == t._2._1).map(t => (t._1._1, t._2._2))))
  // R13: on one current snapshot, the combined order and conflict waits contain no cycle.
  val orderConflictAcyclic = {
    val c = waitClosure(waitsOf(state))
    PRS.forall(n => not(c.contains((n, n))))
  }
  // R4, R16 and R18: every current post preserves the queued member's Queued verdict and the actual shared
  // check's success, even when an unqueued alias remains Held or Not judged. Known unfinished orders appear
  // in unenforced instead of orderHolders; unread diagnostics remain visible, never claimed to be enforced.
  val queuedWorkPreserved = HEADS.forall(h => current(state, h) implies {
    val v = state.posted.get(h).verdict
    val queuedHere = openAt(state.facts, h).exists(m => state.facts.prs.get(m).queued)
    and {
      v.members.keys().forall(n => state.facts.prs.get(n).queued implies v.members.get(n).kind == "queued"),
      queuedHere implies v.passes,
      queuedHere implies v.members.keys().forall(n => v.members.get(n).orderHolders == Set()),
    }
  })
  // R26, outside a give-way: no window step lets a request in while the queue holds as many entries as its cap, so no
  // current post passes at a head where no request is queued. A head where a request is queued keeps its check a
  // success for that stay (R4, R18), and that request already counts among the queue's entries, as R26 counts every
  // entry. The property reads the head's one check, which lets every request at it in, not a member's kind: a head the
  // cap does not judge can show a Free member and still fail on another.
  val capRespected = HEADS.forall(h => and {
      holdChecked(state, h), state.facts.queueCap > 0, not(queuedAt(state.facts, h)), state.posted.get(h).verdict.passes,
    } implies queueLength(state.facts) < state.facts.queueCap)
  // A head's request of kind k on its post.
  pure def postsKind(s: State, h: int, k: str): bool =
    s.posted.get(h).verdict.members.keys().exists(n => s.posted.get(h).verdict.members.get(n).kind == k)
  // The heads among cands whose runs can land: every layer below a request at it, at another head and not queued, is
  // at a head where a request is queued or at a head of cands whose run can land too. The architect's decision on R26
  // (README, "The queue cap and the read gap"), (a): a layer whose run waits for a lower layer that is not freed is
  // not freed by every other rule, since root R7 judges a stack by the run it would land, which cannot land then. A
  // greatest fixed point over the heads.
  pure def capLands(f: Facts, cx: Ctx, cands: Set[int]): Set[int] =
    HEADS.fold(cands, (acc, _) => acc.filter(h => capBelow(f, cx, h).forall(x => {
      val hx = f.prs.get(x).head
      queuedAt(f, hx) or acc.contains(hx)
    })))
  // The heads freed with head g's run: g and, transitively, each head of cands of a layer below a request at one.
  pure def capRunFrom(f: Facts, cx: Ctx, cands: Set[int], g: int): Set[int] =
    HEADS.fold(Set(g), (acc, _) =>
      acc.union(acc.map(y => capBelow(f, cx, y).map(x => f.prs.get(x).head)).flatten().intersect(cands)))
  // Head x goes ahead of head g in the order the cap gives places, the code's (queuecap.go, capOrder and admit), at
  // the ranks given: a head with a ready request before one with none; then by effective rank; between two heads
  // neither ranks above, the one that became ready first, then the lower number. The model records no time of
  // readiness, so the number orders them, and only where every head of cands that ranks above x ranks above g too: a
  // head above x alone goes before x and may let g go before both.
  pure def capAhead(f: Facts, ranks: int -> Set[DeliveryRank], cands: Set[int], x: int, g: int): bool =
    if (capReadyAt(f, x) != capReadyAt(f, g)) capReadyAt(f, x)
    else ranksAbove(f.rankOrder, ranks.get(x), ranks.get(g)) or and {
      not(ranksAbove(f.rankOrder, ranks.get(g), ranks.get(x))), headNumber(f, x) < headNumber(f, g),
      cands.forall(y => and { capReadyAt(f, y) == capReadyAt(f, x), ranksAbove(f.rankOrder, ranks.get(y), ranks.get(x)) }
        implies ranksAbove(f.rankOrder, ranks.get(y), ranks.get(g))),
    }
  // R26, outside a give-way: free places go by effective rank, then the earliest ready, then the number, and the
  // first head that does not fit stops every head after it (the architect's decision, (b)). So no request is freed by
  // the cap while a request ahead of it in that order (capAhead), which every other rule frees, waits for the cap. A
  // request is freed by the cap at a head the cap judges (capCandidate: every other rule frees each request at it, by
  // the definitions' verdict for the current facts, evaluateHeadIn, which applies no cap), with its run: a lower
  // layer is freed with the run of a layer above it, so it is checked at the place of a head whose run frees it
  // (capRunFrom), that head freed too. A request that waits for the cap counts only where its run can land (capLands,
  // (a)). A head's rank is the one it takes places at (capRanksAt: R6's top ready request, R7's run). Two requests
  // freed for two places enter in either order, since no one waits. The property reads the posted verdicts and the
  // definitions of every other rule; it does not run the cap's walk (capIn).
  val capByRank = state.facts.queueCap == 0 or givesWay(state.facts) or {
    val cx = ctxOf(state.facts)
    val others = HEADS.mapBy(x => evaluateHeadIn(state.facts, cx, x, SOUND))
    val cands = HEADS.filter(x => capCandidate(state.facts, others, x))
    val ranks = cands.mapBy(x => capRanksAt(state.facts, cx, x))
    val waiting = capLands(state.facts, cx, cands)
      .filter(x => holdChecked(state, x) and postsKind(state, x, "waits-for-cap"))
    cands.forall(h => and { holdChecked(state, h), postsKind(state, h, "free") } implies cands.exists(g => and {
      holdChecked(state, g), postsKind(state, g, "free"), capRunFrom(state.facts, cx, cands, g).contains(h),
      waiting.forall(x => not(capAhead(state.facts, ranks, cands, x, g))),
    }))
  }
  // R8: on a current post, a request gives way exactly while the repository is past the read gap and the request is
  // not queued: no give-way success before the gap (none from a partial failed read), no hold during it, and once a
  // complete read comes back every head is judged again by every hold.
  val giveWayOnlyPastReadGap = HEADS.forall(h => current(state, h) implies {
    val v = state.posted.get(h).verdict
    v.members.keys().forall(n =>
      (v.members.get(n).kind == "gives-way") == (givesWay(state.facts) and not(state.facts.prs.get(n).queued)))
  })
  val safety = and { entryRespectsCurrent, holdersReady, holdersHigher, holdersConflict, highestNeverHeld,
    windowNeverDequeues, stackNeverHoldsItself, queuedConflictNeverFree }
  val orderSafety = and { orderEntrySafe, orderConflictAcyclic, queuedWorkPreserved }
  val capSafety = and { capRespected, capByRank, giveWayOnlyPastReadGap }
  val noRace = not(state.raceEntry)
  // Witnesses: each step must be reached, as an observation.
  val someEntered = state.entered
  val someHeld = state.wasHeld.size() > 0 or state.freed
  val someFreed = state.freed
  val someLanded = state.landed.size() > 0
  // A run of layers landed as one merge.
  val someStackLanded = state.stackLanded
  // R8: a head the window would otherwise hold gets the give-way success once the read gap has passed: its current
  // post gives way and passes, and the definitions for the same facts, read just now, hold a request at it.
  val someGaveWay = HEADS.exists(h => and {
    current(state, h), givesWay(state.facts), state.posted.get(h).verdict.passes,
    state.posted.get(h).verdict.members.keys().exists(n => state.posted.get(h).verdict.members.get(n).kind == "gives-way"),
  } and {
    val ordinary = evaluateHead({ ...state.facts, readAge: 0, everRead: true }, h)
    ordinary.members.keys().exists(n => ordinary.members.get(n).kind == "held")
  })
  // A posted verdict that holds a pull request whose merge lands more than one layer: the run rule at work.
  val someStackHeld = HEADS.exists(h => {
    val v = state.posted.get(h)
    v.present and v.verdict.members.keys().exists(n => and {
      v.verdict.members.get(n).kind == "held", chainOf(v.facts, n).layers.length() > 1 })
  })
  // A current post holds an entry for an explicit predecessor.
  val someOrderHeld = HEADS.exists(h => current(state, h) and state.posted.get(h).verdict.members.keys().exists(n =>
    state.posted.get(h).verdict.members.get(n).orderHolders.size() > 0))
  // A current post frees a member of a check whose explicit predecessor has completed its merge.
  val someOrderReleased = {
    val cs = chainsOf(state.facts)
    HEADS.exists(h => and {
      current(state, h), unitOrders(state.facts, cs, h).exists(k => state.facts.complete.contains(k)),
      state.posted.get(h).verdict.members.keys().exists(n => state.posted.get(h).verdict.members.get(n).kind == "free"),
    })
  }
  // A request that holds others and that no such request ranks strictly above by effective rank (topIn).
  def top(n: int): bool = topIn(state.facts, n)
  // The checks n's run needs have no unfinished explicit predecessor, as the facts are. An unfinished predecessor
  // can still hold the top ready request (the window's spec, R6, version 20), and orderHolderReleased
  // checks that hold instead (R3).
  pure def orderClear(f: Facts, n: int): bool = {
    val cs = chainsOf(f)
    layersOf(cs.get(n).layers).forall(x => unitOrders(f, cs, f.prs.get(x).head).forall(k => f.complete.contains(k)))
  }
  // A top ready request whose run GitHub would merge, the window's own check apart: the stack base's rules
  // hold for every layer below it, and its explicit order is met.
  def topReady(n: int): bool = top(n) and runMergeable(state.facts, n) and orderClear(state.facts, n)

  def namesHolder(p: int, q: int): bool = HEADS.exists(h => {
    val v = state.posted.get(h)
    and { v.present, v.verdict.members.keys().contains(p), v.verdict.members.get(p).holders.contains(q) }
  })
  // A posted verdict names issue k as an order holder.
  def namesOrderHolder(k: str): bool = HEADS.exists(h => {
    val v = state.posted.get(h)
    v.present and v.verdict.members.keys().exists(n => v.verdict.members.get(n).orderHolders.exists(o => o._1 == k))
  })
  // The temporal properties' bodies, each checked under the fairness of the module that runs it.
  temporal staleSettles = leadsTo(stale, not(stale))
  temporal readyEnters = PRS.forall(n => always(always(eligible(n)) implies eventually(state.facts.prs.get(n).queued)))
  // A lost approval must not leave a permanent conflict hold. If the holder becomes ready
  // again before any new verdict, its current readiness can still justify the hold.
  temporal holderReleased = leadsTo(
    and { namesHolder(4, 2), not(ready(state.facts.prs.get(2))) },
    or { not(namesHolder(4, 2)), ready(state.facts.prs.get(2)) })
  // The window's spec, R6 (version 15): the top ready pull request reaches the merge queue, unless it
  // stops being the top ready request first.
  temporal topEnters = PRS.forall(n => leadsTo(topReady(n), state.facts.prs.get(n).queued or not(topReady(n))))
  // R13: once predecessor k has completed its merge, no posted verdict names it as an order holder. A close
  // without a merge and a lost readiness complete nothing, so neither releases the hold.
  temporal orderHolderReleased = ORDER_ISSUES.forall(k =>
    leadsTo(and { namesOrderHolder(k), state.facts.complete.contains(k) }, not(namesOrderHolder(k))))

  temporal fairEvaluate = weakFair(evaluate, state)
  temporal fairReconcile = weakFair(reconcile, state)
  temporal fairMerger = PRS.forall(n => weakFair(enterN(n), state))
  temporal fairQueue = and { weakFair(build, state), weakFair(resolveGroup, state), weakFair(mergeGroup, state), weakFair(ejectGroup, state) }
  temporal fair = and { fairEvaluate, fairReconcile, fairMerger, fairQueue }
  temporal staleBecomesCurrent = fair implies staleSettles
  temporal staleWithoutEvaluator = and { fairReconcile, fairMerger, fairQueue } implies staleSettles
  temporal staleWithoutReconcile = and { fairEvaluate, fairMerger, fairQueue } implies staleSettles
  temporal readyReachesQueue = fair implies readyEnters
  temporal readyWithoutMerger = and { fairEvaluate, fairReconcile, fairQueue } implies readyEnters
  temporal holderEventuallyReleased = fair implies holderReleased
  temporal holderWithoutEvaluator = and { fairReconcile, fairMerger, fairQueue } implies holderReleased
  temporal topReachesQueue = fair implies topEnters
  temporal topWithoutMerger = and { fairEvaluate, fairReconcile, fairQueue } implies topEnters
  temporal orderHolderEventuallyReleased = fair implies orderHolderReleased
  temporal orderHolderWithoutEvaluator = and { fairReconcile, fairMerger, fairQueue } implies orderHolderReleased
}
