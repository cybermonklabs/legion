// -*- mode: Bluespec; -*-
/// How one notice reaches someone: the daemon's notice core decides it, the outbox executor
/// publishes each attempt to Envoy, and Envoy's listener stores it for the holder's live session,
/// keeps it for the lane's next session, copies an unread frame to the kept lane when its holder
/// loses the role, sends the sender a receipt when a session takes a frame or a kept copy, and drops
/// a kept copy at the keep's end with a dead letter, while the role's and the controller's holders
/// come and go. It states the notice core at origin/infra-3570/notice-core 5e58256c
/// (Cores/Notice/Step.lean and State.lean, and the executor in internal/daemon/notice_core.go), with
/// one bound per notice at each target, counted from its first publish there: each publish asks
/// Envoy to keep it only for the time left to that publish's keep end, and none goes once no time is
/// left. The core's own rules, a full keep for every publish and publishes until the bound, are the
/// planted fault core-bound-from-sent. Two protocols: today's publish, which asks Envoy to keep
/// nothing, and the keep-time publish of cybermonklabs/legion#10289. README.md names the Go and the
/// Lean each action states, and the clock, recovery and delivery assumptions.
module notice_delivery {
  // ---------------------------------------------------------------------------------------------
  // Bounds. The protocol's times are parameters, not constants of the code: the deployed keep is
  // one hour (Limits.default's keep, Notice/State.lean:240; roleKeepWindow), and so is Envoy's lag,
  // deployed too (Limits.default's lag). One time unit here stands for the longest of Envoy's
  // sweep interval, a dead letter's or a receipt's delivery and the stream clock's lead, so the
  // model checks the order of the events around the keep's end, not its length.
  // ---------------------------------------------------------------------------------------------

  /// The core's keep, and the most keep time the daemon asks Envoy for (keep_for). Two units, so a
  /// publish again after a failure, paced to the next unit, still has time left to ask for.
  pure val KEEP = 2
  /// How far ahead of the listener's clock the stream's clock may stamp a stored copy: Envoy
  /// counts a copy's window from the stream's store time (keptCopyDeadline) and judges its end on
  /// the listener's clock (keptCopyExpired).
  pure val MAX_SKEW = 1
  /// Envoy's longest expiry lag: a copy past its window is dropped by a walk within SWEEP, and a
  /// dead letter or a receipt reaches the daemon within LETTER while both are up and not slow.
  pure val SWEEP = 1
  pure val LETTER = 1
  /// The executor carries each row it holds within CARRY of the row's ready time.
  pure val CARRY = 1
  /// The keep plus Envoy's longest expiry lag: the core's Limits.bound (keep + lag), counted from the
  /// notice's first publish at its target.
  pure val FALLBACK = KEEP + MAX_SKEW + SWEEP + LETTER
  /// The longest a notice waits at its recipient, and at the controller, before a session there
  /// takes it or it moves on (G6, notice_reaches_someone clauses 6 and 7, with the executor's
  /// carry and Envoy's lag added).
  pure val BOUND = FALLBACK + 2
  /// The last time unit a behaviour reaches.
  pure val TMAX = 2 * BOUND

  /// The dedupe key of every publish of the notice: the executor publishes every attempt, to the
  /// role and to the controller, under its outbox row's key (record.OutboxKey(row.ID):
  /// notice_core.go:740 for an escalate, and Notice.Published for a deliver, outbox.go:2937, at
  /// 5e58256c).
  pure val ROW_KEY = 1

  /// What the environment may do in one behaviour.
  type Budget = {
    churn: int,    // changes of the role's session, startability or eligibility
    ctrl: int,     // changes of the controller's session or its project's pause
    losses: int,   // lost answers, failed forwards and lost dead letters
  }
  const BUDGET: Budget
  /// The stream clock's leads over the listener's clock a behaviour may choose from, each at most
  /// MAX_SKEW.
  const SKEWS: Set[int]

  pure val ROLE = "role"
  pure val CTRL = "controller"

  // The core's phases of the notice.
  pure val NONE = "none"
  pure val WAITING = "waiting"
  pure val REACHED = "reached"
  pure val OUTAGE = "outage"

  // What the executor gives the core for one publish (Outcome, Notice/State.lean:148-153).
  pure val OK_STORED = "stored"   // 200 holder: stored on the holder's agent subject, its receipt owed
  pure val OK_HELD = "held"       // 202, or an answer that did not come (notify.ErrAnswerLost)
  pure val FAILED = "failed"      // 404 with nothing kept, or 504

  // A copy's states.
  pure val STORED = "stored"      // on the holder's agent subject, its session's ack owed
  pure val KEPT = "kept"          // on the lane's kept lane
  pure val TAKEN = "taken"        // a session's consumer acknowledged it
  pure val DROPPED = "dropped"    // a walk dropped it, or a takeover did not copy it

  // ---------------------------------------------------------------------------------------------
  // State.
  // ---------------------------------------------------------------------------------------------

  /// What the core was last told of a holder (Holder, Notice/State.lean:80-83): the role's state
  /// mapped from Envoy's registry and Legion's start (NT-17), and its eligibility.
  type Holder = { told: bool, state: str, eligible: bool }

  /// The notice the core holds (Notice, Notice/State.lean:88-107): its phase, its current target,
  /// its publishes so far (the attempt a result must name), when the publish to its current target
  /// went out (sent), when it was raised, and whether its current publish has no answer yet
  /// (outstanding, the core's `awaiting`). held is an observation: whether the current target's last
  /// answer stored or kept the notice.
  type Notice = {
    phase: str, target: str, attempts: int, sent: int, raised: int, held: bool, outstanding: bool,
  }

  /// One outbox publish of the executor: an attempt and its target, the time from which the
  /// executor may carry it (a publish again after a failure is paced to the next time unit), the
  /// notice's first publish at that target (sent), and whether it was carried and answered.
  type Row = { attempt: int, target: str, ready: int, sent: int, carried: bool, answered: bool }

  /// What the executor gives the core for a carry of the publish of an attempt.
  type Answer = { attempt: int, target: str, outcome: str }

  /// A copy of the notice in Envoy: its lane, its dedupe key, the end of its window on the stream's
  /// clock (its store time plus the keep its publish asked for), whether its publish asked for less
  /// than the full keep (short), its state, and whether a takeover copied it to the kept lane.
  type Copy = { lane: str, key: int, until: int, short: bool, state: str, over: bool }

  /// What Envoy tells the sender of a copy: its lane and key, whether a session took it (a receipt)
  /// or a walk dropped it (a dead letter), and when it is due at the daemon.
  type Report = { lane: str, key: int, took: bool, due: int }

  /// Observations, never decisions.
  type Watch = {
    roleTook: bool,       // a role session took a copy
    ctrlTook: bool,       // a controller session took a copy
    lateRoleTake: bool,   // a role session took a copy after a controller session took one
    lateCtrlTake: bool,   // the controller took a copy after a role session took one
    atOnceFromRole: bool, // the core moved the notice on from its role at once, its holder no longer taking it
    keptTaken: bool,      // a session took a copy Envoy kept at a publish's 202
    takenOver: bool,      // a session took a takeover's copy of a frame its holder did not read
    shortTaken: bool,     // a session took a copy whose publish asked for less than the full keep
    receipted: bool,      // a receipt ended the notice
    outageOnLetter: bool, // the controller copy's dead letter wrote the notice into the outage item
    lateLetter: bool,     // a report came after the core had moved the notice on
    fellBack: bool,       // the core moved a held notice on at its own point
    reachedUntaken: bool, // the core ended a notice as reached that no session took
  }

  var now: int
  /// The stream clock's lead over the listener's, chosen per behaviour.
  var skew: int
  /// The protocol: whether the executor asks Envoy for a keep time (#10289) or keeps nothing.
  var keepFor: bool
  /// The role's holder as the world has it: whether a session runs (Envoy's registry live),
  /// whether Legion can start one, and whether its issue is eligible.
  var role: { live: bool, startable: bool, eligible: bool }
  /// The controller as the world has it: whether its session runs, and whether its project is
  /// paused.
  var ctrl: { live: bool, paused: bool }
  var roleView: Holder
  var ctrlView: Holder
  var notice: Notice
  var rows: Set[Row]
  var answers: Set[Answer]
  var copies: Set[Copy]
  var reports: Set[Report]
  var spent: Budget
  var watch: Watch

  // ---------------------------------------------------------------------------------------------
  // Rules.
  // ---------------------------------------------------------------------------------------------

  /// A holder takes a notice: it is eligible, and its session runs or Legion can start one
  /// (Holder.takes, Notice/Step.lean:48-49).
  pure def takes(h: Holder): bool = h.told and h.eligible and (h.state == "running" or h.state == "startable")

  /// The core's holder state of the role (NT-17): a live session is running; with none, Legion can
  /// start one or cannot.
  pure def roleHolder(r: { live: bool, startable: bool, eligible: bool }): Holder =
    { told: true, state: if (r.live) "running" else if (r.startable) "startable" else "notStartable", eligible: r.eligible }

  /// The controller's holder: R42 says a person stops it by pausing its project, and an operator
  /// starts it (no executor starts it, NT-21), so an unpaused controller takes notices.
  pure def ctrlHolder(c: { live: bool, paused: bool }): Holder =
    { told: true, state: if (c.live) "running" else "startable", eligible: not(c.paused) }

  def viewOf(target: str): Holder = if (target == ROLE) roleView else ctrlView

  pure def forRow(r: Row, a: Answer): bool = r.attempt == a.attempt and r.target == a.target

  /// Whether a result of the given attempt answers the notice's current publish (Rules.apply's
  /// result, Notice/Step.lean:174-180: only the current attempt's).
  def answersCurrent(attempt: int, target: str): bool =
    notice.phase == WAITING and notice.attempts == attempt and notice.target == target

  /// Whether the core moves the waiting notice on now (mustMove, Notice/Step.lean:110-111). A notice
  /// whose current publish has no answer stays put (the core's `awaiting`). Any other moves on at once
  /// once its target no longer takes it, R14's and R42's "the controller gets the notice at once",
  /// and at its one bound otherwise: its first publish at the target plus the keep plus Envoy's lag.
  def mustMove: bool = and {
    notice.phase == WAITING,
    not(notice.outstanding),
    or {
      not(takes(viewOf(notice.target))),
      now >= notice.sent + FALLBACK,
    },
  }

  /// The keep a publish asks Envoy for: the time left to its first publish's keep end at the target.
  def keepLeft(r: Row): int = if (r.sent + KEEP > now) r.sent + KEEP - now else 0

  /// A new publish of attempt to target, ready at `ready`.
  pure def rowOf(attempt: int, target: str, ready: int, sent: int): Row =
    { attempt: attempt, target: target, ready: ready, sent: sent, carried: false, answered: false }

  /// The notice moved on from its target (moveOn, Notice/Step.lean:83-90): from its recipient to
  /// the controller when the controller takes it, else into the outage item; from the controller
  /// into the outage item. A move on from the role whose holder no longer takes the notice is
  /// R14's at-once move, which Envoy's copy of it can outlive (atOnceFromRole, exactlyOnePair).
  def movedOn: { notice: Notice, rows: Set[Row], watch: Watch } = {
    val atOnce = notice.target == ROLE and not(takes(roleView))
    val after = { ...watch, atOnceFromRole: watch.atOnceFromRole or atOnce }
    if (notice.target == ROLE and takes(ctrlView))
      {
        notice: { ...notice, target: CTRL, attempts: notice.attempts + 1, sent: now, held: false, outstanding: true },
        rows: rows.union(Set(rowOf(notice.attempts + 1, CTRL, now, now))),
        watch: after,
      }
    else
      { notice: { ...notice, phase: OUTAGE, held: false, outstanding: false }, rows: rows, watch: after }
  }

  /// The core's result for its current publish (onResult, Notice/Step.lean:119-123): stored and
  /// held keep the notice, its receipt owed; failed moves it on where its target no longer takes it,
  /// publishes it again while time is left to its keep end, and otherwise leaves it for its bound.
  /// No answer ends a notice: only a receipt does.
  def resulted(outcome: str): { notice: Notice, rows: Set[Row], watch: Watch } =
    if (outcome == OK_STORED)
      { notice: { ...notice, held: true, outstanding: false }, rows: rows, watch: watch }
    else if (outcome == OK_HELD)
      { notice: { ...notice, held: true, outstanding: false }, rows: rows, watch: watch }
    else if (not(takes(viewOf(notice.target))))
      movedOn
    else if (now + 1 >= notice.sent + KEEP)
      { notice: { ...notice, outstanding: false }, rows: rows, watch: watch }
    else
      {
        notice: { ...notice, attempts: notice.attempts + 1, outstanding: true },
        rows: rows.union(Set(rowOf(notice.attempts + 1, notice.target, now + 1, notice.sent))),
        watch: watch,
      }

  /// A session of lane takes a copy now: the observations it changes.
  def tookOn(w: Watch, lane: str, kept: bool): Watch =
    if (lane == ROLE)
      { ...w, roleTook: true, lateRoleTake: w.lateRoleTake or w.ctrlTook, keptTaken: w.keptTaken or kept }
    else
      { ...w, ctrlTook: true, lateCtrlTake: w.lateCtrlTake or w.roleTook, keptTaken: w.keptTaken or kept }

  /// The receipt Envoy sends the sender once a session's consumer acknowledged copy c (#10420).
  def receiptOf(c: Copy): Set[Report] = Set({ lane: c.lane, key: c.key, took: true, due: now + LETTER })

  def laneLive(lane: str): bool = if (lane == ROLE) role.live else ctrl.live

  /// A copy is past its window on the listener's clock (keptCopyExpired).
  def expired(c: Copy): bool = now > c.until

  // ---------------------------------------------------------------------------------------------
  // Init.
  // ---------------------------------------------------------------------------------------------

  action init = all {
    now' = 0,
    nondet s = SKEWS.oneOf()
    skew' = s,
    nondet k = Set(false, true).oneOf()
    keepFor' = k,
    nondet live = Set(false, true).oneOf()
    role' = { live: live, startable: true, eligible: true },
    nondet clive = Set(false, true).oneOf()
    ctrl' = { live: clive, paused: false },
    roleView' = { told: false, state: "none", eligible: false },
    ctrlView' = { told: false, state: "none", eligible: false },
    notice' = { phase: NONE, target: ROLE, attempts: 0, sent: 0, raised: 0, held: false, outstanding: false },
    rows' = Set(),
    answers' = Set(),
    copies' = Set(),
    reports' = Set(),
    spent' = { churn: 0, ctrl: 0, losses: 0 },
    watch' = { roleTook: false, ctrlTook: false, lateRoleTake: false, lateCtrlTake: false, atOnceFromRole: false,
      keptTaken: false, takenOver: false, shortTaken: false, receipted: false, outageOnLetter: false, lateLetter: false, fellBack: false,
      reachedUntaken: false },
  }

  // ---------------------------------------------------------------------------------------------
  // The holders.
  // ---------------------------------------------------------------------------------------------

  /// The role's session starts or ends, Legion's ability to start one changes, or its issue's
  /// eligibility changes. A session starts only for an eligible role Legion can start.
  action roleChanges: bool = all {
    spent.churn < BUDGET.churn,
    nondet live = Set(false, true).oneOf()
    nondet startable = Set(false, true).oneOf()
    nondet eligible = Set(false, true).oneOf()
    all {
      (live and not(role.live)) implies (startable and eligible),
      { live: live, startable: startable, eligible: eligible } != role,
      role' = { live: live, startable: startable, eligible: eligible },
    },
    spent' = { ...spent, churn: spent.churn + 1 },
    now' = now, skew' = skew, keepFor' = keepFor, ctrl' = ctrl, roleView' = roleView, ctrlView' = ctrlView,
    notice' = notice, rows' = rows, answers' = answers, copies' = copies, reports' = reports, watch' = watch,
  }

  /// The controller's session starts or ends (an operator launches it), or its project is paused or
  /// resumed.
  action ctrlChanges: bool = all {
    spent.ctrl < BUDGET.ctrl,
    nondet live = Set(false, true).oneOf()
    nondet paused = Set(false, true).oneOf()
    all {
      { live: live, paused: paused } != ctrl,
      ctrl' = { live: live, paused: paused },
    },
    spent' = { ...spent, ctrl: spent.ctrl + 1 },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, roleView' = roleView, ctrlView' = ctrlView,
    notice' = notice, rows' = rows, answers' = answers, copies' = copies, reports' = reports, watch' = watch,
  }

  /// A holder event reaches the core: what the world holds of the role, or of the controller, as
  /// it is now. Holder events may lag the world by any time; the core is told each holder before
  /// the first raise (NT-18, raise below).
  action tellHolder(target: str): bool = all {
    if (target == ROLE) all { roleView != roleHolder(role), roleView' = roleHolder(role), ctrlView' = ctrlView }
    else all { ctrlView != ctrlHolder(ctrl), ctrlView' = ctrlHolder(ctrl), roleView' = roleView },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl,
    notice' = notice, rows' = rows, answers' = answers, copies' = copies, reports' = reports, spent' = spent, watch' = watch,
  }

  // ---------------------------------------------------------------------------------------------
  // The notice core.
  // ---------------------------------------------------------------------------------------------

  /// A producer raises the notice to the role (Rules.apply's raise and publish, Notice/Step.lean:94-96
  /// and :170-173): the core publishes it when the role takes it, and moves it on at once otherwise.
  /// Every time is counted from the raise, so it comes at time 0, after the holders are told.
  action raise: bool = all {
    notice.phase == NONE,
    now == 0,
    roleView.told,
    ctrlView.told,
    val first = { ...notice, phase: WAITING, target: ROLE, attempts: 1, sent: now, raised: now, outstanding: true }
    if (takes(roleView))
      all { notice' = first, rows' = Set(rowOf(1, ROLE, now, now)) }
    else if (takes(ctrlView))
      all { notice' = { ...first, target: CTRL }, rows' = Set(rowOf(1, CTRL, now, now)) }
    else
      all { notice' = { ...first, phase: OUTAGE, outstanding: false }, rows' = rows },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, answers' = answers, copies' = copies, reports' = reports, spent' = spent, watch' = watch,
  }

  /// The core's settle at an event: a notice that must move moves on (settle, Notice/Step.lean:114-115).
  action settle: bool = all {
    mustMove,
    val after = movedOn
    all { notice' = after.notice, rows' = after.rows },
    watch' = { ...movedOn.watch, fellBack: watch.fellBack or notice.held and takes(viewOf(notice.target)) },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, answers' = answers, copies' = copies, reports' = reports, spent' = spent,
  }

  // ---------------------------------------------------------------------------------------------
  // The executor and Envoy's listener.
  // ---------------------------------------------------------------------------------------------

  /// The executor carries a publish to Envoy (publishKept, outbox.go:468), with keep false today
  /// or with the keep time (#10289's keep_for), under the row's key. Envoy answers a repeat of a key
  /// a session of the lane was stored or took with 200 and forwards it to no one (beforeForward's
  /// repeat), stores a new frame for a live holder (200 holder), or fails the forward (504); with no
  /// live holder it keeps the message on the lane's kept lane, or answers a repeat of a key whose
  /// copy is still inside its window with that copy, and answers 202; with keep false it keeps
  /// nothing and answers 404. An answer that does not come is given to the core as held
  /// (notify.ErrAnswerLost).
  action carry(r: Row, forwardFails: bool, lose: bool): bool = all {
    rows.contains(r),
    not(r.carried),
    now >= r.ready,
    (forwardFails or lose) implies spent.losses < BUDGET.losses,
    val keep = keepFor
    val key = ROW_KEY
    val live = laneLive(r.target)
    val delivered = copies.exists(c => c.lane == r.target and c.key == key and (c.state == STORED or c.state == TAKEN))
    val standing = copies.exists(c => c.lane == r.target and c.key == key and c.state == KEPT and not(expired(c)))
    val window = keepLeft(r)
    val outcome = if (delivered) OK_STORED
      else if (live and not(forwardFails)) OK_STORED
      else if (live) FAILED
      else if (keep) OK_HELD
      else FAILED
    all {
      copies' = if (delivered) copies
        else if (live and not(forwardFails)) copies.union(Set({ lane: r.target, key: key, until: now + skew + window, short: window < KEEP, state: STORED, over: false }))
        else if (not(live) and keep and not(standing)) copies.union(Set({ lane: r.target, key: key, until: now + skew + window, short: window < KEEP, state: KEPT, over: false }))
        else copies,
      answers' = answers.union(Set({ attempt: r.attempt, target: r.target, outcome: if (lose) OK_HELD else outcome })),
      rows' = rows.exclude(Set(r)).union(Set({ ...r, carried: true })),
    },
    spent' = if (forwardFails or lose) { ...spent, losses: spent.losses + 1 } else spent,
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, notice' = notice, reports' = reports, watch' = watch,
  }

  /// The executor gives the core the result of a publish (runNotice, notice_core.go:225-243); an
  /// answer to a publish already answered is dropped.
  action answer(a: Answer): bool = all {
    answers.contains(a),
    answers' = answers.exclude(Set(a)),
    val open = rows.filter(r => forRow(r, a) and not(r.answered))
    if (open == Set())
      all { notice' = notice, rows' = rows, watch' = watch }
    else if (answersCurrent(a.attempt, a.target))
      val after = resulted(a.outcome)
      all {
        notice' = after.notice,
        rows' = after.rows.map(x => if (forRow(x, a)) { ...x, answered: true } else x),
        watch' = { ...after.watch, reachedUntaken: after.watch.reachedUntaken or
          (after.notice.phase == REACHED and not(if (a.target == ROLE) watch.roleTook else watch.ctrlTook)) },
      }
    else
      all { notice' = notice, rows' = rows.map(x => if (forRow(x, a)) { ...x, answered: true } else x), watch' = watch },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, copies' = copies, reports' = reports, spent' = spent,
  }

  /// The holder's live session takes a frame stored on its agent subject inside the frame's window:
  /// its consumer acknowledges it, and Envoy sends the sender a receipt (#10420).
  action ack(c: Copy): bool = all {
    copies.contains(c),
    c.state == STORED,
    laneLive(c.lane),
    not(expired(c)),
    copies' = copies.exclude(Set(c)).union(Set({ ...c, state: TAKEN })),
    reports' = reports.union(receiptOf(c)),
    watch' = { ...tookOn(watch, c.lane, false), shortTaken: watch.shortTaken or c.short },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, notice' = notice, rows' = rows, answers' = answers, spent' = spent,
  }

  /// The holder lost the role before its session read a stored frame: the next claim's takeover
  /// pass copies the frame to the lane's kept lane under its key, with the frame's own window
  /// (runTakeoverPass, keepTakenRoleFrame, role_takeover.go), or does not copy a frame past its
  /// window.
  action takeover(c: Copy): bool = all {
    copies.contains(c),
    c.state == STORED,
    not(laneLive(c.lane)),
    copies' = copies.exclude(Set(c)).union(Set({ ...c, state: if (expired(c)) DROPPED else KEPT, over: true })),
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, notice' = notice, rows' = rows, answers' = answers, reports' = reports, spent' = spent,
    watch' = watch,
  }

  /// Envoy hands a kept copy inside its window to the lane's live session (drainKeptRole,
  /// role_keep.go:1469), whose consumer acknowledges it, and sends the sender a receipt.
  action handOver(c: Copy): bool = all {
    copies.contains(c),
    c.state == KEPT,
    laneLive(c.lane),
    not(expired(c)),
    copies' = copies.exclude(Set(c)).union(Set({ ...c, state: TAKEN })),
    reports' = reports.union(receiptOf(c)),
    watch' = { ...tookOn(watch, c.lane, not(c.over)), takenOver: watch.takenOver or c.over, shortTaken: watch.shortTaken or c.short },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, notice' = notice, rows' = rows, answers' = answers, spent' = spent,
  }

  /// A walk drops a kept copy past its window and sends its sender a dead letter
  /// (judgeKeptRoleCopy and endKeptCopyWithDeadLetter), which may be lost.
  action drop(c: Copy, lose: bool): bool = all {
    copies.contains(c),
    c.state == KEPT,
    expired(c),
    lose implies spent.losses < BUDGET.losses,
    copies' = copies.exclude(Set(c)).union(Set({ ...c, state: DROPPED })),
    reports' = if (lose) reports else reports.union(Set({ lane: c.lane, key: c.key, took: false, due: now + LETTER })),
    spent' = if (lose) { ...spent, losses: spent.losses + 1 } else spent,
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, notice' = notice, rows' = rows, answers' = answers, watch' = watch,
  }

  /// A report reaches the daemon, on time or late. A receipt ends the notice whatever its target
  /// (takeCopy, Notice/Step.lean:106: the one rule that ends a notice). A dead letter of the copy for
  /// the notice's current target moves it on, from the role to the controller and from the
  /// controller into the outage item, once its current publish is answered (expire, :101-102); a
  /// dead letter for a target it has left changes nothing. Both match the notice and the target, not
  /// the attempt: every attempt goes under the row's key.
  action report(p: Report): bool = all {
    reports.contains(p),
    reports' = reports.exclude(Set(p)),
    if (p.took and notice.phase == WAITING)
      all {
        notice' = { ...notice, phase: REACHED, held: false, outstanding: false },
        rows' = rows,
        watch' = { ...watch, receipted: true },
      }
    else if (not(p.took) and notice.phase == WAITING and notice.target == p.lane and not(notice.outstanding))
      val after = movedOn
      all {
        notice' = after.notice,
        rows' = after.rows,
        watch' = { ...after.watch, outageOnLetter: after.watch.outageOnLetter or (notice.target == CTRL) },
      }
    else
      all {
        notice' = notice, rows' = rows,
        watch' = { ...watch, lateLetter: watch.lateLetter or notice.phase != WAITING or notice.target != p.lane },
      },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, answers' = answers, copies' = copies, spent' = spent,
  }

  // ---------------------------------------------------------------------------------------------
  // Time.
  // ---------------------------------------------------------------------------------------------

  /// Work that must happen before time goes on: a publish the executor must carry by now, an answer
  /// to give the core, a kept copy past its window that no walk dropped within SWEEP, a stored frame
  /// whose live session has not taken it by its window's end, a report due at the daemon, and the
  /// core's settle. Holder events, takeovers and handovers may wait any time.
  val due: bool = or {
    rows.exists(r => not(r.carried) and now >= r.ready + CARRY),
    answers != Set(),
    copies.exists(c => c.state == KEPT and now >= c.until + 1 + SWEEP),
    copies.exists(c => c.state == STORED and laneLive(c.lane) and now >= c.until),
    reports.exists(p => now >= p.due),
    mustMove,
  }

  /// Time goes on while the notice waits, or while Envoy holds a copy of it.
  action tick: bool = all {
    now < TMAX,
    not(due),
    notice.phase == WAITING or copies.exists(c => c.state == KEPT or c.state == STORED),
    now' = now + 1,
    skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView, ctrlView' = ctrlView,
    notice' = notice, rows' = rows, answers' = answers, copies' = copies, reports' = reports, spent' = spent, watch' = watch,
  }

  action step = any {
    raise,
    settle,
    nondet r = rows.oneOf()
    nondet fails = Set(false, true).oneOf()
    nondet lose = Set(false, true).oneOf()
    carry(r, fails, lose),
    nondet a = answers.oneOf()
    answer(a),
    nondet c = copies.oneOf()
    nondet lose = Set(false, true).oneOf()
    any { ack(c), takeover(c), handOver(c), drop(c, lose) },
    nondet p = reports.oneOf()
    report(p),
    roleChanges,
    ctrlChanges,
    nondet t = Set(ROLE, CTRL).oneOf()
    tellHolder(t),
    tick,
  }

  // ---------------------------------------------------------------------------------------------
  // Properties.
  // ---------------------------------------------------------------------------------------------

  /// G6 (notice_reaches_someone): each notice reaches a session of its recipient, or the
  /// controller, or the outage item, within the bound: a notice still waiting at its recipient
  /// BOUND after its raise has a role session that took it, and one still waiting at the controller
  /// BOUND after it went there has a session that took it.
  val reachesSomeone: bool = and {
    (notice.phase == WAITING and notice.target == ROLE and now > notice.raised + BOUND) implies watch.roleTook,
    (notice.phase == WAITING and notice.target == CTRL and now > notice.sent + BOUND) implies watch.ctrlTook,
  }

  /// The exactly-one pair, both ways: no role session takes a copy of the notice after a controller
  /// session took one, and the controller takes none after a role session took one. The named
  /// exception is R14's at-once move: a holder that stops taking the notice sends it to the
  /// controller at once, while Envoy keeps its copy for the role's next holder to the end of its
  /// own window, and Envoy's listener has no route by which a sender withdraws that copy.
  val exactlyOnePair: bool = not(watch.lateRoleTake or watch.lateCtrlTake) or watch.atOnceFromRole

  /// A take receipt means delivered (NT-12): the core ends no notice as reached that no session took.
  val reachedMeansTaken: bool = not(watch.reachedUntaken)

  /// Witness: a session took a copy Envoy kept for it (the keep path, NT-10): today's keep-false
  /// publish cannot reach it.
  val keptCopyTaken: bool = watch.keptTaken

  /// Witness: a receipt ended the notice, so the controller got no copy of it.
  val receiptEndedIt: bool = watch.receipted and not(watch.ctrlTook)

  /// Witness: the holder lost the role before its session read the stored frame, and the next
  /// holder took the takeover's copy (#10420's path).
  val storedFrameTakenOver: bool = watch.takenOver

  /// Witness: a session took a copy whose publish, a publish again after a failure, asked Envoy for
  /// only the time left to the first publish's keep end: the single bound's rule is exercised.
  val shortKeepTaken: bool = watch.shortTaken

  /// Witness: the named exception: the core moved the notice on from the role at once, the
  /// controller took it, and the role's next holder then took Envoy's copy of it.
  val keptCopyAfterAtOnceMove: bool = watch.lateRoleTake and watch.atOnceFromRole

  /// Witness: the dead letter of the controller's own kept copy wrote the notice into the outage
  /// item, the dead-letter rule at the controller stage.
  val outageOnControllerLetter: bool = watch.outageOnLetter

  /// Witness: a dead letter that is missing or late: the core moved a held notice on at its own
  /// point, and the controller took it.
  val fellBackWithoutLetter: bool = watch.fellBack and watch.ctrlTook

  /// Witness: a report that came late, after the core had moved the notice on.
  val lateLetterIgnored: bool = watch.lateLetter

  /// Witness: today's protocol delivers by a failed answer and a publish again: a role session
  /// took a later attempt of a notice published with keep false.
  val deliveredOnRepublish: bool = not(keepFor) and watch.roleTook and notice.attempts >= 2 and notice.target == ROLE
}
