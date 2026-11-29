/// The entry window; stacks and implementation conformance are separate models/tests.
/// `plan-window:N` cites line N of dispatch://INFRA-6534/artifact/plan-window-md@v6.
module merge_window {
  pure val PRS = Set(1, 2, 3, 4)
  pure val HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)
  pure val REQUIRED = Set("ci-ok")
  // GitHub builds at most BUILD_LIMIT groups at once and merges at most MERGE_LIMIT requests from a passed group.
  pure val BUILD_LIMIT = 3
  pure val MERGE_LIMIT = 2
  // One of each environment event per behavior. A passed group result is not counted: a group passes at most once,
  // and groups are built again only after a queue change, of which a behavior has finitely many.
  pure val EVENTS = Set("push", "approve", "dismiss", "checks", "rank", "issue", "close", "reopen", "unread", "group-failed", "group-timed-out", "person", "lost", "main")

  type DeliveryRank = { known: bool, unread: str, hasIssue: bool, issueKey: str, project: str, priority: int, boardRank: str }
  // checksHead 0 is the code's ChecksHead "": no checks fact. unread holds "reviews" and "checks" (plan-window:96).
  type PullRequest = {
    number: int, head: int, factsHead: int, headRef: str, baseRef: str,
    draft: bool, queued: bool, status: str, approvals: Set[int], carriedFrom: Set[int],
    failedChecks: Set[str], checksHead: int, stack: int, stackKnown: bool,
    rank: DeliveryRank, unread: Set[str],
  }
  // conflicts: the conflict worker's answers at base, for every pair (change head, protected head).
  // unreadConflicts: the pairs whose answer failed in the evaluator's pass.
  type Facts = { prs: int -> PullRequest, conflicts: Set[(int, int)], unreadConflicts: Set[(int, int)], base: int }
  type Readiness = { ready: bool, unread: str }
  type PullRequestVerdict = { number: int, kind: str, holders: Set[int], unread: Set[str] }
  type HeadVerdict = { members: int -> PullRequestVerdict, passes: bool }
  type Posted = { present: bool, head: int, facts: Facts, verdict: HeadVerdict }
  type Exit = { members: Set[int], cause: str, actor: str }
  type Group = { members: List[int], result: str }
  // facts: the window's inputs as they are: GitHub's facts, Dispatch's ranks and issue links, and failed reads.
  // recorded: the facts Dispatch holds and the evaluator reads. A lost GitHub event is missing from them
  // until the reconcile reads GitHub. The properties compare posted verdicts with facts.
  type State = {
    facts: Facts, recorded: Facts, posted: int -> Posted, queue: List[int], groups: List[Group],
    pending: Set[int], ownPush: Set[int], counts: str -> int,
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

  // plan-window:16 and :171-172: an approval at the head (or carried to it) with no required check failed at
  // that head, or a place in the queue. "A fact Ready needs and cannot read gives Unread, never Ready": the
  // rows of TestReadyPullRequest, plan-window:311-325. A pull request with no approval at its head needs no
  // checks fact, so an unread one gives no Unread; the reconcile reads checks only for a pull request approved
  // at its head or queued (plan-window:305). Checks read at an older head show no failure at this head
  // (plan-window:314).
  pure def readiness(p: PullRequest): Readiness =
    if (p.status != "open") { ready: false, unread: "" }
    else if (p.queued) { ready: true, unread: "" }
    else if (p.factsHead != p.head) { ready: false, unread: "state" }
    else if (p.unread.contains("reviews")) { ready: false, unread: "reviews" }
    else if (not(p.approvals.exists(h => h == p.head or p.carriedFrom.contains(h)))) { ready: false, unread: "" }
    else if (p.checksHead == 0 or p.unread.contains("checks")) { ready: false, unread: "checks" }
    else { ready: p.checksHead != p.head or p.failedChecks.intersect(REQUIRED).size() == 0, unread: "" }
  pure def ready(p: PullRequest): bool = readiness(p).ready
  pure def unreadState(p: PullRequest): bool = readiness(p).unread != ""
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
  // The conflict worker's possible answers at a new base: the initial edges, none, or every pair of distinct heads.
  // A commit never conflicts with itself: git's merge-tree of two identical commits finds no conflict.
  pure val CATALOG = Set(initialFacts.conflicts, Set(), tuples(HEADS, HEADS).filter(e => e._1 != e._2))
  // plan-window:399-405, `Evaluate`'s steps 3 to 5, with no stacks: every trunk is main. A request at P's own
  // head lands in the same commit, so it never counts against P.
  pure def judge(f: Facts, n: int): PullRequestVerdict = {
    val p = f.prs.get(n)
    // Step 3: a Q counts when it is ready (a holder) or its Readiness.Unread is set, and it is ranked above P
    // or either rank is unknown.
    val relevant = PRS.filter(q => {
      val other = f.prs.get(q)
      and { q != n, other.head != p.head, other.status == "open", ready(other) or unreadState(other),
        not(p.rank.known) or not(other.rank.known) or compareRank(other.rank, p.rank) == -1 }
    })
    val holders = relevant.filter(q => {
      val other = f.prs.get(q)
      and { ready(other), p.rank.known, other.rank.known,
        compareRank(other.rank, p.rank) == -1, f.conflicts.contains((p.head, other.head)),
        not(f.unreadConflicts.contains((p.head, other.head))) }
    })
    // Step 4: a conflict adds an unknown rank and an unread Q's state; a missing answer adds an unread Q's
    // state and any other Q's conflict (plan-window:401-402); a clean answer adds nothing.
    val unread = relevant.map(q => {
      val other = f.prs.get(q)
      val pair = (p.head, other.head)
      if (f.unreadConflicts.contains(pair)) Set(if (unreadState(other)) "state" else "conflict")
      else if (not(f.conflicts.contains(pair))) Set()
      else (if (not(p.rank.known)) Set(p.rank.unread) else Set())
        .union(if (not(other.rank.known)) Set(other.rank.unread) else Set())
        .union(if (unreadState(other)) Set("state") else Set())
    }).flatten()
    if (p.queued) { number: n, kind: "queued", holders: Set(), unread: Set() }
    else { number: n, kind: if (holders.size() > 0) "held" else if (unread.size() > 0) "not-judged" else "free", holders: holders, unread: unread }
  }
  pure def subjectsAt(f: Facts, h: int): Set[int] = PRS.filter(n => f.prs.get(n).head == h and subject(f.prs.get(n)))
  // The ready requests at head h that no ready request at h ranks strictly above: the rank the head is judged at.
  pure def topsAt(f: Facts, h: int): Set[int] = {
    val readyAt = subjectsAt(f, h).filter(n => ready(f.prs.get(n)))
    readyAt.filter(m => not(readyAt.exists(o => and {
      f.prs.get(o).rank.known, f.prs.get(m).rank.known, compareRank(f.prs.get(o).rank, f.prs.get(m).rank) == -1 })))
  }
  pure def verdictScore(v: PullRequestVerdict): int = if (v.kind == "held") 2 else if (v.kind == "not-judged") 1 else 0
  // dispatch://INFRA-6534/spec R6 (version 15): a head that several pull requests share is judged once, at the
  // rank of the highest-ranked ready pull request at it; it is held only by a ready pull request ranked above
  // that one, and every pull request at the head shows that verdict. When none at the head is ready, each keeps
  // its own verdict and the head fails when one is held or Not judged. With tied top requests (equal rank across
  // projects) the head is judged at each: it is held only when every top request is held, which the decided
  // property "the top ready pull request reaches the queue" (topReachesQueue) requires. perMember is the rule
  // before that decision, kept as the control that must deadlock (faults/shared-head-per-member.patch).
  pure def evaluateHeadWith(f: Facts, h: int, perMember: bool): HeadVerdict = {
    val own = subjectsAt(f, h).mapBy(n => judge(f, n))
    val tops = topsAt(f, h)
    val best = tops.fold(2, (s, m) => if (verdictScore(own.get(m)) < s) verdictScore(own.get(m)) else s)
    val atBest = tops.filter(m => verdictScore(own.get(m)) == best)
    val headKind = if (best == 2) "held" else if (best == 1) "not-judged" else "free"
    val headHolders = if (best == 2) atBest.map(m => own.get(m).holders).flatten() else Set()
    val headUnread = if (best == 1) atBest.map(m => own.get(m).unread).flatten() else Set()
    val members = if (perMember or tops.size() == 0) own
      else own.keys().mapBy(n => if (f.prs.get(n).queued) own.get(n)
        else { number: n, kind: headKind, holders: headHolders, unread: headUnread })
    { members: members, passes: members.keys().forall(n => {
      val k = members.get(n).kind
      k == "free" or k == "queued"
    }) }
  }
  pure def evaluateHead(f: Facts, h: int): HeadVerdict = evaluateHeadWith(f, h, false)
  // A post for a head with no subject is never read (every reader asks `present` first), so it is kept in one
  // canonical form: otherwise each pass would leave a different copy of the facts there and multiply the states.
  pure val absentVerdict: HeadVerdict = { members: Map(), passes: true }
  pure def postAt(f: Facts, h: int, v: HeadVerdict): Posted =
    if (subjectsAt(f, h).size() > 0) { present: true, head: h, facts: f, verdict: v }
    else { present: false, head: h, facts: initialFacts, verdict: absentVerdict }
  pure def postAll(f: Facts): int -> Posted = HEADS.mapBy(h => postAt(f, h, evaluateHead(f, h)))
  pure val emptyExit: Exit = { members: Set(), cause: "none", actor: "none" }
  pure def heldMembers(posted: int -> Posted): Set[int] = PRS.filter(n => HEADS.exists(h => {
    val v = posted.get(h)
    and { v.present, v.verdict.members.keys().contains(n), v.verdict.members.get(n).kind == "held" }
  }))

  // Each event's write to one pull request, applied to GitHub's facts and, when delivered, to Dispatch's.
  // An event clears the unread entry for the fact it carries (plan-window:113).
  pure def approved(p: PullRequest, commit: int): PullRequest = { ...p, approvals: p.approvals.union(Set(commit)), unread: p.unread.exclude(Set("reviews")) }
  pure def dismissed(p: PullRequest): PullRequest = { ...p, approvals: Set(), carriedFrom: Set(), unread: p.unread.exclude(Set("reviews")) }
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
  pure def unreadIn(f: Facts, n: int, kind: str, pair: (int, int)): Facts =
    if (kind == "rank" or kind == "issue") { ...f, prs: f.prs.setBy(n, p => { ...p, rank: { ...p.rank, known: false, unread: kind } }) }
    else if (kind == "conflict") { ...f, unreadConflicts: f.unreadConflicts.union(Set(pair)) }
    else { ...f, prs: f.prs.setBy(n, p => { ...p, unread: p.unread.union(Set(kind)) }) }

  // The window's inputs become f. Dispatch records r and its trigger wakes the evaluator (plan-window:113),
  // unless the event is lost: then nothing is recorded or woken, and a later event of another kind does not
  // carry the lost fact. Only the reconcile's read of GitHub records it (plan-window:32-37).
  pure def record(s: State, f: Facts, r: Facts, delivered: bool): State = {
    ...s, facts: f, recorded: if (delivered) r else s.recorded,
    pending: if (delivered) PRS else s.pending,
    counts: if (delivered) s.counts else s.counts.setBy("lost", n => n + 1),
  }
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
  def budget(event: str): bool = state.counts.get(event) < 1
  def lossAllowed(delivered: bool): bool = delivered or state.counts.get("lost") < 1
  // The state before any step: posts computed from f, Dispatch's records equal to f, and an evaluation pending.
  pure def startState(f: Facts, queue: List[int]): State = {
    facts: f, recorded: f, posted: postAll(f), queue: queue, groups: List(),
    pending: PRS, ownPush: Set(), counts: EVENTS.mapBy(_ => 0),
    entered: Set(), wasHeld: Set(), freed: Set(), landed: Set(), badEntry: false, raceEntry: false,
    badWindowExit: false, lastExit: emptyExit,
  }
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
  // A `pr.<n>.checks` settlement at GitHub's head (plan-window:283).
  action checks(n: int, failed: bool, delivered: bool): bool = all {
    budget("checks"), lossAllowed(delivered),
    val sha = state.facts.prs.get(n).head
    val f = { ...state.facts, prs: state.facts.prs.setBy(n, p => settled(p, failed, sha)) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => settled(p, failed, sha)) }
    state' = record(touched(state, "checks"), f, r, delivered),
  }
  // On GitHub the new head's checks run and none has failed. The `synchronize` envelope writes the head and
  // takes the request out of the queue (plan-window:285); its checks wait for a settlement or the reconcile.
  action push(n: int, forward: bool, h: int, delivered: bool): bool = all {
    budget("push"), lossAllowed(delivered), state.facts.prs.get(n).status == "open", h != state.facts.prs.get(n).head,
    nondet edges = CATALOG.oneOf()
    val s = dropQueued(state, Set(n), "head-pushed", "github")
    val conflicts = if (PRS.exists(q => s.facts.prs.get(q).head == h)) s.facts.conflicts
      else s.facts.conflicts.filter(pair => pair._1 != h and pair._2 != h)
        .union(edges.filter(pair => pair._1 == h or pair._2 == h))
    val old = s.facts.prs.get(n)
    val carried = if (forward) old.carriedFrom.union(Set(old.head)) else Set()
    val f = { ...s.facts, conflicts: conflicts, prs: s.facts.prs.setBy(n, p => {
      ...p, head: h, factsHead: h, checksHead: h, failedChecks: Set(), carriedFrom: carried,
    }) }
    // The worker answers for commits: at the base Dispatch holds, its answers follow GitHub's when that base is GitHub's.
    val answers = if (state.recorded.base == state.facts.base) conflicts else state.recorded.conflicts
    val answered = { ...state.recorded, conflicts: answers }
    val r = { ...answered, prs: answered.prs.setBy(n, p => { ...p, head: h, factsHead: h, queued: false, carriedFrom: carried }) }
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
    val s = dropQueued(state, Set(n), "closed", "github")
    val f = { ...s.facts, prs: s.facts.prs.setBy(n, p => { ...p, status: "closed" }) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, p => { ...p, status: "closed", queued: false }) }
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

  // Only this call site is changed by planted faults. The properties never read its altered input.
  action evaluate = evaluateWith(true, false, false, false, false, false)
  action evaluateWith(allEvents: bool, approvalOnly: bool, unreadAsNone: bool, ignoreConflicts: bool, dequeue: bool, perMember: bool): bool = all {
    state.pending.size() > 0, allEvents or state.ownPush.size() > 0,
    // A pass asks every needed conflict question again (plan-window:409). An answer that failed in the last
    // pass is read again now; one that failed since that pass is this pass's failure, and asked again next.
    val asked = HEADS.map(h => state.posted.get(h).facts.unreadConflicts).flatten()
    val markers = state.recorded.unreadConflicts.exclude(asked)
    val f = { ...state.recorded, unreadConflicts: markers }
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
      if (allEvents or state.ownPush.exists(n => f.prs.get(n).head == h)) postAt(f, h, evaluateHeadWith(input, h, perMember))
      else state.posted.get(h))
    val held = heldMembers(posted)
    val s = if (dequeue) dropQueued(state, PRS, "window", "window") else { ...state, lastExit: emptyExit }
    state' = {
      ...s, posted: posted,
      facts: { ...s.facts, unreadConflicts: markers },
      recorded: { ...f, prs: dequeued(f.prs, s.lastExit.members) },
      pending: if (markers.size() > 0) PRS else Set(), ownPush: Set(),
      wasHeld: state.wasHeld.union(held), freed: state.freed.union(state.wasHeld.exclude(held)),
      badWindowExit: state.badWindowExit or state.queue.indices().exists(i => not(s.queue.indices().exists(j => s.queue.nth(j) == state.queue.nth(i)))),
    },
  }
  // The window reconcile (plan-window:300-307) and the delivery reconcile's head pass (delivery/reconcile.go,
  // reconcilePullRequestHeads) read GitHub every 5 minutes. A read records GitHub's facts and clears the unread
  // entries it covers; a read that fails is failedRead.
  pure def readGitHub(f: Facts): Facts = { ...f, prs: f.prs.keys().mapBy(n => {
    val p = f.prs.get(n)
    { ...p, unread: Set(), rank: { ...p.rank, known: true, unread: "" } }
  }) }
  action reconcile: bool = all {
    state.recorded != state.facts or readGitHub(state.facts) != state.facts,
    val f = readGitHub(state.facts)
    state' = { ...state, facts: f, recorded: f, pending: PRS, lastExit: emptyExit },
  }
  def stale: bool = HEADS.exists(h => state.posted.get(h).present and state.posted.get(h).facts != state.facts)
  pure def current(s: State, h: int): bool = s.posted.get(h).present and s.posted.get(h).facts == s.facts
  def admissible(n: int): bool = {
    val p = state.facts.prs.get(n)
    and { subject(p), not(p.queued), p.failedChecks.intersect(REQUIRED).size() == 0,
      state.posted.get(p.head).present, state.posted.get(p.head).verdict.passes }
  }
  def eligible(n: int): bool = admissible(n) and ready(state.facts.prs.get(n))
  // The `enqueued` envelope sets queued (plan-window:285).
  action enter(n: int, delivered: bool): bool = all {
    admissible(n), lossAllowed(delivered),
    val p = state.facts.prs.get(n)
    val truth = evaluateHead(state.facts, p.head).passes
    val f = { ...state.facts, prs: state.facts.prs.set(n, { ...p, queued: true }) }
    val r = { ...state.recorded, prs: state.recorded.prs.setBy(n, q => { ...q, queued: true }) }
    state' = {
      ...record(state, f, r, delivered),
      queue: state.queue.append(n), entered: state.entered.union(Set(n)), lastExit: emptyExit,
      badEntry: state.badEntry or (current(state, p.head) and not(truth)),
      raceEntry: state.raceEntry or not(truth),
    },
  }
  action enter1 = { nondet delivered = Set(true, false).oneOf() enter(1, delivered) }
  action enter2 = { nondet delivered = Set(true, false).oneOf() enter(2, delivered) }
  action enter3 = { nondet delivered = Set(true, false).oneOf() enter(3, delivered) }
  action enter4 = { nondet delivered = Set(true, false).oneOf() enter(4, delivered) }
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
  // GitHub merges the front of a passed group, at most MERGE_LIMIT requests. Its events are each landed
  // request's close and the push to the default branch.
  action mergeGroup: bool = {
    nondet index = state.groups.indices().filter(i => state.groups.nth(i).result == "passed").oneOf()
    nondet edges = CATALOG.oneOf()
    nondet delivered = Set(true, false).oneOf()
    val members = state.groups.nth(index).members
    val merged = members.slice(0, if (members.length() < MERGE_LIMIT) members.length() else MERGE_LIMIT)
    val group = PRS.filter(n => merged.indices().exists(i => merged.nth(i) == n))
    val s = dropQueued(state, group, "landed", "github")
    val f = { ...s.facts, base: s.facts.base + 1, conflicts: edges, prs: s.facts.prs.keys().mapBy(n => {
      val p = s.facts.prs.get(n)
      { ...p, status: if (group.contains(n)) "landed" else p.status }
    }) }
    val r = { ...state.recorded, base: f.base, conflicts: edges, prs: state.recorded.prs.keys().mapBy(n => {
      val p = state.recorded.prs.get(n)
      if (group.contains(n)) { ...p, status: "landed", queued: false } else p
    }) }
    all { lossAllowed(delivered), state' = { ...record(s, f, r, delivered), landed: state.landed.union(group) } }
  }
  action ejectGroup: bool = {
    nondet index = state.groups.indices().filter(i => state.groups.nth(i).result == "failed" or state.groups.nth(i).result == "timed-out").oneOf()
    nondet delivered = Set(true, false).oneOf()
    val group = state.groups.nth(index)
    val removed = Set(group.members.nth(group.members.length() - 1))
    val s = dropQueued(state, removed, if (group.result == "failed") "group-failed" else "group-timed-out", "github")
    val r = { ...state.recorded, prs: dequeued(state.recorded.prs, s.lastExit.members) }
    all { lossAllowed(delivered), state' = record(s, s.facts, r, delivered) }
  }
  action removeByPerson(n: int, delivered: bool): bool = all {
    budget("person"), lossAllowed(delivered), state.queue.indices().exists(i => state.queue.nth(i) == n),
    val s = dropQueued(state, Set(n), "person", "person")
    val r = { ...state.recorded, prs: dequeued(state.recorded.prs, Set(n)) }
    state' = { ...record(touched(s, "person"), s.facts, r, delivered), lastExit: s.lastExit },
  }
  action environment: bool = {
    nondet delivered = Set(true, false).oneOf()
    any {
      { nondet n = PRS.oneOf() approve(n, delivered) },
      { nondet n = PRS.oneOf() dismiss(n, delivered) },
      { nondet n = PRS.oneOf() nondet failed = Set(true, false).oneOf() checks(n, failed, delivered) },
      { nondet n = PRS.oneOf() nondet forward = Set(true, false).oneOf()
        nondet nextHead = HEADS.oneOf() push(n, forward, nextHead, delivered) },
      { nondet n = PRS.oneOf() nondet priority = Set(0, 1, 5).oneOf()
        nondet board = Set("B", "U", "V", "a").oneOf() changeRank(n, priority, board) },
      { nondet n = PRS.oneOf() nondet hasIssue = Set(true, false).oneOf()
        nondet project = Set("A", "B").oneOf() changeIssue(n, hasIssue, project) },
      { nondet n = PRS.oneOf() closePR(n, delivered) },
      { nondet n = PRS.oneOf() reopen(n, delivered) },
      { nondet n = PRS.oneOf() nondet q = PRS.oneOf()
        nondet kind = Set("rank", "issue", "reviews", "checks", "conflict").oneOf() failedRead(n, kind, q) },
      { nondet n = PRS.oneOf() removeByPerson(n, delivered) },
      mainMoves(delivered),
    }
  }
  action stutter = all { state' = state }
  action step = any { environment, evaluate, reconcile, enter1, enter2, enter3, enter4, build, resolveGroup, mergeGroup, ejectGroup, stutter }

  // History flags are captured on the firing step, not checked against an exit label that can lag.
  val entryRespectsCurrent = not(state.badEntry)
  val windowNeverDequeues = not(state.badWindowExit)
  val holdersReady = HEADS.forall(h => current(state, h) implies state.posted.get(h).verdict.members.keys().forall(n =>
    state.posted.get(h).verdict.members.get(n).holders.forall(q => ready(state.facts.prs.get(q)))))
  // A holder ranks strictly above the rank the head is judged at: one of its top ready requests when one is ready
  // (dispatch://INFRA-6534/spec R6, version 15; with tied tops each is held, each by a holder above it), else the
  // member itself.
  val holdersHigher = HEADS.forall(h => current(state, h) implies state.posted.get(h).verdict.members.keys().forall(n => {
    val tops = topsAt(state.facts, h)
    val judged = if (tops.size() > 0) tops else Set(n)
    state.posted.get(h).verdict.members.get(n).holders.forall(q =>
      judged.exists(m => compareRank(state.facts.prs.get(q).rank, state.facts.prs.get(m).rank) == -1))
  }))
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
  // Witnesses: each step must be reached, as an observation.
  val someEntered = state.entered.size() > 0
  val someHeld = state.wasHeld.size() > 0
  val someFreed = state.freed.size() > 0
  val someLanded = state.landed.size() > 0
  // A ready request that no ready request ranks strictly above.
  def top(n: int): bool = {
    val p = state.facts.prs.get(n)
    ready(p) and PRS.forall(q => not(ready(state.facts.prs.get(q))) or compareRank(state.facts.prs.get(q).rank, p.rank) != -1)
  }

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
  // dispatch://INFRA-6534/spec R6 (version 15): the top ready pull request reaches the merge queue, unless it
  // stops being the top ready request first.
  temporal topReachesQueue = fair implies and {
    leadsTo(top(1), state.facts.prs.get(1).queued or not(top(1))),
    leadsTo(top(2), state.facts.prs.get(2).queued or not(top(2))),
    leadsTo(top(3), state.facts.prs.get(3).queued or not(top(3))),
    leadsTo(top(4), state.facts.prs.get(4).queued or not(top(4))),
  }
  temporal topWithoutMerger = and { fairEvaluate, fairReconcile, fairQueue } implies and {
    leadsTo(top(1), state.facts.prs.get(1).queued or not(top(1))),
    leadsTo(top(2), state.facts.prs.get(2).queued or not(top(2))),
    leadsTo(top(3), state.facts.prs.get(3).queued or not(top(3))),
    leadsTo(top(4), state.facts.prs.get(4).queued or not(top(4))),
  }
}
