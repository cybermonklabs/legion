// -*- mode: Bluespec; -*-
/// INFRA-3570's task-take rule: engine-design-md version 5, and rules 4, 7 and 8 of
/// tasks-replace-steps-brief-md version 9. Dispatch records who has each task and which attempt it
/// is on. The order is take, confirm, launch. A task belongs to one team at a time. A release has
/// two steps (rule 8): a close, after which Dispatch answers no about the closed attempt, then an
/// open, only after a look taken after the close found no agent of that attempt. A launch is keyed
/// by task, attempt and launch number. A report names its attempt and launch; only the newest
/// launch of the current attempt counts. One task X, its input W, two daemons D1 and D2 (one team
/// each), and two checks
/// of X's work: K1 (independent of X's authors) and K2 (not). Rule 13 (brief version 27): the
/// confirmation also checks that X is still ready (CONFREADY). Brief version 34 ("Rules added from
/// the task-graph model"): a check whose input has a new attempt since its take is refused at the
/// confirmation, and its team takes the new attempt (CHECKREADY); after a refused confirmation the
/// team keeps X and confirms again only with the revision of a later snapshot that shows X ready
/// (RECONFIRM). README.md names each rule, fault and property.
module task_take {
  const RULES: Set[str]
  const MAX_FAULTS: int
  def on(rule: str): bool = RULES.contains(rule)

  pure val DAEMONS = Set("D1", "D2")
  pure val NOBODY = ""
  pure val CHECK_IDS = Set("K1", "K2")
  pure def independent(k: str): bool = k == "K1"

  /// A take request: the readiness revision of X the daemon read, and its request id.
  type Req = { d: str, rev: int, rid: int }
  /// Dispatch's answer to a take. g is a ghost: the grant it belongs to.
  type Ans = { d: str, granted: bool, a: int, g: int }
  /// An agent of X: attempt a, launch number ln, launched by daemon d under grant g (ghost).
  type Agent = { d: str, a: int, ln: int, g: int, id: int }
  /// A confirmation Dispatch gave daemon d for attempt a and launch number ln.
  type Conf = { d: str, a: int, ln: int }
  /// A check of X's work: who has it, whether Dispatch confirmed its start, its live agents,
  /// whether it reported and passed, the attempt of X it checks, and the number of its current hold.
  type Check = { holder: str, confirmed: bool, live: int, done: bool, passed: bool, on: int, gen: int }
  /// A daemon's memory about one of its checks (rule 8 for checks).
  type DK = { d: str, k: str }
  /// A confirmed launch of check k by daemon d, under hold gen, not yet started (a paused launch).
  type KTok = { d: str, k: str, gen: int }
  /// A grant Dispatch stores under the take's request id (rule 8).
  type Grant = { d: str, a: int, released: bool }
  /// A daemon's close of X's attempt a (rule 8, release step 1).
  type Close = { d: str, a: int }
  /// What a daemon last read from Dispatch.
  type View = { known: bool, rev: int, holder: str, attempt: int, done: bool, inPlan: bool, ready: bool }

  type State = {
    // Dispatch
    dup: bool,                     // Dispatch is up
    holder: str,                   // who has X
    attempt: int,                  // X's attempt
    done: bool,                    // X has a result for its current attempt
    rev: int,                      // X's readiness revision
    inPlan: bool,                  // truth for P4: X is in the plan
    ready: bool,                   // truth for P4: X's start can rest on W
    newestOf: int -> int,          // the newest launch number Dispatch confirmed, per attempt of X
    grants: int -> Grant,          // rule 8: grants by request id
    checks: str -> Check,
    planned: Set[str],             // the checks the plan names
    waitSet: Set[str],             // rule 4: the checks a failed round waits for
    failPending: Set[str],         // DSET removed: failures the daemon has not learned yet
    failedOn: Set[int],            // ghost: attempts of X with an accepted failure
    merged: bool,
    // messages waiting for Dispatch, and answers waiting for a daemon
    reqs: Set[Req],
    answers: Set[Ans],
    reports: Set[Agent],           // agents' reports, waiting for Dispatch
    closes: Set[Close],            // rule 8: daemons' closes, waiting for Dispatch
    closeAcks: Set[str],           // Dispatch's answers to closes, waiting for a daemon
    closedA: int,                  // rule 8: X's attempt that is closed and not yet opened, or -1
    over: Set[int],                // rule 8: attempts of X that are over (closed)
    pLookA: int,                   // the attempt a person's look found without agents, or -1
    kClosed: Set[str],             // checks a person closed and has not opened
    kLooked: Set[str],             // closed checks whose look found no agent
    kTok: Set[KTok],               // memory: confirmed check launches not yet started
    dkClosed: Set[DK],             // memory: a daemon closed its check (rule 8)
    dkLooked: Set[DK],             // memory: its look after the close found no agent of the check
    nextGen: int,                  // the next check hold number
    held: Set[int],                // CLOSETASK: findings of rounds that named X while closed, for X's next attempt
    // daemons: up, view, pending, launched and tokens are memory; record, lnum, rid and stopping
    // survive a crash
    up: str -> bool,
    view: str -> View,
    pending: str -> bool,          // a take is out and unanswered
    record: str -> int,            // the recorded start: the attempt, or -1
    lnum: str -> int,              // the launch number of the recorded start
    tokens: Set[Conf],             // confirmed launches not yet made; a paused launch keeps its token
    rid: str -> int,               // rule 8: the request id of the daemon's last take, saved first, or -1
    ridRev: str -> int,            // the revision that take named, saved with the request id
    startRev: str -> int,          // CONFREADY: the readiness revision the recorded start rests on, saved with it
    nextRid: int,
    launched: str -> bool,         // the daemon launched its current launch number
    stopping: str -> bool,         // the team is stopped
    closeSent: str -> bool,        // memory: the daemon sent its close
    closeAcked: str -> bool,       // memory: Dispatch answered the daemon's close
    relA: str -> int,              // memory: the attempt the daemon closes, or -1
    lookA: str -> int,             // memory: the attempt the daemon's look found without agents, or -1
    // the process layer
    inflight: Set[Agent],          // launches not yet started
    live: Set[Agent],              // agent processes that exist
    yes: Set[int],                 // AGENTASK: agents Dispatch answered yes
    no: Set[int],                  // agents Dispatch answered no; they do no work
    working: Set[int],             // agents that started work on X
    nextId: int,
    // ghosts
    grant: int,                    // grants made so far; the current grant's number
    badGrant: bool,                // Dispatch granted a take of X while X was not in the plan or not ready
    badConfirm: bool,              // Dispatch confirmed a launch of X while X was not in the plan or not ready
    badCheckConfirm: bool,         // Dispatch confirmed a check's launch on an attempt of X that is no longer current
    oldChanged: bool,              // a report of an earlier grant changed Dispatch's result
    oldLaunch: bool,               // a report of an older launch of the current attempt changed the result
    badCheckStart: bool,           // a check outside the waiting set started on an attempt with an accepted failure
    badMerge: bool,                // X merged while a named check did not count, or no named check was independent
    named: Set[int],               // findings of rounds that named X while it was closed
    deliveredN: int -> int,        // how many new attempts' briefs got each finding
    nextF: int,
    reopens: int,
    faults: int,
  }

  var s: State

  pure val NO_VIEW: View = { known: false, rev: 0, holder: NOBODY, attempt: 0, done: false, inPlan: false, ready: false }
  pure val NO_CHECK: Check = { holder: NOBODY, confirmed: false, live: 0, done: false, passed: false, on: -1, gen: -1 }

  pure val INIT: State = {
    dup: true, holder: NOBODY, attempt: 0, done: false, rev: 0, inPlan: true, ready: true,
    newestOf: Map(),
    grants: Map(), checks: CHECK_IDS.mapBy(k => NO_CHECK), planned: CHECK_IDS,
    waitSet: Set(), failPending: Set(), failedOn: Set(), merged: false,
    reqs: Set(), answers: Set(), reports: Set(), closes: Set(), closeAcks: Set(), closedA: -1, over: Set(),
    pLookA: -1, kClosed: Set(), kLooked: Set(), held: Set(), kTok: Set(), dkClosed: Set(), dkLooked: Set(), nextGen: 0,
    up: DAEMONS.mapBy(d => true), view: DAEMONS.mapBy(d => NO_VIEW), pending: DAEMONS.mapBy(d => false),
    record: DAEMONS.mapBy(d => -1), lnum: DAEMONS.mapBy(d => 0), tokens: Set(),
    rid: DAEMONS.mapBy(d => -1), ridRev: DAEMONS.mapBy(d => 0), startRev: DAEMONS.mapBy(d => 0), nextRid: 0,
    launched: DAEMONS.mapBy(d => false),
    stopping: DAEMONS.mapBy(d => false), closeSent: DAEMONS.mapBy(d => false), closeAcked: DAEMONS.mapBy(d => false),
    relA: DAEMONS.mapBy(d => -1), lookA: DAEMONS.mapBy(d => -1),
    inflight: Set(), live: Set(), yes: Set(), no: Set(), working: Set(), nextId: 0,
    grant: 0, badGrant: false, badConfirm: false, badCheckConfirm: false, oldChanged: false, oldLaunch: false,
    badCheckStart: false, badMerge: false,
    named: Set(), deliveredN: Map(), nextF: 0, reopens: 0, faults: 0,
  }

  pure def agentsOf(st: State, d: str): Set[Agent] = st.live.union(st.inflight).filter(x => x.d == d)
  pure def tokensOf(st: State, d: str): Set[Conf] = st.tokens.filter(c => c.d == d)
  pure def newest(st: State, a: int): int = if (st.newestOf.keys().contains(a)) st.newestOf.get(a) else 0
  /// The live agents of daemon d that have no answer yet and do no work.
  pure def unanswered(st: State, d: str): Set[Agent] =
    st.live.filter(x => x.d == d and not(st.yes.contains(x.id)) and not(st.no.contains(x.id)) and not(st.working.contains(x.id)))
  pure def workers(st: State): Set[Agent] = st.live.filter(x => st.working.contains(x.id))
  pure def released(g: Grant): Grant = { ...g, released: true }
  pure def releaseGrants(st: State, d: str): int -> Grant =
    st.grants.keys().mapBy(i => if (st.grants.get(i).d == d) released(st.grants.get(i)) else st.grants.get(i))
  /// Rule 8, step 2 for a check: it can be taken again, and it leaves its round (rule 4) with no pass.
  pure def openCheck(st: State, k: str): State =
    { ...st, checks: st.checks.set(k, { ...st.checks.get(k), holder: NOBODY, confirmed: false }),
      kClosed: st.kClosed.exclude(Set(k)), kLooked: st.kLooked.exclude(Set(k)), waitSet: st.waitSet.exclude(Set(k)),
      dkClosed: st.dkClosed.filter(x => x.k != k), dkLooked: st.dkLooked.filter(x => x.k != k) }
  /// Rule 8, step 1: Dispatch closes X's attempt a held by team d. The attempt is over; X stays
  /// with d, and nobody can take it, until the open. A close sent again changes nothing.
  pure def closeX(st: State, d: str, a: int): State =
    if (st.holder == d and st.attempt == a and st.closedA < 0 and a >= 0)
      { ...st, closedA: a, over: st.over.union(Set(a)), grants: releaseGrants(st, d) }
    else st
  /// Rule 8, step 2: the open of the closed attempt a; X can be taken again. FINDKEEP: findings
  /// held while X was closed stay for its next attempt; without it the open drops them.
  pure def openX(st: State, a: int): State =
    if (st.closedA == a and a >= 0)
      { ...st, holder: NOBODY, closedA: -1, rev: st.rev + 1, held: if (on("FINDKEEP")) st.held else Set() }
    else st
  /// CLOSETASK (owner, 22:39Z): the close is about the task and the team that holds it. Until the
  /// open, Dispatch answers no about every attempt of X, and no reopening or failed round starts a
  /// new attempt of it; their findings are held for the next attempt after the open.
  pure def answersNo(st: State, a: int): bool = st.over.contains(a) or (on("CLOSETASK") and st.closedA >= 0)
  /// A failed round or a reopening names X while X is closed: no new attempt; the finding is held.
  pure def holdFinding(st: State): State =
    { ...st, done: false, held: st.held.union(Set(st.nextF)), named: st.named.union(Set(st.nextF)), nextF: st.nextF + 1 }
  /// A new attempt's brief gets the held findings. FINDONCE: the take that delivers them clears
  /// them; without it they stay and the next new attempt gets them again.
  pure def deliverHeld(st: State): State =
    { ...st,
      deliveredN: st.held.fold(st.deliveredN, (m, f) => m.put(f, (if (m.keys().contains(f)) m.get(f) else 0) + 1)),
      held: if (on("FINDONCE")) Set() else st.held }
  /// The attempt daemon d's release is about: the one it closed, else X's if its team holds X,
  /// else its recorded start.
  pure def relTarget(st: State, d: str): int =
    if (st.closeSent.get(d)) st.relA.get(d) else if (st.dup and st.holder == d) st.attempt else st.record.get(d)
  pure def liveOf(st: State, a: int): bool = st.live.exists(x => x.a == a)
  /// The attempt a person's release is about: the closed one, else X's if a team holds X.
  pure def pTarget(st: State): int = if (st.closedA >= 0) st.closedA else if (st.holder != NOBODY) st.attempt else -1
  /// Whether daemon d's confirmation is refused now for the old revision of its start (CONFREADY):
  /// its team holds X on the recorded attempt, nothing is launched, and X's revision moved since.
  def confirmRefused(st: State, d: str): bool =
    on("CONFREADY") and st.up.get(d) and st.dup and st.holder == d and st.record.get(d) == st.attempt and
    not(st.launched.get(d)) and not(st.done) and not(st.stopping.get(d)) and
    not(st.tokens.exists(c => c.d == d and c.a == st.record.get(d))) and st.startRev.get(d) != st.rev

  // ---- Dispatch ----

  /// Dispatch answers a take. R-take: it grants only if nobody holds X (compare and set). R-idem: a
  /// repeated take by the holder returns its grant. R-attempt: a new grant starts a new attempt.
  /// REV: the take names X's readiness revision, and Dispatch refuses it if the revision moved.
  /// RID: a repeated take of a released grant says the attempt is over; without RID it brings the
  /// grant back.
  def answerTake(st: State, r: Req): { st: State, ans: Ans } = {
    val revOk = not(on("REV")) or r.rev == st.rev
    val old = st.grants.keys().contains(r.rid)
    val repeat = st.holder == r.d and on("R-idem")
    val free = not(on("R-take")) or st.holder == NOBODY or repeat
    // Rule 8: while X is closed every take is refused; a repeated take of a closed attempt says
    // that the attempt is over (RID).
    if (st.closedA >= 0)
      { st: st, ans: { d: r.d, granted: false, a: st.closedA, g: st.grant } }
    else if (old and st.grants.get(r.rid).released and on("RID"))
      { st: st, ans: { d: r.d, granted: false, a: st.grants.get(r.rid).a, g: st.grant } }
    else if (old and st.grants.get(r.rid).released)
      { st: { ...st, holder: r.d, attempt: st.grants.get(r.rid).a,
              grants: st.grants.set(r.rid, { ...st.grants.get(r.rid), released: false }) },
        ans: { d: r.d, granted: true, a: st.grants.get(r.rid).a, g: st.grant } }
    else {
      val granted = revOk and free and not(st.done)
      val fresh = granted and not(repeat)
      val a2 = if (fresh and on("R-attempt")) st.attempt + 1 else st.attempt
      val g2 = if (fresh) st.grant + 1 else st.grant
      val st2 = { ...st,
              holder: if (granted) r.d else st.holder,
              attempt: a2, grant: g2,
              grants: if (granted and r.rid >= 0) st.grants.put(r.rid, { d: r.d, a: a2, released: false }) else st.grants,
              badGrant: st.badGrant or (granted and not(st.inPlan and st.ready)) }
      { st: if (fresh) deliverHeld(st2) else st2,
        ans: { d: r.d, granted: granted, a: a2, g: g2 } }
    }
  }

  /// Dispatch takes in a report of X's agent. R-old: a report of an old attempt changes nothing.
  /// NEWEST: only the newest launch of the attempt may report. Rule 8: a report of a closed attempt
  /// is history only.
  def takeReport(st: State, r: Agent): State = {
    val counts = (not(on("R-old")) or r.a == st.attempt) and (not(on("NEWEST")) or r.ln >= newest(st, r.a)) and
                 not(st.over.contains(r.a))
    { ...st,
      reports: st.reports.exclude(Set(r)),
      done: st.done or counts,
      oldChanged: st.oldChanged or (counts and r.g != st.grant),
      oldLaunch: st.oldLaunch or (counts and r.a == st.attempt and r.ln < newest(st, st.attempt)) }
  }

  // ---- checks of X's work (rule 4 in Dispatch) ----

  /// A check's report. A report on an old attempt of X changes nothing. DSET: the transaction that
  /// accepts the first failure fixes the set of confirmed, unreported checks on that attempt. Rule 8:
  /// a report of a closed check is history only.
  def checkReport(st: State, k: str, isFail: bool): State = {
    val c = st.checks.get(k)
    val st1 = { ...st, checks: st.checks.set(k, { ...c, live: c.live - 1, done: true, passed: not(isFail) }) }
    if (st.kClosed.contains(k)) { ...st, checks: st.checks.set(k, { ...c, live: c.live - 1 }) }
    else if (c.on != st.attempt or not(isFail)) st1
    else if (on("DSET")) {
      val running = CHECK_IDS.filter(x => x != k and st.checks.get(x).confirmed and not(st.checks.get(x).done) and
                                          st.checks.get(x).on == st.attempt)
      { ...st1, failedOn: st1.failedOn.union(Set(st.attempt)),
        waitSet: st.waitSet.union(Set(k)).union(running) }
    }
    else { ...st1, failedOn: st1.failedOn.union(Set(st.attempt)), failPending: st1.failPending.union(Set(k)) }
  }

  def learnFail(st: State): State = {
    val running = CHECK_IDS.filter(x => st.checks.get(x).confirmed and not(st.checks.get(x).done) and
                                        st.checks.get(x).on == st.attempt)
    { ...st, waitSet: st.waitSet.union(st.failPending).union(running), failPending: Set() }
  }

  /// Rule 4: when every check of the set has reported, or was cancelled, Dispatch opens one new
  /// attempt of X; the team keeps X. The checks of the set start again on the new attempt.
  /// CLOSETASK: while X is closed the round starts no attempt; its finding is held for the next one.
  def closeRound(st: State): State = {
    val st1 = { ...st, waitSet: Set(), rev: st.rev + 1,
                checks: st.checks.keys().mapBy(c => if (st.waitSet.contains(c)) NO_CHECK else st.checks.get(c)) }
    if (on("CLOSETASK") and st.closedA >= 0) holdFinding(st1) else { ...st1, attempt: st.attempt + 1, done: false }
  }

  pure def passedNow(st: State, k: str): bool = st.checks.get(k).passed and st.checks.get(k).on == st.attempt
  /// Whether a check counts for the merge's independence. CANCELNOPASS: a cancelled check gives no
  /// pass; without it a cancelled check counts as a pass.
  def countsForMerge(st: State, k: str): bool =
    (st.planned.contains(k) and passedNow(st, k)) or (not(on("CANCELNOPASS")) and not(st.planned.contains(k)))

  // ---- moves without faults ----

  type Move = { kind: str, d: str, k: str }
  pure val KINDS = Set("dispatchUp", "restart", "deliverTake", "deliverClose", "receiveClose", "deliverReport", "receive",
    "adopt", "confirm", "launch", "start", "report", "endAgent", "close", "resendClose", "look", "open", "read", "take",
    "seeEnd", "personClose", "personLook", "personOpen", "lost", "launchStale", "ask", "work", "quit", "retake",
    "checkTake", "checkLaunch", "checkStart", "checkPass", "checkRelaunch", "learnFail", "closeRound", "personCloseCheck",
    "personLookCheck", "personOpenCheck", "checkEnd", "checkClose", "checkLook", "checkOpen", "merge", "readyAgain",
    "renew")

  pure def firstReq(st: State, d: str): Set[Req] = st.reqs.filter(r => r.d == d)
  pure def firstAns(st: State, d: str): Set[Ans] = st.answers.filter(a => a.d == d)
  pure def one(xs: Set[a], z: a): a = xs.fold(z, (acc, x) => x)
  pure val NO_REQ: Req = { d: NOBODY, rev: 0, rid: -1 }
  pure val NO_ANS: Ans = { d: NOBODY, granted: false, a: 0, g: 0 }
  pure val NO_AGENT: Agent = { d: NOBODY, a: 0, ln: 0, g: 0, id: -1 }

  /// Whether daemon d may launch its recorded start now.
  /// The token a launch uses: the daemon's newest token (launch), or its oldest (launchStale, a
  /// paused launch that goes on).
  pure def pickToken(ts: Set[Conf], newestFirst: bool): Conf =
    ts.fold({ d: NOBODY, a: -1, ln: -1 }, (acc, c) =>
      if (acc.a < 0 or (newestFirst and c.a > acc.a) or (not(newestFirst) and c.a < acc.a)) c else acc)
  def mayLaunch(st: State, d: str): bool =
    st.up.get(d) and not(st.stopping.get(d)) and
    (if (on("CONFIRM") and tokensOf(st, d) != Set())
       // A confirmed launch goes on with its token; R-exist-check: not while an agent of that attempt
       // is live (it only saves work).
       not(on("R-exist-check") and st.live.exists(x => x.a == pickToken(tokensOf(st, d), true).a))
     else if (not(on("CONFIRM")) and st.record.get(d) >= 0)
       not(st.launched.get(d)) and not(st.done) and (st.record.get(d) == st.attempt or not(st.dup)) and
       not(on("R-exist-check") and st.live.exists(x => x.a == st.record.get(d)))
     else
       st.record.get(d) == -1 and not(st.launched.get(d)) and not(st.done) and
       // R-down removed: the daemon launches on its own reading that X is open.
       not(on("R-down")) and st.view.get(d).known and st.view.get(d).holder == NOBODY and not(st.view.get(d).done))

  def canMove(st: State, mv: Move): bool = {
    val d = mv.d
    val k = mv.k
    if (mv.kind == "dispatchUp") not(st.dup) and d == "D1"
    else if (mv.kind == "restart") on("RESTART") and not(st.up.get(d))
    else if (mv.kind == "deliverTake") st.dup and firstReq(st, d) != Set()
    else if (mv.kind == "deliverClose") st.dup and st.closes.exists(c => c.d == d)
    else if (mv.kind == "receiveClose") st.up.get(d) and st.closeAcks.contains(d)
    else if (mv.kind == "deliverReport") st.dup and st.reports.exists(r => r.d == d)
    else if (mv.kind == "receive") st.up.get(d) and firstAns(st, d) != Set()
    // R-idem: the daemon acts on Dispatch's record of who holds X, not on the answer it got.
    // CONFREADY: the daemon's core starts X only if the snapshot it adopts shows X in the plan and
    // ready (rule 7); the start rests on that snapshot's readiness revision.
    else if (mv.kind == "adopt")
      on("R-idem") and st.up.get(d) and st.dup and st.holder == d and not(st.done) and
      st.record.get(d) != st.attempt and not(st.stopping.get(d)) and agentsOf(st, d) == Set() and
      (not(on("CONFREADY")) or (st.inPlan and st.ready))
    // CONFIRM: just before the launch Dispatch confirms that the team still has this attempt; it
    // records the launch number as the attempt's newest. If Dispatch cannot answer, nothing launches.
    // Rule 8: Dispatch answers no about a closed attempt.
    // CONFREADY (rule 13): the confirmation names the readiness revision the start rests on, and
    // Dispatch refuses it if X's revision moved since that snapshot: the old start is refused.
    else if (mv.kind == "confirm")
      on("CONFIRM") and st.up.get(d) and st.dup and not(st.launched.get(d)) and
      not(st.tokens.exists(c => c.d == d and c.a == st.record.get(d))) and
      not(st.done) and not(st.stopping.get(d)) and st.holder == d and st.record.get(d) == st.attempt and
      st.lnum.get(d) >= newest(st, st.attempt) and not(answersNo(st, st.attempt)) and
      (not(on("CONFREADY")) or st.startRev.get(d) == st.rev)
    else if (mv.kind == "launch") mayLaunch(st, d)
    else if (mv.kind == "start") st.inflight.exists(x => x.d == d)
    // An agent reports only on work it did.
    else if (mv.kind == "report") workers(st).exists(x => x.d == d) and not(st.stopping.get(d))
    // A paused launch of an older token goes on.
    else if (mv.kind == "launchStale") on("CONFIRM") and st.up.get(d) and tokensOf(st, d) != Set()
    // AGENTASK: before it works, the agent asks Dispatch whether its launch is still its attempt's
    // newest (ASKNEWEST) and whether its team still has X (ASKTEAM); ASKATTEMPT adds whether its
    // attempt is X's current attempt. Until Dispatch answers, nothing happens.
    else if (mv.kind == "ask") on("AGENTASK") and st.dup and unanswered(st, d) != Set()
    // An agent with a yes starts work; any steps may come between the yes and the work. Without
    // AGENTASK an agent works at once; without ASKWAIT it also works unanswered while Dispatch is down.
    else if (mv.kind == "work")
      st.live.exists(x => x.d == d and st.yes.contains(x.id) and not(st.working.contains(x.id))) or
      (not(on("AGENTASK")) and unanswered(st, d) != Set()) or
      (not(on("ASKWAIT")) and not(st.dup) and unanswered(st, d) != Set())
    // An agent with a no does no work and exits.
    else if (mv.kind == "quit") st.live.exists(x => x.d == d and st.no.contains(x.id))
    // The daemon's core sees that its team no longer has X and drops its recorded start.
    else if (mv.kind == "lost")
      st.up.get(d) and st.dup and st.record.get(d) >= 0 and st.holder != d and agentsOf(st, d) == Set()
    else if (mv.kind == "endAgent") agentsOf(st, d) != Set() and st.stopping.get(d)
    // Rule 8, release step 1: a stopped team sends its close first. A daemon that finds its team's
    // attempt closed (after its own crash, or once its issue was resumed) also finishes the release.
    // REFUSEREL (a control, not a rule): a team whose confirmation was refused releases X.
    else if (mv.kind == "close")
      st.up.get(d) and not(st.closeSent.get(d)) and relTarget(st, d) >= 0 and
      (st.stopping.get(d) or (on("FINISH") and st.dup and st.holder == d and st.closedA == st.attempt) or
       (on("REFUSEREL") and confirmRefused(st, d)))
    // A close whose answer did not come is sent again; it changes nothing.
    else if (mv.kind == "resendClose")
      st.up.get(d) and st.closeSent.get(d) and not(st.closeAcked.get(d)) and
      not(st.closes.exists(c => c.d == d)) and not(st.closeAcks.contains(d))
    // The look reads the live agents of the attempt at that moment. CLOSE: only after Dispatch
    // answered the close; without CLOSE the daemon may look before its close is applied.
    else if (mv.kind == "look")
      st.up.get(d) and relTarget(st, d) >= 0 and st.lookA.get(d) != relTarget(st, d) and
      not(liveOf(st, relTarget(st, d))) and
      (if (on("CLOSE")) st.closeAcked.get(d) else (st.closeSent.get(d) or st.stopping.get(d)))
    // Rule 8, release step 2. R-stop: only after a look that found no agent of the closed attempt.
    else if (mv.kind == "open")
      st.up.get(d) and st.dup and st.closeAcked.get(d) and (not(on("R-stop")) or st.lookA.get(d) == st.relA.get(d))
    else if (mv.kind == "read") st.up.get(d) and st.dup
    else if (mv.kind == "take")
      st.up.get(d) and not(st.stopping.get(d)) and not(st.pending.get(d)) and st.record.get(d) == -1 and
      // The daemon's core takes X only if its snapshot shows X in the plan and ready (rule 7).
      st.view.get(d).known and st.view.get(d).holder == NOBODY and not(st.view.get(d).done) and
      st.view.get(d).inPlan and st.view.get(d).ready
    // Rule 8: after a crash the daemon repeats its saved take, under the same request id.
    else if (mv.kind == "retake")
      st.up.get(d) and st.rid.get(d) >= 0 and st.record.get(d) == -1 and not(st.pending.get(d)) and
      not(st.stopping.get(d)) and st.view.get(d).known
    // R-seen: after its agent ended, the daemon uses the next launch number, only once it has seen
    // the earlier launch end. Without R-seen it moves to the next number without having seen that.
    else if (mv.kind == "seeEnd")
      st.up.get(d) and not(st.done) and
      (if (on("R-seen")) st.launched.get(d) and agentsOf(st, d) == Set()
       // Without R-seen the daemon decides the earlier launch ended without having seen it, also
       // after its own crash (it lost sight of the launch).
       else st.record.get(d) >= 0)
    // A person releases X when its daemon seems gone (a person cannot tell a pause from a crash):
    // close, look, open. PERSON-check: the open only after a look that found no agent of the
    // closed attempt. CLOSE: the look only after the close.
    else if (mv.kind == "personClose")
      on("PERSON") and d == "D1" and st.dup and st.holder != NOBODY and st.closedA < 0
    else if (mv.kind == "personLook")
      on("PERSON") and d == "D1" and pTarget(st) >= 0 and st.pLookA != pTarget(st) and not(liveOf(st, pTarget(st))) and
      (not(on("CLOSE")) or st.closedA >= 0)
    else if (mv.kind == "personOpen")
      on("PERSON") and d == "D1" and st.dup and st.closedA >= 0 and (not(on("PERSON-check")) or st.pLookA == st.closedA)
    // Rule 4: a team takes a check of X's finished attempt. DSET: once Dispatch has accepted a
    // failure, it refuses a take of a new check on that attempt. RETAKE: a released check of the
    // waiting set is not refused for the hold of its own round. CHECKREADY: a team that holds a
    // check taken on an older attempt of X, and not confirmed, keeps it and takes the new attempt.
    else if (mv.kind == "checkTake")
      CHECK_IDS.contains(k) and st.planned.contains(k) and st.up.get(d) and st.dup and not(st.stopping.get(d)) and
      (st.checks.get(k).holder == NOBODY or
       (on("CHECKREADY") and st.checks.get(k).holder == d and not(st.checks.get(k).confirmed) and
        st.checks.get(k).on != st.attempt and not(st.kClosed.contains(k)))) and
      st.done and not(st.merged) and
      not(st.checks.get(k).done and st.checks.get(k).on == st.attempt) and
      not(on("DSET") and st.waitSet != Set() and (not(st.waitSet.contains(k)) or not(on("RETAKE"))))
    // CORDER: Dispatch confirms a check's start in the same order as failures, so a check taken but
    // not confirmed cannot start on an attempt with an accepted failure unless it is in the set.
    // The confirmation gives the daemon a token; `checkStart` starts the agent, at once or after a pause.
    // CHECKREADY (brief version 34): Dispatch refuses the confirmation of a check whose input X has a
    // new attempt since the check's take.
    else if (mv.kind == "checkLaunch")
      CHECK_IDS.contains(k) and st.checks.get(k).holder == d and st.up.get(d) and st.dup and not(st.stopping.get(d)) and
      not(st.checks.get(k).done) and not(st.checks.get(k).confirmed) and not(st.kClosed.contains(k)) and
      not(on("CORDER") and st.waitSet != Set() and st.checks.get(k).on == st.attempt and not(st.waitSet.contains(k))) and
      (not(on("CHECKREADY")) or st.checks.get(k).on == st.attempt)
    // A confirmed check launch goes on (also after a pause, and while its team stops). AGENTASK: the
    // check's agent asks before it works; without an answer it does not start.
    else if (mv.kind == "checkStart")
      CHECK_IDS.contains(k) and st.up.get(d) and st.kTok.exists(t => t.d == d and t.k == k) and (not(on("AGENTASK")) or st.dup)
    else if (mv.kind == "checkPass") CHECK_IDS.contains(k) and st.dup and st.checks.get(k).live > 0
    // R2 for checks: a confirmed check of the plan whose agent ended without a report starts again.
    else if (mv.kind == "checkRelaunch")
      CHECK_IDS.contains(k) and st.planned.contains(k) and st.checks.get(k).holder == d and st.up.get(d) and
      not(st.stopping.get(d)) and not(st.kTok.exists(t => t.d == d and t.k == k)) and
      st.checks.get(k).confirmed and st.checks.get(k).live == 0 and not(st.checks.get(k).done) and
      not(st.kClosed.contains(k))
    else if (mv.kind == "learnFail")
      not(on("DSET")) and st.up.get(d) and st.dup and st.holder == d and st.failPending != Set()
    // Rule 4: the round closes when every check of the set has reported or was cancelled (CANCELWAIT).
    else if (mv.kind == "closeRound")
      d == "D1" and st.dup and st.waitSet != Set() and
      st.waitSet.forall(c => st.checks.get(c).done or (on("CANCELWAIT") and not(st.planned.contains(c))))
    // A person releases a check whose daemon seems gone: close, look, open (PERSON-check, CLOSE as
    // for X). Rule 8: a check of a waiting set leaves the round at the open.
    else if (mv.kind == "personCloseCheck")
      on("PERSON") and CHECK_IDS.contains(k) and d == "D1" and st.checks.get(k).holder != NOBODY and
      not(st.checks.get(k).done) and not(st.up.get(st.checks.get(k).holder)) and not(st.kClosed.contains(k))
    else if (mv.kind == "personLookCheck")
      on("PERSON") and CHECK_IDS.contains(k) and d == "D1" and not(st.kLooked.contains(k)) and st.checks.get(k).live == 0 and
      (if (on("CLOSE")) st.kClosed.contains(k) else st.checks.get(k).holder != NOBODY and not(st.checks.get(k).done))
    else if (mv.kind == "personOpenCheck")
      on("PERSON") and CHECK_IDS.contains(k) and d == "D1" and st.kClosed.contains(k) and
      (not(on("PERSON-check")) or st.kLooked.contains(k))
    // Rule 8 for a stopping daemon's check: close, end the agents, look, open. FINISH: a daemon that
    // finds a check of its team closed and not opened (after a crash) finishes the release.
    else if (mv.kind == "checkEnd")
      CHECK_IDS.contains(k) and st.checks.get(k).holder == d and st.stopping.get(d) and st.checks.get(k).live > 0
    else if (mv.kind == "checkClose")
      CHECK_IDS.contains(k) and st.up.get(d) and st.dup and st.checks.get(k).holder == d and not(st.checks.get(k).done) and
      not(st.dkClosed.contains({ d: d, k: k })) and (st.stopping.get(d) or (on("FINISH") and st.kClosed.contains(k)))
    // CLOSE: the look only after the daemon's close; without CLOSE it may look before.
    else if (mv.kind == "checkLook")
      CHECK_IDS.contains(k) and st.up.get(d) and st.checks.get(k).live == 0 and not(st.dkLooked.contains({ d: d, k: k })) and
      (if (on("CLOSE")) st.dkClosed.contains({ d: d, k: k })
       else st.checks.get(k).holder == d and not(st.checks.get(k).done) and
            (st.stopping.get(d) or st.dkClosed.contains({ d: d, k: k })))
    // R-stop: the open only after a look that found no agent of the check.
    else if (mv.kind == "checkOpen")
      CHECK_IDS.contains(k) and st.up.get(d) and st.dup and st.dkClosed.contains({ d: d, k: k }) and st.kClosed.contains(k) and
      (not(on("R-stop")) or st.dkLooked.contains({ d: d, k: k }))
    // Rule 10: X merges only when every check the plan names counts, and (INDEP) at least one named
    // check is independent.
    else if (mv.kind == "merge")
      d == "D1" and st.dup and st.done and not(st.merged) and st.waitSet == Set() and
      st.planned.forall(c => passedNow(st, c)) and
      (not(on("INDEP")) or CHECK_IDS.exists(c => independent(c) and countsForMerge(st, c)))
    // X's start can rest on W again: W runs again and passes (after a reopening of W, or a pass of W
    // that stopped counting). REV: Dispatch raises X's readiness revision.
    else if (mv.kind == "readyAgain") d == "D1" and st.dup and st.inPlan and not(st.ready)
    // RECONFIRM (brief version 34): a team whose start rests on an old revision keeps X, and moves its
    // recorded start to the revision of a later snapshot only if that snapshot shows X held by its
    // team on the same attempt, in the plan and ready. Then it confirms again. Without RECONFIRM the
    // team confirms only with the revision its start rested on, which Dispatch refuses for good.
    else if (mv.kind == "renew")
      on("RECONFIRM") and st.up.get(d) and not(st.stopping.get(d)) and st.record.get(d) >= 0 and
      not(st.launched.get(d)) and st.view.get(d).known and st.view.get(d).holder == d and
      st.view.get(d).attempt == st.record.get(d) and st.view.get(d).inPlan and st.view.get(d).ready and
      not(st.view.get(d).done) and st.view.get(d).rev > st.startRev.get(d)
    else false
  }

  def applyMove(st: State, mv: Move): State = {
    val d = mv.d
    val k = mv.k
    if (mv.kind == "dispatchUp") { ...st, dup: true }
    else if (mv.kind == "restart") { ...st, up: st.up.set(d, true) }
    else if (mv.kind == "deliverTake") {
      val r = one(firstReq(st, d), NO_REQ)
      val res = answerTake(st, r)
      { ...res.st, reqs: st.reqs.exclude(Set(r)), answers: st.answers.union(Set(res.ans)) }
    }
    else if (mv.kind == "deliverClose") {
      val c = one(st.closes.filter(x => x.d == d), { d: NOBODY, a: -1 })
      { ...closeX(st, c.d, c.a), closes: st.closes.exclude(Set(c)), closeAcks: st.closeAcks.union(Set(d)) }
    }
    else if (mv.kind == "receiveClose")
      { ...st, closeAcked: st.closeAcked.set(d, true), closeAcks: st.closeAcks.exclude(Set(d)) }
    else if (mv.kind == "deliverReport") takeReport(st, one(st.reports.filter(r => r.d == d), NO_AGENT))
    else if (mv.kind == "receive") {
      val an = one(firstAns(st, d), NO_ANS)
      val st1 = { ...st, answers: st.answers.exclude(Set(an)), pending: st.pending.set(d, false) }
      if (not(an.granted)) { ...st1, view: st1.view.set(d, NO_VIEW), rid: st1.rid.set(d, -1) }
      // The start is recorded before the launch, with the readiness revision its take named.
      else { ...st1, record: st1.record.set(d, an.a), lnum: st1.lnum.set(d, 0), launched: st1.launched.set(d, false),
             startRev: st1.startRev.set(d, st1.ridRev.get(d)) }
    }
    else if (mv.kind == "adopt")
      { ...st, record: st.record.set(d, st.attempt), lnum: st.lnum.set(d, newest(st, st.attempt)), launched: st.launched.set(d, false),
        startRev: st.startRev.set(d, st.rev) }
    else if (mv.kind == "confirm")
      // The confirmation names the launch number; Dispatch stores it as the attempt's newest.
      { ...st, newestOf: st.newestOf.put(st.attempt, st.lnum.get(d)),
        tokens: st.tokens.union(Set({ d: d, a: st.attempt, ln: st.lnum.get(d) })),
        badConfirm: st.badConfirm or not(st.inPlan and st.ready) }
    else if (mv.kind == "launch" or mv.kind == "launchStale") {
      if (on("CONFIRM") and tokensOf(st, d) != Set()) {
        val c = pickToken(tokensOf(st, d), mv.kind == "launch")
        { ...st, launched: st.launched.set(d, true), tokens: st.tokens.exclude(Set(c)),
          inflight: st.inflight.union(Set({ d: d, a: c.a, ln: c.ln, g: st.grant, id: st.nextId })), nextId: st.nextId + 1 }
      } else {
        val a = if (st.record.get(d) >= 0) st.record.get(d) else st.view.get(d).attempt + 1
        { ...st, record: st.record.set(d, a), launched: st.launched.set(d, true),
          inflight: st.inflight.union(Set({ d: d, a: a, ln: st.lnum.get(d), g: st.grant, id: st.nextId })),
          nextId: st.nextId + 1 }
      }
    }
    else if (mv.kind == "ask") {
      val x = one(unanswered(st, d), NO_AGENT)
      val ok = (not(on("ASKNEWEST")) or x.ln == newest(st, x.a)) and (not(on("ASKTEAM")) or st.holder == x.d) and
               (not(on("ASKATTEMPT")) or x.a == st.attempt) and not(answersNo(st, x.a))
      if (ok) { ...st, yes: st.yes.union(Set(x.id)) } else { ...st, no: st.no.union(Set(x.id)) }
    }
    else if (mv.kind == "work") {
      val ready = st.live.filter(x => x.d == d and st.yes.contains(x.id) and not(st.working.contains(x.id)))
      val x = if (ready != Set()) one(ready, NO_AGENT) else one(unanswered(st, d), NO_AGENT)
      { ...st, working: st.working.union(Set(x.id)) }
    }
    else if (mv.kind == "quit") {
      val x = one(st.live.filter(y => y.d == d and st.no.contains(y.id)), NO_AGENT)
      { ...st, live: st.live.exclude(Set(x)) }
    }
    else if (mv.kind == "lost") { ...st, record: st.record.set(d, -1), launched: st.launched.set(d, false) }
    else if (mv.kind == "start") {
      val x = one(st.inflight.filter(y => y.d == d), NO_AGENT)
      val key = { d: x.d, a: x.a, ln: x.ln }
      // The launch key (task, attempt, launch number): a second launch of a key starts no second agent.
      val dup2 = on("R-exist-key") and st.live.exists(y => y.a == x.a and y.ln == x.ln)
      { ...st, inflight: st.inflight.exclude(Set(x)), live: if (dup2) st.live else st.live.union(Set(x)) }
    }
    else if (mv.kind == "report") {
      val x = one(workers(st).filter(y => y.d == d), NO_AGENT)
      { ...st, live: st.live.exclude(Set(x)), reports: st.reports.union(Set(x)) }
    }
    else if (mv.kind == "endAgent") {
      val xs = agentsOf(st, d)
      { ...st, live: st.live.exclude(xs), inflight: st.inflight.exclude(xs) }
    }
    else if (mv.kind == "close") {
      val a = relTarget(st, d)
      { ...st, closes: st.closes.union(Set({ d: d, a: a })), closeSent: st.closeSent.set(d, true), relA: st.relA.set(d, a),
        record: st.record.set(d, -1), launched: st.launched.set(d, false) }
    }
    else if (mv.kind == "resendClose") { ...st, closes: st.closes.union(Set({ d: d, a: st.relA.get(d) })) }
    else if (mv.kind == "look") { ...st, lookA: st.lookA.set(d, relTarget(st, d)) }
    else if (mv.kind == "open")
      { ...openX(st, st.relA.get(d)), closeSent: st.closeSent.set(d, false), closeAcked: st.closeAcked.set(d, false),
        relA: st.relA.set(d, -1), lookA: st.lookA.set(d, -1) }
    else if (mv.kind == "read")
      { ...st, view: st.view.set(d, { known: true, rev: st.rev, holder: st.holder, attempt: st.attempt, done: st.done,
                                      inPlan: st.inPlan, ready: st.ready }) }
    else if (mv.kind == "take")
      // Rule 8: the daemon saves the request id first, then sends the take.
      { ...st, reqs: st.reqs.union(Set({ d: d, rev: st.view.get(d).rev, rid: st.nextRid })),
        rid: st.rid.set(d, st.nextRid), ridRev: st.ridRev.set(d, st.view.get(d).rev), nextRid: st.nextRid + 1,
        pending: st.pending.set(d, true) }
    else if (mv.kind == "retake")
      // The repeat is the same request: the same request id and the same revision.
      { ...st, reqs: st.reqs.union(Set({ d: d, rev: st.ridRev.get(d), rid: st.rid.get(d) })),
        pending: st.pending.set(d, true) }
    else if (mv.kind == "seeEnd")
      { ...st, launched: st.launched.set(d, false), lnum: st.lnum.set(d, st.lnum.get(d) + 1) }
    else if (mv.kind == "personClose") closeX(st, st.holder, st.attempt)
    else if (mv.kind == "personLook") { ...st, pLookA: pTarget(st) }
    else if (mv.kind == "personOpen") { ...openX(st, st.closedA), pLookA: -1 }
    else if (mv.kind == "checkTake")
      { ...st, checks: st.checks.set(k, { ...NO_CHECK, holder: d, on: st.attempt, live: st.checks.get(k).live, gen: st.nextGen }),
        nextGen: st.nextGen + 1 }
    else if (mv.kind == "checkLaunch") {
      val c = st.checks.get(k)
      { ...st, checks: st.checks.set(k, { ...c, confirmed: true }), kTok: st.kTok.union(Set({ d: d, k: k, gen: c.gen })),
        badCheckStart: st.badCheckStart or (st.failedOn.contains(c.on) and not(st.waitSet.contains(k))),
        badCheckConfirm: st.badCheckConfirm or c.on != st.attempt }
    }
    else if (mv.kind == "checkStart") {
      val t = one(st.kTok.filter(x => x.d == d and x.k == k), { d: NOBODY, k: "", gen: -1 })
      val c = st.checks.get(k)
      // The ask: the team still holds the check, under the hold it confirmed, and the check is not closed.
      val ok = not(on("AGENTASK")) or (c.holder == d and c.gen == t.gen and not(st.kClosed.contains(k)))
      { ...st, kTok: st.kTok.exclude(Set(t)), checks: if (ok) st.checks.set(k, { ...c, live: c.live + 1 }) else st.checks }
    }
    else if (mv.kind == "checkPass") checkReport(st, k, false)
    else if (mv.kind == "checkRelaunch")
      { ...st, checks: st.checks.set(k, { ...st.checks.get(k), live: st.checks.get(k).live + 1 }) }
    else if (mv.kind == "learnFail") learnFail(st)
    else if (mv.kind == "closeRound") closeRound(st)
    else if (mv.kind == "personCloseCheck") { ...st, kClosed: st.kClosed.union(Set(k)) }
    else if (mv.kind == "personLookCheck") { ...st, kLooked: st.kLooked.union(Set(k)) }
    else if (mv.kind == "personOpenCheck") openCheck(st, k)
    else if (mv.kind == "checkEnd") { ...st, checks: st.checks.set(k, { ...st.checks.get(k), live: 0 }) }
    else if (mv.kind == "checkClose")
      { ...st, kClosed: st.kClosed.union(Set(k)), dkClosed: st.dkClosed.union(Set({ d: d, k: k })) }
    else if (mv.kind == "checkLook") { ...st, dkLooked: st.dkLooked.union(Set({ d: d, k: k })) }
    else if (mv.kind == "checkOpen") openCheck(st, k)
    else if (mv.kind == "merge") {
      val named = st.planned
      val ok = named.forall(c => st.checks.get(c).passed and st.checks.get(c).on == st.attempt) and
               named.exists(c => independent(c))
      { ...st, merged: true, badMerge: st.badMerge or not(ok) }
    }
    else if (mv.kind == "readyAgain") { ...st, ready: true, rev: if (on("REV")) st.rev + 1 else st.rev }
    else if (mv.kind == "renew") { ...st, startRev: st.startRev.set(d, st.view.get(d).rev) }
    else st
  }

  // ---- P2 and P6: pure bounded runs with no more faults ----

  pure val MOVE_LIST: List[Move] =
    [{ kind: "dispatchUp", d: "D1", k: "" }, { kind: "readyAgain", d: "D1", k: "" }].concat(["D1", "D2"].foldl([], (acc, d) => acc.concat([
      { kind: "restart", d: d, k: "" }, { kind: "deliverTake", d: d, k: "" }, { kind: "receive", d: d, k: "" },
      { kind: "deliverClose", d: d, k: "" }, { kind: "receiveClose", d: d, k: "" },
      { kind: "deliverReport", d: d, k: "" }, { kind: "adopt", d: d, k: "" },
      { kind: "seeEnd", d: d, k: "" }, { kind: "renew", d: d, k: "" }, { kind: "confirm", d: d, k: "" }, { kind: "launch", d: d, k: "" },
      { kind: "start", d: d, k: "" }, { kind: "endAgent", d: d, k: "" }, { kind: "close", d: d, k: "" },
      { kind: "resendClose", d: d, k: "" }, { kind: "look", d: d, k: "" }, { kind: "open", d: d, k: "" }])))
      .concat(["D1", "D2"].foldl([], (acc, d) => acc.concat([
        { kind: "ask", d: d, k: "" }, { kind: "work", d: d, k: "" }, { kind: "quit", d: d, k: "" }, { kind: "lost", d: d, k: "" }])))
      .concat([{ kind: "personClose", d: "D1", k: "" }, { kind: "personLook", d: "D1", k: "" }, { kind: "personOpen", d: "D1", k: "" }])
      .concat(["K1", "K2"].foldl([], (acc, c) => acc.concat([
        { kind: "personCloseCheck", d: "D1", k: c }, { kind: "personLookCheck", d: "D1", k: c },
        { kind: "personOpenCheck", d: "D1", k: c },
        { kind: "checkEnd", d: "D1", k: c }, { kind: "checkEnd", d: "D2", k: c },
        { kind: "checkClose", d: "D1", k: c }, { kind: "checkClose", d: "D2", k: c },
        { kind: "checkLook", d: "D1", k: c }, { kind: "checkLook", d: "D2", k: c },
        { kind: "checkOpen", d: "D1", k: c }, { kind: "checkOpen", d: "D2", k: c },
        { kind: "checkRelaunch", d: "D1", k: c }, { kind: "checkRelaunch", d: "D2", k: c },
        { kind: "checkLaunch", d: "D1", k: c }, { kind: "checkLaunch", d: "D2", k: c },
        { kind: "checkStart", d: "D1", k: c }, { kind: "checkStart", d: "D2", k: c },
        { kind: "checkPass", d: "D1", k: c }])))
      .concat([{ kind: "closeRound", d: "D1", k: "" }, { kind: "learnFail", d: "D1", k: "" }, { kind: "learnFail", d: "D2", k: "" }])
      .concat(["K1", "K2"].foldl([], (acc, c) => acc.concat([
        { kind: "checkTake", d: "D1", k: c }, { kind: "checkTake", d: "D2", k: c }])))
      .concat([{ kind: "read", d: "D1", k: "" }, { kind: "read", d: "D2", k: "" }])
  pure val FINISH_STEPS = 30

  /// X is done, open, or held by a team with a live agent (also while X is closed: that agent ends
  /// on its own, and then the look and the open can follow). Or X is out of the plan: then no agent
  /// is owed. An X that is in the plan but not ready is not settled: in the fault-free run W passes
  /// again (`readyAgain`), and the team must then start X (RECONFIRM).
  pure def settled(st: State): bool =
    st.done or st.holder == NOBODY or st.live.exists(x => x.d == st.holder) or not(st.inPlan)

  /// In the fault-free run, a check is taken only to replace a released check of the waiting set,
  /// and a daemon reads only when it has no snapshot or its snapshot is older than X's revision.
  def nextNoFault(st: State): State =
    MOVE_LIST.foldl((false, st), (acc, mv) =>
      if (acc._1) acc
      else if (canMove(st, mv) and not(mv.kind == "read" and st.view.get(mv.d).known and st.view.get(mv.d).rev == st.rev) and
               not(mv.kind == "checkTake" and not(st.waitSet.contains(mv.k))))
        (true, applyMove(st, mv))
      else acc)._2
  def finishes(st: State): bool =
    range(0, FINISH_STEPS).foldl((settled(st), st), (acc, i) => {
      val n = nextNoFault(acc._2)
      (acc._1 or settled(n), n)
    })._1
  def roundCloses(st: State): bool =
    range(0, FINISH_STEPS).foldl((st.waitSet == Set(), st), (acc, i) => {
      val n = nextNoFault(acc._2)
      (acc._1 or n.waitSet == Set(), n)
    })._1

  // ---- faults ----

  /// (a) Both daemons' takes reach Dispatch in the same step.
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

  pure def crashed(st: State, d: str): State =
    { ...st, up: st.up.set(d, false), view: st.view.set(d, NO_VIEW), pending: st.pending.set(d, false),
      launched: st.launched.set(d, false), tokens: st.tokens.filter(c => c.d != d),
      closeSent: st.closeSent.set(d, false), closeAcked: st.closeAcked.set(d, false), relA: st.relA.set(d, -1),
      lookA: st.lookA.set(d, -1), closeAcks: st.closeAcks.exclude(Set(d)), kTok: st.kTok.filter(t => t.d != d),
      dkClosed: st.dkClosed.filter(x => x.d != d), dkLooked: st.dkLooked.filter(x => x.d != d), faults: st.faults + 1 }

  /// (b1, b2) A daemon crashes: its memory is lost; its recorded start, launch number, request id
  /// and stop are kept.
  action crash = { nondet d = DAEMONS.oneOf() all { s.up.get(d), s' = crashed(s, d) } }

  /// (c) Dispatch's answer to a take is lost.
  action loseAnswer = {
    nondet d = DAEMONS.oneOf()
    all { firstAns(s, d) != Set(), s' = { ...s, answers: s.answers.exclude(firstAns(s, d)), faults: s.faults + 1 } }
  }

  /// (c2) Dispatch's answer to a close is lost (rule 8: the daemon sends the close again).
  action loseCloseAnswer = {
    nondet d = DAEMONS.oneOf()
    all { s.closeAcks.contains(d), s' = { ...s, closeAcks: s.closeAcks.exclude(Set(d)), faults: s.faults + 1 } }
  }

  /// (d2) A stop is undone: the issue is resumed.
  action resume = {
    nondet d = DAEMONS.oneOf()
    all { s.stopping.get(d), s' = { ...s, stopping: s.stopping.set(d, false), faults: s.faults + 1 } }
  }

  /// (d) A team stops; its agents are asked to end.
  action stopTeam = {
    nondet d = DAEMONS.oneOf()
    all { not(s.stopping.get(d)), s' = { ...s, stopping: s.stopping.set(d, true), faults: s.faults + 1 } }
  }

  /// (e) Something X's start rests on changes: X is removed from the plan, W reopens, or W's pass
  /// stops counting. REV: Dispatch raises X's readiness revision each time; REVPASS removed: not
  /// when a pass stops counting.
  pure def planChanged(st: State, how: str): State = {
    val raise = on("REV") and (how != "voided" or on("REVPASS"))
    val st1 = if (how == "removed") { ...st, inPlan: false } else { ...st, ready: false }
    { ...st1, rev: if (raise) st.rev + 1 else st.rev }
  }
  action changePlan = {
    nondet how = Set("removed", "reopened", "voided").oneOf()
    all { s.inPlan and s.ready, s' = { ...planChanged(s, how), faults: s.faults + 1 } }
  }

  /// A failed round of another kind reopens X: a new attempt, and the team keeps X. CLOSETASK: while
  /// X is closed, no new attempt; the finding is held for the next attempt after the open.
  pure def reopened(st: State): State =
    if (on("CLOSETASK") and st.closedA >= 0) { ...holdFinding(st), reopens: st.reopens + 1, faults: st.faults + 1 }
    else { ...st, done: false, attempt: st.attempt + 1, reopens: st.reopens + 1, faults: st.faults + 1 }
  action reopen = all { s.done and s.holder != NOBODY and s.reopens < 1 and not(s.merged), s' = reopened(s) }

  /// X's agent ends without a report.
  action agentDies = {
    nondet d = DAEMONS.oneOf()
    val xs = s.live.filter(x => x.d == d)
    all { xs != Set(), s' = { ...s, live: s.live.exclude(Set(one(xs, NO_AGENT))), faults: s.faults + 1 } }
  }

  /// A check fails, naming X; or its agent ends without a report.
  action checkFail = {
    nondet c = CHECK_IDS.oneOf()
    all { s.dup, s.checks.get(c).live > 0, s' = { ...checkReport(s, c, true), faults: s.faults + 1 } }
  }
  pure def checkDied(st: State, c: str): State =
    { ...st, checks: st.checks.set(c, { ...st.checks.get(c), live: st.checks.get(c).live - 1 }), faults: st.faults + 1 }
  action checkDies = { nondet c = CHECK_IDS.oneOf() all { s.checks.get(c).live > 0, s' = checkDied(s, c) } }

  /// The architect cancels a check by a plan change: the plan no longer names it, and its agent ends.
  pure def cancelled(st: State, c: str): State =
    { ...st, planned: st.planned.exclude(Set(c)),
      checks: st.checks.set(c, { ...st.checks.get(c), live: 0, holder: NOBODY }), faults: st.faults + 1 }
  action cancelCheck = { nondet c = CHECK_IDS.oneOf() all { s.planned.contains(c), s' = cancelled(s, c) } }

  /// (f) Dispatch is down: takes, closes and reports wait.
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
          any { takeBoth, crash, loseAnswer, loseCloseAnswer, stopTeam, resume, changePlan, dispatchDown, reopen,
                agentDies, checkFail, checkDies, cancelCheck } },
  }

  // ---- named steps for the scripted runs in task_take_test.qnt ----

  action mv(kind: str, d: str): bool =
    all { canMove(s, { kind: kind, d: d, k: "" }), s' = applyMove(s, { kind: kind, d: d, k: "" }) }
  action mvk(kind: str, d: str, c: str): bool =
    all { canMove(s, { kind: kind, d: d, k: c }), s' = applyMove(s, { kind: kind, d: d, k: c }) }
  action checkFailAs(c: str): bool = all { s.dup, s.checks.get(c).live > 0, s' = { ...checkReport(s, c, true), faults: s.faults + 1 } }
  action checkDiesAs(c: str): bool = all { s.checks.get(c).live > 0, s' = checkDied(s, c) }
  action cancelAs(c: str): bool = all { s.planned.contains(c), s' = cancelled(s, c) }
  action crashAs(d: str): bool = all { s.up.get(d), s' = crashed(s, d) }
  action loseAnswerOf(d: str): bool = all {
    firstAns(s, d) != Set(), s' = { ...s, answers: s.answers.exclude(firstAns(s, d)), faults: s.faults + 1 },
  }
  action stopAs(d: str): bool = all { s' = { ...s, stopping: s.stopping.set(d, true), faults: s.faults + 1 } }
  action resumeAs(d: str): bool = all { s.stopping.get(d), s' = { ...s, stopping: s.stopping.set(d, false), faults: s.faults + 1 } }
  action loseCloseAnswerOf(d: str): bool =
    all { s.closeAcks.contains(d), s' = { ...s, closeAcks: s.closeAcks.exclude(Set(d)), faults: s.faults + 1 } }
  action changePlanTo(how: str): bool = all { s' = { ...planChanged(s, how), faults: s.faults + 1 } }
  action reopenAs: bool = all { s.done and s.holder != NOBODY, s' = reopened(s) }
  action dieAs(d: str): bool = {
    val xs = s.live.filter(x => x.d == d)
    all { xs != Set(), s' = { ...s, live: s.live.exclude(Set(one(xs, NO_AGENT))), faults: s.faults + 1 } }
  }
  action downAs: bool = all { s.dup, s' = { ...s, dup: false, faults: s.faults + 1 } }

  // ---- properties ----

  /// P1w: no two agents work on X at once, across teams, attempts and launches; no check has two
  /// live agents.
  val p1w = workers(s).size() <= 1 and CHECK_IDS.forall(c => s.checks.get(c).live <= 1)
  /// P1 (a measure, expected to fail under AGENTASK): no two live agent processes of X at once.
  val p1 = s.live.size() <= 1 and CHECK_IDS.forall(c => s.checks.get(c).live <= 1)
  /// P1a: no attempt of X has two live agents.
  val p1a = s.live.forall(x => s.live.forall(y => x.a == y.a implies x == y))
  /// P2: from this state, the fixed fault-free schedule MOVE_LIST (Dispatch up, W passing again if X
  /// is not ready, crashed daemons restarting when RESTART is on, a person's releases when PERSON is
  /// on) reaches X done, X open, X held by a team with a live agent, or X out of the plan, within 30
  /// steps.
  val p2 = finishes(s)
  /// P3: a report of an earlier grant changes nothing in Dispatch's result.
  val p3 = not(s.oldChanged)
  /// P4: every take Dispatch grants is of a task in the current plan and ready at that moment.
  val p4 = not(s.badGrant)
  /// P5: once Dispatch has accepted a failure on an attempt of X, no check outside its waiting set
  /// starts on that attempt.
  val p5 = not(s.badCheckStart)
  /// P6: a waiting round of rule 4 can still close: the same fault-free run empties the waiting set.
  val p6 = roundCloses(s)
  /// P7: only the newest launch of X's current attempt changes its result.
  val p7 = not(s.oldLaunch)
  /// P8 (rule 10): X merges only when every check the plan names passed on the current attempt and
  /// at least one named check is independent.
  val p8 = not(s.badMerge)
  /// P9: an agent works on X only while its team holds X.
  val p9 = workers(s).forall(x => s.holder == x.d)
  /// P10 (owner, 22:39Z): no finding of a round that named X while X was closed is lost or
  /// delivered twice: it is held, or exactly one new attempt's brief got it.
  val p10 = s.named.forall(f => {
    val n = if (s.deliveredN.keys().contains(f)) s.deliveredN.get(f) else 0
    n <= 1 and (s.held.contains(f) or n == 1)
  })
  /// P11 (rule 13; brief version 34 for checks): Dispatch never confirms a launch of X while X is
  /// out of the plan or not ready, nor a check's launch on an attempt of X that is no longer X's
  /// current attempt.
  val p11 = not(s.badConfirm) and not(s.badCheckConfirm)
  /// Witnesses.
  val liveWitness = s.live == Set()
  val mergeWitness = not(s.merged)
}
