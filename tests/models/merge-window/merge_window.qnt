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
  // of which a behavior has finitely many. "cap" is Dispatch's queue-cap setting, "gap" a read gap, and "blocking" a
  // change of an issue's blocked_by facts (R19). Two "window-required" reads allow optional then required again.
  pure val EVENTS = Set("push", "approve", "dismiss", "checks", "rank", "issue", "blocking", "close", "reopen", "unread", "group-failed", "group-timed-out", "person", "lost", "main", "stack", "cap", "gap", "base-conflict", "window-required")
  pure val WINDOW_REQUIRED_CHANGES = 2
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
  // A pull request's delivery rank is its issue's own rank in one board order across all projects:
  // its board rank, then its creation time, then its key. An unfinished start prerequisite
  // (`blocked_by`) ranks at least as high as each unfinished issue that it blocks. Priority orders nothing.
  // RANK_RULE is that rule (R1 and R19).
  // A rank rule names each of the four retained gaps of the old comparator:
  // priority first (byPriority), two projects' issues of one priority equal (projectsTie), no blocked_by rule
  // (blockedBy false), and two issues at one board place equal (byCreation false; byCreation orders them by creation
  // time, then by key). CODE_RANK has all four; no start and no event reads it: the Go replays read it alone, as the
  // rank control that tells a known failure of the rank from any other difference, and the three rules between it and
  // RANK_RULE tell which gap a known failure comes from (Verification v33, c-conformance; rankControlAt).
  type RankRule = { byPriority: bool, projectsTie: bool, blockedBy: bool, byCreation: bool }
  pure val RANK_RULE: RankRule = { byPriority: false, projectsTie: false, blockedBy: true, byCreation: true }
  pure val CODE_RANK: RankRule = { byPriority: true, projectsTie: true, blockedBy: false, byCreation: false }

  // priority stays a recorded fact: the window's code still orders by it, and the rank control computes the code's
  // order (CODE_RANK). blocks holds the issues whose blocked_by names this issue as a start prerequisite, and finished
  // whether this issue is finished; a failed read of either leaves the rank unread ("blocked-by"), as a failed read of
  // the rank or the issue link does ("rank", "issue").
  type DeliveryRank = {
    known: bool, unread: str, hasIssue: bool, issueKey: str, project: str, priority: int, boardRank: str,
    blocks: Set[str], finished: bool,
  }
  // checksHead 0 is the code's ChecksHead "": no checks fact. unread holds "reviews" and "checks" (plan-window:96).
  // checkResults holds each check's result at checksHead, one of CHECK_RESULTS; a check it does not name has not run
  // there (checkResult). baseConflict is the head's conflict with the base branch. carriedFrom keeps ancestors
  // separated from this head only by base merges, including conflict resolutions. resolvedFrom records which of
  // those ancestors cross a resolution for trace readability and real-Git construction, not approval eligibility.
  type PullRequest = {
    number: int, head: int, factsHead: int, headRef: str, baseRef: str,
    draft: bool, queued: bool, status: str, baseConflict: bool, approvals: Set[int], carriedFrom: Set[int], resolvedFrom: Set[int],
    checkResults: str -> str, checksHead: int, stack: int, stackKnown: bool,
    rank: DeliveryRank, unread: Set[str],
  }
  // conflicts: the conflict worker's answers at base, for every pair (change head, protected head).
  // unreadConflicts: the pairs whose answer failed in the evaluator's pass.
  // R26 and R8: queueCap is the configured cap (0 for none); windowRequired records whether the base requires
  // merge-window, independently of REQUIRED (the readiness checks). Only their conjunction enforces the cap.
  // readAge counts gaps since the last complete read; everRead is false before the first complete read.
  type Facts = {
    prs: int -> PullRequest, conflicts: Set[(int, int)], unreadConflicts: Set[(int, int)], base: int,
    queueCap: int, windowRequired: bool, readAge: int, everRead: bool,
  }
  // A pull request's landing run: the layers its merge lands, bottom first; every layer the walk
  // reached, a broken walk's included; and whether the walk broke.
  type Chain = { layers: List[int], reach: Set[int], broken: bool }
  type Readiness = { ready: bool, unread: str }
  // holders are conflict holders (pull requests). R26: wait is what a request that waits for the queue cap
  // ("waits-for-cap") waits on, and lowerLayer the layer below it that a request waits for under the cap
  // ("waits-for-layer"), 0 for every other verdict. R8: "gives-way" is the success of a repository read past the read gap.
  type CapWait = { length: int, cap: int, above: int }
  type PullRequestVerdict = {
    number: int, kind: str, holders: Set[int], unread: Set[str],
    wait: CapWait, lowerLayer: int,
  }
  type HeadVerdict = { members: int -> PullRequestVerdict, passes: bool }
  type Posted = { present: bool, head: int, facts: Facts, verdict: HeadVerdict }
  // The Go replays' rank control of the posts on facts (rankControlAt): the model's verdict at each head a subject is
  // at, under CODE_RANK (code), under CODE_RANK with two projects' issues of one priority in one board order (oneOrder),
  // under RANK_RULE with no blocked_by rule and two issues at one board place equal (ownBoard), and under RANK_RULE with
  // no blocked_by rule (ownRank). present is false where a state records none (rankControlOf).
  type RankControl = {
    present: bool, facts: Facts, code: int -> HeadVerdict, oneOrder: int -> HeadVerdict, ownBoard: int -> HeadVerdict,
    ownRank: int -> HeadVerdict,
  }
  type Exit = { members: Set[int], cause: str, actor: str }
  type Group = { members: List[int], result: str }
  // facts: the window's inputs as they are: GitHub's facts, Dispatch's ranks, issue links, queue cap and read age,
  // and failed reads.
  // recorded: the facts Dispatch holds and the evaluator reads. A lost GitHub event is missing from them
  // until the reconcile reads GitHub. The properties compare posted verdicts with facts.
  // capStarted remembers the first enforcement, even after give-way or a change back to optional.
  // tailPending lasts from that enforcement until an entry, a give-way or the one tail operation.
  type State = {
    facts: Facts, recorded: Facts, posted: int -> Posted, queue: List[int], groups: List[Group],
    pending: Set[int], ownPush: Set[int], counts: str -> int,
    entered: bool, wasHeld: Set[int], freed: bool, landed: Set[int], stackLanded: bool,
    badEntry: bool, raceEntry: bool, badWindowExit: bool, lastExit: Exit, tailPending: bool, capStarted: bool,
  }
  var state: State

  pure def rank(priority: int, project: str, board: str): DeliveryRank = {
    known: true, unread: "", hasIssue: true, issueKey: project, project: project, priority: priority, boardRank: board,
    blocks: Set(), finished: false,
  }
  pure val noPriority = rank(5, "A", "U")
  pure val noIssue = { ...noPriority, hasIssue: false, issueKey: "", project: "", boardRank: "" }
  // These finite strings retain the production byte order, including B before a.
  pure val BOARD = Map("" -> 0, "B" -> 1, "U" -> 2, "V" -> 3, "a" -> 4)
  // Each issue key's fixed place in creation order, the earliest first. Distinct creation times give a total
  // order, so the key after creation time never decides and the model needs no creation-time state variable.
  // ACME-10 was created after ACME-2 though its key sorts before it; the scripted creationBeforeKey run
  // distinguishes creation-first from key-first ordering. The table holds every key of the native instance
  // (merge_window_deep.qnt, ISSUE_KEYS), "" for no issue, and the scripted-only key ACME-10.
  pure val CREATED = Map("" -> 0, "A" -> 1, "ACME-1" -> 2, "ACME-2" -> 3, "ACME-3" -> 4, "B" -> 5, "EXAMPLE-1" -> 6, "ACME-10" -> 7)
  // How rank a stands against rank b under the rank rule: -1 above, 1 below, 0 equal. A pull request with no issue
  // ranks lowest under every rule (R1). RANK_RULE (R1 and R19 at version 41): the issue's own rank, one order across
  // all projects: its board rank, then at one board place its creation time, the earlier above, then its key, so only
  // two pull requests of one issue rank equal, whatever their priorities and projects. A rule with byPriority orders
  // by resolved priority first, P0 above P1 above P2 above P3 above none (5); one with projectsTie ranks two projects'
  // issues of one priority equal; one without byCreation ranks two issues at one board place equal. A rule's blockedBy
  // is read by effectiveRanksWith. Known is not read here: a rank not read has no order, so callers ask known first
  // (counts, ranksAbove).
  pure def compareRankIn(rule: RankRule, a: DeliveryRank, b: DeliveryRank): int =
    if (not(a.hasIssue) and not(b.hasIssue)) 0
    else if (not(a.hasIssue)) 1
    else if (not(b.hasIssue)) -1
    else if (rule.byPriority and a.priority < b.priority) -1
    else if (rule.byPriority and a.priority > b.priority) 1
    else if (rule.projectsTie and a.project != b.project) 0
    else if (BOARD.get(a.boardRank) < BOARD.get(b.boardRank)) -1
    else if (BOARD.get(a.boardRank) > BOARD.get(b.boardRank)) 1
    else if (rule.byCreation and CREATED.get(a.issueKey) < CREATED.get(b.issueKey)) -1
    else if (rule.byCreation and CREATED.get(a.issueKey) > CREATED.get(b.issueKey)) 1
    else 0
  pure def compareRank(a: DeliveryRank, b: DeliveryRank): int = compareRankIn(RANK_RULE, a, b)

  // R2 at version 41: a check's result at the checks head is passed, failed, still running, or missing (not run).
  pure val CHECK_RESULTS = Set("passed", "failed", "running", "missing")
  // Every required check with the one result r.
  pure def results(r: str): str -> str = REQUIRED.mapBy(_ => r)
  // Check c's result at p's checks head: a check checkResults does not name has not run there.
  pure def checkResult(p: PullRequest, c: str): str = if (p.checkResults.keys().contains(c)) p.checkResults.get(c) else "missing"
  // Every required check has passed at p's head: checks read at an older head show none passed at this one.
  pure def checksPassed(p: PullRequest): bool = p.checksHead == p.head and REQUIRED.forall(c => checkResult(p, c) == "passed")
  // A required check failed, at whatever head the checks were read: GitHub's rule for its merge queue.
  pure def checkFailed(p: PullRequest): bool = REQUIRED.exists(c => checkResult(p, c) == "failed")

  // Root R2: queued requests stay ready; an unqueued head conflicting with the base is not ready, with nothing unread.
  // An approval at the head or carried through base merges, including a merge that resolved a conflict, needs every
  // required check passed at that head (checksPassed): one still running or not run leaves it not ready, with nothing
  // unread. A commit of the pull request's own clears the carry ancestry.
  // The other rows follow TestReadyPullRequest (plan-window:311-325): no standing approval needs
  // no checks fact, and a checks fact that was not read is unread. Checks read at a head other than the pull request's
  // head are no checks fact at its head: an older head says nothing of the current one.
  // Dispatch's loader joins the checks record on the head, so those checks are unread too, as checksHead 0 is.
  pure def readiness(p: PullRequest): Readiness =
    if (p.status != "open") { ready: false, unread: "" }
    else if (p.queued) { ready: true, unread: "" }
    else if (p.baseConflict) { ready: false, unread: "" }
    else if (p.factsHead != p.head) { ready: false, unread: "state" }
    else if (p.unread.contains("reviews")) { ready: false, unread: "reviews" }
    else if (not(p.approvals.exists(h => h == p.head or p.carriedFrom.contains(h)))) { ready: false, unread: "" }
    else if (p.checksHead != p.head or p.unread.contains("checks")) { ready: false, unread: "checks" }
    else { ready: checksPassed(p), unread: "" }
  pure def ready(p: PullRequest): bool = readiness(p).ready
  pure def unreadState(p: PullRequest): bool = readiness(p).unread != ""
  // plan-window:401, `Evaluate` step 3: a Q holds lower pull requests when it is ready and lands
  // on the default branch; it is unread when a fact its readiness needs was not read, or it is
  // ready on a trunk that was not read. A pull request with no approval, no queue place and no
  // unread review cannot be ready, whatever else is unread.
  pure def mayHold(p: PullRequest): bool = p.queued or p.approvals != Set() or p.unread.contains("reviews")
  pure def holds(p: PullRequest): bool = ready(p) and trunkKnown(p) and trunkOf(p) == TRUNK
  // The window's spec, R25: an entry already in the merge queue that lands on the default branch holds a request
  // whose head conflicts with it, at any rank, for its stay. A queued request is ready, so it holds others too.
  pure def queueHolds(p: PullRequest): bool = p.queued and holds(p)
  pure def unreadHolder(p: PullRequest): bool =
    mayHold(p) and (unreadState(p) or (ready(p) and not(trunkKnown(p))))
  // plan-window:399 and Decision 4: a subject is open, not a draft, queued or approved at some commit
  // or with reviews not read, and lands on the default branch or on a trunk that was not read.
  pure def subject(p: PullRequest): bool = and {
    p.status == "open", not(p.draft), p.queued or p.approvals != Set() or p.unread.contains("reviews"),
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
    if (onRef.exists(q => onRef.forall(r => r == q))) PRS.fold(0, (acc, q) => if (onRef.contains(q)) q else acc) else 0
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
  pure def sameStack(f: Facts, i: int, j: int): bool = { val cs = chainsOf(f) oneStack(f, cs, i, j) }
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
  // The start: 1 (P0, project A, board B) ranks above 2 (P1 A U) and 3 (P1 B U), and they above 4 (P1 A a), by board
  // rank (R1 at version 41), the order priority first gave them too; 2 (ACME-2) ranks above 3 (EXAMPLE-1) at board U,
  // since ACME-2 was created first (CREATED), where the window's code ranks the two equal. Every required check has
  // passed at each head, and no issue blocks another.
  pure def initialPR(n: int): PullRequest = {
    number: n, head: n, factsHead: n, headRef: Map(1 -> "p1", 2 -> "p2", 3 -> "p3", 4 -> "p4", 5 -> "p5").get(n), baseRef: "main", draft: false,
    queued: false, status: "open", baseConflict: false, approvals: if (n == 2 or n == 3) Set(n) else Set(5),
    carriedFrom: Set(), resolvedFrom: Set(), checkResults: results("passed"), checksHead: n, stack: 0, stackKnown: true,
    rank: { ...rank(if (n == 1) 0 else 1, if (n == 3) "B" else "A", if (n == 1) "B" else if (n == 4) "a" else "U"),
      issueKey: Map(1 -> "ACME-1", 2 -> "ACME-2", 3 -> "EXAMPLE-1", 4 -> "ACME-3", 5 -> "EXAMPLE-1").get(n) },
    unread: Set(),
  }
  // No queue cap at the start, and the repository read completely just now.
  pure val initialFacts: Facts = {
    prs: PRS.mapBy(initialPR), conflicts: Set((2, 1), (4, 1), (4, 2), (3, 2)), unreadConflicts: Set(), base: 0,
    queueCap: 0, windowRequired: true, readAge: 0, everRead: true,
  }
  // The conflict worker's possible answers at a new base: the initial edges, none, or every pair of distinct heads.
  // A commit never conflicts with itself: git's merge-tree of two identical commits finds no conflict.
  pure val CATALOG = Set(initialFacts.conflicts, Set(), tuples(HEADS, HEADS).filter(e => e._1 != e._2))
  // The planted faults, each a change of one field at the evaluator's call and nowhere else
  // for an evaluation fault, or at the corresponding reconcile or entry call for those actions.
  // `SOUND` is the model's rule (README, "Planted faults"); properties never read an altered fault argument.
  type Faults = {
    ownPushOnly: bool, approvalOnly: bool, unreadAsNone: bool, ignoreConflicts: bool, dequeue: bool, noQueueHold: bool,
    perMember: bool, perLayerRank: bool, noStacks: bool, topLayerOnly: bool, noInheritance: bool, sameStackAlias: bool,
    noCap: bool, capLowestFirst: bool, earlyGiveWay: bool, capWhileOptional: bool,
    baseConflictReady: bool,
    reconcileDequeue: bool, lowerRankHolds: bool, neverReleaseHolder: bool, loseEntry: bool, approveAndEnter: bool,
  }
  pure val SOUND: Faults = {
    ownPushOnly: false, approvalOnly: false, unreadAsNone: false, ignoreConflicts: false, dequeue: false, noQueueHold: false,
    perMember: false, perLayerRank: false, noStacks: false, topLayerOnly: false, noInheritance: false, sameStackAlias: false,
    noCap: false, capLowestFirst: false, earlyGiveWay: false, capWhileOptional: false,
    baseConflictReady: false,
    reconcileDequeue: false, lowerRankHolds: false, neverReleaseHolder: false, loseEntry: false, approveAndEnter: false,
  }
  // The window's spec, stacks (R7, version 19), and the native-stack inheritance
  // decision: a ready upper layer lends its rank
  // to every open lower layer it still needs, also to a request for the lower layer alone. An upper
  // layer lends only through the run its stack validates (`stackRunValid`): it holds others (ready, and
  // landing on the default branch), its stack was read at its head and base, its chain is whole, no
  // layer of it was read in another stack, and the lower layer is in it. A lower layer needs no stack
  // read of its own (Decision 16). A closed or landed layer is in no chain, so it lends and inherits nothing.
  pure def nativeLendingLayers(f: Facts, cs: int -> Chain): int -> Set[int] =
    PRS.mapBy(u => if (holds(f.prs.get(u)) and stackRunValid(f, cs, u)) layersOf(cs.get(u).layers) else Set())
  // A subject takes ranks only from other qualified lenders whose layers include it.
  pure def lendersFrom(layers: int -> Set[int], x: int): Set[int] =
    PRS.filter(u => u != x and layers.get(u).contains(x))
  // Derive the same native relation for callers that need only one subject.
  pure def lendersOf(f: Facts, cs: int -> Chain, x: int): Set[int] = {
    val layers = nativeLendingLayers(f, cs)
    lendersFrom(layers, x)
  }
  // R19: an unfinished start prerequisite takes the rank of each unfinished issue that it blocks.
  // Both ends must be unfinished: a finished issue neither takes a dependent's rank nor lends its own.
  // Pull-request status does not finish its issue. A rank whose read failed names no issue it blocks:
  // its own rank is unread already. An unfinished dependent whose rank was not read lends that unread rank.
  pure def blockedByLendersOf(f: Facts, x: int): Set[int] = {
    val r = f.prs.get(x).rank
    if (not(r.known) or not(r.hasIssue) or r.finished) Set()
    else PRS.filter(v => and {
      f.prs.get(v).rank.hasIssue, not(f.prs.get(v).rank.finished),
      r.blocks.contains(f.prs.get(v).rank.issueKey),
    })
  }

  // Discard only a known rank strictly dominated by another known member, under the rank rule.
  // Equal ranks remain separate where a rule ranks separate issues equal; an unread rank is never pruned.
  pure def maximalRanks(rule: RankRule, rs: Set[DeliveryRank]): Set[DeliveryRank] =
    rs.filter(r => not(rs.exists(q => r.known and q.known and compareRankIn(rule, q, r) == -1)))
  // The requests whose unfinished blocked_by closure contains a cycle, including a stored self-link. Start with
  // actual edges, not reflexive reachability: only a path back to its start establishes a cycle. Native stack
  // lending is a separate relation and does not make a dependency cycle.
  pure def blockedByCycles(f: Facts, rule: RankRule): Set[int] = {
    val blocked = PRS.mapBy(x => if (rule.blockedBy) blockedByLendersOf(f, x) else Set())
    val reach = PRS.fold(blocked, (acc, _) =>
      PRS.mapBy(x => acc.get(x).union(acc.get(x).map(y => blocked.get(y)).flatten())))
    val cyclic = PRS.filter(x => reach.get(x).contains(x))
    PRS.filter(x => Set(x).union(reach.get(x)).intersect(cyclic) != Set())
  }
  // Each request takes its own rank, those of its lending upper layers, and, under a rule with blockedBy, those of the
  // unfinished issues its issue blocks; and so on transitively. A cyclic issue closure supplies only an unread rank,
  // not the raw known ranks inside it. Native lenders still supply their independent ranks, unread ones included.
  // ownOnly reads no native inheritance (perLayerRank, noInheritance). No stored fact or action is changed.
  pure def effectiveRanksWith(f: Facts, cs: int -> Chain, ownOnly: bool, rule: RankRule, cyclic: Set[int]): int -> Set[DeliveryRank] = {
    val nativeLayers = if (ownOnly) Map() else nativeLendingLayers(f, cs)
    val lends = PRS.mapBy(x => (if (ownOnly) Set() else lendersFrom(nativeLayers, x))
      .union(if (rule.blockedBy and not(cyclic.contains(x))) blockedByLendersOf(f, x) else Set()))
    val sources = PRS.fold(PRS.mapBy(x => Set(x)), (acc, _) =>
      PRS.mapBy(x => acc.get(x).union(acc.get(x).map(y => lends.get(y)).flatten())))
    PRS.mapBy(x => {
      val rs = sources.get(x).map(v => {
        val r = f.prs.get(v).rank
        if (cyclic.contains(v)) { ...r, known: false, unread: "blocked-by" } else r
      })
      maximalRanks(rule, rs)
    })
  }
  pure def effectiveRanks(f: Facts, cs: int -> Chain): int -> Set[DeliveryRank] = {
    val cyclic = blockedByCycles(f, RANK_RULE)
    effectiveRanksWith(f, cs, false, RANK_RULE, cyclic)
  }
  // One pass's derived facts: landing runs, effective ranks, dependency-only own rank uncertainty, the requests whose
  // issue closures are cyclic, and the rule every comparison reads: RANK_RULE, but for the Go replays' rank control
  // (verdictsUnder). ownRankUnread and cyclic are derived, not stored state.
  type Ctx = {
    cs: int -> Chain, er: int -> Set[DeliveryRank], ownRankUnread: int -> Set[str], cyclic: Set[int], rule: RankRule,
  }
  // No dependency edge exists when the rule disables it or every stored blocks set is empty.
  pure def dependencyEdgesEmpty(f: Facts, rule: RankRule): bool =
    not(rule.blockedBy) or PRS.forall(n => f.prs.get(n).rank.blocks == Set())
  pure def ctxUnder(f: Facts, cs: int -> Chain, faults: Faults, rule: RankRule): Ctx = {
    val emptyDependencies = dependencyEdgesEmpty(f, rule)
    val cyclic = if (emptyDependencies) Set() else blockedByCycles(f, rule)
    val ownRanks = if (emptyDependencies) PRS.mapBy(n => Set(f.prs.get(n).rank))
      else effectiveRanksWith(f, cs, true, rule, cyclic)
    {
      cs: cs, er: if (faults.perLayerRank or faults.noInheritance) ownRanks else effectiveRanksWith(f, cs, false, rule, cyclic),
      ownRankUnread: PRS.mapBy(n => unreadRanks(ownRanks.get(n))),
      cyclic: cyclic, rule: rule,
    }
  }
  pure def ctxFrom(f: Facts, cs: int -> Chain, faults: Faults): Ctx = ctxUnder(f, cs, faults, RANK_RULE)
  pure def ctxWith(f: Facts, faults: Faults): Ctx = { val cs = chainsOf(f) ctxFrom(f, cs, faults) }
  pure def ctxOf(f: Facts): Ctx = ctxWith(f, SOUND)
  pure val noWait: CapWait = { length: 0, cap: 0, above: 0 }
  pure def verdict(n: int, kind: str, holders: Set[int], unread: Set[str]): PullRequestVerdict =
    { number: n, kind: kind, holders: holders, unread: unread, wait: noWait, lowerLayer: 0 }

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
  pure def runRanksIn(f: Facts, cx: Ctx, n: int): Set[DeliveryRank] = {
    val rs = layersOf(cx.cs.get(n).layers).filter(x => ready(f.prs.get(x))).map(x => cx.er.get(x)).flatten()
    maximalRanks(cx.rule, rs)
  }
  pure def runRanksWith(f: Facts, cs: int -> Chain, n: int, ownOnly: bool): Set[DeliveryRank] =
    { val cx = ctxFrom(f, cs, { ...SOUND, noInheritance: ownOnly }) runRanksIn(f, cx, n) }
  // Q counts against a change compared at rank r: it ranks above r, or either rank was not read.
  pure def counts(rule: RankRule, q: DeliveryRank, r: DeliveryRank): bool =
    not(q.known) or not(r.known) or compareRankIn(rule, q, r) == -1
  // Q, with ranks qs, counts against a change compared at ranks rs: one rank of Q counts against
  // every rank of rs.
  pure def countsAgainst(rule: RankRule, qs: Set[DeliveryRank], rs: Set[DeliveryRank]): bool =
    qs.exists(s => rs.forall(r => counts(rule, s, r)))
  // Q, with ranks qs, holds against ranks rs: every rank of rs was read, and one rank of Q that was read
  // ranks strictly above every rank of rs. A holder is compared with every rank the change is judged at,
  // never with one picked from them by number or by map order.
  pure def ranksAbove(rule: RankRule, qs: Set[DeliveryRank], rs: Set[DeliveryRank]): bool =
    rs != Set() and rs.forall(r => r.known) and qs.exists(s => s.known and rs.forall(r => compareRankIn(rule, s, r) == -1))
  // The unread facts of the ranks rs.
  pure def unreadRanks(rs: Set[DeliveryRank]): Set[str] = rs.filter(r => not(r.known)).map(r => r.unread)
  // R8 (spec b-r-unknown): a pull request's own unread facts, its delivery rank (its issue link or rank read failed)
  // and the fact its readiness could not read. They are its own uncertainty, so they give it no new success.
  pure def ownUnread(p: PullRequest): Set[str] =
    (if (not(p.rank.known)) Set(p.rank.unread) else Set())
      .union(if (unreadState(p)) Set(readiness(p).unread) else Set()).filter(r => r != "")
  // An issue's own rank includes unfinished dependency inheritance, but not native-stack lending. Cache its unread
  // sources for the pass, keeping each source's reason; cycles supply "blocked-by" through effectiveRanksWith.
  pure def ownUnreadIn(f: Facts, cx: Ctx, n: int): Set[str] =
    ownUnread(f.prs.get(n)).union(cx.ownRankUnread.get(n))
  // Subject n's own stack, issue delivery rank or readiness fact is unread. Such a subject is Not judged
  // unless a holder names it (judgeIn, judgeRun), and at a shared head it keeps that verdict (evaluateHeadIn).
  pure def subjectUnread(f: Facts, cx: Ctx, n: int): bool = or {
    not(trunkKnown(f.prs.get(n))), cx.cs.get(n).broken, ownUnreadIn(f, cx, n) != Set(),
  }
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
        countsAgainst(cx.rule, cx.er.get(e._2), at.get(e._1)) or (queueHold and other.queued) }
    })
    val held = asked.filter(e => {
      val x = f.prs.get(e._1)
      val other = f.prs.get(e._2)
      and { or { queueHold and queueHolds(other), holds(other) and ranksAbove(cx.rule, cx.er.get(e._2), at.get(e._1)) },
        f.conflicts.contains((x.head, other.head)), not(f.unreadConflicts.contains((x.head, other.head))) }
    })
    val unread = asked.exclude(held).map(e => {
      val x = f.prs.get(e._1)
      val other = f.prs.get(e._2)
      val pair = (x.head, other.head)
      val byRank = countsAgainst(cx.rule, cx.er.get(e._2), at.get(e._1))
      if (f.unreadConflicts.contains(pair)) Set(if (unreadHolder(other)) "state" else "conflict")
      else if (not(f.conflicts.contains(pair))) Set()
      else (if (byRank) unreadRanks(at.get(e._1)).union(unreadRanks(cx.er.get(e._2))) else Set())
        .union(if (unreadHolder(other)) Set("state") else Set())
    }).flatten()
    val holders = held.map(e => e._2)
    // R8: the subject's own unread facts and its derived unread rank prevent a new success even when no conflict
    // question was needed. A confirmed holder still holds, and judgeIn keeps queued and give-way precedence.
    val allUnread = unread.union(ownUnreadIn(f, cx, n))
    verdict(n, if (holders != Set()) "held" else if (allUnread != Set()) "not-judged" else "free", holders, allUnread)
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
  // (faults/same-stack-alias.patch).
  pure def judgeIn(f: Facts, cx: Ctx, n: int, faults: Faults): PullRequestVerdict = {
    val p = f.prs.get(n)
    val chain = cx.cs.get(n)
    val runRanks = runRanksIn(f, cx, n)
    val excluded = if (faults.sameStackAlias) Set()
      else PRS.filter(q => openAt(f, p.head).exists(m => m != n and stackMates(f, cx.cs, m, q)))
    if (p.queued) verdict(n, "queued", Set(), Set())
    // R8: past the read gap every request not queued gives way, before any rule that holds it is read; a repository
    // never read completely is Not judged within the gap (window.go, judge).
    else if (wholeRepoKind(f, faults) != "") verdict(n, wholeRepoKind(f, faults), Set(), Set("repository"))
    else if (not(trunkKnown(p)) or chain.broken) verdict(n, "not-judged", Set(), Set("stack"))
    else judgeRun(f, cx, n, chain.layers,
      layersOf(chain.layers).mapBy(x => if (faults.perLayerRank or runRanks == Set()) cx.er.get(x) else runRanks),
      excluded, not(faults.noQueueHold))
  }
  pure def judgeWith(f: Facts, cs: int -> Chain, n: int, faults: Faults): PullRequestVerdict = {
    val cx = ctxFrom(f, cs, faults)
    judgeIn(f, cx, n, faults)
  }
  pure def judge(f: Facts, n: int): PullRequestVerdict = { val cs = chainsOf(f) judgeWith(f, cs, n, SOUND) }
  pure def judgeAtOwnRanks(f: Facts, n: int): PullRequestVerdict = { val cs = chainsOf(f) judgeWith(f, cs, n, { ...SOUND, perLayerRank: true }) }
  pure def subjectsAt(f: Facts, h: int): Set[int] = PRS.filter(n => f.prs.get(n).head == h and subject(f.prs.get(n)))
  // The ready requests at head h that no ready request at h ranks strictly above by effective rank: the
  // ranks the head is judged at. A rank not read is above none and below none.
  pure def topsIn(f: Facts, cx: Ctx, h: int): Set[int] = {
    val readyAt = subjectsAt(f, h).filter(n => ready(f.prs.get(n)))
    readyAt.filter(m => not(readyAt.exists(o => ranksAbove(cx.rule, cx.er.get(o), cx.er.get(m)))))
  }
  pure def topsAt(f: Facts, h: int): Set[int] = { val cx = ctxOf(f) topsIn(f, cx, h) }
  pure def verdictScore(v: PullRequestVerdict): int = if (v.kind == "held") 2 else if (v.kind == "not-judged") 1 else 0
  // The window's spec, R6 (version 15): a head that several pull requests share is judged once, at the
  // rank of the highest-ranked ready pull request at it; it is held only by a ready pull request ranked above
  // that one, and every pull request at the head shows that verdict. When none at the head is ready, each keeps
  // its own verdict and the head fails when one is held or Not judged. With tied top requests (equal rank: two pull
  // requests of one issue) the head is judged at each: it is held only when every top request is held, which
  // the decided property "the top ready pull request reaches the queue" (topReachesQueue) requires. perMember is the
  // rule before that decision, kept as the control that must deadlock (faults/shared-head-per-member.patch).
  // R7 (version 19): each subject's own verdict already holds nothing by a stack mate of another pull request
  // at h (judgeIn), so neither does the verdict the head shares. A queued member preserves the one check's success
  // for its stay, even when an unqueued alias is Held or Not judged.
  // R8 (spec b-r-unknown): a nonqueued member whose own stack, delivery rank or readiness fact is unread
  // (subjectUnread) keeps its own verdict, Not judged unless a holder names it, so the head fails: a passing check
  // would let that member enter the queue too (window.go, judgeHead). While the repository as a whole cannot be
  // judged (R8, wholeRepoKind), every member keeps its own verdict: queued, or given way, or Not judged.
  // Each request's own verdict, judged once for every head: judgeIn reads no head.
  pure def judgedIn(f: Facts, cx: Ctx, faults: Faults): int -> PullRequestVerdict = PRS.mapBy(n => judgeIn(f, cx, n, faults))
  pure def evaluateHeadIn(f: Facts, cx: Ctx, h: int, faults: Faults): HeadVerdict = {
    val judged = judgedIn(f, cx, faults)
    evaluateHeadFrom(f, cx, h, faults, judged)
  }
  pure def evaluateHeadFrom(f: Facts, cx: Ctx, h: int, faults: Faults, judged: int -> PullRequestVerdict): HeadVerdict = {
    val own = subjectsAt(f, h).mapBy(n => judged.get(n))
    val tops = topsIn(f, cx, h)
    val best = PRS.fold(2, (s, m) => if (tops.contains(m)) (if (verdictScore(own.get(m)) < s) verdictScore(own.get(m)) else s) else s)
    val atBest = tops.filter(m => verdictScore(own.get(m)) == best)
    val headKind = if (best == 2) "held" else if (best == 1) "not-judged" else "free"
    val headHolders = if (best == 2) PRS.filter(q => atBest.exists(m => own.get(m).holders.contains(q))) else Set()
    val headUnread = if (best == 1) atBest.map(m => own.get(m).unread).flatten() else Set()
    val shared = if (faults.perMember or tops == Set()) own
      else own.keys().mapBy(n => if (f.prs.get(n).queued or subjectUnread(f, cx, n)) own.get(n)
        else { ...own.get(n), kind: headKind, holders: headHolders, unread: headUnread })
    val members = if (wholeRepoKind(f, faults) != "") own else shared
    val queuedHere = openAt(f, h).exists(n => f.prs.get(n).queued)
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
  pure def enforcedCap(f: Facts): int = if (f.windowRequired) f.queueCap else 0
  // A request at head h is queued, so h's check stays a success for that stay (R4).
  pure def queuedAt(f: Facts, h: int): bool = openAt(f, h).exists(m => f.prs.get(m).queued)
  // A head the cap judges, given the head verdicts v of every other rule: no request at it is queued, and every other
  // rule frees each subject at it. Each subject at it takes a place, since the head's one check frees them all.
  pure def capCandidate(f: Facts, v: int -> HeadVerdict, h: int): bool = and {
    not(queuedAt(f, h)), subjectsAt(f, h) != Set(), subjectsAt(f, h).forall(n => v.get(h).members.get(n).kind == "free"),
  }
  // A head whose places go first: a ready request is at it.
  pure def capReadyAt(f: Facts, h: int): bool = subjectsAt(f, h).exists(n => ready(f.prs.get(n)))
  // The layers whose effective ranks head h takes places at: the ready layers of the runs of its ready requests (R6
  // judges a shared head at its top ready request, R7 a run at its highest ready layer), or, with none ready, each
  // request at it.
  pure def capLayersAt(f: Facts, cx: Ctx, h: int): Set[int] =
    if (capReadyAt(f, h)) PRS.filter(x => ready(f.prs.get(x)) and subjectsAt(f, h).exists(n =>
      ready(f.prs.get(n)) and layersOf(cx.cs.get(n).layers).contains(x)))
    else subjectsAt(f, h)
  // The effective ranks head h takes places at: those of its layers (capLayersAt), the run ranks of its ready requests
  // or, with none ready, each request's effective ranks.
  pure def capRanksAt(f: Facts, cx: Ctx, h: int): Set[DeliveryRank] =
    maximalRanks(cx.rule, capLayersAt(f, cx, h).map(x => cx.er.get(x)).flatten())
  // Request s's effective rank as a source of a place, an issue's effective rank in R1's total order
  // (#7693's deliveryrank.Ranked.Effective): its own rank with the effective ranks of the requests whose issues its
  // issue blocks (blockedByLendersOf, under a rule with blockedBy), and not what a ready upper layer lends it, since
  // that layer is a source of its own (lendersOf; #7693's window.lend lends the upper layer's whole rank).
  pure def capSourceRanks(f: Facts, cx: Ctx, s: int): Set[DeliveryRank] = {
    if (cx.cyclic.contains(s)) Set({ ...f.prs.get(s).rank, known: false, unread: "blocked-by" })
    else {
      val taken = if (cx.rule.blockedBy) blockedByLendersOf(f, s) else Set()
      maximalRanks(cx.rule, PRS.filter(v => taken.contains(v)).map(v => cx.er.get(v)).flatten().union(Set(f.prs.get(s).rank)))
    }
  }
  // The own ranks head h takes places at after its effective ranks (R1's total order: effective rank, then own rank,
  // each by board rank, then creation time, then key; #7693's capOrder compares capCandidate.sources by
  // deliveryrank.CompareRanked): the own ranks of the sources that give h its effective rank. A source is a layer of
  // capLayersAt or a ready upper layer that lends one of them its rank (lendersOf; none where lends is false, the
  // faults with no native inheritance), and it gives h its effective rank where its own effective rank as a source
  // (capSourceRanks) is among h's (capRanksAt). So an unfinished prerequisite and the issue it blocks, at one effective
  // rank, take places by their own ranks.
  pure def capOwnAt(f: Facts, cx: Ctx, lends: bool, h: int): Set[DeliveryRank] = {
    val layers = capLayersAt(f, cx, h)
    val top = capRanksAt(f, cx, h)
    PRS.filter(s => and {
      layers.contains(s) or (lends and layers.exists(x => lendersOf(f, cx.cs, x).contains(s))),
      capSourceRanks(f, cx, s).exists(r => top.contains(r)),
    }).map(s => f.prs.get(s).rank)
  }
  // The rank facts the cap could not read at head h: the rank or the issue link of a source of its effective ranks,
  // as the code sets aside a candidate with a source whose Rank is not Known (queuecap.go, admit).
  pure def capUnreadAt(f: Facts, cx: Ctx, h: int): Set[str] = unreadRanks(capRanksAt(f, cx, h))
  // The layers below the requests at h that their runs land, at another head and not queued: GitHub queues a layer
  // with every layer below it, so the places a head takes are its run's.
  pure def capBelow(f: Facts, cx: Ctx, h: int): Set[int] = {
    val subjects = subjectsAt(f, h)
    PRS.filter(x => and { subjects.exists(n => layersOf(cx.cs.get(n).layers).contains(x)),
      f.prs.get(x).head != h, not(f.prs.get(x).queued) })
  }
  // The lowest-numbered subject at h, which orders heads of one effective and own rank, as the code orders them when
  // no time of readiness is recorded (queuecap.go, readyBefore).
  pure def headNumber(f: Facts, h: int): int = { val subjects = subjectsAt(f, h) PRS.fold(100, (m, n) => if (subjects.contains(n) and n < m) n else m) }
  // Head a takes its places before head b at the effective ranks and own ranks given (R1's total order): a's
  // effective ranks are above b's, or neither's are above the other's and a's own ranks are above b's. Conflict holds
  // read the effective ranks alone (ranksAbove in judgeRun and topsIn). capLowestFirst, a planted fault, gives places
  // to the lowest ranks first.
  pure def capBefore(rule: RankRule, ranks: int -> Set[DeliveryRank], owns: int -> Set[DeliveryRank], faults: Faults,
      a: int, b: int): bool = {
    val hi = if (faults.capLowestFirst) b else a
    val lo = if (faults.capLowestFirst) a else b
    and {
      ranks.get(hi) != Set(), ranks.get(lo) != Set(),
      ranks.get(hi).forall(r => r.known), ranks.get(lo).forall(r => r.known),
      ranksAbove(rule, ranks.get(hi), ranks.get(lo)) or and {
        not(ranksAbove(rule, ranks.get(lo), ranks.get(hi))), ranksAbove(rule, owns.get(hi), owns.get(lo)),
      },
    }
  }
  // The places the heads hs take: one for each subject at them.
  pure def capPlaces(f: Facts, hs: Set[int]): int = PRS.filter(n => subject(f.prs.get(n)) and hs.contains(f.prs.get(n).head)).size()
  // The order the cap gives the heads hs places: ready heads first; among them, each head before every head it takes
  // its places before (capBefore: effective rank, then own rank); among the heads none is before, the lowest number
  // first.
  pure def capOrder(f: Facts, rule: RankRule, hs: Set[int], ranks: int -> Set[DeliveryRank], owns: int -> Set[DeliveryRank],
      faults: Faults): List[int] =
    hs.fold({ left: hs, order: List() }, (acc, _) => {
      val readyLeft = acc.left.filter(h => capReadyAt(f, h))
      val pool = if (readyLeft != Set()) readyLeft else acc.left
      val firsts = pool.filter(h => not(pool.exists(o => capBefore(rule, ranks, owns, faults, o, h))))
      val pick = HEADS.fold(0, (best, h) => if (firsts.contains(h) and (best == 0 or headNumber(f, h) < headNumber(f, best))) h else best)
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
    PRS.fold(100, (m, x) => {
      val hx = f.prs.get(x).head
      if (and { below.contains(x), not(queuedAt(f, hx)), not(cands.contains(hx)) or blocked.contains(hx), x < m }) x else m
    })
  // The cap's part of one pass over the head verdicts v of every other rule (R26). Every request at a queued head that
  // is not itself queued takes a place first, since that head's check stays a success. With a place for every request
  // the cap judges, every head that waits for no layer is freed and no rank is compared. Otherwise a head with a rank
  // source not read (capUnreadAt) is Not judged, naming it, and takes no place; the others take places in capOrder,
  // each for the requests of its run not yet freed, until one finds too few: it and every head after it wait for the
  // cap, naming the queue's length, its cap and how many wait above it. A run that takes more places than the cap
  // takes them when it is first and the queue is empty. A head freed with an earlier run takes no place again.
  pure def capIn(f: Facts, cx: Ctx, v: int -> HeadVerdict, faults: Faults): int -> HeadVerdict = {
    val cap = enforcedCap(f)
    val qlen = queueLength(f)
    val taken = PRS.filter(n => and { subject(f.prs.get(n)), not(f.prs.get(n).queued), queuedAt(f, f.prs.get(n).head) }).size()
    val free0 = cap - qlen - taken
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
    val owns = ranked.mapBy(h => capOwnAt(f, cx, not(faults.perLayerRank or faults.noInheritance), h))
    val walk = if (roomy) { free: free0, stopped: false, settled: ranked.exclude(blocked), above: 0, waits: Map() }
      else capOrder(f, cx.rule, ranked.exclude(blocked), ranks, owns, faults).foldl(
        { free: free0, stopped: false, settled: Set(), above: 0, waits: Map() }, (acc, h) =>
          if (acc.settled.contains(h)) acc
          else {
            val runHeads = runOf.get(h).exclude(acc.settled)
            val n = capPlaces(f, runHeads)
            if (not(acc.stopped) and (n <= acc.free or acc.free == cap))
              { ...acc, free: acc.free - n, settled: acc.settled.union(runHeads) }
            else { ...acc, stopped: true, waits: acc.waits.put(h, { length: qlen, cap: cap, above: acc.above }),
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
    val judged = judgedIn(f, cx, faults)
    val heads = HEADS.mapBy(h => evaluateHeadFrom(f, cx, h, faults, judged))
    if (enforcedCap(f) == 0 or faults.noCap or wholeRepoKind(f, faults) != "") heads else capIn(f, cx, heads, faults)
  }
  pure def verdictsOf(f: Facts): int -> HeadVerdict = { val cx = ctxOf(f) verdictsIn(f, cx, SOUND) }
  // The facts as a rank rule that reads no blocked_by fact reads them: a rank left unread only by a failed read of its
  // issue's blocked_by facts is read.
  pure def withoutBlockedBy(f: Facts): Facts = { ...f, prs: f.prs.keys().mapBy(n => {
    val p = f.prs.get(n)
    if (p.rank.unread == "blocked-by") { ...p, rank: { ...p.rank, known: true } } else p
  }) }
  // Every head's verdict by the model's own definitions on facts f under the rank rule given, RANK_RULE's being
  // verdictsOf's. Only the Go replays' rank control reads another rule (rankControlAt).
  pure def verdictsUnder(rule: RankRule, f: Facts): int -> HeadVerdict = {
    val g = if (rule.blockedBy) f else withoutBlockedBy(f)
    val cs = chainsOf(g)
    val cx = ctxUnder(g, cs, SOUND, rule)
    verdictsIn(g, cx, SOUND)
  }
  pure def evaluateHeadWith(f: Facts, h: int, faults: Faults): HeadVerdict = { val cx = ctxWith(f, faults) verdictsIn(f, cx, faults).get(h) }
  pure def evaluateHead(f: Facts, h: int): HeadVerdict = evaluateHeadWith(f, h, SOUND)
  // A post for a head with no subject is never read (every reader asks `present` first), so it is kept in one
  // canonical form: otherwise each pass would leave a different copy of the facts there and multiply the states.
  pure val absentVerdict: HeadVerdict = { members: Map(), passes: true }
  pure def postAt(f: Facts, h: int, v: HeadVerdict): Posted =
    if (subjectsAt(f, h) != Set()) { present: true, head: h, facts: f, verdict: v }
    else { present: false, head: h, facts: initialFacts, verdict: absentVerdict }
  pure def postAll(f: Facts): int -> Posted = {
    val pf = f
    val v = verdictsOf(pf)
    HEADS.mapBy(h => postAt(pf, h, v.get(h)))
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
  pure def settled(p: PullRequest, result: str, sha: int): PullRequest = {
    ...p, checkResults: results(result), checksHead: sha, unread: p.unread.exclude(Set("checks")),
  }
  pure def reranked(p: PullRequest, priority: int, board: str): PullRequest = { ...p, rank: { ...p.rank, known: true, priority: priority, boardRank: board } }
  pure def relinked(p: PullRequest, hasIssue: bool, project: str): PullRequest = { ...p, rank: if (hasIssue) rank(1, project, "U") else noIssue }
  pure def blocking(p: PullRequest, blocks: Set[str], finished: bool): PullRequest = { ...p, rank: { ...p.rank, blocks: blocks, finished: finished } }
  pure def dequeued(prs: int -> PullRequest, removed: Set[int]): int -> PullRequest = prs.keys().mapBy(n => {
    val p = prs.get(n)
    { ...p, queued: if (removed.contains(n)) false else p.queued }
  })
  // A failed read is Dispatch's own write, so no transport loses it: Dispatch's facts and the inputs change together.
  // A refused stack read leaves the membership unread (plan-window:307), here the stack fact itself. A failed read of
  // an issue's rank, its link, or its blocked_by facts leaves the delivery rank unread.
  pure def unreadIn(f: Facts, n: int, kind: str, pair: (int, int)): Facts =
    if (kind == "rank" or kind == "issue" or kind == "blocked-by") { ...f, prs: f.prs.setBy(n, p => { ...p, rank: { ...p.rank, known: false, unread: kind } }) }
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
  // It carries no review, head, check, rank or stack fact missing from Dispatch's records.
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
    PRS.filter(n => chainOf(f, n).reach.intersect(removed) != Set())
  def budget(event: str): bool = state.counts.get(event) < 1
  def lossAllowed(delivered: bool): bool = delivered or state.counts.get("lost") < 1
  // The state before any step: posts computed from f, Dispatch's records equal to f, and an evaluation pending.
  pure def startState(f: Facts, queue: List[int]): State = {
    facts: f, recorded: f, posted: postAll(f), queue: queue, groups: List(),
    pending: PRS, ownPush: Set(), counts: EVENTS.mapBy(_ => 0),
    entered: false, wasHeld: Set(), freed: false, landed: Set(), stackLanded: false,
    badEntry: false, raceEntry: false, badWindowExit: false, lastExit: emptyExit, tailPending: false, capStarted: enforcedCap(f) > 0,
  }
  // The model's start.
  action init = all { state' = startState(initialFacts, List()) }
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
  // A `pr.<n>.checks` event at GitHub's head (plan-window:283) carries each required check's result there: passed,
  // failed, still running (a re-run), or missing (not run). checks is the settlement, passed or failed.
  action reportChecks(n: int, result: str, delivered: bool): bool = all {
    budget("checks"), lossAllowed(delivered), CHECK_RESULTS.contains(result),
    val sha = state.facts.prs.get(n).head
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => settled(p, result, sha)) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => settled(p, result, sha)) }
    state' = record(touched(state, "checks"), f, r, delivered),
  }
  action checks(n: int, failed: bool, delivered: bool): bool = reportChecks(n, if (failed) "failed" else "passed", delivered)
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
  // On GitHub the new head's required checks run. The `synchronize` envelope writes the head and takes the request out
  // of the queue (plan-window:285); Dispatch keeps the older head's checks until a checks event or the reconcile.
  // forward means this head adds only a merge of the base, not an own commit or an own edit in a clean merge.
  // resolved records a conflict resolution for trace/Git construction only; it never stops an approval carrying.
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
    val resolutions = if (forward) (if (resolved) old.resolvedFrom.union(carried) else old.resolvedFrom) else Set()
    val f = { ...s.facts, conflicts: conflicts, prs: s.facts.prs.setBy(n, p => {
      ...p, head: h, factsHead: h, checksHead: h, checkResults: results("running"), carriedFrom: carried, resolvedFrom: resolutions,
      baseConflict: baseConflictAt(s.facts, h),
    }) }
    // The worker answers for commits: at the base Dispatch holds, its answers follow GitHub's when that base is GitHub's.
    val answers = if (state.recorded.base == state.facts.base) conflicts else state.recorded.conflicts
    val answered = { ...state.recorded, conflicts: answers }
    val r = { ...answered, prs: answered.prs.setBy(n, p => {
      ...p, head: h, factsHead: h, queued: false, carriedFrom: carried, resolvedFrom: resolutions,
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
  // R19: Dispatch's blocked_by links and an issue's status are its own records, which wake the evaluator. n's issue
  // becomes a start prerequisite of q's issue, as q's issue's blocked_by names it (none when q is n or has no issue),
  // and finished or not.
  action changeBlocking(n: int, q: int, finished: bool): bool = all {
    budget("blocking"),
    val dependant = state.facts.prs.get(q).rank
    val blocks = if (q == n or not(dependant.hasIssue)) Set() else Set(dependant.issueKey)
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => blocking(p, blocks, finished)) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => blocking(p, blocks, finished)) }
    state' = record(touched(state, "blocking"), f, r, true),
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
  // A failed read of n's rank, issue link or blocked_by facts, of its reviews or checks, or of the conflict answer for
  // the pair the evaluator asks about n and q: the heads Dispatch holds for them.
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
  // A configured cap opens no tail window while optional. Its first enforcement consumes the opportunity even
  // during give-way, so recovering or requiring the check again never opens a second window.
  pure def firstEnforcement(s: State, f: Facts): State = {
    val first = not(s.capStarted) and enforcedCap(f) > 0
    { ...s, capStarted: s.capStarted or first,
      tailPending: (s.tailPending or first) and not(givesWay(f)) }
  }
  action configureCap(c: int): bool = all {
    budget("cap"), state.facts.queueCap == 0, CAPS.contains(c),
    val f = { ...state.facts, queueCap: c }
    val r = { ...state.recorded, queueCap: c }
    state' = firstEnforcement(record(touched(state, "cap"), f, r, true), r),
  }
  // A successful complete reconcile observes changed base rules, including readRules. This is not a lost
  // webhook or a default for missing rules. Two changes exercise both directions without changing old budgets.
  action changeWindowRequired(required: bool): bool = all {
    state.counts.get("window-required") < WINDOW_REQUIRED_CHANGES, state.facts.windowRequired != required,
    val f = readGitHub({ ...state.facts, windowRequired: required })
    val s = record(touched(state, "window-required"), f, f, true)
    state' = firstEnforcement(s, { ...f, readAge: state.facts.readAge }),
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
  // The Go replays' rank control (Verification v33, c-conformance and c-sequence): the verdicts the model's own
  // definitions give on facts f, at each head a subject of f is at, under CODE_RANK, the retained old comparator
  // (code); under CODE_RANK with two projects' issues of one priority ordered by
  // board rank (oneOrder); under RANK_RULE with no blocked_by rule and two issues at one board place equal (ownBoard);
  // and under RANK_RULE with no blocked_by rule (ownRank). A replay counts a difference between the code and a post on f
  // as a known failure of the rank only where the code gives the code verdict there; any other difference fails it. The
  // first of oneOrder, ownBoard, ownRank and the post that differs from the one before names the gap the failure comes
  // from: two projects' issues of one priority ranked equal, priority first, two issues at one board place ranked equal,
  // or no blocked_by rule.
  // The replays' modules record it beside the model's state (packages/envoy/internal/dispatch/mergewindow/testdata).
  // No property, action or start reads it.
  pure def rankControlAt(f: Facts): RankControl = {
    val heads = HEADS.filter(h => subjectsAt(f, h).size() > 0)
    val code = verdictsUnder(CODE_RANK, f)
    val oneOrder = verdictsUnder({ ...CODE_RANK, projectsTie: false }, f)
    val ownBoard = verdictsUnder({ ...RANK_RULE, blockedBy: false, byCreation: false }, f)
    val ownRank = verdictsUnder({ ...RANK_RULE, blockedBy: false }, f)
    { present: true, facts: f, code: heads.mapBy(h => code.get(h)), oneOrder: heads.mapBy(h => oneOrder.get(h)),
      ownBoard: heads.mapBy(h => ownBoard.get(h)), ownRank: heads.mapBy(h => ownRank.get(h)) }
  }
  // The rank control of the facts an evaluation of state s posts (evaluationFacts), or none where s owes no evaluation:
  // a state's posts are the last evaluation's, so a replay keeps their control until the posts change.
  pure def rankControlOf(s: State): RankControl =
    if (s.pending.size() > 0) rankControlAt(evaluationFacts(s))
    else { present: false, facts: initialFacts, code: Map(), oneOrder: Map(), ownBoard: Map(), ownRank: Map() }

  // Only this call site is changed by planted faults. The properties never read its altered input.
  action evaluate = evaluateWith(SOUND)
  action evaluateWith(faults: Faults): bool = all {
    state.pending.size() > 0, not(faults.ownPushOnly) or state.ownPush.size() > 0,
    val f = evaluationFacts(state)
    val input = { ...f,
      windowRequired: f.windowRequired or faults.capWhileOptional,
      prs: PRS.mapBy(n => {
        val p = f.prs.get(n)
        { ...p,
          // approvalOnly reads every required check as passed at the head: readiness by approval alone.
          checkResults: if (faults.approvalOnly) results("passed") else p.checkResults,
          checksHead: if (faults.approvalOnly and p.checksHead != 0) p.head else p.checksHead,
          rank: if (faults.unreadAsNone and p.rank.unread == "issue") noIssue else p.rank,
          baseConflict: p.baseConflict and not(faults.baseConflictReady),
          // topLayerOnly reads every base as the trunk, so every landing run is the subject alone;
          // noStacks reads no stack at all, so the layers of one stack count against each other.
          baseRef: if (faults.topLayerOnly or faults.noStacks) TRUNK else p.baseRef,
          stack: if (faults.noStacks) 0 else p.stack,
        }
      }),
      conflicts: if (faults.ignoreConflicts) tuples(HEADS, HEADS) else f.conflicts,
    }
    val cx = ctxWith(input, faults)
    val verdicts = verdictsIn(input, cx, faults)
    val posted = HEADS.mapBy(h => {
      val v = verdicts.get(h)
      // Negative control: keep readiness, directional conflicts and stack exclusions, but ignore rank.
      val judged = if (faults.lowerRankHolds) {
        val members = v.members.keys().mapBy(n => {
          val own = v.members.get(n)
          val lower = PRS.filter(q => and {
            q != n, holds(f.prs.get(q)), not(f.prs.get(q).queued), f.prs.get(q).head != h,
            not(rankedAbove(cx, q, n)), f.conflicts.contains((h, f.prs.get(q).head)),
            not(oneStack(f, cx.cs, n, q)), openAt(f, h).forall(m => not(stackMates(f, cx.cs, m, q))),
          })
          { ...own, kind: if (lower != Set()) "held" else own.kind, holders: own.holders.union(lower) }
        })
        { ...v, members: members, passes: v.passes and members.keys().forall(n => members.get(n).holders == Set()) }
      } else v
      // Negative control: refresh the snapshot but never replace a previously posted conflict hold.
      val kept = state.posted.get(h)
      val sticky = faults.neverReleaseHolder and kept.present and
        kept.verdict.members.keys().exists(n => kept.verdict.members.get(n).holders != Set())
      if (not(faults.ownPushOnly) or state.ownPush.exists(n => f.prs.get(n).head == h))
        postAt(f, h, if (sticky) kept.verdict else judged)
      else kept
    })
    val held = heldMembers(posted)
    val freed = state.freed or state.wasHeld.exclude(held).size() > 0
    val evaluated = {
      ...state, posted: posted, lastExit: emptyExit,
      facts: { ...state.facts, unreadConflicts: f.unreadConflicts }, recorded: f,
      pending: if (f.unreadConflicts.size() > 0) PRS else Set(), ownPush: Set(),
      // Once a held member is freed, the witness someFreed holds for good and the held members are no longer
      // needed, so they are dropped: a behavior's past holds no longer tell apart states that are otherwise equal.
      wasHeld: if (freed) Set() else state.wasHeld.union(held), freed: freed,
    }
    val nextState = if (faults.dequeue) {
      val removed = dropQueued(evaluated, PRS, "window", "window")
      { ...removed, recorded: readQueueMembership(removed.facts, removed.recorded) }
    } else evaluated
    state' = watched(state, nextState, false),
  }
  // The window reconcile (plan-window:300-307) and the delivery reconcile's head pass (delivery/reconcile.go,
  // reconcilePullRequestHeads) read GitHub every 5 minutes, and Dispatch's own records with them. A read records
  // GitHub's facts and clears the unread entries it covers; a read that fails is failedRead. A complete read renews
  // the repository's read age (R8), which no partial read renews.
  pure def readGitHub(f: Facts): Facts = { ...f, readAge: 0, everRead: true,
    prs: f.prs.keys().mapBy(n => {
      val p = f.prs.get(n)
      { ...p, unread: Set(), stackKnown: true, rank: { ...p.rank, known: true, unread: "" } }
    }) }
  action reconcile = reconcileWith(SOUND)
  action reconcileWith(faults: Faults): bool = all {
    state.recorded != state.facts or readGitHub(state.facts) != state.facts,
    val f = readGitHub(state.facts)
    val observed = { ...state, facts: f, recorded: f, pending: PRS, lastExit: emptyExit }
    val nextState = if (faults.reconcileDequeue) {
      val removed = dropQueued(observed, PRS, "window", "window")
      { ...removed, recorded: readQueueMembership(removed.facts, removed.recorded) }
    } else observed
    state' = watched(state, nextState, false),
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
      not(checkFailed(p)) }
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
    and { subject(p), not(p.queued), not(checkFailed(p)),
      runMergeable(state.facts, n),
      layersOf(chainOf(state.facts, n).layers).forall(x => {
        val h = state.facts.prs.get(x).head
        state.posted.get(h).present and state.posted.get(h).verdict.passes }) }
  }
  def eligible(n: int): bool = admissible(n) and ready(state.facts.prs.get(n))
  // GitHub adds every layer of the run to the queue in order ("Merging through a merge queue").
  // A delivered `enqueued` envelope wakes a successful whole-queue read. Admission and race classification
  // use the pre-entry snapshot, before that read; it cannot undo a race GitHub already admitted.
  action enter(n: int, delivered: bool): bool = enterWith(n, delivered, SOUND)
  action enterWith(n: int, delivered: bool, faults: Faults): bool = all {
    admissible(n), lossAllowed(delivered),
    // Negative control: collapse the approval that makes 2's passing post stale and its entry into one step.
    val s = if (faults.approveAndEnter and PRS.contains(1) and n == 2 and budget("approve")) {
      val f = { ...state.facts, prs: state.facts.prs.setBy(1, p => approved(p, p.head)) }
      val r = { ...state.recorded, prs: state.recorded.prs.setBy(1, p => approved(p, p.head)) }
      record(touched(state, "approve"), f, r, true)
    } else state
    val cx = ctxOf(s.facts)
    val chain = cx.cs.get(n)
    val layers = layersOf(chain.layers)
    val entering = layers.filter(x => not(s.facts.prs.get(x).queued))
    val verdicts = verdictsIn(s.facts, cx, SOUND)
    val truth = layers.forall(x => verdicts.get(s.facts.prs.get(x).head).passes)
    // Negative control: acknowledge the entry and deliver its wakeup, but lose GitHub's queue write.
    val f = { ...s.facts, prs: s.facts.prs.keys().mapBy(m =>
      { ...s.facts.prs.get(m), queued: s.facts.prs.get(m).queued or (not(faults.loseEntry) and entering.contains(m)) }) }
    val r = readQueueMembership(f, s.recorded)
    state' = {
      ...record(s, f, r, delivered),
      queue: if (faults.loseEntry) s.queue else s.queue.concat(chain.layers.select(x => entering.contains(x))),
      entered: true, lastExit: emptyExit,
      // An entry ends the time the one tail removal may run: entries made under the cap never leave by it (R26).
      tailPending: false,
      badEntry: s.badEntry or layers.exists(x => {
        val h = s.facts.prs.get(x).head
        current(s, h) and not(verdicts.get(h).passes) }),
      raceEntry: s.raceEntry or not(truth),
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
  // It runs only while first enforcement is pending, and only while the base requires merge-window. Setting a cap
  // while optional does not start it. Entry, give-way or the operation closes it; recovery opens no second window.
  // Nothing leaves while the repository gives way or was never read completely, as the code's plan
  // lists nothing while the repository's facts are not read. The model takes the plan from GitHub's queue itself; the
  // code's plan reads Dispatch's last read of the queue, which it refuses while that read is old or torn (a gap).
  pure def tailRemovalAllowed(s: State): bool =
    and { enforcedCap(s.recorded) > 0, s.tailPending, s.recorded.everRead, not(givesWay(s.recorded)) }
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
  // Every window action passes its final assigned record through this one monitor.
  // Environment and GitHub actions do not: their queue removals are not window steps.
  pure def watched(pre: State, post: State, tailStep: bool): State =
    { ...post, badWindowExit: pre.badWindowExit or not(windowExitAllowed(pre, post, tailStep)) }
  action removeTail: bool = all {
    tailRemovalAllowed(state),
    val removed = tailBehindBuilds(state)
    val s = { ...state, facts: { ...state.facts, prs: dequeued(state.facts.prs, removed) },
      queue: state.queue.select(n => not(removed.contains(n))),
      lastExit: { members: removed, cause: "window-tail", actor: "window" } }
    val nextState = { ...record(s, s.facts, readQueueMembership(s.facts, state.recorded), true), tailPending: false }
    state' = watched(state, nextState, true),
  }
  // The environment's actions, including the queue cap's setting, the read gap and the blocked_by facts.
  action environment: bool = {
    nondet delivered = Set(true, false).oneOf()
    any {
      { nondet n = PRS.oneOf() approve(n, delivered) },
      { nondet n = PRS.oneOf() dismiss(n, delivered) },
      { nondet n = PRS.oneOf() nondet result = CHECK_RESULTS.oneOf() reportChecks(n, result, delivered) },
      { nondet n = PRS.oneOf() nondet forward = Set(true, false).oneOf()
        nondet resolved = (if (forward) Set(true, false) else Set(false)).oneOf()
        nondet nextHead = HEADS.oneOf() push(n, forward, resolved, nextHead, delivered) },
      { nondet n = PRS.oneOf() nondet priority = Set(0, 1, 5).oneOf()
        nondet board = Set("B", "U", "V", "a").oneOf() changeRank(n, priority, board) },
      { nondet n = PRS.oneOf() nondet hasIssue = Set(true, false).oneOf()
        nondet project = Set("A", "B").oneOf() changeIssue(n, hasIssue, project) },
      { nondet n = PRS.oneOf() nondet q = PRS.oneOf() nondet finished = Set(true, false).oneOf() changeBlocking(n, q, finished) },
      { nondet n = PRS.oneOf() closePR(n, delivered) },
      { nondet n = PRS.oneOf() reopen(n, delivered) },
      { nondet n = PRS.oneOf() nondet q = PRS.oneOf()
        nondet kind = Set("rank", "issue", "blocked-by", "reviews", "checks", "conflict", "stack").oneOf() failedRead(n, kind, q) },
      { nondet n = PRS.oneOf() nondet base = Set("main", "p1", "p2", "p3", "p4").oneOf()
        nondet stack = Set(0, 1).oneOf() restack(n, base, stack, delivered) },
      { nondet n = PRS.oneOf() removeByPerson(n, delivered) },
      { nondet n = PRS.oneOf() nondet conflicted = Set(true, false).oneOf() changeBaseConflict(n, conflicted, delivered) },
      mainMoves(delivered),
      { nondet c = CAPS.oneOf() configureCap(c) },
      { nondet required = Set(true, false).oneOf() changeWindowRequired(required) },
      readGap,
    }
  }
  action stutter = all { state' = state }
  // One step of the full model.
  action step: bool =
    any { environment, evaluate, reconcile, enterAny, build, resolveGroup, mergeGroup, ejectGroup, removeTail, stutter }

  // History flags are captured on the firing step, not checked against an exit label that can lag. A window step
  // removes no queue entry but the one tail removal (windowExitAllowed), during a give-way too.
  val entryRespectsCurrent = not(state.badEntry)
  val windowNeverDequeues = not(state.badWindowExit)
  // R8: the properties of the holds that keep a request out of the queue read a current post outside a give-way, since
  // none of those holds applies during one.
  pure def holdChecked(s: State, h: int): bool = current(s, h) and not(givesWay(s.facts))
  // Every conflict holder is ready.
  val holdersReady = HEADS.forall(h => holdChecked(state, h) implies state.posted.get(h).verdict.members.keys().forall(n =>
    state.posted.get(h).verdict.members.get(n).holders.forall(q => ready(state.facts.prs.get(q)))))
  // The rank sets a verdict of n compares changes against: the ranks of its run when a layer of the run is
  // ready, or, with no ready layer in the run, each layer's own effective ranks (R7).
  pure def judgedRankSets(f: Facts, cx: Ctx, n: int): Set[Set[DeliveryRank]] = {
    val runRanks = runRanksIn(f, cx, n)
    if (runRanks.size() > 0) Set(runRanks) else layersOf(cx.cs.get(n).layers).map(x => cx.er.get(x))
  }
  // The requests member n's verdict was judged for under evaluateHeadIn's sound rule: n itself when no request at h
  // is ready, n is queued, n's own stack, rank or readiness fact is unread (subjectUnread), or the repository cannot
  // be judged as a whole (wholeRepoKind); otherwise h's top ready requests (R6). A member keeping its own verdict
  // was judged by judgeIn at its own run's ranks. This follows the unread-fact rule R8 and
  // evaluateHeadIn, not the planted perMember fault, which keeps every member's own verdict.
  pure def judgedFor(f: Facts, cx: Ctx, h: int, n: int): Set[int] = {
    val tops = topsIn(f, cx, h)
    val keepsOwn = or { tops.size() == 0, f.prs.get(n).queued, subjectUnread(f, cx, n), wholeRepoKind(f, SOUND) != "" }
    if (keepsOwn) Set(n) else tops
  }
  // q ranks strictly above every rank of rs by effective rank, with the same unread guard as verdict comparisons.
  pure def rankedAboveAll(cx: Ctx, q: int, rs: Set[DeliveryRank]): bool =
    ranksAbove(cx.rule, cx.er.get(q), rs)
  // q ranks strictly above n by effective rank.
  pure def rankedAbove(cx: Ctx, q: int, n: int): bool = rankedAboveAll(cx, q, cx.er.get(n))
  // q is an entry already in the merge queue, as the facts are: R25's holder, of any rank, for its stay.
  pure def inQueue(f: Facts, q: int): bool = f.prs.get(q).queued
  // Holder q of member n at head h is an entry already in the merge queue (R25), or ranks strictly above, by
  // effective rank, every rank of a set that the verdict was judged at (judgedFor): of one top ready request at the
  // head (with tied tops each is held, each by a holder above it), or of the member where it keeps its own verdict
  // (R8, evaluateHeadIn), and for a stack the ranks of its run (R7).
  pure def holderHigherIn(f: Facts, cx: Ctx, h: int, n: int, q: int): bool = or {
    inQueue(f, q),
    judgedFor(f, cx, h, n).exists(m => judgedRankSets(f, cx, m).exists(rs => rankedAboveAll(cx, q, rs))),
  }
  pure def holderHigher(f: Facts, h: int, n: int, q: int): bool = { val cx = ctxOf(f) holderHigherIn(f, cx, h, n, q) }
  // Holder q of member n at head h receives the conflict from a layer that the merge of a pull request the
  // verdict was judged for lands: its landing run (R7), its own head outside a stack.
  // judgedFor follows evaluateHeadIn: use the member where it keeps its own verdict (R8), else the head's tops.
  pure def holderConflictsIn(f: Facts, cx: Ctx, h: int, n: int, q: int): bool =
    judgedFor(f, cx, h, n).exists(m => layersOf(cx.cs.get(m).layers).exists(x =>
      f.conflicts.contains((f.prs.get(x).head, f.prs.get(q).head))))
  pure def holderConflicts(f: Facts, h: int, n: int, q: int): bool = { val cx = ctxOf(f) holderConflictsIn(f, cx, h, n, q) }
  // R7: holder q of member n at head h is outside the stack of a pull request the verdict was judged for, so the
  // layers of one stack hold nothing against each other; and (version 19) q is a stack mate, by facts read now,
  // of no open pull request at h, so another pull request at a layer's head imports no holder from that layer's
  // stack. A stack that was not read gives no such exclusion, so it is not asked of one here.
  // judgedFor follows evaluateHeadIn: use the member where it keeps its own verdict (R8), else the head's tops.
  pure def holderOutsideStacksIn(f: Facts, cx: Ctx, h: int, n: int, q: int): bool =
    and { judgedFor(f, cx, h, n).exists(m => not(oneStack(f, cx.cs, m, q))), openAt(f, h).forall(m => not(stackMates(f, cx.cs, m, q))) }
  pure def holderOutsideStacks(f: Facts, h: int, n: int, q: int): bool = { val cx = ctxOf(f) holderOutsideStacksIn(f, cx, h, n, q) }
  // n holds others (ready, and landing on the default branch, so a subject with a posted verdict) and no pull
  // request that holds others ranks strictly above it by effective rank. A ready pull request on another
  // trunk holds nobody and gets no verdict, so it is on neither side of this.
  pure def isTop(f: Facts, cx: Ctx, n: int): bool =
    holds(f.prs.get(n)) and PRS.forall(q => not(holds(f.prs.get(q))) or not(rankedAbove(cx, q, n)))
  pure def topIn(f: Facts, n: int): bool = { val cx = ctxOf(f) isTop(f, cx, n) }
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
  // holds it at any rank for its stay.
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
  // queued stay of R4, where the one check stays successful whatever its aliases show,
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
  // R26, outside a give-way: no window step lets a request in while the queue holds as many entries as its cap, so no
  // current post passes at a head where no request is queued. A head where a request is queued keeps its check a
  // success for that stay (R4), and that request already counts among the queue's entries, as R26 counts every
  // entry. The property reads the head's one check, which lets every request at it in, not a member's kind: a head the
  // cap does not judge can show a Free member and still fail on another.
  val capRespected = HEADS.forall(h => and {
      holdChecked(state, h), enforcedCap(state.facts) > 0, not(queuedAt(state.facts, h)), state.posted.get(h).verdict.passes,
    } implies queueLength(state.facts) < enforcedCap(state.facts))
  // A head's request of kind k on its post.
  pure def postsKind(s: State, h: int, k: str): bool =
    s.posted.get(h).verdict.members.keys().exists(n => s.posted.get(h).verdict.members.get(n).kind == k)
  // Independent observation: with the check optional, every current post equals the other rules' verdict,
  // computed without the cap walk. The existing transition monitor also forbids optional tail dequeues.
  val capApplicability = windowNeverDequeues and {
    val f = state.facts
    val cx = ctxOf(f)
    val judged = judgedIn(f, cx, SOUND)
    HEADS.forall(h => (not(f.windowRequired) and current(state, h)) implies
      state.posted.get(h).verdict == evaluateHeadFrom(f, cx, h, SOUND, judged))
  }
  // The heads among cands whose runs can land: every layer below a request at it, at another head and not queued, is
  // at a head where a request is queued or at a head of cands whose run can land too. Under R26,
  // a layer whose run waits for a lower layer that is not freed is not freed by every other rule,
  // since R7 judges a stack by the run it would land, which cannot land then.
  // A greatest fixed point over the heads (README, "The queue cap and the read gap").
  pure def capLands(f: Facts, cx: Ctx, cands: Set[int]): Set[int] =
    HEADS.fold(cands, (acc, _) => acc.filter(h => capBelow(f, cx, h).forall(x => {
      val hx = f.prs.get(x).head
      queuedAt(f, hx) or acc.contains(hx)
    })))
  // The heads freed with head g's run: g and, transitively, each head of cands of a layer below a request at one.
  pure def capRunFrom(f: Facts, cx: Ctx, cands: Set[int], g: int): Set[int] =
    HEADS.fold(Set(g), (acc, _) =>
      acc.union(acc.map(y => capBelow(f, cx, y).map(x => f.prs.get(x).head)).flatten().intersect(cands)))
  // The rank pairs head h's entry is ordered by, as #7693's capOrder orders capCandidate.sources by
  // deliveryrank.CompareRanked: for each source of h's places, a layer h takes places at (capLayersAt)
  // or a ready upper layer that lends one of them its rank (lendersOf), one pair of its effective rank as a source
  // (capSourceRanks) and its own rank. The property orders these pairs itself (entryAbove); it reads no cap order.
  pure def capEntryOf(f: Facts, cx: Ctx, h: int): Set[(DeliveryRank, DeliveryRank)] = {
    val layers = capLayersAt(f, cx, h)
    PRS.filter(s => layers.contains(s) or layers.exists(x => lendersOf(f, cx.cs, x).contains(s)))
      .map(s => capSourceRanks(f, cx, s).map(e => (e, f.prs.get(s).rank))).flatten()
  }
  // Entry e is above entry d in R1's total order: every pair of d was read, and one pair of e that was read is above
  // each of them by its effective rank, or at one effective rank by its own rank. A rank not read is above none and
  // below none.
  pure def entryAbove(e: Set[(DeliveryRank, DeliveryRank)], d: Set[(DeliveryRank, DeliveryRank)]): bool =
    d != Set() and d.forall(q => q._1.known and q._2.known) and e.exists(p => and {
      p._1.known, p._2.known,
      d.forall(q => compareRank(p._1, q._1) == -1 or (compareRank(p._1, q._1) == 0 and compareRank(p._2, q._2) == -1)),
    })
  // Head x goes ahead of head g in the order the cap gives places, the code's (queuecap.go, capOrder and admit), at
  // the entries given: a head with a ready request before one with none; then by R1's total order of their entries,
  // effective rank, then own rank (entryAbove); between two heads neither is above, the one
  // that became ready first, then the lower number. The model records no time of readiness, so the number orders
  // them, and only where every head of cands above x is above g too: a head above x alone goes before x and may let g
  // go before both.
  pure def capAhead(f: Facts, entries: int -> Set[(DeliveryRank, DeliveryRank)], cands: Set[int], x: int, g: int): bool =
    if (capReadyAt(f, x) != capReadyAt(f, g)) capReadyAt(f, x)
    else entryAbove(entries.get(x), entries.get(g)) or and {
      not(entryAbove(entries.get(g), entries.get(x))), headNumber(f, x) < headNumber(f, g),
      cands.forall(y => and { capReadyAt(f, y) == capReadyAt(f, x), entryAbove(entries.get(y), entries.get(x)) }
        implies entryAbove(entries.get(y), entries.get(g))),
    }
  // R26, outside a give-way: free places go by effective rank, then own rank, then the earliest ready, then the
  // number, and the first head that does not fit stops every head after it. So no
  // request is freed by the cap while a request ahead of it in that order (capAhead), which every other rule frees,
  // waits for the cap. A request is freed by the cap at a head the cap judges (capCandidate: every other rule frees
  // each request at it, by the definitions' verdict for the current facts, evaluateHeadIn, which applies no cap), with
  // its run: a lower layer is freed with the run of a layer above it, so it is checked at the place of a head whose
  // run frees it (capRunFrom), that head freed too. A request that waits for the cap counts only where its run can
  // land (capLands, (a)). A head's entry is the one it takes places at (capEntryOf: R6's top ready request, R7's run).
  // Two requests freed for two places enter in either order, since no one waits. The property reads the posted
  // verdicts and the definitions of every other rule; it does not run the cap's walk (capIn).
  val capByRank = enforcedCap(state.facts) == 0 or givesWay(state.facts) or {
    val cx = ctxOf(state.facts)
    val judged = judgedIn(state.facts, cx, SOUND)
    val others = HEADS.mapBy(x => evaluateHeadFrom(state.facts, cx, x, SOUND, judged))
    val cands = HEADS.filter(x => capCandidate(state.facts, others, x))
    val entries = cands.mapBy(x => capEntryOf(state.facts, cx, x))
    val waiting = capLands(state.facts, cx, cands)
      .filter(x => holdChecked(state, x) and postsKind(state, x, "waits-for-cap"))
    cands.forall(h => and { holdChecked(state, h), postsKind(state, h, "free") } implies cands.exists(g => and {
      holdChecked(state, g), postsKind(state, g, "free"), capRunFrom(state.facts, cx, cands, g).contains(h),
      waiting.forall(x => not(capAhead(state.facts, entries, cands, x, g))),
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
  val capSafety = and { capRespected, capByRank, capApplicability, giveWayOnlyPastReadGap }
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
  // A request that holds others and that no such request ranks strictly above by effective rank (topIn).
  def top(n: int): bool = topIn(state.facts, n)
  // A top ready request whose run GitHub would merge, the window's own check apart: the stack base's rules
  // hold for every layer below it.
  def topReady(n: int): bool = top(n) and runMergeable(state.facts, n)

  def namesHolder(p: int, q: int): bool = HEADS.exists(h => {
    val v = state.posted.get(h)
    and { v.present, v.verdict.members.keys().contains(p), v.verdict.members.get(p).holders.contains(q) }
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
}
