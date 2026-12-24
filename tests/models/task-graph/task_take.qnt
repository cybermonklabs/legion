// -*- mode: Bluespec; -*-
/// INFRA-3570's task-take rule (engine-design-md version 5): Dispatch records who has each task and
/// which attempt it is on. A daemon takes the task in Dispatch, records the start, then launches
/// the agent. A task belongs to one team at a time. When a team stops, its tasks open again once its
/// agents have ended. After a crash a daemon launches an agent only if that agent does not exist. A
/// report names its attempt; a report for an old attempt changes nothing. One task X, two daemons
/// D1 and D2 (one team each). README.md names each rule, fault and property.
module task_take {
  const RULES: Set[str]
  const MAX_FAULTS: int
  def on(rule: str): bool = RULES.contains(rule)

  pure val DAEMONS = Set("D1", "D2")
  pure val NOBODY = ""

  /// A take request, carrying the plan version the daemon read.
  type Req = { d: str, ver: int, inA: int, rid: int }
  /// Dispatch's answer to a take. g is a ghost: the grant it belongs to.
  type Ans = { d: str, granted: bool, a: int, g: int }
  /// An agent of attempt a, launched by daemon d under grant g (ghost).
  type Agent = { d: str, a: int, g: int, id: int }
  /// A check of X's work (K1, K2): who has it, its live agents, whether it has reported, and the
  /// attempt of X it checks.
  type Check = { holder: str, live: int, done: bool, on: int }
  /// A grant Dispatch stores under the take's request id (rule 8).
  type Grant = { d: str, a: int, released: bool }
  /// What a daemon last read from Dispatch.
  type View = { known: bool, ver: int, inA: int, holder: str, attempt: int, inPlan: bool, ready: bool, done: bool }

  type State = {
    // Dispatch
    dup: bool,                     // Dispatch is up
    holder: str,                   // who has X
    attempt: int,                  // X's attempt
    done: bool,                    // X has a result for its current attempt
    planVer: int,
    inPlan: bool,
    ready: bool,
    inputAttempt: int,             // the attempt of X's input W
    grants: int -> Grant,          // rule 8: grants by request id
    checks: str -> Check,
    waitSet: Set[str],             // rule 4: the checks a failed round waits for
    waitOn: int,                   // the attempt of X that set is for
    failPending: Set[str],         // DSET removed: failures the daemon has not learned yet
    failedOn: Set[int],            // ghost: attempts of X with an accepted failure
    badCheckTake: bool,            // ghost: a new check was taken on an attempt with an accepted failure
    // messages waiting for Dispatch, and answers waiting for a daemon
    reqs: Set[Req],
    answers: Set[Ans],
    reports: Set[Agent],           // agents' reports, waiting for Dispatch
    releases: Set[str],            // daemons' releases, waiting for Dispatch
    // daemons: up, view, pending and launched are memory; record and stopping survive a crash
    up: str -> bool,
    view: str -> View,
    pending: str -> bool,          // a take is out and unanswered
    record: str -> int,            // the recorded start: the attempt, or -1
    rid: str -> int,               // rule 8: the request id of the daemon's last take, saved first, or -1
    nextRid: int,
    toRecord: str -> int,          // RECORD removed only: launched, start not recorded yet (memory)
    launched: str -> bool,         // the daemon launched the agent of its record
    stopping: str -> bool,         // the team is stopped
    // the process layer
    inflight: Set[Agent],          // launches not yet started
    live: Set[Agent],
    nextId: int,
    // ghosts
    grant: int,                    // grants made so far; the current grant's number
    badGrant: bool,                // Dispatch granted a take of X while X was not in the plan or not ready
    oldChanged: bool,              // a report of an earlier grant changed Dispatch's results or holder
    reopens: int,
    faults: int,
  }

  var s: State

  pure val NO_VIEW: View = { known: false, ver: 0, inA: 0, holder: NOBODY, attempt: 0, inPlan: false, ready: false, done: false }

  pure val INIT: State = {
    dup: true, holder: NOBODY, attempt: 0, done: false, planVer: 1, inPlan: true, ready: true, inputAttempt: 0,
    grants: Map(), checks: Set("K1", "K2").mapBy(k => { holder: NOBODY, live: 0, done: false, on: -1 }),
    waitSet: Set(), waitOn: -1, failPending: Set(), failedOn: Set(), badCheckTake: false,
    rid: DAEMONS.mapBy(d => -1), nextRid: 0,
    reqs: Set(), answers: Set(), reports: Set(), releases: Set(),
    up: DAEMONS.mapBy(d => true), view: DAEMONS.mapBy(d => NO_VIEW), pending: DAEMONS.mapBy(d => false),
    record: DAEMONS.mapBy(d => -1), toRecord: DAEMONS.mapBy(d => -1), launched: DAEMONS.mapBy(d => false),
    stopping: DAEMONS.mapBy(d => false),
    inflight: Set(), live: Set(), nextId: 0,
    grant: 0, badGrant: false, oldChanged: false, reopens: 0, faults: 0,
  }

  pure def agentsOf(st: State, d: str): Set[Agent] = st.live.union(st.inflight).filter(x => x.d == d)

  // ---- Dispatch ----

  /// Dispatch answers a take request. R-take: it grants only if nobody holds X (compare and set).
  /// R-idem: a repeated take by the holder returns its existing grant. R-attempt: a new grant starts
  /// a new attempt. R-plan: the take names the plan version and the input's attempt the daemon read,
  /// and Dispatch refuses it if either has changed. R-ready (proposed): Dispatch also checks at the
  /// take that X is in the plan and ready.
  def answerTake(st: State, r: Req): { st: State, ans: Ans } = {
    val planOk = (not(on("R-plan")) or (r.ver == st.planVer and r.inA == st.inputAttempt)) and
      (not(on("R-ready")) or (st.inPlan and st.ready))
    val old = st.grants.keys().contains(r.rid)
    val repeat = st.holder == r.d and on("R-idem")
    val free = not(on("R-take")) or st.holder == NOBODY or repeat
    // Rule 8 (RID): a repeated take returns the grant it made, or says the attempt is over; it never
    // brings back a released task. Without RID it brings back the old grant.
    if (old and st.grants.get(r.rid).released and on("RID"))
      { st: st, ans: { d: r.d, granted: false, a: st.grants.get(r.rid).a, g: st.grant } }
    else if (old and st.grants.get(r.rid).released)
      { st: { ...st, holder: r.d, attempt: st.grants.get(r.rid).a,
              grants: st.grants.set(r.rid, { ...st.grants.get(r.rid), released: false }) },
        ans: { d: r.d, granted: true, a: st.grants.get(r.rid).a, g: st.grant } }
    else {
      val granted = planOk and free and not(st.done)
      val fresh = granted and not(repeat)
      val a2 = if (fresh and on("R-attempt")) st.attempt + 1 else st.attempt
      val g2 = if (fresh) st.grant + 1 else st.grant
      { st: { ...st,
              holder: if (granted) r.d else st.holder,
              attempt: a2, grant: g2,
              grants: if (granted and r.rid >= 0) st.grants.put(r.rid, { d: r.d, a: a2, released: false }) else st.grants,
              badGrant: st.badGrant or (granted and not(st.inPlan and st.ready)) },
        ans: { d: r.d, granted: granted, a: a2, g: g2 } }
    }
  }

  /// Dispatch takes in an agent's report. A report for an old attempt changes nothing (R-old).
  def takeReport(st: State, r: Agent): State = {
    val counts = not(on("R-old")) or r.a == st.attempt
    { ...st,
      reports: st.reports.exclude(Set(r)),
      done: st.done or counts,
      oldChanged: st.oldChanged or (counts and r.g != st.grant) }
  }

  // ---- checks of X's work (rule 4 in Dispatch) ----

  def checkTake(st: State, k: str, d: str): State =
    { ...st, checks: st.checks.set(k, { holder: d, live: st.checks.get(k).live + 1, done: false, on: st.attempt }),
      badCheckTake: st.badCheckTake or (st.failedOn.contains(st.attempt) and not(st.waitSet.contains(k))) }

  /// A check's report. A report on an old attempt of X changes nothing. DSET: the transaction that
  /// accepts the first failure fixes the set of running checks on that attempt to wait for.
  def checkReport(st: State, k: str, isFail: bool): State = {
    val c = st.checks.get(k)
    val st1 = { ...st, checks: st.checks.set(k, { ...c, live: c.live - 1, done: true }) }
    if (c.on != st.attempt or not(isFail)) st1
    else if (on("DSET")) {
      val running = CHECK_IDS.filter(x => x != k and st.checks.get(x).live > 0 and st.checks.get(x).on == st.attempt)
      { ...st1, failedOn: st1.failedOn.union(Set(st.attempt)), waitOn: st.attempt,
        waitSet: if (st.waitSet == Set()) Set(k).union(running) else st.waitSet.union(Set(k)) }
    }
    else { ...st1, failedOn: st1.failedOn.union(Set(st.attempt)), failPending: st1.failPending.union(Set(k)) }
  }

  def learnFail(st: State): State = {
    val running = CHECK_IDS.filter(x => st.checks.get(x).live > 0 and st.checks.get(x).on == st.attempt)
    { ...st, waitSet: st.waitSet.union(st.failPending).union(running), waitOn: st.attempt, failPending: Set() }
  }

  def closeRound(st: State): State =
    { ...st, attempt: st.attempt + 1, done: false, waitSet: Set(), waitOn: -1,
      checks: st.checks.keys().mapBy(c => if (st.waitSet.contains(c)) { holder: NOBODY, live: 0, done: false, on: -1 }
                                         else st.checks.get(c)) }

  // ---- moves without faults ----

  type Move = { kind: str, d: str, k: str }
  pure val KINDS = Set("dispatchUp", "restart", "deliverTake", "deliverRelease", "deliverReport", "receive",
    "adopt", "launch", "recordAfter", "start", "report", "endAgent", "release", "read", "take", "seeEnd",
    "personRelease", "retake", "checkTake", "checkPass", "checkRelaunch", "learnFail", "closeRound",
    "personReleaseCheck")
  pure val CHECK_IDS = Set("K1", "K2")

  pure def firstReq(st: State, d: str): Set[Req] = st.reqs.filter(r => r.d == d)
  pure def firstAns(st: State, d: str): Set[Ans] = st.answers.filter(a => a.d == d)
  pure def one(xs: Set[a], z: a): a = xs.fold(z, (acc, x) => x)
  pure val NO_REQ: Req = { d: NOBODY, ver: 0, inA: 0, rid: -1 }
  pure val NO_ANS: Ans = { d: NOBODY, granted: false, a: 0, g: 0 }
  pure val NO_AGENT: Agent = { d: NOBODY, a: 0, g: 0, id: -1 }

  def canMove(st: State, mv: Move): bool = {
    val d = mv.d
    if (mv.kind == "dispatchUp") not(st.dup) and d == "D1"
    else if (mv.kind == "restart") on("RESTART") and not(st.up.get(d))
    else if (mv.kind == "deliverTake") st.dup and firstReq(st, d) != Set()
    else if (mv.kind == "deliverRelease") st.dup and st.releases.contains(d)
    else if (mv.kind == "deliverReport") st.dup and st.reports.exists(r => r.d == d)
    else if (mv.kind == "receive") st.up.get(d) and firstAns(st, d) != Set()
    // R-idem: the daemon acts on Dispatch's record of who holds X, not on the answer it got.
    else if (mv.kind == "adopt")
      on("R-idem") and st.up.get(d) and st.dup and st.holder == d and not(st.done) and
      st.record.get(d) != st.attempt and st.toRecord.get(d) == -1 and not(st.stopping.get(d)) and
      agentsOf(st, d) == Set()
    else if (mv.kind == "launch")
      // R-seen: the daemon launches again under the same attempt only after it has seen the
      // earlier launch end. Without R-seen it relaunches without having seen that.
      st.up.get(d) and not(st.stopping.get(d)) and (not(st.launched.get(d)) or not(on("R-seen"))) and
      not(st.done) and
      (if (st.record.get(d) >= 0)
         // CONFIRM (brief rule 8): the daemon confirms in Dispatch that its team still has X under
         // the recorded attempt, then launches. Without CONFIRM it launches on its record alone when
         // Dispatch cannot be read. R-exist: launch only if no agent of that attempt exists.
         (if (on("CONFIRM")) st.dup and st.holder == d and st.record.get(d) == st.attempt
          else st.record.get(d) == st.attempt or not(st.dup)) and
         not(on("R-exist-check") and st.live.exists(x => x.a == st.record.get(d)))
       else
         // R-down removed: the daemon launches on its own reading that X is open.
         not(on("R-down")) and st.view.get(d).known and st.view.get(d).holder == NOBODY and
         not(st.view.get(d).done))
    else if (mv.kind == "recordAfter") st.up.get(d) and st.toRecord.get(d) >= 0
    else if (mv.kind == "start") st.inflight.exists(x => x.d == d)
    else if (mv.kind == "report") st.live.exists(x => x.d == d) and not(st.stopping.get(d))
    else if (mv.kind == "endAgent") st.live.union(st.inflight).exists(x => x.d == d) and st.stopping.get(d)
    // R-stop: a stopped team releases X only after its agents have ended, also after its own crash.
    else if (mv.kind == "release")
      st.up.get(d) and st.stopping.get(d) and not(st.releases.contains(d)) and
      (not(on("R-stop")) or agentsOf(st, d) == Set()) and
      // The daemon acts on Dispatch's record of who holds X (or on its own recorded start).
      ((st.dup and st.holder == d) or st.record.get(d) >= 0)
    else if (mv.kind == "read") st.up.get(d) and st.dup
    // Rule 8: after a crash the daemon repeats its saved take, under the same request id.
    else if (mv.kind == "retake")
      st.up.get(d) and st.rid.get(d) >= 0 and st.record.get(d) == -1 and not(st.pending.get(d)) and
      not(st.stopping.get(d)) and st.view.get(d).known
    // Rule 4: a check of X's finished attempt is taken (and its agent started) by a team. DSET: once
    // Dispatch has accepted a failure, it refuses a take of a new check on that attempt.
    else if (mv.kind == "checkTake")
      CHECK_IDS.contains(mv.k) and st.up.get(d) and st.dup and not(st.stopping.get(d)) and
      st.checks.get(mv.k).holder == NOBODY and st.done and
      not(st.checks.get(mv.k).done and st.checks.get(mv.k).on == st.attempt) and
      not(on("DSET") and st.waitSet != Set() and not(st.waitSet.contains(mv.k)))
    else if (mv.kind == "checkPass") CHECK_IDS.contains(mv.k) and st.dup and st.checks.get(mv.k).live > 0
    // R2 for checks: a check's daemon starts it again if its agent ended without a report.
    else if (mv.kind == "checkRelaunch")
      CHECK_IDS.contains(mv.k) and st.checks.get(mv.k).holder == d and st.up.get(d) and
      st.checks.get(mv.k).live == 0 and not(st.checks.get(mv.k).done)
    // DSET removed: X's daemon fixes the set when it learns of the failure.
    else if (mv.kind == "learnFail") not(on("DSET")) and st.up.get(d) and st.dup and st.holder == d and st.failPending != Set()
    // Rule 4: when every check of the set has reported, Dispatch opens one new attempt of X; the
    // team keeps X.
    else if (mv.kind == "closeRound")
      d == "D1" and st.dup and st.waitSet != Set() and st.waitSet.forall(c => st.checks.get(c).done)
    // (6) for checks: a person releases a check whose daemon is down, after its agent has ended.
    else if (mv.kind == "personReleaseCheck")
      on("PERSON") and CHECK_IDS.contains(mv.k) and d == "D1" and st.checks.get(mv.k).holder != NOBODY and
      not(st.up.get(st.checks.get(mv.k).holder)) and
      (not(on("PERSON-check")) or st.checks.get(mv.k).live == 0)
    // The daemon sees that its launched agent has ended.
    else if (mv.kind == "seeEnd") st.up.get(d) and st.launched.get(d) and agentsOf(st, d) == Set()
    // (6) With the daemon down, a person may release its task, after its old agents have ended
    // (PERSON). PERSON-check removed: the person releases while an old agent still runs.
    else if (mv.kind == "personRelease")
      on("PERSON") and d == "D1" and st.dup and st.holder != NOBODY and not(st.up.get(st.holder)) and
      (not(on("PERSON-check")) or agentsOf(st, st.holder) == Set())
    else if (mv.kind == "take")
      st.up.get(d) and not(st.stopping.get(d)) and not(st.pending.get(d)) and st.record.get(d) == -1 and
      st.view.get(d).known and st.view.get(d).holder == NOBODY and st.view.get(d).inPlan and
      st.view.get(d).ready and not(st.view.get(d).done)
    else false
  }

  def applyMove(st: State, mv: Move): State = {
    val d = mv.d
    if (mv.kind == "dispatchUp") { ...st, dup: true }
    else if (mv.kind == "restart") { ...st, up: st.up.set(d, true) }
    else if (mv.kind == "deliverTake") {
      val r = one(firstReq(st, d), NO_REQ)
      val res = answerTake(st, r)
      { ...res.st, reqs: st.reqs.exclude(Set(r)), answers: st.answers.union(Set(res.ans)) }
    }
    else if (mv.kind == "deliverRelease")
      { ...st, releases: st.releases.exclude(Set(d)), holder: if (st.holder == d) NOBODY else st.holder,
        grants: st.grants.keys().mapBy(i => if (st.grants.get(i).d == d) { ...st.grants.get(i), released: true }
                                            else st.grants.get(i)) }
    else if (mv.kind == "deliverReport") takeReport(st, one(st.reports.filter(r => r.d == d), NO_AGENT))
    else if (mv.kind == "receive") {
      val an = one(firstAns(st, d), NO_ANS)
      val st1 = { ...st, answers: st.answers.exclude(Set(an)), pending: st.pending.set(d, false) }
      if (not(an.granted)) { ...st1, view: st1.view.set(d, NO_VIEW), rid: st1.rid.set(d, -1) }
      // R-record: the start is recorded before the launch.
      else if (on("R-record")) { ...st1, record: st1.record.set(d, an.a) }
      // R-record removed: the daemon launches first and records the start in a later step.
      else { ...st1, inflight: st1.inflight.union(Set({ d: d, a: an.a, g: an.g, id: st1.nextId })),
             nextId: st1.nextId + 1, launched: st1.launched.set(d, true), toRecord: st1.toRecord.set(d, an.a) }
    }
    else if (mv.kind == "adopt") { ...st, record: st.record.set(d, st.attempt), launched: st.launched.set(d, false) }
    else if (mv.kind == "seeEnd") { ...st, launched: st.launched.set(d, false) }
    else if (mv.kind == "personRelease")
      { ...st, holder: NOBODY, record: st.record.set(st.holder, -1),
        grants: st.grants.keys().mapBy(i => if (st.grants.get(i).d == st.holder) { ...st.grants.get(i), released: true }
                                            else st.grants.get(i)) }
    else if (mv.kind == "launch") {
      val a = if (st.record.get(d) >= 0) st.record.get(d) else st.view.get(d).attempt + 1
      { ...st, record: st.record.set(d, a), launched: st.launched.set(d, true),
        inflight: st.inflight.union(Set({ d: d, a: a, g: st.grant, id: st.nextId })), nextId: st.nextId + 1 }
    }
    else if (mv.kind == "recordAfter")
      { ...st, record: st.record.set(d, st.toRecord.get(d)), toRecord: st.toRecord.set(d, -1) }
    else if (mv.kind == "start") {
      val x = one(st.inflight.filter(y => y.d == d), NO_AGENT)
      // R-exist: a launch is keyed by (task, attempt), so a second launch of a key makes no second agent.
      val dup2 = on("R-exist-key") and st.live.exists(y => y.a == x.a)
      { ...st, inflight: st.inflight.exclude(Set(x)), live: if (dup2) st.live else st.live.union(Set(x)) }
    }
    else if (mv.kind == "report") {
      val x = one(st.live.filter(y => y.d == d), NO_AGENT)
      { ...st, live: st.live.exclude(Set(x)), reports: st.reports.union(Set(x)) }
    }
    else if (mv.kind == "endAgent") {
      val xs = st.live.union(st.inflight).filter(y => y.d == d)
      { ...st, live: st.live.exclude(xs), inflight: st.inflight.exclude(xs) }
    }
    else if (mv.kind == "release")
      { ...st, releases: st.releases.union(Set(d)), record: st.record.set(d, -1), launched: st.launched.set(d, false) }
    else if (mv.kind == "read")
      { ...st, view: st.view.set(d, { known: true, ver: st.planVer, inA: st.inputAttempt, holder: st.holder, attempt: st.attempt,
                                      inPlan: st.inPlan, ready: st.ready, done: st.done }) }
    else if (mv.kind == "take")
      // Rule 8: the daemon saves the request id first, then sends the take.
      { ...st, reqs: st.reqs.union(Set({ d: d, ver: st.view.get(d).ver, inA: st.view.get(d).inA, rid: st.nextRid })),
        rid: st.rid.set(d, st.nextRid), nextRid: st.nextRid + 1, pending: st.pending.set(d, true) }
    else if (mv.kind == "retake")
      { ...st, reqs: st.reqs.union(Set({ d: d, ver: st.view.get(d).ver, inA: st.view.get(d).inA, rid: st.rid.get(d) })),
        pending: st.pending.set(d, true) }
    else if (mv.kind == "checkTake") checkTake(st, mv.k, d)
    else if (mv.kind == "checkPass") checkReport(st, mv.k, false)
    else if (mv.kind == "checkRelaunch")
      { ...st, checks: st.checks.set(mv.k, { ...st.checks.get(mv.k), live: st.checks.get(mv.k).live + 1 }) }
    else if (mv.kind == "learnFail") learnFail(st)
    else if (mv.kind == "closeRound") closeRound(st)
    else if (mv.kind == "personReleaseCheck")
      { ...st, checks: st.checks.set(mv.k, { ...st.checks.get(mv.k), holder: NOBODY }) }
    else st
  }

  // ---- P2: a pure bounded run with no more faults, Dispatch up, daemons restarting ----

  pure val MOVE_LIST: List[Move] =
    [{ kind: "dispatchUp", d: "D1", k: "" }].concat(["D1", "D2"].foldl([], (acc, d) => acc.concat([
      { kind: "restart", d: d, k: "" }, { kind: "deliverTake", d: d, k: "" }, { kind: "receive", d: d, k: "" },
      { kind: "deliverRelease", d: d, k: "" }, { kind: "adopt", d: d, k: "" }, { kind: "recordAfter", d: d, k: "" },
      { kind: "seeEnd", d: d, k: "" }, { kind: "launch", d: d, k: "" }, { kind: "start", d: d, k: "" }, { kind: "endAgent", d: d, k: "" },
      { kind: "release", d: d, k: "" }])))
      .concat([{ kind: "personRelease", d: "D1", k: "" }])
      .concat([{ kind: "read", d: "D1", k: "" }, { kind: "read", d: "D2", k: "" }])
  pure val FINISH_STEPS = 30

  /// X is done, open, or held by a team with a live agent.
  pure def settled(st: State): bool =
    st.done or st.holder == NOBODY or st.live.exists(x => x.d == st.holder)

  def nextNoFault(st: State): State =
    MOVE_LIST.foldl((false, st), (acc, mv) =>
      if (acc._1) acc else if (canMove(st, mv) and not(mv.kind == "read" and st.view.get(mv.d).known))
        (true, applyMove(st, mv)) else acc)._2
  def finishes(st: State): bool =
    range(0, FINISH_STEPS).foldl((settled(st), st), (acc, i) => {
      val n = nextNoFault(acc._2)
      (acc._1 or settled(n), n)
    })._1

  // ---- faults ----

  /// (a) Both daemons' takes reach Dispatch in the same step. With R-take (compare and set) the
  /// second sees the first's grant; without it both are answered from the same state.
  action takeBoth = {
    val r1 = one(firstReq(s, "D1"), NO_REQ)
    val r2 = one(firstReq(s, "D2"), NO_REQ)
    val x1 = answerTake(s, r1)
    val x2 = if (on("R-take")) answerTake(x1.st, r2) else answerTake(s, r2)
    all {
      s.dup, firstReq(s, "D1") != Set(), firstReq(s, "D2") != Set(),
      s' = { ...x2.st, badGrant: x1.st.badGrant or x2.st.badGrant,
             reqs: s.reqs.exclude(Set(r1, r2)), answers: s.answers.union(Set(x1.ans, x2.ans)),
             faults: s.faults + 1 },
    }
  }

  /// (b1, b2) A daemon crashes: after Dispatch's yes and before the launch, or after the launch and
  /// before it learns the launch worked. Its memory is lost; its recorded start and stop are kept.
  action crash = {
    nondet d = DAEMONS.oneOf()
    all { s.up.get(d), s' = { ...s, up: s.up.set(d, false), view: s.view.set(d, NO_VIEW),
                               pending: s.pending.set(d, false), launched: s.launched.set(d, false),
                               toRecord: s.toRecord.set(d, -1), faults: s.faults + 1 } }
  }

  /// (c) Dispatch's answer to a take is lost.
  action loseAnswer = {
    nondet d = DAEMONS.oneOf()
    all { firstAns(s, d) != Set(), s' = { ...s, answers: s.answers.exclude(firstAns(s, d)), faults: s.faults + 1 } }
  }

  /// (d) A team stops (its issue moves to the backlog); its agents are asked to end.
  action stopTeam = {
    nondet d = DAEMONS.oneOf()
    all { not(s.stopping.get(d)), s' = { ...s, stopping: s.stopping.set(d, true), faults: s.faults + 1 } }
  }

  /// (e) Between a daemon's read and its take, X is removed from the plan (a new plan version), or
  /// X is no longer ready: its input W reopened (a new attempt of W), or W's pass stopped counting
  /// (no new version and no new attempt).
  pure def planChanged(st: State, how: str): State =
    if (how == "removed") { ...st, planVer: st.planVer + 1, inPlan: false }
    else if (how == "reopened") { ...st, inputAttempt: st.inputAttempt + 1, ready: false }
    else { ...st, ready: false }
  action changePlan = {
    nondet how = Set("removed", "reopened", "voided").oneOf()
    all { s.inPlan and s.ready, s' = { ...planChanged(s, how), faults: s.faults + 1 } }
  }

  /// (1) A failed round reopens X: a new attempt, and the team that has X keeps it.
  action reopen = all {
    s.done and s.holder != NOBODY and s.reopens < 1,
    s' = { ...s, done: false, attempt: s.attempt + 1, reopens: s.reopens + 1, faults: s.faults + 1 },
  }

  /// (4) An agent ends without a report.
  action agentDies = {
    nondet d = DAEMONS.oneOf()
    val xs = s.live.filter(x => x.d == d)
    all { xs != Set(), s' = { ...s, live: s.live.exclude(Set(one(xs, NO_AGENT))), faults: s.faults + 1 } }
  }

  /// Rule 4: a check fails, naming X.
  action checkFail = {
    nondet c = CHECK_IDS.oneOf()
    all { s.dup, s.checks.get(c).live > 0, s' = { ...checkReport(s, c, true), faults: s.faults + 1 } }
  }

  /// A check's agent ends without a report.
  action checkDies = {
    nondet c = CHECK_IDS.oneOf()
    all { s.checks.get(c).live > 0,
          s' = { ...s, checks: s.checks.set(c, { ...s.checks.get(c), live: s.checks.get(c).live - 1 }), faults: s.faults + 1 } }
  }

  /// (f) Dispatch is down: takes, releases and reports wait.
  action dispatchDown = all { s.dup, s' = { ...s, dup: false, faults: s.faults + 1 } }

  action init = s' = INIT

  action step = any {
    {
      nondet kind = KINDS.oneOf()
      nondet d = DAEMONS.oneOf()
      nondet c = CHECK_IDS.oneOf()
      all { canMove(s, { kind: kind, d: d, k: c }), s' = applyMove(s, { kind: kind, d: d, k: c }) }
    },
    all { s.faults < MAX_FAULTS,
          any { takeBoth, crash, loseAnswer, stopTeam, changePlan, dispatchDown, reopen, agentDies, checkFail, checkDies } },
  }

  // ---- named steps for the scripted runs in task_take_test.qnt ----

  action mv(kind: str, d: str): bool =
    all { canMove(s, { kind: kind, d: d, k: "" }), s' = applyMove(s, { kind: kind, d: d, k: "" }) }
  action mvk(kind: str, d: str, c: str): bool =
    all { canMove(s, { kind: kind, d: d, k: c }), s' = applyMove(s, { kind: kind, d: d, k: c }) }
  action checkFailAs(c: str): bool = all {
    s.dup, s.checks.get(c).live > 0, s' = { ...checkReport(s, c, true), faults: s.faults + 1 },
  }
  action checkDiesAs(c: str): bool = all {
    s.checks.get(c).live > 0,
    s' = { ...s, checks: s.checks.set(c, { ...s.checks.get(c), live: s.checks.get(c).live - 1 }), faults: s.faults + 1 },
  }
  action crashAs(d: str): bool = all {
    s.up.get(d), s' = { ...s, up: s.up.set(d, false), view: s.view.set(d, NO_VIEW), pending: s.pending.set(d, false),
                         launched: s.launched.set(d, false), toRecord: s.toRecord.set(d, -1), faults: s.faults + 1 },
  }
  action loseAnswerOf(d: str): bool = all {
    firstAns(s, d) != Set(), s' = { ...s, answers: s.answers.exclude(firstAns(s, d)), faults: s.faults + 1 },
  }
  action stopAs(d: str): bool = all { s' = { ...s, stopping: s.stopping.set(d, true), faults: s.faults + 1 } }
  action changePlanTo(how: str): bool = all { s' = { ...planChanged(s, how), faults: s.faults + 1 } }
  action reopenAs: bool = all {
    s.done and s.holder != NOBODY, s' = { ...s, done: false, attempt: s.attempt + 1, reopens: s.reopens + 1, faults: s.faults + 1 },
  }
  action dieAs(d: str): bool = {
    val xs = s.live.filter(x => x.d == d)
    all { xs != Set(), s' = { ...s, live: s.live.exclude(Set(one(xs, NO_AGENT))), faults: s.faults + 1 } }
  }
  action downAs: bool = all { s.dup, s' = { ...s, dup: false, faults: s.faults + 1 } }

  // ---- properties ----

  /// P1: no two live agents of X at once, across teams and attempts; and no check has two live agents.
  val p1 = s.live.size() <= 1 and CHECK_IDS.forall(c => s.checks.get(c).live <= 1)
  /// P1a: no attempt of X has two live agents.
  val p1a = s.live.forall(x => s.live.forall(y => x.a == y.a implies x == y))
  /// P2: from this state, the fixed fault-free schedule MOVE_LIST (Dispatch up, crashed daemons
  /// restarting) reaches X done, X open, or X held by a team with a live agent within 30 steps.
  val p2 = finishes(s)
  /// P3: a report of an earlier grant changes nothing in Dispatch's results or holder.
  val p3 = not(s.oldChanged)
  /// P4: every take Dispatch grants is of a task in the current plan and ready at that moment.
  val p4 = not(s.badGrant)
  /// P5: once Dispatch has accepted a failure on an attempt of X, no new check is taken on it.
  val p5 = not(s.badCheckTake)
  /// A witness that an agent runs.
  val liveWitness = s.live == Set()
}
