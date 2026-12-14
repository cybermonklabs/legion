// -*- mode: Bluespec; -*-
/// When the Legion daemon tells a role that its issue's pull request conflicts with its base.
///
/// The model states the daemon's conflict-notice policy, including cybermonklabs/legion#6233 (dispatch://INFRA-6559),
/// for issues whose pull requests share one base. GitHub, Legion's phase moves, the transport of
/// GitHub's events and the sessions that hold each role are the environment. Every read of GitHub
/// is an action of the daemon, so a conflict nobody reads is a state the checker reaches
/// (dispatch://INFRA-3577/comment/d1557ea5-6982-41a5-ae75-74c7555da716). "Told" is a delivery to a
/// live session, not a queued outbox row.
///
/// Each daemon action names the Go function it states. The README names what the model leaves out.
module stall_notice {
  // ---------------------------------------------------------------------------------------------
  // Bounds. The README names each instance's file and the reason for its scope.
  // ---------------------------------------------------------------------------------------------

  /// The issues, each with one pull request, all on one base.
  const ISSUES: Set[str]
  /// The phases each task walks, in order (workflow's Walk.Line): one per step, then retro and merging.
  const LINE: List[str]
  /// The scenarios a behaviour can start in: the phases each issue can stand in when its pull
  /// request is first read, the base's rules, whether each head conflicts at first, and the limits
  /// of what the environment does. A fixture of small scenarios keeps every state checkable; the
  /// simulator's one scenario is free.
  const SCENARIOS: Set[Scenario]
  /// The largest head number any scenario reaches: a pull request starts at head 0, and each push to
  /// it adds one.
  const MAX_HEAD: int
  /// Answers of GitHub's reads that the daemon holds at once before it applies them.
  const MAX_INFLIGHT: int
  /// Whether the daemon runs the rules of `main` at 824cea7ea76f, before cybermonklabs/legion#6233:
  /// a push read only where a merge forward stands (a head move) or past implementing (a base
  /// push), an ask in testing and reviewing, no conflict notice, and an ask asked again on a move.
  /// The scenarios run both rule sets; every other instance runs the rules that merge (false).
  const MAIN_RULES: bool
  /// Whether the outbox keeps every row kind (the Go test's instance), or only the conflict notice
  /// and the ask, which the claims of delivery read (every other instance): the watch judges every
  /// row as it is queued either way.
  const ALL_ROWS: bool
  /// The scenarios whose outbox can be interrupted for a stretch of a behaviour: the project pauses
  /// once (pauseProject) and the listener refuses forwards for one stretch (stopAccepting). Either
  /// only delays a delivery, which a run can leave untaken anyway, so an instance interrupts only
  /// the fixtures whose claims, controls or faults read the pause or the refusals.
  const INTERRUPTIONS: Set[Scenario]

  // ---------------------------------------------------------------------------------------------
  // Names.
  // ---------------------------------------------------------------------------------------------

  pure val ADMITTED = "admitted"
  pure val AWAITING_PERSON = "awaiting_person"
  pure val AWAITING_CHILDREN = "awaiting_children"
  pure val PLANNING = "planning"
  pure val IMPLEMENTING = "implementing"
  pure val TESTING = "testing"
  pure val REVIEWING = "reviewing"
  pure val STEP = "step"
  pure val NEXT_STEP = "step:linter"
  pure val ACCEPTING = "accepting"
  pure val RETRO = "retro"
  pure val MERGING = "merging"
  pure val DONE = "done"

  pure val ARCHITECT = "architect"
  pure val PLANNER = "planner"
  pure val IMPLEMENTER = "implementer"
  pure val TESTER = "tester"
  pure val REVIEWER = "reviewer"
  pure val MERGER = "merger"
  pure val CHECKER = "checker"
  pure val LINTER = "linter"
  pure val ROLES = Set(ARCHITECT, PLANNER, IMPLEMENTER, TESTER, REVIEWER, MERGER, CHECKER, LINTER)

  /// GitHub's `mergeable`: null (not computed), false or true (record.Mergeability).
  pure val UNKNOWN = "UNKNOWN"
  pure val MERGEABLE = "MERGEABLE"
  pure val CONFLICTING = "CONFLICTING"

  /// record.ConflictWhy; "" is no reason to merge forward now.
  pure val MERGE_NEXT = "merge-next"
  pure val RULES_UNREAD = "base-rules-unread"
  pure val REQUIRES_CURRENT = "base-requires-current"
  pure val CHECK_NOT_GREEN = "required-check-not-green"

  pure val OPEN = "open"
  pure val CLOSED = "closed"
  pure val MERGED = "merged"

  /// The GitHub head rollup: unread, running, concluded without a required run, or concluded with
  /// a green/red result. classify.technicalReviewNeedsMerge distinguishes concluded from unread
  /// and running, and a missing check result from a result that is red.
  pure val CI_NONE = "none"
  pure val CI_RUNNING = "running"
  pure val CI_MISSING = "missing"
  pure val CI_RED = "red"
  pure val CI_GREEN = "green"

  /// Outbox row kinds: record.RoleMessage carrying record.ConflictNotice, the merge-forward steps of
  /// record.MergeForwardMessage, and the architect's checks-red record.Notice.
  pure val NOTICE = "notice"
  pure val ASK = "ask"
  pure val HOLD = "hold"
  pure val WITHDRAWN = "withdrawn"
  pure val LANDED = "landed"
  pure val REVIEW_ASK = "review"
  /// Only Engine.mergeForward's checks-red Notice whose reason names this conflicting head.
  pure val CONFLICT_NOTICE = "merge-conflict-notice"
  pure val REVIEW_STUCK = "review-stuck"

  /// The reads the daemon owes: a ladder of one pull request or of its base's batch, which reads
  /// again while GitHub answers `unknown` (daemon's queueMergeState, queueBaseMergeStates,
  /// followOnBase); the read on a handoff, once (readHandedOff); the read at start, which hands an
  /// `unknown` to a ladder (readIssuesAtStart). A handoff and a start read follow the head first
  /// (followHead).
  pure val LADDER = "ladder"
  pure val HANDOFF = "handoff"
  pure val START = "start"
  pure val ONCE = "once"

  /// The one-minute wait of the second read (workflow's conflictConfirmWait), in ticks of the
  /// daemon's 30-second ladder wait (mergeStateLadderWait).
  pure val CONFIRM_TICKS = 2

  // ---------------------------------------------------------------------------------------------
  // Types.
  // ---------------------------------------------------------------------------------------------

  type Rules = { unread: bool, strict: bool, required: bool }

  /// GitHub's side of one pull request.
  type GitHub = {
    state: str,
    head: int,
    // Whether the head conflicts with the base as it stands.
    conflicts: bool,
    // Whether GitHub has computed `mergeable` for this head and base.
    computed: bool,
    ci: str,
  }

  /// A first CONFLICTING read (record.ConflictRead) and whether its durable second read
  /// (record.ConflictConfirm) is still queued. head is -1 for none; age counts ticks since the read
  /// and stops at CONFIRM_TICKS.
  type FirstRead = { head: int, age: int, row: bool }

  /// The merge forward the record holds (record.MergeForward). head is -1 for none.
  type Ask = { head: int, role: str, phase: str, why: str, landed: bool, withdrawn: bool, sentLaunch: int }

  /// A conflict notice's assignment (workflow's conflictNoticeAssignment): the head, the role it is
  /// for, and the phase it was queued in.
  type Assignment = { head: int, role: str, phase: str }

  /// A conflict notice's state on the pull request (record.ConflictNoticeState).
  type Notice = { head: int, role: str, phase: str, delivered: bool, sentLaunch: int }

  /// The daemon's record of one issue and its pull request (record.Issue, record.PullRequest).
  type Record = {
    phase: str,
    // phase is record.StandsAt: a held issue still stands at its hold's From phase.
    held: bool,
    // PullRequest.BaseMoved: an identical base delivery owes no second read.
    baseMoved: int,
    launches: str -> int,
    prState: str,
    head: int,
    ci: str,
    first: FirstRead,
    // PullRequest.ConflictingHead; -1 for none.
    conflicting: int,
    ask: Ask,
    // The head at which the reviewer recorded its technical review with no decision; -1 for none.
    reviewed: int,
    // ReviewDecision.DeferredStuck's head; the durable entry-sweep deadline survives restart.
    deferred: int,
    // The pull request's conflict notice (record.ConflictNoticeState): the head, the role and the
    // phase it is assigned to, and whether it reached a session; head -1 for none. A state of
    // another head than the record's is none (workflow's conflictNoticeOf).
    notice: Notice,
    // The assignments with a notice row in the outbox (record.Store.QueuedConflictNotice).
    pending: Set[Assignment],
    // The head at which a MERGEABLE answer was applied (the record's merge state); -1 for none.
    mergeableAt: int,
  }

  /// An answer carries its independent read-order timestamp. Timestamps are compressed to their
  /// relative ranks after application, so arbitrarily many unknown reads still have finite state.
  type Answer = { head: int, mergeable: str, rulesUnread: bool, ci: str, readAt: int }

  /// The daemon's memory, which a restart loses.
  type Memory = { owed: Set[str], inflight: List[Answer] }

  /// One outbox row: its kind, the role it is for, the head it names, and the phase the issue stood
  /// in when it was queued (a conflict notice's record.ConflictDelivery.Phase).
  type Row = { issue: str, kind: str, role: str, head: int, phase: str }

  /// Pending synchronize and base-push deliveries. Entries may occur twice and are selected in any
  /// order. Head numbers also order lifecycle clocks; base commits deliberately have no late fence.
  type Net = { heads: str -> List[int], bases: List[int] }

  /// What the environment may do in one behaviour, and what it has done: the largest head; pushes
  /// to the base; GitHub events lost for good, the redelivery sweep's 72 hours past; restarts of the
  /// daemon; reads of the base's rules that fail; moves back to implementing; closes of the pull
  /// request, each of which a reopen can follow; sessions that end while their role owns the phase;
  /// and moves forward along the line.
  type Limits = { head: int, base: int, lost: int, restarts: int, ruleFails: int, back: int, close: int, crash: int, holds: int, adv: int }
  type Spent = Limits

  /// Each scenario chooses its active issues, task line, holds and duplicate event deliveries.
  /// Other issues are terminal and have no events, sessions or reads.
  type Scenario = { issues: Set[str], line: List[str], held: Set[bool], redeliver: bool, maxInflight: int, phases: Set[str], rules: Set[Rules], conflicts: Set[bool], limits: Limits }

  type Env = { rules: Rules, limits: Limits, spent: Spent, line: List[str], redeliver: bool, maxInflight: int, paused: bool, pauseUsed: bool, accepting: bool, refusalUsed: bool }

  /// Independent observations, never daemon decisions. Only timestamp instrumentation reads
  /// lastApplied to label new reads with their relative order. noticed records heads with a notice
  /// queued; confirmed the heads two CONFLICTING reads at least a
  /// minute apart answered, judged from the state before each read; told the heads told to a live
  /// session by a notice or an ask; bad the names of the safety claims a step broke; seen the names
  /// of the witnesses reached; cleared and unknown the heads a MERGEABLE read cleared and an
  /// unknown answer named. firstEpoch dates the start of each two-read confirmation independently.
  type Watch = {
    noticed: str -> Set[int],
    confirmed: str -> Set[int],
    told: str -> Set[int],
    bad: Set[str],
    seen: Set[str],
    cleared: str -> Set[int],
    unknown: str -> Set[int],
    firstEpoch: str -> int,
    // The heads whose notice reached the live session of each issue's role; a launch of the role
    // empties its part.
    gotNow: Set[(str, int, str)],
    // Immutable receipt history: no daemon mark, launch or fault can erase another owner/phase.
    delivered: Set[(str, int, str, str)],
    // Unmatched owner receipts and conflicting standing phases; settleOwnerReceipts joins them.
    received: Set[(str, int, str, str)],
    holdsReceived: Set[(str, int, str, str)],
    stood: Set[(str, int, str)],
    ownerReceived: Set[(str, int)],
    ownerHeld: Set[(str, int)],
    ownerConflictNoticed: Set[(str, int)],
    // Entry's witness also needs the actual merger receipt, regardless of GitHub's current state.
    mergerReceived: Set[(str, int)],
    // Current-launch asks are read only by issue, head and role, never by their original phase.
    askNow: Set[(str, int, str)],
    mergingEntries: Set[(str, int)],
    // Independent last-applied read time, rank-compressed with the outstanding read timestamps.
    lastApplied: str -> int,
    // Number of delivered notices, capped at two: enough to witness exactly one, or a repeat.
    deliveries: str -> int,
    rechecked: Set[(str, int)],
    // The first row the listener refused that is still in the outbox: its later receipt is the run
    // toldInTimeWithoutAcceptance names. One row is enough for it, and a row that leaves the outbox
    // leaves this mark, so the mark holds no history of refusals.
    refused: Set[Row],
  }

  /// Liveness reads only whether an actual owner receipt matched a conflicting standing phase.
  /// Once matched, its phase and every further matching receipt are indistinguishable. Keep
  /// unmatched halves, so a receipt can still match a later visit (and a visit a later receipt).
  pure def settleOwnerReceipts(w: Watch): Watch =
    // No pending receipts and no completed-owner visits to remove: every output is unchanged.
    if (w.received == Set() and w.holdsReceived == Set()
      and (w.ownerReceived == Set() or (w.stood == Set() and w.ownerHeld == Set()))) w else {
      val received = w.ownerReceived.union(w.received
        .filter(d => d._3 == ownerOf(d._4) and w.stood.contains((d._1, d._2, d._4)))
        .map(d => (d._1, d._2)))
      val held = w.ownerHeld.union(w.holdsReceived
        .filter(d => d._3 == ownerOf(d._4) and w.stood.contains((d._1, d._2, d._4)))
        .map(d => (d._1, d._2))).exclude(received)
      {
        ...w,
        ownerReceived: received, ownerHeld: held,
        mergerReceived: w.mergerReceived.union(w.received
          .filter(d => d._3 == MERGER and d._4 == MERGING).map(d => (d._1, d._2))),
        received: w.received.filter(d => d._3 == ownerOf(d._4) and not(received.contains((d._1, d._2)))),
        holdsReceived: w.holdsReceived.filter(d => d._3 == ownerOf(d._4)
          and not(received.contains((d._1, d._2))) and not(held.contains((d._1, d._2)))),
        stood: w.stood.filter(d => not(received.contains((d._1, d._2)))),
      }
    }

  /// Forget only history no future reader can distinguish. Heads never move backwards: the
  /// current-head queries need no older queued/read/launch entries. Immutable notice delivery
  /// history is deliberately untouched; owner receipts retain exactly their joined predicates.
  pure def canonicalWatch(raw: Watch, i: str, currentHead: int, epoch: int, restartLimit: int): Watch = {
    val w = settleOwnerReceipts(raw)
    // The base-push witness needs exactly one delivery; two is an absorbing failure to match it.
    val twice = w.deliveries.get(i) >= 2
    val rechecked = w.rechecked.filter(d => d._1 != i or (not(twice) and d._2 >= currentHead))
    val first = w.firstEpoch.get(i)
    {
      ...w,
      // A recheck already recorded needs no further evidence that its notice had been queued.
      noticed: w.noticed.set(i, if (twice or rechecked.contains((i, currentHead))) Set() else w.noticed.get(i).filter(h => h >= currentHead)),
      cleared: w.cleared.set(i, w.cleared.get(i).filter(h => h >= currentHead)),
      unknown: if (w.seen.contains("unknownThenConfirmed")) ISSUES.mapBy(j => Set())
        else w.unknown.set(i, w.unknown.get(i).filter(h => h >= currentHead)),
      // Only earlier/current/no start matters, and a current start matters only before another
      // possible restart. Once the restart witness is reached, none of its pending starts matter.
      firstEpoch: if (w.seen.contains("confirmedAcrossRestart")) ISSUES.mapBy(j => -1)
        else w.firstEpoch.set(i, if (first >= 0 and first < epoch) epoch - 1
          else if (first == epoch and epoch < restartLimit) epoch else -1),
      gotNow: w.gotNow.filter(d => d._1 != i or d._2 >= currentHead),
      askNow: w.askNow.filter(d => d._1 != i or d._2 >= currentHead),
      mergingEntries: w.mergingEntries.filter(d => d._1 != i or d._2 >= currentHead),
      rechecked: rechecked,
    }
  }

  pure def stoodWhileConflicting(w: Watch, i: str, h: int, p: str, conflicting: bool): Watch =
    if (conflicting and inWorkflow(p)) settleOwnerReceipts({ ...w, stood: w.stood.union(Set((i, h, p))) }) else w

  // ---------------------------------------------------------------------------------------------
  // State.
  // ---------------------------------------------------------------------------------------------

  var gh: str -> GitHub
  var net: Net
  var rec: str -> Record
  var mem: str -> Memory
  var outbox: Set[Row]
  /// The roles whose session is live, per issue.
  var live: str -> Set[str]
  var env: Env
  var watch: Watch

  // ---------------------------------------------------------------------------------------------
  // Pure rules of the daemon, each as the Go function it names.
  // ---------------------------------------------------------------------------------------------

  pure def indexIn(line: List[str], p: str): int =
    line.indices().fold(-1, (found, k) => if (found < 0 and line[k] == p) k else found)

  /// record.InWorkflow.
  pure def inWorkflow(p: str): bool = p != DONE

  /// phase.RoleFor; "" where no worker owns the phase.
  pure def roleFor(p: str): str =
    if (p == PLANNING) PLANNER
    else if (p == IMPLEMENTING or p == RETRO) IMPLEMENTER
    else if (p == TESTING) TESTER
    else if (p == REVIEWING) REVIEWER
    else if (p == STEP) CHECKER
    else if (p == NEXT_STEP) LINTER
    else if (p == ADMITTED or p == ACCEPTING) ARCHITECT
    else if (p == MERGING) MERGER
    else ""

  /// The owner tellConfirmedConflict addresses: the worker of the phase, else the owning architect.
  pure def ownerOf(p: str): str = { val r = roleFor(p) if (r == "") ARCHITECT else r }

  /// classify.MergeForwardStands.
  def mergeForwardStands(p: str): bool = {
    val impl = indexIn(env.line, IMPLEMENTING)
    (p == IMPLEMENTING and impl >= 0) or (impl >= 0 and indexIn(env.line, p) > impl)
  }

  /// classify.MergeComesNext: in accepting, where no step of the task follows it, so the next phase
  /// of the line is the retro, or the merge on the line whose retro runs beside the merge.
  def mergeComesNext(p: str): bool =
    if (p == RETRO or p == MERGING) true
    else if (p == ACCEPTING) {
      val at = indexIn(env.line, ACCEPTING)
      at >= 0 and at + 1 < env.line.length() and Set(RETRO, MERGING).contains(env.line[at + 1])
    } else false

  /// classify.ConflictDefersForRound.
  pure def conflictDefersForRound(p: str): bool = p == TESTING or p == REVIEWING

  /// classify.ConflictNeedsMerge, with rules read (haveRules) or nil, and the head's rollup as the
  /// read gave it: a required check with no pass waits while a check of the head runs.
  def conflictNeedsMerge(p: str, r: Rules, haveRules: bool, ci: str): str =
    if (p == MERGING) MERGE_NEXT
    else if ((not(MAIN_RULES) and conflictDefersForRound(p)) or mergeComesNext(p)) ""
    else if (not(haveRules) or r.unread) RULES_UNREAD
    else if (r.strict) REQUIRES_CURRENT
    else if (r.required and ci != CI_GREEN and (MAIN_RULES or ci != CI_RUNNING)) CHECK_NOT_GREEN
    else ""

  /// classify.technicalReviewNeedsMerge: a technical handoff waits for a concluded head rollup.
  /// A strict base alone is not a reason to merge at this boundary; missing required results are.
  pure def headChecksConcluded(ci: str): bool = Set(CI_MISSING, CI_RED, CI_GREEN).contains(ci)

  pure def technicalReviewNeedsMerge(ci: str, r: Rules): str =
    if (not(headChecksConcluded(ci))) ""
    else if (r.unread) RULES_UNREAD
    else if (r.required and ci == CI_MISSING) CHECK_NOT_GREEN
    else ""

  /// record.OpenMergeForward.
  pure def openAsk(x: Record): bool =
    x.prState == OPEN and x.ask.head >= 0 and x.ask.head == x.head and not(x.ask.landed)

  /// record.MergeForwardOwedAt.
  pure def owedAt(a: Ask, at: str): bool =
    if (a.withdrawn) false
    else if (a.role == MERGER) at == MERGING
    else if (a.phase == IMPLEMENTING) at == IMPLEMENTING
    else true

  /// record.OwedMergeForward.
  pure def owedAsk(x: Record): bool = openAsk(x) and owedAt(x.ask, x.phase)

  /// record.MergeForwardWorker for the hold step: the worker of the phase a hold reaches.
  pure def holdWorker(p: str): str = {
    val r = roleFor(p)
    if (Set(PLANNER, TESTER, REVIEWER, MERGER, CHECKER, LINTER).contains(r)) r else ""
  }

  /// record.MergeForwardHolds.
  pure def holds(x: Record, role: str): bool =
    role != "" and owedAsk(x) and holdWorker(x.phase) == role and role != x.ask.role

  /// classify.ConflictRound.
  pure def conflictRound(x: Record): bool = x.conflicting >= 0 and x.conflicting == x.head

  /// Whether a head move owes a read (workflow's mergeStateOwed): on `main`, only where a merge
  /// forward stands (classify.MergeStateReadOwed, MergeForwardStands).
  def headMoveRead(p: str): bool = if (MAIN_RULES) mergeForwardStands(p) else inWorkflow(p)

  /// Whether a push to the base owes a read (workflow's basePush, mergeStateOwed): on `main`, only
  /// past implementing on the task's line (phase.MovesBackOn).
  def basePushRead(p: str): bool =
    if (MAIN_RULES) indexIn(env.line, IMPLEMENTING) >= 0 and indexIn(env.line, p) > indexIn(env.line, IMPLEMENTING) else inWorkflow(p)

  /// Whether a tester's round, or a reviewer's technical review of head h, is in progress.
  pure def roundInProgress(x: Record, h: int): bool =
    x.phase == TESTING or (x.phase == REVIEWING and x.reviewed != h)

  pure val noNotice: Notice = { head: -1, role: "", phase: "", delivered: false, sentLaunch: 0 }
  pure val noAsk: Ask = { head: -1, role: "", phase: "", why: "", landed: false, withdrawn: false, sentLaunch: 0 }
  pure val noFirst: FirstRead = { head: -1, age: 0, row: false }

  /// The rows the outbox keeps (ALL_ROWS).
  pure def kept(rows: Set[Row]): Set[Row] = if (ALL_ROWS) rows else rows.filter(m => Set(NOTICE, ASK, HOLD, CONFLICT_NOTICE).contains(m.kind))

  pure def row(i: str, kind: str, role: str, x: Record): Row = { issue: i, kind: kind, role: role, head: x.head, phase: x.phase }

  // ---------------------------------------------------------------------------------------------
  // The daemon's steps on one record, as pure functions: each returns the record and the rows it
  // queues.
  // ---------------------------------------------------------------------------------------------

  type Step = { r: Record, rows: Set[Row] }

  /// workflow's Engine.mergeForward.
  def mergeForward(i: str, x: Record, why: str): Step =
    if (x.prState != OPEN or not(mergeForwardStands(x.phase)) or owedAsk(x)) { r: x, rows: Set() }
    else {
      val asker = if (x.phase == MERGING) MERGER else IMPLEMENTER
      val worker = holdWorker(x.phase)
      val hold = if (worker != "" and worker != asker) Set(row(i, HOLD, worker, x)) else Set()
      val withdraw =
        if (asker == MERGER and openAsk(x) and not(x.ask.withdrawn) and x.ask.role == IMPLEMENTER)
          Set(row(i, WITHDRAWN, IMPLEMENTER, x))
        else Set()
      // workflow's Engine.mergeForward binds the checks-red reason, and its Conflict, to x.head's conflict.
      val red = if (x.phase != IMPLEMENTING) Set(row(i, CONFLICT_NOTICE, ARCHITECT, x)) else Set()
      {
        r: { ...x, ask: { head: x.head, role: asker, phase: x.phase, why: why, landed: false, withdrawn: false, sentLaunch: 0 } },
        rows: Set(row(i, ASK, asker, x)).union(hold).union(withdraw).union(red),
      }
    }

  /// workflow's conflictNoticeOwed: a confirmed conflict at the head of an open pull request of an
  /// issue in the workflow, which no owed merge-forward ask covers.
  pure def conflictNoticeOwed(x: Record): bool =
    x.prState == OPEN and inWorkflow(x.phase) and conflictRound(x) and not(owedAsk(x))

  /// workflow's conflictNoticeOf: the notice state of the record's head, if any.
  pure def noticeOf(x: Record): Notice = if (x.notice.head == x.head and x.head >= 0) x.notice else noNotice

  /// workflow's Engine.tellConfirmedConflict: the notice of a confirmed conflict no owed ask covers
  /// is assigned to the owner of the phase, unless it reached a session already or is assigned to
  /// this phase, and one row is queued for it unless one waits.
  pure def tellConfirmedConflict(i: str, x: Record): Step = {
    val st = noticeOf(x)
    val a = { head: x.head, role: ownerOf(x.phase), phase: x.phase }
    if (not(conflictNoticeOwed(x)) or (st.head >= 0 and (st.delivered or st.phase == x.phase))) { r: x, rows: Set() }
    else {
      val assigned = { ...x, notice: { head: x.head, role: a.role, phase: a.phase, delivered: false, sentLaunch: 0 } }
      if (x.pending.contains(a)) { r: assigned, rows: Set() }
      else { r: { ...assigned, pending: x.pending.union(Set(a)) }, rows: Set(row(i, NOTICE, a.role, x)) }
    }
  }

  /// workflow's matchesConflictNotice: the notice state is this row's head, phase and role.
  pure def matches(x: Record, a: Assignment): bool = {
    val st = noticeOf(x)
    st.head >= 0 and st.head == a.head and st.phase == a.phase and st.role == a.role
  }

  /// workflow's ConflictNoticeAt: whether a queued conflict notice m still applies to the record.
  pure def noticeApplies(m: Row, x: Record): bool =
    conflictNoticeOwed(x) and x.phase == m.phase and x.head == m.head and matches(x, { head: m.head, role: m.role, phase: m.phase })

  /// The decision on a confirmed conflict in workflow's Engine.mergeability.
  def decide(i: str, x: Record, r: Rules): Step = {
    val why =
      if (not(MAIN_RULES) and not(x.held) and x.phase == REVIEWING and x.reviewed == x.head and conflictRound(x)) technicalReviewNeedsMerge(x.ci, r)
      else conflictNeedsMerge(x.phase, r, true, x.ci)
    val a = if (why != "") mergeForward(i, x, why) else { r: x, rows: Set() }
    // main at 824cea7ea76f logs a conflict no ask covers, and tells nobody.
    val b = if (MAIN_RULES) a else tellConfirmedConflict(i, a.r)
    { r: b.r, rows: a.rows.union(b.rows) }
  }

  /// workflow's Engine.mergeability, for an answer about the record's head under rules r.
  def readMergeability(i: str, x0: Record, a: Answer, r: Rules): Step = {
    val x = { ...x0, ci: a.ci, mergeableAt: -1 }
    if (a.mergeable == CONFLICTING) {
      if (x.prState != OPEN) { r: x, rows: Set() }
      else if (x.conflicting == x.head) decide(i, x, r)
      else if (x.first.head == x.head) {
        if (x.first.age >= CONFIRM_TICKS) decide(i, { ...x, conflicting: x.head, first: noFirst }, r)
        else { r: x, rows: Set() }
      } else { r: { ...x, first: { head: x.head, age: 0, row: true } }, rows: Set() }
    } else if (a.mergeable == MERGEABLE) {
      // workflow.mergeability clears an undelivered notice with this head's confirmed conflict.
      val clears = x.conflicting == x.head
      {
        r: {
          ...x,
          conflicting: if (clears) -1 else x.conflicting,
          first: noFirst,
          mergeableAt: x.head,
          notice: if (clears and not(noticeOf(x).delivered)) noNotice else x.notice,
        },
        rows: Set(),
      }
    } else { r: x, rows: Set() }
  }

  /// workflow.deferredReviewOf: an old head or a closed pull request cannot finish this wait.
  pure def deferredReview(x: Record): bool =
    x.deferred >= 0 and x.deferred == x.head and x.reviewed == x.head and x.prState == OPEN

  /// workflow.mergeability/finishDeferredReview: a decisive read consumes the wait atomically
  /// with the undecided-review notice. An owed merge-forward ask takes that notice's place.
  def mergeability(i: str, x: Record, a: Answer, r: Rules): Step = {
    val s = readMergeability(i, x, a, r)
    val decide = a.mergeable == CONFLICTING and x.prState == OPEN and
      (x.conflicting == x.head or (x.first.head == x.head and x.first.age >= CONFIRM_TICKS))
    val finish = not(x.held) and x.phase == REVIEWING and deferredReview(s.r) and
      (a.mergeable == MERGEABLE or (decide and headChecksConcluded(a.ci)))
    if (finish) {
      r: { ...s.r, deferred: -1 },
      rows: s.rows.union(if (owedAsk(s.r)) Set() else Set(row(i, REVIEW_STUCK, ARCHITECT, s.r))),
    } else s
  }

  /// classify.advance and workflow's mergeForwardLanded, on a head move to h.
  def headMoved(i: str, x: Record, h: int): Step = {
    // workflow.putPullRequest keeps a notice only for the final head the store holds.
    // reaskRound clears an old head's deferred wait and tells its new undecided round.
    val reask = not(x.held) and x.phase == REVIEWING and x.reviewed >= 0 and x.head != h
    val moved = { ...x, head: h, ci: CI_NONE, notice: if (x.notice.head == h) x.notice else noNotice, deferred: if (reask) -1 else x.deferred }
    val stuck = if (reask) Set(row(i, REVIEW_STUCK, ARCHITECT, moved)) else Set()
    if (x.ask.head >= 0 and not(x.ask.landed) and x.ask.head != h) {
      // workflow's mergeForwardLanded tells the phase's worker, including the merger in merging.
      // A landed merge needs no new reviewer approval. MAIN_RULES retains the historical rule.
      val worker = holdWorker(x.phase)
      val tell = if (owedAt(x.ask, x.phase) and worker != "") Set(row(i, LANDED, worker, x)) else Set()
      val review =
        if (MAIN_RULES and indexIn(env.line, REVIEWING) >= 0 and indexIn(env.line, x.phase) > indexIn(env.line, REVIEWING)) Set(row(i, REVIEW_ASK, REVIEWER, x))
        else Set()
      { r: { ...moved, ask: { ...x.ask, landed: true } }, rows: tell.union(review).union(stuck) }
    } else { r: moved, rows: stuck }
  }

  /// workflow's withdrawUnowed.
  pure def withdrawUnowed(i: str, x: Record): Step =
    if (not(openAsk(x)) or x.ask.withdrawn or x.ask.role != IMPLEMENTER) { r: x, rows: Set() }
    else if ((MAIN_RULES or not(conflictDefersForRound(x.phase))) and owedAt(x.ask, x.phase)) { r: x, rows: Set() }
    else { r: { ...x, ask: { ...x.ask, withdrawn: true } }, rows: Set(row(i, WITHDRAWN, IMPLEMENTER, x)) }

  /// workflow's Engine.mergeForwardOnEntry on `main` at 824cea7ea76f: an open ask owed where the move
  /// lands holds the started worker; otherwise a confirmed conflict asks the merger in merging, and
  /// asks again, for the reason the open ask gave, in a phase where a step still runs.
  def mergeForwardOnEntryOnMain(i: str, x: Record): Step =
    if (x.phase == IMPLEMENTING) { r: { ...x, ask: noAsk }, rows: Set() }
    else if (openAsk(x) and owedAt(x.ask, x.phase)) {
      val again = if (x.ask.role == MERGER) Set(row(i, ASK, MERGER, x)) else Set()
      val worker = holdWorker(x.phase)
      val hold = if (holds(x, worker)) Set(row(i, HOLD, worker, x)) else Set()
      { r: x, rows: again.union(hold) }
    } else {
      val m =
        if (conflictRound(x) and x.phase == MERGING) mergeForward(i, x, MERGE_NEXT)
        else if (conflictRound(x) and openAsk(x) and not(mergeComesNext(x.phase)))
          mergeForward(i, x, if (x.ask.why == MERGE_NEXT) RULES_UNREAD else x.ask.why)
        else { r: x, rows: Set() }
      val w = withdrawUnowed(i, m.r)
      { r: w.r, rows: m.rows.union(w.rows) }
    }

  /// workflow's Engine.mergeForwardOnEntry, after the move into x.phase.
  def mergeForwardOnEntry(i: str, x: Record): Step =
    if (MAIN_RULES) mergeForwardOnEntryOnMain(i, x)
    else if (x.phase == IMPLEMENTING) tellConfirmedConflict(i, { ...x, ask: noAsk })
    else if (conflictDefersForRound(x.phase)) {
      val w = withdrawUnowed(i, x)
      if (conflictRound(w.r)) {
        val t = tellConfirmedConflict(i, w.r)
        { r: t.r, rows: w.rows.union(t.rows) }
      } else w
    } else if (openAsk(x) and owedAt(x.ask, x.phase)) {
      // askMergerAtEntry sends the merger's ask again; holdStartedWorker holds the started worker.
      val again = if (x.ask.role == MERGER) Set(row(i, ASK, MERGER, x)) else Set()
      val worker = holdWorker(x.phase)
      val hold = if (holds(x, worker)) Set(row(i, HOLD, worker, x)) else Set()
      { r: x, rows: again.union(hold) }
    } else {
      val m =
        if (conflictRound(x) and (openAsk(x) or x.phase == MERGING)) {
          val why = conflictNeedsMerge(x.phase, { unread: true, strict: false, required: false }, false, CI_NONE)
          if (why != "") mergeForward(i, x, why) else { r: x, rows: Set() }
        } else { r: x, rows: Set() }
      val w = withdrawUnowed(i, m.r)
      val c = tellConfirmedConflict(i, w.r)
      { r: c.r, rows: m.rows.union(w.rows).union(c.rows) }
    }

  /// Whether a merge-forward row is no longer owed to its role (workflow's leftMergeForwardAt).
  /// MAIN_RULES judges a withdrawal as `main` at 824cea7ea76f did, by the ask the record holds.
  def rowStale(m: Row, x: Record): bool =
    or {
      not(inWorkflow(x.phase)),
      x.head < 0,
      x.prState != OPEN,
      m.role == MERGER and x.phase != MERGING,
      if (m.kind == WITHDRAWN and not(MAIN_RULES)) withdrawalStale(m, x)
      else or {
        x.ask.head < 0,
        x.ask.head != m.head,
        (m.kind == ASK or m.kind == HOLD) and x.ask.landed,
        m.kind == ASK and m.role != x.ask.role,
        (m.kind == ASK or m.kind == HOLD) and not(owedAt(x.ask, x.phase)),
        m.kind == WITHDRAWN and x.ask.role == IMPLEMENTER and owedAt(x.ask, x.phase),
      },
    }

  /// workflow's withdrawalLeft. With no merge forward recorded, a withdrawal goes where a merge
  /// forward stands where the task stands (mergeForwardStands), except to the agent of the
  /// implementation step it stands at (implementationAgent), whose own work is the merge: the ask
  /// was dropped with the stretch of work it was asked in, and its role is told to stop merging
  /// wherever the task went from there. With one, it goes while that ask is of the row's head and
  /// the row's role does not owe it again where the issue stands.
  def withdrawalStale(m: Row, x: Record): bool =
    if (x.ask.head < 0) not(mergeForwardStands(x.phase)) or (x.phase == IMPLEMENTING and m.role == IMPLEMENTER)
    else x.ask.head != m.head or (x.ask.role == m.role and owedAt(x.ask, x.phase))

  // ---------------------------------------------------------------------------------------------
  // The watch: each step's rows judged against the claims, from the state around the step and
  // never from the daemon's own answers.
  // ---------------------------------------------------------------------------------------------

  /// The safety claims the rows queued by one step break: post is the record after the step, and
  /// noticed and confirmed the heads noticed before it and confirmed after it.
  pure def judge(post: Record, rows: Set[Row], confirmed: Set[int]): Set[str] =
    rows.fold(Set(), (acc, m) => acc
      .union(if ((m.kind == NOTICE or m.kind == ASK) and not(confirmed.contains(m.head))) Set("toldOnlyConfirmed") else Set())
      .union(if (m.kind == NOTICE and m.role != ownerOf(post.phase)) Set("noticeToOwner") else Set())
      .union(if (m.kind == NOTICE and (post.head != m.head or post.prState != OPEN or not(inWorkflow(post.phase)) or owedAsk(post))) Set("noticeEligible") else Set())
      .union(if ((m.kind == ASK or m.kind == HOLD) and roundInProgress(post, m.head)) Set("roundGoesOn") else Set()))

  /// The watch after issue i's step queued rows, its record now post.
  pure def watchQueued(w: Watch, i: str, post: Record, rows: Set[Row]): Watch = {
    val newNotices = rows.filter(m => m.kind == NOTICE).map(m => m.head)
    {
      ...w,
      noticed: w.noticed.set(i, w.noticed.get(i).union(newNotices)),
      bad: w.bad.union(judge(post, rows, w.confirmed.get(i))),
    }
  }

  def watched(w: Watch, i: str, post: Record, rows: Set[Row]): Watch =
    canonicalWatch(watchQueued(w, i, post, rows), i, post.head, env.spent.restarts, env.limits.restarts)

  // ---------------------------------------------------------------------------------------------
  // Initial states.
  // ---------------------------------------------------------------------------------------------

  pure val noSpent: Spent = { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 }

  /// Limits no hand-written run reaches (the model's tests and the captured traces).
  pure def freeLimits(heads: int): Limits =
    { head: heads, base: 9, lost: 9, restarts: 9, ruleFails: 9, back: 9, close: 9, crash: 9, holds: 9, adv: 99 }

  /// The initial state of a behaviour: each issue's phase, whether each head conflicts, the base's
  /// rules, and whether the outbox can be interrupted (INTERRUPTIONS). Each pull request is open at
  /// head 0, GitHub has not computed it, and its opened event is on its way to the daemon.
  action initScenario(phases: str -> str, conflicts: str -> bool, r: Rules, limits: Limits, line: List[str], held: str -> bool, redeliver: bool, maxInflight: int, interruptions: bool): bool = all {
    maxInflight >= 1 and maxInflight <= 2,
    // issues_held_from_check excludes awaiting_children, even in a seeded state.
    ISSUES.forall(i => not(Set(AWAITING_CHILDREN, AWAITING_PERSON).contains(phases.get(i))) or not(held.get(i))),
    gh' = ISSUES.mapBy(i => { state: if (inWorkflow(phases.get(i))) OPEN else CLOSED, head: 0, conflicts: inWorkflow(phases.get(i)) and conflicts.get(i), computed: false, ci: CI_NONE }),
    net' = { heads: ISSUES.mapBy(i => if (not(inWorkflow(phases.get(i)))) List() else if (redeliver) List(0, 0) else List(0)), bases: List() },
    rec' = ISSUES.mapBy(i => {
      phase: phases.get(i), held: inWorkflow(phases.get(i)) and held.get(i), baseMoved: -1, prState: if (inWorkflow(phases.get(i))) OPEN else CLOSED, head: -1, ci: CI_NONE, first: noFirst,
      launches: ROLES.mapBy(r => if (inWorkflow(phases.get(i)) and (r == ARCHITECT or r == ownerOf(phases.get(i)))) 1 else 0),
      conflicting: -1, ask: noAsk, reviewed: -1, deferred: -1, notice: noNotice, pending: Set(), mergeableAt: -1,
    }),
    mem' = ISSUES.mapBy(i => { owed: Set(), inflight: List() }),
    outbox' = Set(),
    live' = ISSUES.mapBy(i => if (inWorkflow(phases.get(i))) Set(ARCHITECT, ownerOf(phases.get(i))) else Set()),
    env' = { rules: r, limits: limits, spent: noSpent, line: line, redeliver: redeliver, maxInflight: maxInflight, paused: false, pauseUsed: not(interruptions), accepting: true, refusalUsed: not(interruptions) },
    watch' = {
      noticed: ISSUES.mapBy(i => Set()), confirmed: ISSUES.mapBy(i => Set()),
      told: ISSUES.mapBy(i => Set()), bad: Set(), seen: Set(),
      cleared: ISSUES.mapBy(i => Set()), unknown: ISSUES.mapBy(i => Set()), firstEpoch: ISSUES.mapBy(i => -1),
      gotNow: Set(), delivered: Set(), received: Set(), holdsReceived: Set(), askNow: Set(), mergingEntries: Set(),
      ownerReceived: Set(), ownerHeld: Set(), ownerConflictNoticed: Set(), mergerReceived: Set(),
      stood: ISSUES.filter(i => inWorkflow(phases.get(i)) and conflicts.get(i)).map(i => (i, 0, phases.get(i))),
      // Rank zero is a virtual read before all real reads, not an extra "never read" history bit.
      lastApplied: ISSUES.mapBy(i => 0), deliveries: ISSUES.mapBy(i => 0), rechecked: Set(),
      refused: Set(),
    },
  }

  action initIn(phases: str -> str, conflicts: str -> bool, r: Rules, limits: Limits): bool =
    initScenario(phases, conflicts, r, limits, LINE, ISSUES.mapBy(i => false), false, 2, true)

  /// A start with no limit a hand-written run reaches.
  action initWith(phases: str -> str, conflicts: str -> bool, r: Rules): bool = initIn(phases, conflicts, r, freeLimits(MAX_HEAD))

  action init = {
    nondet sc = SCENARIOS.oneOf()
    nondet r = sc.rules.oneOf()
    nondet chosen = ISSUES.setOfMaps(sc.phases).oneOf()
    nondet conflicts = ISSUES.setOfMaps(sc.conflicts).oneOf()
    nondet held = ISSUES.setOfMaps(sc.held).oneOf()
    val phases = ISSUES.mapBy(i => if (sc.issues.contains(i)) chosen.get(i) else DONE)
    initScenario(phases, conflicts, r, sc.limits, sc.line, held, sc.redeliver, sc.maxInflight, INTERRUPTIONS.contains(sc))
  }

  // ---------------------------------------------------------------------------------------------
  // The environment: GitHub.
  // ---------------------------------------------------------------------------------------------

  /// A push to the pull request's branch: a new head, which conflicts or not (c), and which GitHub
  /// has not computed. Its synchronize event goes to the daemon, or is lost for good (lose).
  action pushHeadWith(i: str, c: bool, lose: bool): bool = all {
    gh.get(i).state == OPEN,
    gh.get(i).head < env.limits.head,
    inWorkflow(rec.get(i).phase),
    lose implies env.spent.lost < env.limits.lost,
    val h = gh.get(i).head + 1
    all {
      gh' = gh.set(i, { ...gh.get(i), head: h, conflicts: c, computed: false, ci: CI_NONE }),
      net' = if (lose) net else { ...net, heads: net.heads.set(i, if (env.redeliver) net.heads.get(i).append(h).append(h) else net.heads.get(i).append(h)) },
    },
    env' = if (lose) { ...env, spent: { ...env.spent, lost: env.spent.lost + 1 } } else env,
    watch' = stoodWhileConflicting(watch, i, gh.get(i).head + 1, rec.get(i).phase, c),
    rec' = rec, mem' = mem, outbox' = outbox, live' = live,
  }

  action pushHead(i: str): bool = {
    nondet c = Set(true, false).oneOf()
    nondet lose = Set(true, false).oneOf()
    pushHeadWith(i, c, lose)
  }

  /// A push to the base: each open pull request's head conflicts or not as c says, and GitHub
  /// computes each again. Its push event goes to the daemon, or is lost for good.
  action pushBaseWith(c: str -> bool, lose: bool): bool = all {
    env.spent.base < env.limits.base,
    lose implies env.spent.lost < env.limits.lost,
    gh' = gh.keys().mapBy(i => {
      val g = gh.get(i)
      if (g.state == OPEN) { ...g, conflicts: c.get(i), computed: false } else g
    }),
    val b = env.spent.base + 1
    net' = if (lose) net else { ...net, bases: if (env.redeliver) net.bases.append(b).append(b) else net.bases.append(b) },
    env' = { ...env, spent: { ...env.spent, base: env.spent.base + 1, lost: if (lose) env.spent.lost + 1 else env.spent.lost } },
    watch' = ISSUES.fold(watch, (w, i) => stoodWhileConflicting(w, i, gh.get(i).head, rec.get(i).phase, gh.get(i).state == OPEN and c.get(i))),
    rec' = rec, mem' = mem, outbox' = outbox, live' = live,
  }

  action pushBase: bool = {
    nondet c = ISSUES.setOfMaps(Set(true, false)).oneOf()
    nondet lose = Set(true, false).oneOf()
    pushBaseWith(c, lose)
  }

  /// GitHub computes `mergeable` for the head and the base as they stand.
  action compute(i: str): bool = all {
    gh.get(i).state == OPEN,
    not(gh.get(i).computed),
    gh' = gh.set(i, { ...gh.get(i), computed: true }),
    net' = net, rec' = rec, mem' = mem, outbox' = outbox, live' = live, env' = env, watch' = watch,
  }

  /// GitHub can conclude that the rollup has no run, or start CI on a mergeable head. A run can
  /// settle green or red whatever the base does since (record.HeadChecksConcluded).
  action runCIWith(i: str, ciNext: str): bool = all {
    val g = gh.get(i)
    all {
      g.state == OPEN,
      if (g.ci == CI_NONE or g.ci == CI_MISSING)
        g.computed and ((ciNext == CI_MISSING and g.ci == CI_NONE) or (not(g.conflicts) and ciNext == CI_RUNNING))
      else g.ci == CI_RUNNING and Set(CI_GREEN, CI_RED).contains(ciNext),
      gh' = gh.set(i, { ...g, ci: ciNext }),
    },
    net' = net, rec' = rec, mem' = mem, outbox' = outbox, live' = live, env' = env, watch' = watch,
  }

  action runCI(i: str): bool = nondet ciNext = Set(CI_RUNNING, CI_MISSING, CI_RED, CI_GREEN).oneOf() runCIWith(i, ciNext)

  // ---------------------------------------------------------------------------------------------
  // The environment: Legion's phase moves and sessions, and the pull request's close.
  // ---------------------------------------------------------------------------------------------

  /// A move into p: where a worker's completion made it (handoff), its handoff read is owed
  /// (readHandedOff, which only a worker's handoff calls: an approval, a sign-off and the start of
  /// the first phase owe none); the new phase's worker is not live until it launches; and the daemon
  /// applies the entry's merge policy (mergeForwardOnEntry).
  action moveTo(i: str, p: str, backward: bool, handoff: bool): bool = all {
    val x = rec.get(i)
    val e = mergeForwardOnEntry(i, { ...x, phase: p, reviewed: if (p == REVIEWING) -1 else x.reviewed, deferred: if (p == REVIEWING or x.phase == REVIEWING) -1 else x.deferred })
    all {
      rec' = rec.set(i, e.r),
      outbox' = outbox.union(kept(e.rows)),
      watch' = {
        ...stoodWhileConflicting(watched(watch, i, e.r, e.rows), i, gh.get(i).head, p, gh.get(i).state == OPEN and gh.get(i).conflicts),
        mergingEntries: if (p == MERGING and conflictRound(e.r) and owedAsk(e.r) and e.r.ask.role == MERGER) watch.mergingEntries.union(Set((i, e.r.head))) else watch.mergingEntries,
      },
      mem' = if (handoff) mem.set(i, { ...mem.get(i), owed: mem.get(i).owed.union(Set(HANDOFF)) }) else mem,
      // The worker that completed leaves, and the new phase's worker is not live until it launches.
      // The architect's session is the tree's, not the phase's: a move neither starts nor ends it.
      live' = live.set(i, live.get(i).exclude(Set(roleFor(x.phase), ownerOf(p)).exclude(Set(ARCHITECT)))),
      env' = { ...env, spent: if (backward) { ...env.spent, back: env.spent.back + 1 } else { ...env.spent, adv: env.spent.adv + 1 } },
    },
    gh' = gh, net' = net,
  }

  /// The phase's worker completes and the issue moves to the next phase of its line.
  action advance(i: str): bool = {
    val p = rec.get(i).phase
    val k = indexIn(env.line, p)
    val nextPhase =
      if (p == ADMITTED or p == AWAITING_CHILDREN) env.line[0]
      else if (k >= 0 and k + 1 < env.line.length()) env.line[k + 1]
      else ""
    val x = rec.get(i)
    all {
      x.prState == OPEN,
      not(x.held),
      live.get(i).contains(ownerOf(p)),
      env.spent.adv < env.limits.adv,
      nextPhase != "",
      p != MERGING,
      // Testing, planning, retro and signOff permit no recorded PR. Implementing waits for
      // its pull request (handoff:1255-1257), and reviewing advances only by its GitHub approval.
      not(Set(IMPLEMENTING, REVIEWING).contains(p)) or x.head >= 0,
      // An approval ends the review round only once the head's merge state does
      // (classify.RoundWaitsOnMergeState): a MERGEABLE read at the head, or a confirmed conflict.
      p != REVIEWING or x.mergeableAt == x.head or conflictRound(x),
      // A worker's handoff moves planning, implementing, testing, a deployment-defined step and
      // retro on; an approval moves reviewing, a sign-off accepting, and admission's start admitted.
      moveTo(i, nextPhase, false, Set(PLANNING, IMPLEMENTING, TESTING, STEP, NEXT_STEP, RETRO).contains(p)),
    }
  }

  /// A tester's fail, a reviewer's request for changes or an architect's return: back to implementing.
  action moveBack(i: str): bool = {
    val p = rec.get(i).phase
    all {
      rec.get(i).prState == OPEN,
      live.get(i).contains(ownerOf(p)),
      p != REVIEWING or rec.get(i).head >= 0,
      env.spent.back < env.limits.back,
      not(rec.get(i).held),
      indexIn(env.line, IMPLEMENTING) >= 0,
      indexIn(env.line, p) > indexIn(env.line, IMPLEMENTING),
      p != MERGING,
      // A tester's fail is a handoff; a request for changes, the architect's return and a backward
      // move from retro are not.
      moveTo(i, IMPLEMENTING, true, p == TESTING),
    }
  }

  /// The reviewer records its technical review at the head with no decision; its completion is a
  /// handoff, whose read is owed.
  action review(i: str): bool = all {
    val x = rec.get(i)
    val wait = not(MAIN_RULES) and conflictRound(x) and not(owedAsk(x))
    val rows = if (wait or owedAsk(x) or x.reviewed >= 0) Set() else Set(row(i, REVIEW_STUCK, ARCHITECT, x))
    all {
      x.phase == REVIEWING,
      not(x.held),
      x.prState == OPEN,
      live.get(i).contains(REVIEWER),
      x.head >= 0,
      rec' = rec.set(i, { ...x, reviewed: x.head, deferred: if (wait) x.head else -1 }),
      outbox' = outbox.union(kept(rows)),
      mem' = mem.set(i, { ...mem.get(i), owed: mem.get(i).owed.union(Set(HANDOFF)) }),
    },
    gh' = gh, net' = net, live' = live, env' = env, watch' = watch,
  }

  /// GitHub merges, in merging, a head it computed clean with its required check green; the daemon
  /// records the merge and the issue leaves the workflow.
  action merge(i: str): bool = all {
    val g = gh.get(i)
    val x = rec.get(i)
    all {
      x.phase == MERGING,
      x.head >= 0,
      g.state == OPEN,
      g.computed,
      not(g.conflicts),
      env.rules.required implies g.ci == CI_GREEN,
      gh' = gh.set(i, { ...g, state: MERGED }),
      // workflow's merged records the head the merge carries (classify.AdvancePullRequestHead).
      // The merged issue leaves the workflow, which clears its merge forward (closeMerged, leave,
      // clearMergeForward).
      rec' = rec.set(i, { ...x, phase: DONE, held: false, prState: MERGED, head: g.head, ask: noAsk, notice: if (x.notice.head == g.head) x.notice else noNotice }),
      mem' = mem.set(i, { owed: Set(), inflight: List() }),
    },
    net' = net, outbox' = outbox, live' = live, env' = env,
    watch' = canonicalWatch(watch, i, gh.get(i).head, env.spent.restarts, env.limits.restarts),
  }

  /// A person or an agent closes the pull request; the daemon records the close at the head the
  /// close carries (workflow's closed, classify.AdvancePullRequestHead), with no landed message and
  /// no read. A close before the daemon recorded the pull request is out of scope (README, Gaps).
  action close(i: str): bool = all {
    env.spent.close < env.limits.close,
    gh.get(i).state == OPEN,
    rec.get(i).prState == OPEN,
    rec.get(i).head >= 0,
    gh' = gh.set(i, { ...gh.get(i), state: CLOSED }),
    rec' = rec.set(i, {
      ...rec.get(i),
      prState: CLOSED,
      head: gh.get(i).head,
      ci: if (gh.get(i).head == rec.get(i).head) rec.get(i).ci else CI_NONE,
      notice: if (rec.get(i).notice.head == gh.get(i).head) rec.get(i).notice else noNotice,
    }),
    env' = { ...env, spent: { ...env.spent, close: env.spent.close + 1 } },
    net' = net, mem' = mem, outbox' = outbox, live' = live,
    watch' = canonicalWatch(watch, i, gh.get(i).head, env.spent.restarts, env.limits.restarts),
  }

  /// The pull request reopens at its head: workflow's pullRequestOpened builds the record again,
  /// without the first read, the conflict mark and the ask, and asks a read. The told marks stay.
  action reopen(i: str): bool = all {
    val g = gh.get(i)
    val x = rec.get(i)
    all {
      g.state == CLOSED,
      x.prState == CLOSED,
      gh' = gh.set(i, { ...g, state: OPEN, computed: false }),
      // pullRequestOpened keeps a notice only where it reached a session at the head that reopens.
      rec' = rec.set(i, { ...x, prState: OPEN, head: g.head, ci: CI_NONE, first: noFirst, conflicting: -1, ask: noAsk, mergeableAt: -1,
        notice: if (x.notice.head == g.head and x.notice.delivered) x.notice else noNotice }),
      mem' = mem.set(i, { ...mem.get(i), owed: if (headMoveRead(x.phase)) mem.get(i).owed.union(Set(LADDER)) else mem.get(i).owed }),
    },
    net' = net, outbox' = outbox, live' = live, env' = env, watch' = watch,
  }

  /// A session of role r launches: the owner of the issue's phase, which the daemon starts, or a
  /// role an ask waits for, which the outbox's held delivery wakes (deliverHeld). Its ready
  /// (workflow's claimReady, conflictNoticesAtLaunch) queues the conflict notice assigned to r again
  /// where it still applies and no row of it waits.
  action launchWith(i: str, r: str): bool = all {
    val x = rec.get(i)
    val again = { issue: i, kind: NOTICE, role: r, head: x.head, phase: x.phase }
    val a = { head: x.head, role: r, phase: x.phase }
    // conflictNoticesAtLaunch, tellConflictAgain: the assignment of this role and phase, once a launch.
    val nextLaunch = x.launches.get(r) + 1
    val replay = matches(x, a) and conflictNoticeOwed(x) and not(x.pending.contains(a)) and nextLaunch > x.notice.sentLaunch
    // workflow's askAgainAtLaunch and holdSentWorker: an ask still owed to r is asked again at its
    // launch unless a row of it waits, and a worker the ask holds is held again.
    val askAgain = owedAsk(x) and x.ask.role == r and nextLaunch > x.ask.sentLaunch and not(outbox.exists(m => m.issue == i and m.kind == ASK and m.role == r and m.head == x.head))
    val again2 = (if (askAgain) Set(row(i, ASK, r, x)) else Set()).union(if (holds(x, r)) Set(row(i, HOLD, r, x)) else Set())
    all {
      inWorkflow(x.phase),
      r == ownerOf(x.phase) or outbox.exists(m => m.issue == i and m.kind == ASK and m.role == r),
      not(live.get(i).contains(r)),
      live' = live.set(i, live.get(i).union(Set(r))),
      outbox' = outbox.union(if (replay) Set(again) else Set()).union(kept(again2)),
      rec' = rec.set(i, { ...x, launches: x.launches.set(r, nextLaunch), pending: if (replay) x.pending.union(Set(a)) else x.pending }),
      watch' = { ...watch, gotNow: watch.gotNow.filter(g => not(g._1 == i and g._3 == r)), askNow: watch.askNow.filter(g => not(g._1 == i and g._3 == r)) },
    },
    gh' = gh, net' = net, mem' = mem, env' = env,
  }

  /// A repeated ClaimReady of the current launch (claimReady, tellConflictAgain). A pending row or
  /// its persisted SentLaunch covers it; it does not create a new launch or clear receipt history.
  action readyAgain(i: str, r: str): bool = all {
    val x = rec.get(i)
    val a = { head: x.head, role: r, phase: x.phase }
    val replay = matches(x, a) and conflictNoticeOwed(x) and not(x.pending.contains(a)) and x.launches.get(r) > x.notice.sentLaunch
    // claimReady also runs askAgain: an owed merge-forward ask/hold is separate from the notice.
    val askAgain = owedAsk(x) and x.ask.role == r and x.launches.get(r) > x.ask.sentLaunch and not(outbox.exists(m => m.issue == i and m.kind == ASK and m.role == r and m.head == x.head))
    val again2 = (if (askAgain) Set(row(i, ASK, r, x)) else Set()).union(if (holds(x, r)) Set(row(i, HOLD, r, x)) else Set())
    all {
      live.get(i).contains(r),
      inWorkflow(x.phase),
      rec' = if (replay) rec.set(i, { ...x, pending: x.pending.union(Set(a)) }) else rec,
      outbox' = outbox.union(if (replay) Set(row(i, NOTICE, r, x)) else Set()).union(kept(again2)),
    },
    gh' = gh, net' = net, mem' = mem, live' = live, env' = env, watch' = watch,
  }

  /// A live session of role r ends while its role still owns the phase (an exit, a released pod).
  action crashWith(i: str, r: str): bool = all {
    env.spent.crash < env.limits.crash,
    live.get(i).contains(r),
    live' = live.set(i, live.get(i).exclude(Set(r))),
    env' = { ...env, spent: { ...env.spent, crash: env.spent.crash + 1 } },
    gh' = gh, net' = net, rec' = rec, mem' = mem, outbox' = outbox, watch' = watch,
  }

  action crash(i: str): bool = nondet r = live.get(i).oneOf() crashWith(i, r)

  action launch(i: str): bool = {
    val candidates = Set(ownerOf(rec.get(i).phase)).union(outbox.filter(m => m.issue == i and m.kind == ASK).map(m => m.role)).exclude(live.get(i))
    nondet r = candidates.oneOf()
    launchWith(i, r)
  }

  /// Enter or leave an issue hold. The hold's From phase is unchanged (record.StandsAt), so reads
  /// and notices still address that phase's owner; a held issue cannot complete a worker step.
  /// Task stops can hold admitted too (plan_stop.go:180-198, stopTask:34-56), not only legacy rows.
  /// Awaiting children cannot be held (taskStopped:206-207; issues_held_from_check), nor can
  /// awaiting_person (stopTask refuses it with TaskAwaitsPerson).
  action holdWith(i: str, held: bool): bool = all {
    inWorkflow(rec.get(i).phase),
    not(Set(AWAITING_CHILDREN, AWAITING_PERSON).contains(rec.get(i).phase)),
    rec.get(i).held != held,
    env.spent.holds < env.limits.holds,
    rec' = rec.set(i, { ...rec.get(i), held: held }),
    env' = { ...env, spent: { ...env.spent, holds: env.spent.holds + 1 } },
    gh' = gh, net' = net, mem' = mem, outbox' = outbox, live' = live, watch' = watch,
  }

  // ---------------------------------------------------------------------------------------------
  // The daemon.
  // ---------------------------------------------------------------------------------------------

  /// A synchronize fact (intake.PullRequestSynchronized): the record moves to the head, and a read
  /// of an issue in the workflow is owed (workflow's askMergeState, mergeStateOwed).
  action applyHeadEventAt(i: str, k: int): bool = all {
    k >= 0 and k < net.heads.get(i).length(),
    val h = net.heads.get(i)[k]
    val x = rec.get(i)
    val m = if (h > x.head) headMoved(i, x, h) else { r: x, rows: Set() }
    all {
      rec' = rec.set(i, m.r),
      outbox' = outbox.union(kept(m.rows)),
      watch' = watched(watch, i, m.r, m.rows),
      // Every synchronize of an open pull request owes a read (askMergeState), also one whose head
      // the record already holds from a close, a reopen or a followed read.
      mem' = if (x.prState == OPEN and headMoveRead(x.phase)) mem.set(i, { ...mem.get(i), owed: mem.get(i).owed.union(Set(LADDER)) }) else mem,
      net' = { ...net, heads: net.heads.set(i, net.heads.get(i).slice(0, k).concat(net.heads.get(i).slice(k + 1, net.heads.get(i).length()))) },
    },
    gh' = gh, live' = live, env' = env,
  }

  action applyHeadEvent(i: str): bool = applyHeadEventAt(i, 0)
  action applyAnyHeadEvent(i: str): bool = {
    val hs = net.heads.get(i)
    // Equal adjacent copies give the same next state whichever copy is removed.
    nondet k = hs.indices().filter(k => k == 0 or hs[k] != hs[k - 1]).oneOf()
    applyHeadEventAt(i, k)
  }

  /// A push to the base (intake.BasePush, workflow's basePush): each open pull request on the base
  /// that has not recorded this push records it, and a read of each in the workflow is owed, in the
  /// base's batch.
  action applyBaseEventAt(k: int): bool = all {
    k >= 0 and k < net.bases.length(),
    val b = net.bases[k]
    // Unlike synchronize's lifecycle clock fence, BaseMoved compares equality, not ordering.
    val walked = ISSUES.filter(i => rec.get(i).head >= 0 and rec.get(i).prState == OPEN and rec.get(i).baseMoved != b)
    all {
      rec' = rec.keys().mapBy(i => if (walked.contains(i)) { ...rec.get(i), baseMoved: b } else rec.get(i)),
      mem' = mem.keys().mapBy(i =>
        if (walked.contains(i) and basePushRead(rec.get(i).phase)) {
          ...mem.get(i), owed: if (mem.get(i).owed.contains(LADDER)) mem.get(i).owed
            else mem.get(i).owed.union(Set(if (not(MAIN_RULES) and rec.get(i).phase == MERGING) ONCE else LADDER))
        }
        else mem.get(i)),
      net' = { ...net, bases: net.bases.slice(0, k).concat(net.bases.slice(k + 1, net.bases.length())) },
    },
    gh' = gh, outbox' = outbox, live' = live, env' = env, watch' = watch,
  }

  action applyBaseEvent: bool = applyBaseEventAt(0)
  action applyAnyBaseEvent: bool = {
    nondet k = net.bases.indices().filter(k => k == 0 or net.bases[k] != net.bases[k - 1]).oneOf()
    applyBaseEventAt(k)
  }

  /// GitHub's answer now for issue i's pull request, with a rules read that failed or not.
  def answerOf(i: str, rulesUnread: bool): Answer = {
    val g = gh.get(i)
    val m = if (not(g.computed)) UNKNOWN else if (g.conflicts) CONFLICTING else MERGEABLE
    // Timestamp instrumentation only: it changes no daemon decision or GitHub answer.
    val latest = mem.get(i).inflight.foldl(watch.lastApplied.get(i), (n, a) => if (a.readAt > n) a.readAt else n)
    { head: g.head, mergeable: m, rulesUnread: rulesUnread and m == CONFLICTING, ci: g.ci, readAt: latest + 1 }
  }

  /// One read of GitHub for an owed read: GitHub answers for the head it holds, and a CONFLICTING
  /// answer carries the base's rules, whose read can fail (daemon's applyMergeability,
  /// readBaseRules). Every read follows a newer head GitHub shows first (followHead), and the
  /// synchronize it applies owes a ladder of its own. A ladder reads again while GitHub answers
  /// `unknown`; a handoff read reads once; a start read, and merging's one read of a base push,
  /// hand an `unknown` to a ladder (the base's follow reads).
  action readWith(i: str, ruleFail: bool): bool = all {
    val x = rec.get(i)
    val m = mem.get(i)
    val g = gh.get(i)
    val ans = answerOf(i, ruleFail)
    val follows = g.head > x.head
    val f = if (follows) headMoved(i, x, g.head) else { r: x, rows: Set() }
    all {
      m.owed.size() > 0,
      x.prState == OPEN,
      g.state == OPEN,
      m.inflight.length() < MAX_INFLIGHT and m.inflight.length() < env.maxInflight,
      ans.rulesUnread implies env.spent.ruleFails < env.limits.ruleFails,
      rec' = rec.set(i, f.r),
      outbox' = outbox.union(kept(f.rows)),
      watch' = watched(watch, i, f.r, f.rows),
      net' = if (follows) { ...net, heads: net.heads.set(i, net.heads.get(i).select(h => h > g.head)) } else net,
      mem' = mem.set(i, {
        // A followed head applied the synchronize its webhook would have (followHead), and that fact
        // owes a ladder of its own (askMergeState), whatever this read answered.
        owed:
          if ((ans.mergeable == UNKNOWN and (m.owed.contains(LADDER) or m.owed.contains(START) or m.owed.contains(ONCE))) or (follows and headMoveRead(x.phase))) Set(LADDER)
          else Set(),
        inflight: m.inflight.append(ans),
      }),
      env' = if (ans.rulesUnread) { ...env, spent: { ...env.spent, ruleFails: env.spent.ruleFails + 1 } } else env,
    },
    gh' = gh, live' = live,
  }

  action read(i: str): bool = nondet ruleFail = Set(true, false).oneOf() readWith(i, ruleFail)

  /// The durable second read of a first CONFLICTING read (daemon's conflictConfirm), due once
  /// CONFIRM_TICKS have passed. It ends with no read where the pull request is not open or the head
  /// moved (conflictReadLeft). A read follows a newer head GitHub shows first, as readWith's does.
  /// An `unknown` answer is read again (giveUp false), or after its last attempt ends the first
  /// read (intake.ConflictConfirmDone) and hands the head to a ladder.
  action confirmRowWith(i: str, ruleFail: bool, giveUp: bool): bool = all {
    val x = rec.get(i)
    val m = mem.get(i)
    val g = gh.get(i)
    val ans = answerOf(i, ruleFail)
    val left = x.prState != OPEN or x.head != x.first.head or g.state != OPEN
    val follows = not(left) and g.head > x.head
    val f = if (follows) headMoved(i, x, g.head) else { r: x, rows: Set() }
    val owed = if (follows and headMoveRead(x.phase)) m.owed.union(Set(LADDER)) else m.owed
    all {
      x.first.row,
      x.first.age >= CONFIRM_TICKS,
      m.inflight.length() < MAX_INFLIGHT and m.inflight.length() < env.maxInflight,
      ans.rulesUnread implies env.spent.ruleFails < env.limits.ruleFails,
      if (left) all {
        rec' = rec.set(i, { ...x, first: { ...x.first, row: false } }),
        mem' = mem,
      } else if (ans.mergeable == UNKNOWN) all {
        rec' = rec.set(i, if (giveUp) { ...f.r, first: noFirst } else f.r),
        mem' = mem.set(i, { ...m, owed: if (giveUp) owed.union(Set(LADDER)) else owed }),
      } else all {
        rec' = rec.set(i, { ...f.r, first: { ...f.r.first, row: false } }),
        mem' = mem.set(i, { owed: owed, inflight: m.inflight.append(ans) }),
      },
      outbox' = outbox.union(kept(f.rows)),
      watch' = if (follows) watched(watch, i, f.r, f.rows) else watch,
      net' = if (follows) { ...net, heads: net.heads.set(i, net.heads.get(i).select(h => h > g.head)) } else net,
      env' = if (not(left) and ans.rulesUnread) { ...env, spent: { ...env.spent, ruleFails: env.spent.ruleFails + 1 } } else env,
    },
    gh' = gh, live' = live,
  }

  action confirmRow(i: str): bool = {
    nondet ruleFail = Set(true, false).oneOf()
    nondet giveUp = Set(true, false).oneOf()
    confirmRowWith(i, ruleFail, giveUp)
  }

  /// The daemon applies the answer at index k of the reads it holds (intake.PullRequestMergeability,
  /// workflow's Engine.mergeability). An answer for another head than the record's is dropped and
  /// writes no read time. Any other answer writes the record's read time, so every answer read
  /// before it is dropped when it comes (ReadAt before StateReadAt).
  action applyRead(i: str, k: int): bool = all {
    val m = mem.get(i)
    all {
      k < m.inflight.length(),
      val a = m.inflight[k]
      val x = rec.get(i)
      val rest = m.inflight.slice(k + 1, m.inflight.length())
      // Relative read times are a finite order-preserving renaming, independent of which reads
      // the daemon retained. A late-read fault changes `remaining`, never this observation.
      val remaining = if (a.head != x.head) m.inflight.slice(0, k).concat(rest) else rest
      val applied = if (a.head == x.head) a.readAt else watch.lastApplied.get(i)
      val times = remaining.foldl(Set(applied), (ts, b) => ts.union(Set(b.readAt)))
      def rank(t) = times.filter(v => v < t).size()
      val r = { ...env.rules, unread: env.rules.unread or a.rulesUnread }
      val s = if (a.head != x.head) { r: x, rows: Set() } else mergeability(i, x, a, r)
      // The watch's own reading of a confirmation: a CONFLICTING answer of the record's head where a
      // first read of that head stands CONFIRM_TICKS old, or the head already stood confirmed.
      val confirms = a.head == x.head and a.mergeable == CONFLICTING and x.prState == OPEN
        and x.conflicting != x.head and x.first.head == x.head and x.first.age >= CONFIRM_TICKS
      val w0 = { ...watch, confirmed: if (confirms) watch.confirmed.set(i, watch.confirmed.get(i).union(Set(x.head))) else watch.confirmed }
      // The final watch update below normalizes once, after all read observations are added.
      val w1 = watchQueued(w0, i, s.r, s.rows)
      all {
        rec' = rec.set(i, s.r),
        outbox' = outbox.union(kept(s.rows)),
        mem' = mem.set(i, { ...m, inflight: remaining.foldl(List(), (xs, b) => xs.append({ ...b, readAt: rank(b.readAt) })) }),
        watch' = canonicalWatch({
          ...w1,
          lastApplied: watch.lastApplied.set(i, rank(applied)),
          firstEpoch: if (a.head == x.head and a.mergeable == CONFLICTING and x.conflicting != x.head
            and x.first.head != x.head) watch.firstEpoch.set(i, env.spent.restarts) else watch.firstEpoch,
          bad: w1.bad
            .union(if (a.head == x.head and a.readAt < watch.lastApplied.get(i)) Set("noOlderRead") else Set())
            .union(if (a.head == x.head and a.mergeable == MERGEABLE and s.r.conflicting == x.head) Set("markFollowsGitHub") else Set()),
          seen: w1.seen
            .union(if (a.head == x.head and k > 0) Set("lateReadDropped") else Set())
            .union(if (confirms and watch.unknown.get(i).contains(x.head)) Set("unknownThenConfirmed") else Set())
            .union(if (confirms and watch.firstEpoch.get(i) >= 0 and watch.firstEpoch.get(i) < env.spent.restarts) Set("confirmedAcrossRestart") else Set()),
          rechecked: if (env.spent.base >= 2 and a.head == x.head and a.mergeable == CONFLICTING and x.conflicting == x.head and watch.noticed.get(i).contains(x.head)) watch.rechecked.union(Set((i, x.head))) else watch.rechecked,
          cleared: if (a.head == x.head and a.mergeable == MERGEABLE and x.conflicting == x.head) watch.cleared.set(i, watch.cleared.get(i).union(Set(x.head))) else watch.cleared,
          unknown: if (a.head == x.head and a.mergeable == UNKNOWN) watch.unknown.set(i, watch.unknown.get(i).union(Set(x.head))) else watch.unknown,
        }, i, s.r.head, env.spent.restarts, env.limits.restarts),
      },
    },
    gh' = gh, net' = net, live' = live, env' = env,
  }

  /// 30 seconds pass while a first read waits. The daemon applies each answer it holds before the
  /// next tick (a stated bound).
  action tick: bool = all {
    ISSUES.forall(i => mem.get(i).inflight.length() == 0),
    ISSUES.exists(i => rec.get(i).first.head >= 0 and rec.get(i).first.age < CONFIRM_TICKS),
    rec' = rec.keys().mapBy(i => {
      val x = rec.get(i)
      if (x.first.head >= 0 and x.first.age < CONFIRM_TICKS) { ...x, first: { ...x.first, age: x.first.age + 1 } } else x
    }),
    gh' = gh, net' = net, mem' = mem, outbox' = outbox, live' = live, env' = env, watch' = watch,
  }

  /// workflow.expireDeferredReviews: the entry sweep runs after NullMergeableTellAfter.
  /// Time advances past every pending review deadline, even if GitHub never answers decisively.
  action expireReviews: bool = {
    val rows = ISSUES.fold(Set(), (rs, i) => {
      val x = rec.get(i)
      rs.union(if (inWorkflow(x.phase) and deferredReview(x) and not(owedAsk(x)))
        Set({ ...row(i, REVIEW_STUCK, ARCHITECT, x), phase: REVIEWING }) else Set())
    })
    all {
      ISSUES.exists(i => rec.get(i).deferred >= 0),
      ISSUES.forall(i => mem.get(i).inflight.length() == 0),
      rec' = rec.keys().mapBy(i => {
        val x = rec.get(i)
        { ...x, deferred: -1, first: if (x.first.head >= 0) { ...x.first, age: CONFIRM_TICKS } else x.first }
      }),
      outbox' = outbox.union(kept(rows)),
      gh' = gh, net' = net, mem' = mem, live' = live, env' = env, watch' = watch,
    }
  }

  /// The daemon restarts: the reads it held in memory are lost, and it reads every open pull
  /// request once at start (readIssuesAtStart). Outbox rows, the record and the marks stay.
  action restart: bool = all {
    env.spent.restarts < env.limits.restarts,
    // readIssuesAtStart reads each pull request the record holds open (issuesInWorkflow), and the
    // branch of each task that has started, its phase on the line, with none recorded
    // (taskBranchesUnrecorded): the pull request GitHub holds open there is recorded as the opened
    // its webhook would carry (issuePullRequest), which the read follows as a newer head.
    mem' = mem.keys().mapBy(i => {
      val x = rec.get(i)
      { owed: if (x.prState == OPEN and (x.head >= 0 or indexIn(env.line, x.phase) >= 0)) Set(START) else Set(), inflight: List() }
    }),
    env' = { ...env, spent: { ...env.spent, restarts: env.spent.restarts + 1 } },
    // There are no outstanding timestamps after restart, so their relative origin is zero.
    watch' = { ...ISSUES.fold(watch, (w, i) => canonicalWatch(w, i, rec.get(i).head, env.spent.restarts + 1, env.limits.restarts)),
      lastApplied: ISSUES.mapBy(i => 0) },
    gh' = gh, net' = net, rec' = rec, outbox' = outbox, live' = live,
  }

  /// record.pauseHolds holds every modeled notice/merge-forward row, even a stale row.
  /// One pause, in a scenario that INTERRUPTIONS names, is enough to check the hold and the
  /// separate eventual-resume assumption.
  action pauseProject: bool = all {
    not(env.paused), not(env.pauseUsed),
    env' = { ...env, paused: true, pauseUsed: true },
    gh' = gh, net' = net, rec' = rec, mem' = mem, outbox' = outbox, live' = live, watch' = watch,
  }

  action resumeProject: bool = all {
    env.paused,
    env' = { ...env, paused: false },
    gh' = gh, net' = net, rec' = rec, mem' = mem, outbox' = outbox, live' = live, watch' = watch,
  }

  /// The Envoy listener starts refusing forwards to live holders, once in a behaviour of a scenario
  /// that INTERRUPTIONS names: a holder that sends no receipt in time, a holder that does not take
  /// the delivery mode, or a grant that denies the forward.
  action stopAccepting: bool = all {
    env.accepting, not(env.refusalUsed),
    env' = { ...env, accepting: false, refusalUsed: true },
    gh' = gh, net' = net, rec' = rec, mem' = mem, outbox' = outbox, live' = live, watch' = watch,
  }

  /// The listener accepts forwards again (fairListener assumes it does at last).
  action acceptForwards: bool = all {
    not(env.accepting),
    env' = { ...env, accepting: true },
    gh' = gh, net' = net, rec' = rec, mem' = mem, outbox' = outbox, live' = live, watch' = watch,
  }

  /// One outbox run whose forward the listener refuses (notify.ErrNotDelivered, ErrRefusedByHolder,
  /// ErrPublishDenied). deliverHeld returns the publish's error, so a conflict notice and a
  /// merge-forward row keep their retry. noticeAnswered keeps a merge-forward checks-red notice
  /// through every refusal while the conflict it tells is owed (MergeConflictNoticeAt, which
  /// deliverNotice reads before the publish); it finishes another architect notice that the holder
  /// refuses or the grant denies, copies one the holder did not confirm (reholdNotice, kept here as
  /// the row), and retries one that never reached the server. A stale row never reaches the publish
  /// (deliver ends it), and nothing is published while the pause holds the outbox.
  action refuseWith(m: Row, answer: str): bool = all {
    outbox.contains(m), not(env.paused), not(env.accepting),
    live.get(m.issue).contains(m.role),
    if (m.kind == NOTICE) noticeApplies(m, rec.get(m.issue))
    else if (m.kind == CONFLICT_NOTICE) conflictNoticeStillOwed(m, rec.get(m.issue))
    else if (m.kind == REVIEW_STUCK) true
    else not(rowStale(m, rec.get(m.issue))),
    Set("receipt-timeout", "delivery-failed", "capability", "publish-denied").contains(answer),
    val ends = m.kind == REVIEW_STUCK and Set("capability", "publish-denied").contains(answer)
    all {
      outbox' = if (ends) outbox.exclude(Set(m)) else outbox,
      watch' = { ...watch, refused: if (watch.refused == Set() and not(ends)) Set(m) else watch.refused },
    },
    gh' = gh, net' = net, rec' = rec, mem' = mem, live' = live, env' = env,
  }

  action refuse(m: Row): bool = {
    nondet answer = Set("receipt-timeout", "delivery-failed", "capability", "publish-denied").oneOf()
    refuseWith(m, answer)
  }

  action attempt(m: Row): bool = any { deliver(m), refuse(m) }

  /// The distinct row kind records mergeForward's reason source, not arbitrary checks-red notices.
  /// Its captured head, architect recipient and phase must join an actual conflicting visit.
  pure def conflictNoticeForOwner(m: Row, w: Watch): bool =
    m.kind == CONFLICT_NOTICE and m.head >= 0 and m.role == ARCHITECT and m.role == ownerOf(m.phase)
      and w.stood.contains((m.issue, m.head, m.phase))

  /// workflow's MergeConflictNoticeAt: whether the conflict that merge-forward checks-red notice m
  /// tells is still owed to its architect, which the daemon reads before each publish of it.
  pure def conflictNoticeStillOwed(m: Row, x: Record): bool =
    inWorkflow(x.phase) and x.phase == m.phase and x.head == m.head and conflictRound(x) and owedAsk(x)

  /// daemon.deliverHeld waits on ErrNoHolder or an unregistered launch. A live named holder
  /// receives an eligible row while the listener accepts forwards; a stale row ends without a
  /// receipt.
  action deliver(m: Row): bool = all {
    outbox.contains(m),
    not(env.paused),
    val x = rec.get(m.issue)
    val here = live.get(m.issue).contains(m.role)
    // A merge-forward checks-red notice ends unread once the conflict it tells is no longer owed
    // (MergeConflictNoticeAt). A review-stuck notice reaches a live architect whatever the issue's
    // state, and ends unread only when no architect holds the role and the tree lingers
    // (noticeAnswered, architectEnded).
    val stale =
      if (m.kind == NOTICE) not(noticeApplies(m, x))
      else if (m.kind == CONFLICT_NOTICE) not(conflictNoticeStillOwed(m, x))
      else if (m.kind == REVIEW_STUCK) not(inWorkflow(x.phase)) and not(here)
      else rowStale(m, x)
    val reached = here and env.accepting and x.launches.get(m.role) > 0 and not(stale)
    val a = { head: m.head, role: m.role, phase: m.phase }
    all {
      stale or (here and env.accepting),
      outbox' = outbox.exclude(Set(m)),
      watch' = canonicalWatch({
        ...watch,
        // Once for each head: a head's notice reaches one assignment, and each launch of it once.
        bad: watch.bad.union(if (env.paused) Set("pauseHoldsOutbox") else Set()).union(
          if (reached and m.kind == NOTICE and (
            watch.delivered.exists(d => d._1 == m.issue and d._2 == m.head and (d._3 != m.role or d._4 != m.phase))
            or watch.gotNow.contains((m.issue, m.head, m.role))))
            Set("onceForEachHead") else Set())
          .union(if (m.kind == NOTICE and here and x.prState == OPEN and inWorkflow(x.phase)
            and x.head == m.head and x.phase == m.phase and x.conflicting == m.head and not(owedAsk(x))
            and matches(x, a) and not(reached)) Set("noticeDeliveredOnRun") else Set())
          .union(if (m.kind == ASK and not(stale) and here and not(reached)) Set("askDeliveredOnRun") else Set()),
        gotNow: if (reached and m.kind == NOTICE) watch.gotNow.union(Set((m.issue, m.head, m.role))) else watch.gotNow,
        delivered: if (reached and m.kind == NOTICE) watch.delivered.union(Set((m.issue, m.head, m.role, m.phase))) else watch.delivered,
        received: if (reached and (m.kind == NOTICE or m.kind == ASK)) watch.received.union(Set((m.issue, m.head, m.role, m.phase))) else watch.received,
        holdsReceived: if (reached and m.kind == HOLD) watch.holdsReceived.union(Set((m.issue, m.head, m.role, m.phase))) else watch.holdsReceived,
        ownerConflictNoticed: if (reached and conflictNoticeForOwner(m, watch)) watch.ownerConflictNoticed.union(Set((m.issue, m.head))) else watch.ownerConflictNoticed,
        askNow: if (reached and m.kind == ASK) watch.askNow.union(Set((m.issue, m.head, m.role))) else watch.askNow,
        deliveries: if (reached and m.kind == NOTICE) watch.deliveries.set(m.issue, if (watch.deliveries.get(m.issue) < 2) watch.deliveries.get(m.issue) + 1 else 2) else watch.deliveries,
        told: if (reached and Set(NOTICE, ASK, HOLD).contains(m.kind)) watch.told.set(m.issue, watch.told.get(m.issue).union(Set(m.head))) else watch.told,
        seen: watch.seen
          .union(if (m.kind == NOTICE and not(reached)) Set("noticeDropped") else Set())
          .union(if (reached and watch.refused.contains(m)) Set("acceptedAfterFirstRefusal") else Set()),
        refused: watch.refused.exclude(Set(m)),
      }, m.issue, x.head, env.spent.restarts, env.limits.restarts),
      rec' =
        if (reached and m.kind == ASK) rec.set(m.issue, { ...x, ask: { ...x.ask,
          sentLaunch: if (x.launches.get(m.role) > x.ask.sentLaunch) x.launches.get(m.role) else x.ask.sentLaunch } })
        else if (m.kind != NOTICE) rec
        else rec.set(m.issue, {
          ...x,
          pending: x.pending.exclude(Set(a)),
          // ConflictNoticeEnded: the assignment that received it is the head's for good.
          notice: if (reached) { head: m.head, role: m.role, phase: m.phase, delivered: true, sentLaunch: x.launches.get(m.role) } else x.notice,
        }),
    },
    gh' = gh, net' = net, mem' = mem, live' = live, env' = env,
  }

  // ---------------------------------------------------------------------------------------------
  // The steps.
  // ---------------------------------------------------------------------------------------------

  action environment = any {
    nondet i = ISSUES.filter(i => inWorkflow(rec.get(i).phase)).oneOf() any {
      pushHead(i), compute(i), runCI(i), advance(i), moveBack(i), review(i), merge(i), close(i), reopen(i), launch(i), crash(i),
      nondet r = live.get(i).oneOf() readyAgain(i, r),
      nondet held = Set(false, true).oneOf() holdWith(i, held),
    },
    pushBase, pauseProject, resumeProject, stopAccepting, acceptForwards,
  }

  // Each daemon action of one issue as one action, for fairness.
  action applyAny(i: str): bool = nondet k = mem.get(i).inflight.indices().oneOf() applyRead(i, k)
  action deliverFor(i: str): bool = nondet m = outbox.filter(r => r.issue == i).oneOf() attempt(m)

  action daemon = any {
    nondet i = ISSUES.oneOf() any { applyAnyHeadEvent(i), read(i), confirmRow(i), applyAny(i), deliverFor(i) },
    applyAnyBaseEvent, tick, expireReviews, restart,
  }

  // No stutter branch: a final state with no step left is the end of a bounded behaviour, which TLC
  // runs with deadlock checking off and the simulator ends a sample at.
  action step = any { environment, daemon }

  // ---------------------------------------------------------------------------------------------
  // Claims (dispatch://INFRA-6565/spec#b-r-claims).
  // ---------------------------------------------------------------------------------------------

  /// Once for each head: a head's conflict notice reaches one assignment (an owner in a phase), however
  /// many base pushes, reads, confirmations, phase moves and restarts come. A later launch of that
  /// assignment's role in that phase gets it again (launchWith), and a move hands a notice that
  /// reached no session to the next phase's owner (tellConfirmedConflict on the entry).
  val onceForEachHead = not(watch.bad.contains("onceForEachHead"))

  /// Not told falsely: each notice and each ask names a head that two CONFLICTING reads at least a
  /// minute apart confirmed.
  val toldOnlyConfirmed = not(watch.bad.contains("toldOnlyConfirmed"))

  /// Not told falsely: the record never applies a read older than one it applied.
  val noOlderRead = not(watch.bad.contains("noOlderRead"))

  /// Not told falsely: a MERGEABLE read of the head clears the record's confirmed conflict of it.
  val markFollowsGitHub = not(watch.bad.contains("markFollowsGitHub"))

  /// The owner: each notice goes to the worker of the phase, or the owning architect.
  val noticeToOwner = not(watch.bad.contains("noticeToOwner"))

  /// The round goes on: no ask and no hold is queued while a tester's round, or a reviewer's
  /// technical review of the head, is in progress.
  val roundGoesOn = not(watch.bad.contains("roundGoesOn"))

  /// The round goes on: in testing, and in reviewing before the technical review, no ask of the
  /// implementer made before the phase stands unwithdrawn.
  val noAskInRound = ISSUES.forall(i => {
    val x = rec.get(i)
    roundInProgress(x, x.head) and openAsk(x) and x.ask.role == IMPLEMENTER implies x.ask.withdrawn
  })

  /// The merge waits: in merging, a confirmed conflict at the head has its merge forward owed.
  val mergerAsked = ISSUES.forall(i => {
    val x = rec.get(i)
    x.phase == MERGING and x.prState == OPEN and conflictRound(x) implies owedAsk(x)
  })

  /// The merge waits: GitHub merged no head while it conflicted (the environment's own rule).
  val mergedClean = ISSUES.forall(i => gh.get(i).state == MERGED implies not(gh.get(i).conflicts))

  /// Queued by the confirming read, not at some historical time: while a confirmed head still
  /// applies, it is covered by an owed ask or an actual pending/delivered notice assignment.
  /// Ask replays use the standing phase, not the original ask phase (askAgain, mergeForwardMessageOf).
  val toldInTime = ISSUES.forall(i => {
    val x = rec.get(i)
    conflictRound(x) and x.prState == OPEN and inWorkflow(x.phase)
      implies ((owedAsk(x) and (watch.askNow.exists(a => a._1 == i and a._2 == x.head and a._3 == x.ask.role)
          or outbox.exists(m => m.issue == i and m.kind == ASK and m.head == x.head and m.role == x.ask.role)))
        or watch.delivered.exists(d => d._1 == i and d._2 == x.head)
        or outbox.exists(m => m.issue == i and m.kind == NOTICE and m.head == x.head and m.role == ownerOf(x.phase) and m.phase == x.phase and not(owedAsk(x))))
  })

  /// The owner follows the phase: a confirmed conflict whose notice was queued and reached no
  /// session has a notice waiting for the owner of the phase the issue stands in, from the step of a
  /// move (tellConfirmedConflict on the entry), not only from the next read.
  val noticeFollowsOwner = ISSUES.forall(i => {
    val x = rec.get(i)
    conflictNoticeOwed(x) and not(noticeOf(x).delivered)
      implies x.pending.contains({ head: x.head, role: ownerOf(x.phase), phase: x.phase })
  })

  val livenessHeadDomain = SCENARIOS.forall(s => s.limits.head <= MAX_HEAD)
  val noticeEligible = not(watch.bad.contains("noticeEligible"))
  val noticeDeliveredOnRun = not(watch.bad.contains("noticeDeliveredOnRun"))
  val askDeliveredOnRun = not(watch.bad.contains("askDeliveredOnRun"))
  val pauseHoldsOutbox = not(watch.bad.contains("pauseHoldsOutbox"))

  val safety = and {
    onceForEachHead, toldOnlyConfirmed, noOlderRead, markFollowsGitHub, noticeToOwner, roundGoesOn,
    noAskInRound, mergerAsked, mergedClean, toldInTime, noticeFollowsOwner,
    livenessHeadDomain, noticeEligible, noticeDeliveredOnRun, askDeliveredOnRun, pauseHoldsOutbox,
  }

  // ---------------------------------------------------------------------------------------------
  // Liveness: a head that conflicts and stays so is told to an owner.
  // ---------------------------------------------------------------------------------------------

  /// Head h of i's pull request conflicts on GitHub while it is open and the issue in the workflow.
  def stuckAt(i: str, h: int): bool = {
    val g = gh.get(i)
    g.state == OPEN and g.head == h and g.conflicts and inWorkflow(rec.get(i).phase)
  }

  /// Told in time with its premise that the listener accepts the first forward removed: a run whose
  /// first forward is refused and whose next is accepted must reach this violation.
  val toldInTimeWithoutAcceptance = not(watch.seen.contains("acceptedAfterFirstRefusal"))

  val vars = (gh, net, rec, mem, outbox, live, env, watch)

  // The assumptions of Told, each its own conjunct so that a control can remove one alone.
  temporal fairEvents = ISSUES.forall(i => weakFair(applyAnyHeadEvent(i), vars)) and weakFair(applyAnyBaseEvent, vars)
  temporal fairGitHub = ISSUES.forall(i => weakFair(compute(i), vars))
  temporal fairReads = ISSUES.forall(i => weakFair(read(i), vars) and weakFair(confirmRow(i), vars) and weakFair(applyAny(i), vars))
  // Reads are applied before a tick. Repeated finite read batches may enable that tick only
  // intermittently; real time still passes, so weak fairness is not enough for this abstraction.
  temporal fairTicks = strongFair(tick, vars)
  temporal fairOutbox = ISSUES.forall(i => weakFair(deliverFor(i), vars))
  temporal fairSessions = ISSUES.forall(i => weakFair(launch(i), vars))
  temporal fairListener = weakFair(acceptForwards, vars)

  def ownerToldWithoutHolds(i: str, h: int): bool = watch.ownerReceived.contains((i, h)) or watch.ownerConflictNoticed.contains((i, h))
  def ownerToldWithoutConflictNotices(i: str, h: int): bool = watch.ownerReceived.contains((i, h)) or watch.ownerHeld.contains((i, h))
  def ownerTold(i: str, h: int): bool = ownerToldWithoutConflictNotices(i, h) or watch.ownerConflictNoticed.contains((i, h))

  /// Each temporal owner-path fixture has no phase move, so the joined receipt cannot come
  /// from a different standing phase. These never-receipt controls must have counterexamples.
  def ownerReceiptAt(p: str): bool = env.limits.adv == 0 and env.limits.back == 0 and ISSUES.exists(i =>
    rec.get(i).phase == p and rec.get(i).head >= 0 and ownerTold(i, rec.get(i).head))
  temporal noReceiptInAdmitted = always(not(ownerReceiptAt(ADMITTED)))
  temporal noReceiptInAwaitingChildren = always(not(ownerReceiptAt(AWAITING_CHILDREN)))
  temporal noReceiptInPlanningFirst = always(not(ownerReceiptAt(PLANNING) and indexIn(env.line, PLANNING) < indexIn(env.line, IMPLEMENTING)))
  temporal noReceiptInPlanningLast = always(not(ownerReceiptAt(PLANNING) and indexIn(env.line, PLANNING) > indexIn(env.line, IMPLEMENTING)))
  temporal noReceiptInImplementing = always(not(ownerReceiptAt(IMPLEMENTING)))
  temporal noReceiptInTesting = always(not(ownerReceiptAt(TESTING)))
  temporal noReceiptInReviewing = always(not(ownerReceiptAt(REVIEWING)))
  temporal noReceiptInAccepting = always(not(ownerReceiptAt(ACCEPTING) and indexIn(env.line, PLANNING) < indexIn(env.line, ACCEPTING)))
  temporal noReceiptInAcceptingBeforePlanner = always(not(ownerReceiptAt(ACCEPTING) and indexIn(env.line, PLANNING) > indexIn(env.line, ACCEPTING)))
  temporal noReceiptInRetro = always(not(ownerReceiptAt(RETRO)))
  temporal noReceiptInMerging = always(not(ownerReceiptAt(MERGING)))
  temporal noReceiptInAwaitingPerson = always(not(ownerReceiptAt(AWAITING_PERSON)))
  temporal noReceiptInStep = always(not(ownerReceiptAt(STEP)))

  temporal toldWhileStuck = ISSUES.forall(i => 0.to(MAX_HEAD).forall(h =>
    eventually(always(stuckAt(i, h))) implies eventually(ownerTold(i, h))))

  temporal fairResume = weakFair(resumeProject, vars)
  temporal fair = and { fairEvents, fairGitHub, fairReads, fairTicks, fairOutbox, fairSessions, fairResume, fairListener }
  /// A behaviour in which every GitHub event reaches the daemon.
  temporal healthy = always(env.spent.lost == 0)

  /// Told: under every assumption, a head that stays conflicting is told to an owner.
  temporal told = fair implies (healthy implies toldWhileStuck)
  /// Told when an event is lost for good, the redelivery sweep's 72 hours past: the gap the README shows.
  temporal toldDespiteALostEvent = fair implies toldWhileStuck
  // Each control removes one assumption and must give a counterexample.
  temporal toldWithoutEvents = and { fairGitHub, fairReads, fairTicks, fairOutbox, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileStuck)
  temporal toldWithoutGitHub = and { fairEvents, fairReads, fairTicks, fairOutbox, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileStuck)
  temporal toldWithoutReads = and { fairEvents, fairGitHub, fairTicks, fairOutbox, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileStuck)
  temporal toldWithoutTicks = and { fairEvents, fairGitHub, fairReads, fairOutbox, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileStuck)
  temporal toldWithoutOutbox = and { fairEvents, fairGitHub, fairReads, fairTicks, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileStuck)
  temporal toldWithoutSessions = and { fairEvents, fairGitHub, fairReads, fairTicks, fairOutbox, fairResume, fairListener } implies (healthy implies toldWhileStuck)
  temporal toldWithoutResume = and { fairEvents, fairGitHub, fairReads, fairTicks, fairOutbox, fairSessions, fairListener } implies (healthy implies toldWhileStuck)
  temporal toldWithoutListener = and { fairEvents, fairGitHub, fairReads, fairTicks, fairOutbox, fairSessions, fairResume } implies (healthy implies toldWhileStuck)
  /// Narrower message-list control: a post-review hold, not the implementer's ask, tells the owner.
  temporal toldWithoutHolds = fair implies (healthy implies ISSUES.forall(i => 0.to(MAX_HEAD).forall(h =>
    eventually(always(stuckAt(i, h))) implies eventually(ownerToldWithoutHolds(i, h)))))
  /// The original NOTICE/ASK/HOLD-only predicate misses accepting before a later planner.
  temporal toldWithoutConflictNotices = fair implies (healthy implies ISSUES.forall(i => 0.to(MAX_HEAD).forall(h =>
    eventually(always(stuckAt(i, h))) implies eventually(ownerToldWithoutConflictNotices(i, h)))))

  /// The current-head form is equivalent on these bounded, increasing GitHub heads.
  /// Joined owner credit is monotone: a hold is removed only when a receipt replaces it.
  /// For the final head, (F G stuck => F received) equals G F (!stuck or received).
  /// Unlike a single eventual current-head receipt, an earlier head cannot satisfy it.
  temporal toldWhileCurrentHead = ISSUES.forall(i => always(eventually(
    not(stuckAt(i, gh.get(i).head)) or ownerTold(i, gh.get(i).head))))
  temporal toldCurrentHead = fair implies (healthy implies toldWhileCurrentHead)
  temporal toldDespiteALostEventCurrentHead = fair implies toldWhileCurrentHead
  temporal toldWithoutEventsCurrentHead = and { fairGitHub, fairReads, fairTicks, fairOutbox, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileCurrentHead)
  temporal toldWithoutGitHubCurrentHead = and { fairEvents, fairReads, fairTicks, fairOutbox, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileCurrentHead)
  temporal toldWithoutReadsCurrentHead = and { fairEvents, fairGitHub, fairTicks, fairOutbox, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileCurrentHead)
  temporal toldWithoutTicksCurrentHead = and { fairEvents, fairGitHub, fairReads, fairOutbox, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileCurrentHead)
  temporal toldWithoutOutboxCurrentHead = and { fairEvents, fairGitHub, fairReads, fairTicks, fairSessions, fairResume, fairListener } implies (healthy implies toldWhileCurrentHead)
  temporal toldWithoutSessionsCurrentHead = and { fairEvents, fairGitHub, fairReads, fairTicks, fairOutbox, fairResume, fairListener } implies (healthy implies toldWhileCurrentHead)
  temporal toldWithoutResumeCurrentHead = and { fairEvents, fairGitHub, fairReads, fairTicks, fairOutbox, fairSessions, fairListener } implies (healthy implies toldWhileCurrentHead)
  temporal toldWithoutListenerCurrentHead = and { fairEvents, fairGitHub, fairReads, fairTicks, fairOutbox, fairSessions, fairResume } implies (healthy implies toldWhileCurrentHead)
  temporal toldWithoutHoldsCurrentHead = fair implies (healthy implies
    ISSUES.forall(i => always(eventually(not(stuckAt(i, gh.get(i).head))
      or ownerToldWithoutHolds(i, gh.get(i).head)))))
  temporal toldWithoutConflictNoticesCurrentHead = fair implies (healthy implies
    ISSUES.forall(i => always(eventually(not(stuckAt(i, gh.get(i).head))
      or ownerToldWithoutConflictNotices(i, gh.get(i).head)))))

  // ---------------------------------------------------------------------------------------------
  // Witnesses (dispatch://INFRA-6565/spec#b-r-witnesses): each an observation the checker must reach.
  // ---------------------------------------------------------------------------------------------

  /// The owner of phase p was told about the head it stands at, by a notice.
  def toldIn(p: str): bool = ISSUES.exists(i => {
    val x = rec.get(i)
    x.phase == p and watch.delivered.contains((i, x.head, ownerOf(p), p))
  })
  val toldInAdmitted = toldIn(ADMITTED)
  val toldInAwaitingChildren = toldIn(AWAITING_CHILDREN)
  val toldInPlanning = toldIn(PLANNING)
  val toldInImplementing = toldIn(IMPLEMENTING)
  val toldInTesting = toldIn(TESTING)
  val toldInReviewing = toldIn(REVIEWING)
  val toldInAccepting = toldIn(ACCEPTING)
  val toldInRetro = toldIn(RETRO)
  val toldInAwaitingPerson = toldIn(AWAITING_PERSON)
  val toldInStep = toldIn(STEP)
  val askedInImplementing = ISSUES.exists(i => {
    val x = rec.get(i)
    x.phase == IMPLEMENTING and x.ask.head == x.head and x.ask.role == IMPLEMENTER and watch.told.get(i).contains(x.head)
  })
  val mergerAskedOnEntry = ISSUES.exists(i => {
    val x = rec.get(i)
    x.phase == MERGING and watch.mergingEntries.contains((i, x.head))
      and watch.mergerReceived.contains((i, x.head))
  })
  val toldTwoHeads = ISSUES.exists(i => watch.delivered.filter(d => d._1 == i).map(d => d._2).size() >= 2)
  val oneNoticeAcrossBasePushes = env.spent.base >= 2 and ISSUES.exists(i => watch.deliveries.get(i) == 1
    and watch.delivered.exists(d => d._1 == i and d._2 == rec.get(i).head and watch.rechecked.contains((i, d._2))))
  val confirmedAcrossRestart = watch.seen.contains("confirmedAcrossRestart")
  val clearedAndReturned = ISSUES.exists(i => watch.cleared.get(i).exists(h => conflictRound(rec.get(i)) and rec.get(i).head == h))
  val unknownThenConfirmed = watch.seen.contains("unknownThenConfirmed")
  val lateReadDropped = watch.seen.contains("lateReadDropped")
  val noticeDropped = watch.seen.contains("noticeDropped")
  val askWithdrawnOnEntry = ISSUES.exists(i => {
    val x = rec.get(i)
    conflictDefersForRound(x.phase) and x.ask.head == x.head and x.ask.withdrawn
  })
  val askAfterReview = ISSUES.exists(i => {
    val x = rec.get(i)
    x.phase == REVIEWING and x.reviewed == x.head and x.ask.head == x.head and x.ask.phase == REVIEWING and not(x.ask.withdrawn)
  })
}
