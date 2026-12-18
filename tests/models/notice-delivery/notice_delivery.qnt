// -*- mode: Bluespec; -*-
/// How one notice reaches someone: the daemon's notice core decides it, the outbox executor
/// publishes each attempt to Envoy, Envoy's listener forwards it to a live session or keeps it for
/// the role's next session and drops its copy at the keep's end with a dead letter, and the role's
/// and the controller's holders come and go. Two protocols: today's publish, which asks Envoy to
/// keep nothing, and the keep-time publish of cybermonklabs/legion#10289, where the core waits on
/// Envoy's kept copy and moves the notice on at that copy's dead letter. README.md names the Go
/// and the Lean each action states, and the clock, recovery and delivery assumptions.
module notice_delivery {
  // ---------------------------------------------------------------------------------------------
  // Bounds. One time unit stands for the longest of Envoy's sweep interval, a dead letter's
  // delivery and the stream clock's lead; README.md gives the scale.
  // ---------------------------------------------------------------------------------------------

  /// The core's keep (Limits.keep, Notice/State.lean:170-176), and the keep time the daemon asks
  /// Envoy for (keep_for), in time units.
  pure val KEEP = 1
  /// How far ahead of the listener's clock the stream's clock may stamp a stored copy: Envoy
  /// counts a copy's window from the stream's store time (role_keep.go:68-75) and judges its end
  /// on the listener's clock (keptCopyExpired, role_keep.go:77-83).
  pure val MAX_SKEW = 1
  /// Envoy's longest expiry lag: a copy past its window is dropped by a walk within SWEEP, and its
  /// dead letter reaches the daemon within LETTER when the daemon and Envoy are up and not slow.
  pure val SWEEP = 1
  pure val LETTER = 1
  /// The core's own point for a notice waiting on a kept copy, counted from Envoy's held answer:
  /// the keep plus Envoy's longest expiry lag, so the point comes only after Envoy dropped the copy.
  pure val FALLBACK = KEEP + MAX_SKEW + SWEEP + LETTER
  /// The longest a notice waits at its recipient, and at the controller, before a session there
  /// takes it or it moves on (G6, notice_reaches_someone clauses 6 and 7, with Envoy's lag added).
  pure val BOUND = FALLBACK + 2
  /// The last time unit a behaviour reaches.
  pure val TMAX = 2 * BOUND + 1

  /// What the environment may do in one behaviour.
  type Budget = {
    churn: int,    // changes of the role's session, startability or eligibility
    ctrl: int,     // changes of the controller's session or its project's pause
    losses: int,   // lost answers, failed forwards and lost dead letters
  }
  const BUDGET: Budget

  pure val ROLE = "role"
  pure val CTRL = "controller"

  // The core's phases of the notice.
  pure val NONE = "none"
  pure val WAITING = "waiting"
  pure val REACHED = "reached"
  pure val OUTAGE = "outage"

  // Envoy's answers to one publish, as the core reads them (Outcome, Notice/State.lean:120-133).
  pure val OK_REACHED = "reached"   // 200: stored for the live holder
  pure val OK_HELD = "held"         // 202: kept for the role's next live holder
  pure val FAILED = "failed"        // 404 with nothing kept, or 504

  // ---------------------------------------------------------------------------------------------
  // State.
  // ---------------------------------------------------------------------------------------------

  /// What the core was last told of a holder (Holder, Notice/State.lean:62-77): the role's state
  /// mapped from Envoy's registry and Legion's start (NT-17), and its eligibility.
  type Holder = { told: bool, state: str, eligible: bool }

  /// The notice the core holds (Notice, Notice/State.lean:79-95): its phase, its current target,
  /// its publishes so far (the attempt a result must name), when the publish to its current target
  /// went out (sent), when it was raised, and, for the keep-time protocol, whether its current
  /// attempt is held at Envoy and when the core heard that. outstanding says the current attempt
  /// has no result yet.
  type Notice = {
    phase: str, target: str, attempts: int, sent: int, raised: int, held: bool, heldAt: int, outstanding: bool,
  }

  /// One outbox row of the executor: an attempt and its target, how often it was carried, whether
  /// it waits for the next time unit (a publish again after a failed one is paced), whether a carry
  /// that asked for a keep lost its answer, so Envoy may keep a copy of it, and whether it is done.
  type Row = { attempt: int, target: str, carries: int, paced: bool, mayHaveKept: bool, answered: bool }

  /// Envoy's answer to a carry of the row of an attempt, on its way to the executor.
  type Answer = { attempt: int, target: str, outcome: str }

  /// A copy Envoy keeps on a lane (the role's or the controller's kept lane): its dedupe key, its
  /// store time on the stream's clock, and whether a session took it or a walk dropped it.
  type Copy = { lane: str, key: int, store: int, state: str }

  /// A dead letter on its way to the daemon: the lane and key of the copy a walk dropped.
  type Letter = { lane: str, key: int }

  /// Observations, never decisions.
  type Watch = {
    roleTook: bool,       // a role session took a copy
    ctrlTook: bool,       // a controller session took a copy
    lateRoleTake: bool,   // a role session took a copy after a controller session took one
    keptTaken: bool,      // a role session took a copy Envoy kept for it
    lateLetter: bool,     // a dead letter came after the core had moved the notice on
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
  var letters: Set[Letter]
  var spent: Budget
  var watch: Watch

  // ---------------------------------------------------------------------------------------------
  // Rules.
  // ---------------------------------------------------------------------------------------------

  /// A holder takes a notice: it is eligible, and its session runs or Legion can start one
  /// (Holder.takes, Notice/Step.lean:31-32).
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

  /// The dedupe key a publish of attempt carries: the attempt itself, so a dead letter names the
  /// publish its copy came from (NT-14).
  pure def keyOf(attempt: int): int = attempt

  pure def forRow(r: Row, a: Answer): bool = r.attempt == a.attempt and r.target == a.target

  /// The result the executor gives the core for an attempt when an answer finishes its row: a
  /// session took it, or Envoy may keep a copy of it (a held answer, or an earlier carry that asked
  /// for a keep and lost its answer), or the answer itself. A failure answered to a later carry
  /// does not show that no earlier carry left a copy.
  pure def resultOf(r: Row, a: Answer): str =
    if (a.outcome == OK_REACHED) OK_REACHED
    else if (a.outcome == OK_HELD or r.mayHaveKept) OK_HELD
    else a.outcome

  /// Whether a result of the given attempt answers the notice's current publish (Rules.apply,
  /// Notice/Step.lean:139-145).
  def answersCurrent(attempt: int, target: str): bool =
    notice.phase == WAITING and notice.attempts == attempt and notice.target == target

  /// Whether a dead letter is of the current attempt's kept copy.
  def letterCurrent(l: Letter): bool =
    notice.phase == WAITING and notice.held and notice.target == l.lane and keyOf(notice.attempts) == l.key

  /// Whether the core moves the waiting notice on now. A notice whose current attempt has no
  /// result waits for it: Envoy may yet store or keep it. A notice whose current attempt Envoy may
  /// keep waits for that copy's dead letter (letter, below), or for its own point, which comes only
  /// after Envoy dropped the copy. Any other notice moves on when its target cannot take it or its
  /// keep there ended (mustMove, Notice/Step.lean:81-82).
  def mustMove: bool = and {
    notice.phase == WAITING,
    not(notice.outstanding),
    if (notice.held) now >= notice.heldAt + FALLBACK
    else not(takes(viewOf(notice.target))) or now >= notice.sent + KEEP,
  }

  /// A new row for attempt to target.
  pure def rowOf(attempt: int, target: str, paced: bool): Row =
    { attempt: attempt, target: target, carries: 0, paced: paced, mayHaveKept: false, answered: false }

  /// The notice moved on from its target (moveOn, Notice/Step.lean:63-72): from its recipient to
  /// the controller when the controller takes it, else into the outage item; from the controller
  /// into the outage item.
  def movedOn: { notice: Notice, rows: Set[Row] } =
    if (notice.target == ROLE and takes(ctrlView))
      {
        notice: { ...notice, target: CTRL, attempts: notice.attempts + 1, sent: now, held: false, heldAt: -1, outstanding: true },
        rows: rows.union(Set(rowOf(notice.attempts + 1, CTRL, false))),
      }
    else
      { notice: { ...notice, phase: OUTAGE, held: false, outstanding: false }, rows: rows }

  /// The core's result for its current publish (onResult, Notice/Step.lean:89-93): reached ends
  /// it; held keeps it, waiting on Envoy's copy; failed publishes it again under the same keep
  /// (paced by the executor), or moves it on where it must move.
  def resulted(outcome: str): { notice: Notice, rows: Set[Row] } =
    if (outcome == OK_REACHED)
      { notice: { ...notice, phase: REACHED, outstanding: false }, rows: rows }
    else if (outcome == OK_HELD)
      { notice: { ...notice, held: true, heldAt: now, outstanding: false }, rows: rows }
    else if (not(takes(viewOf(notice.target))) or now >= notice.sent + KEEP)
      movedOn
    else
      {
        notice: { ...notice, attempts: notice.attempts + 1, outstanding: true },
        rows: rows.union(Set(rowOf(notice.attempts + 1, notice.target, true))),
      }

  /// A session of lane takes a copy now: the observations it changes.
  def tookOn(w: Watch, lane: str, kept: bool): Watch =
    if (lane == ROLE) { ...w, roleTook: true, lateRoleTake: w.lateRoleTake or w.ctrlTook, keptTaken: w.keptTaken or kept }
    else { ...w, ctrlTook: true }

  def laneLive(lane: str): bool = if (lane == ROLE) role.live else ctrl.live

  /// A kept copy is past its window on the listener's clock (keptCopyExpired, role_keep.go:77-83).
  def expired(c: Copy): bool = now > c.store + KEEP

  // ---------------------------------------------------------------------------------------------
  // Init.
  // ---------------------------------------------------------------------------------------------

  action init = all {
    now' = 0,
    nondet s = 0.to(MAX_SKEW).oneOf()
    skew' = s,
    nondet k = Set(false, true).oneOf()
    keepFor' = k,
    nondet live = Set(false, true).oneOf()
    role' = { live: live, startable: true, eligible: true },
    nondet clive = Set(false, true).oneOf()
    ctrl' = { live: clive, paused: false },
    roleView' = { told: false, state: "none", eligible: false },
    ctrlView' = { told: false, state: "none", eligible: false },
    notice' = { phase: NONE, target: ROLE, attempts: 0, sent: 0, raised: 0, held: false, heldAt: -1, outstanding: false },
    rows' = Set(),
    answers' = Set(),
    copies' = Set(),
    letters' = Set(),
    spent' = { churn: 0, ctrl: 0, losses: 0 },
    watch' = { roleTook: false, ctrlTook: false, lateRoleTake: false, keptTaken: false, lateLetter: false,
      fellBack: false, reachedUntaken: false },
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
    notice' = notice, rows' = rows, answers' = answers, copies' = copies, letters' = letters, watch' = watch,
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
    notice' = notice, rows' = rows, answers' = answers, copies' = copies, letters' = letters, watch' = watch,
  }

  /// A holder event reaches the core: what the world holds of the role, or of the controller, as
  /// it is now. Holder events may lag the world by any time; the core is told each holder before
  /// the first raise (NT-18, raise below).
  action tellHolder(target: str): bool = all {
    if (target == ROLE) all { roleView != roleHolder(role), roleView' = roleHolder(role), ctrlView' = ctrlView }
    else all { ctrlView != ctrlHolder(ctrl), ctrlView' = ctrlHolder(ctrl), roleView' = roleView },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl,
    notice' = notice, rows' = rows, answers' = answers, copies' = copies, letters' = letters, spent' = spent, watch' = watch,
  }

  // ---------------------------------------------------------------------------------------------
  // The notice core.
  // ---------------------------------------------------------------------------------------------

  /// A producer raises the notice to the role (Rules.apply's raise, Notice/Step.lean:135-138): the
  /// core publishes it when the role takes it, and moves it on at once otherwise.
  action raise: bool = all {
    notice.phase == NONE,
    roleView.told,
    ctrlView.told,
    val first = { ...notice, phase: WAITING, target: ROLE, attempts: 1, sent: now, raised: now, outstanding: true }
    if (takes(roleView))
      all { notice' = first, rows' = Set(rowOf(1, ROLE, false)) }
    else if (takes(ctrlView))
      all { notice' = { ...first, target: CTRL }, rows' = Set(rowOf(1, CTRL, false)) }
    else
      all { notice' = { ...first, phase: OUTAGE, outstanding: false }, rows' = rows },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, answers' = answers, copies' = copies, letters' = letters, spent' = spent, watch' = watch,
  }

  /// The core's settle at an event: a notice that must move moves on (settle, Notice/Step.lean:85-86).
  action settle: bool = all {
    mustMove,
    val after = movedOn
    all { notice' = after.notice, rows' = after.rows },
    watch' = { ...watch, fellBack: watch.fellBack or notice.held },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, answers' = answers, copies' = copies, letters' = letters, spent' = spent,
  }

  // ---------------------------------------------------------------------------------------------
  // The executor and Envoy's listener.
  // ---------------------------------------------------------------------------------------------

  /// The executor carries a row to Envoy (POST /v1/messages/publish through notify's publish,
  /// notify.go:269): with keep false today, or with the keep time (#10289's keep_for). Envoy
  /// stores the message for a live holder (200), or a forward to it fails (504); with no live
  /// holder it keeps the message on the lane under the row's key, or answers a repeat of a key
  /// whose copy is still inside its window with that copy (storeKeptRoleCopy), and answers 202;
  /// with keep false it keeps nothing and answers 404. The answer may be lost, and the row is then
  /// carried again: one claimant carries a row at a time.
  action carry(r: Row, forwardFails: bool, lose: bool): bool = all {
    rows.contains(r),
    not(r.answered),
    not(r.paced),
    not(answers.exists(a => forRow(r, a))),
    (forwardFails or lose) implies spent.losses < BUDGET.losses,
    val keep = keepFor
    val key = keyOf(r.attempt)
    val live = laneLive(r.target)
    val standing = copies.filter(c => c.lane == r.target and c.key == key and c.state == "kept" and not(expired(c)))
    val outcome = if (live and not(forwardFails)) OK_REACHED
      else if (live) FAILED
      else if (keep) OK_HELD
      else FAILED
    all {
      copies' = if (not(live) and keep and standing == Set())
        copies.union(Set({ lane: r.target, key: key, store: now + skew, state: "kept" }))
        else copies,
      answers' = if (lose) answers else answers.union(Set({ attempt: r.attempt, target: r.target, outcome: outcome })),
      watch' = if (outcome == OK_REACHED) tookOn(watch, r.target, false) else watch,
      rows' = rows.exclude(Set(r)).union(Set({ ...r, carries: r.carries + 1, mayHaveKept: r.mayHaveKept or (lose and keep) })),
    },
    spent' = if (forwardFails or lose) { ...spent, losses: spent.losses + 1 } else spent,
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, notice' = notice, letters' = letters,
  }

  /// Envoy's answer reaches the executor, which finishes the attempt's row and gives the core the
  /// attempt's result (resultOf); an answer to a row already done is dropped.
  action answer(a: Answer): bool = all {
    answers.contains(a),
    answers' = answers.exclude(Set(a)),
    val open = rows.filter(r => forRow(r, a) and not(r.answered))
    if (open == Set())
      all { notice' = notice, rows' = rows, watch' = watch }
    else
      val r = open.fold({ attempt: 0, target: "", carries: 0, paced: false, mayHaveKept: false, answered: false }, (acc, x) => x)
      val outcome = resultOf(r, a)
      if (answersCurrent(a.attempt, a.target))
        val after = resulted(outcome)
        all {
          notice' = after.notice,
          rows' = after.rows.map(x => if (forRow(x, a)) { ...x, answered: true } else x),
          watch' = { ...watch, reachedUntaken: watch.reachedUntaken or
            (outcome == OK_REACHED and not(if (a.target == ROLE) watch.roleTook else watch.ctrlTook)) },
        }
      else
        all { notice' = notice, rows' = rows.map(x => if (forRow(x, a)) { ...x, answered: true } else x), watch' = watch },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, copies' = copies, letters' = letters, spent' = spent,
  }

  /// Envoy hands a kept copy inside its window to the lane's live session (drainKeptRole,
  /// role_keep.go:1154-1189).
  action handOver(c: Copy): bool = all {
    copies.contains(c),
    c.state == "kept",
    laneLive(c.lane),
    not(expired(c)),
    copies' = copies.exclude(Set(c)).union(Set({ ...c, state: "taken" })),
    watch' = tookOn(watch, c.lane, true),
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, notice' = notice, rows' = rows, answers' = answers, letters' = letters, spent' = spent,
  }

  /// A walk drops a kept copy past its window and sends its sender a dead letter
  /// (judgeKeptRoleCopy, role_keep.go:2119-2200), which may be lost.
  action drop(c: Copy, lose: bool): bool = all {
    copies.contains(c),
    c.state == "kept",
    expired(c),
    lose implies spent.losses < BUDGET.losses,
    copies' = copies.exclude(Set(c)).union(Set({ ...c, state: "dropped" })),
    letters' = if (lose) letters else letters.union(Set({ lane: c.lane, key: c.key })),
    spent' = if (lose) { ...spent, losses: spent.losses + 1 } else spent,
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, notice' = notice, rows' = rows, answers' = answers, watch' = watch,
  }

  /// A dead letter reaches the daemon, on time or late: the core moves the notice on when it names
  /// the copy of the current attempt, and changes nothing otherwise.
  action letter(l: Letter): bool = all {
    letters.contains(l),
    letters' = letters.exclude(Set(l)),
    if (letterCurrent(l))
      val after = movedOn
      all { notice' = after.notice, rows' = after.rows, watch' = watch }
    else
      all { notice' = notice, rows' = rows, watch' = { ...watch, lateLetter: watch.lateLetter or notice.phase != WAITING or notice.target != l.lane } },
    now' = now, skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView,
    ctrlView' = ctrlView, answers' = answers, copies' = copies, spent' = spent,
  }

  // ---------------------------------------------------------------------------------------------
  // Time.
  // ---------------------------------------------------------------------------------------------

  /// Work that must happen before time goes on: a row to carry, an answer to deliver, a copy past
  /// its window that the walk has not dropped within SWEEP, and the core's settle. Holder events,
  /// handovers and dead letters may wait any time. A publish again after a failed one waits for the
  /// next time unit.
  val due: bool = or {
    rows.exists(r => not(r.answered) and not(r.paced) and not(answers.exists(a => forRow(r, a)))),
    answers != Set(),
    copies.exists(c => c.state == "kept" and now >= c.store + KEEP + 1 + SWEEP),
    mustMove,
  }

  /// Time goes on while the notice waits, or while Envoy keeps a copy of it.
  action tick: bool = all {
    now < TMAX,
    not(due),
    notice.phase == WAITING or copies.exists(c => c.state == "kept"),
    now' = now + 1,
    rows' = rows.map(r => { ...r, paced: false }),
    skew' = skew, keepFor' = keepFor, role' = role, ctrl' = ctrl, roleView' = roleView, ctrlView' = ctrlView,
    notice' = notice, answers' = answers, copies' = copies, letters' = letters, spent' = spent, watch' = watch,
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
    any { handOver(c), drop(c, lose) },
    nondet l = letters.oneOf()
    letter(l),
    roleChanges,
    ctrlChanges,
    nondet t = Set(ROLE, CTRL).oneOf()
    tellHolder(t),
    tick,
  }

  // ---------------------------------------------------------------------------------------------
  // Properties.
  // ---------------------------------------------------------------------------------------------

  /// G6 (notice_reaches_someone, Notice/Spec.lean:196-212): each notice reaches a session of its
  /// recipient, or the controller within the bound, or the outage item: a notice still waiting at
  /// its recipient BOUND after its raise has a role session that took it, and one still waiting at
  /// the controller BOUND after it went there has a session that took it.
  val reachesSomeone: bool = and {
    (notice.phase == WAITING and notice.target == ROLE and now > notice.raised + BOUND) implies watch.roleTook,
    (notice.phase == WAITING and notice.target == CTRL and now > notice.sent + BOUND) implies watch.ctrlTook,
  }

  /// The exactly-one pair: no role session takes a copy of the notice after a controller session
  /// took one.
  val exactlyOnePair: bool = not(watch.lateRoleTake)

  /// Envoy's reached means a session took the publish (NT-12): the core ends no notice as reached
  /// that no session took.
  val reachedMeansTaken: bool = not(watch.reachedUntaken)

  /// Witness: a role session took a copy Envoy kept for it after a held answer (the keep path,
  /// NT-10): today's keep-false publish cannot reach it.
  val keptCopyTaken: bool = watch.keptTaken

  /// Witness: a dead letter that is missing or late: the core moved a held notice on at its own
  /// point, and the controller took it.
  val fellBackWithoutLetter: bool = watch.fellBack and watch.ctrlTook

  /// Witness: a dead letter that came late, after the core had moved the notice on.
  val lateLetterIgnored: bool = watch.lateLetter

  /// Witness: today's protocol delivers by a failed answer and a publish again: a role session
  /// took a later attempt of a notice published with keep false.
  val deliveredOnRepublish: bool = not(keepFor) and watch.roleTook and notice.attempts >= 2 and notice.target == ROLE

  /// Witness: a role session took a kept copy, and the controller was sent the notice too, since
  /// Envoy tells the daemon of a dropped copy but not of a taken one.
  val takenAndEscalated: bool = watch.keptTaken and notice.target == CTRL
}
