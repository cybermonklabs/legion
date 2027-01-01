// -*- mode: Bluespec; -*-
// The privacy rule, with Dispatch's own count: no message that is written after Dispatch shows the project as private
// reaches a connection without the right to it. A message written before may arrive late. Dispatch counts WAIT on its
// own monotonic clock from the moment it has read the key as stored at the list's leader; at the earliest that is the
// closing, and after a restore of the list the operator's confirmation. A restart of Dispatch starts the count again,
// later, so it is left out; no NATS time is used. The model takes the length of WAIT as given: nothing here shows how
// long it has to be. Every read of the list is at the leader (`STREAM.MSG.GET`) and takes `synced` with the key; a list
// without `synced` (after a restore, until the operator confirms) is unknown. Each judge (a fan-out slice owner, the
// read service) judges at processing time by its reading of the key; a reading not renewed within UNKNOWN is unknown,
// and then the judge judges nothing that the list decides. The live-push holds are ordinary delays of texts whose
// messages were written before, so they are left out. Hangs: the list's leader may hang whenever it still shows the old
// list, including the first stale window after closing; each wake gives STALE more. A hub may hang again in its grace
// second. The "still" budget bounds hangs, not distinct servers.
module wayAWritten {
  import waFault.* from "./way_a_fault"

  // One step of time is one second. The parts, by their names in the design and in the 480 s margin.
  pure val LIFE = 600    // natsgrant.MailLoginLife: the hub ends each connection of a judge after 10 minutes,
  pure val CLOCK = 60    // later by a step back of the hub server's clock while the judge signs in;
  pure val CLOSING = 25  // the last writes of a closing connection, rounding, late timers.
  pure val STALL = 240   // A hub server's machine stands still,
  pure val HANG = 155    // or the server hangs until its health check stops it, and then passes on what it holds.
  pure val HOLD = STALL + HANG
  pure val STALE = 20    // A leader without a quorum shows the old key up to and including 20 s after the closing,
  pure val LISTSTILL = 480 // and the list's leader that stood still since before the closing, as long as 8 minutes,
                           // shows it for 20 s after it wakes.
  pure val UNKNOWN = 60  // A reading not renewed within 60 s by the judge's monotonic clock is unknown.
  // Dispatch's wait, 30 minutes.
  pure val WAIT = 1800
  // Two owners of one slice (a takeover is a new connection of the other one) and the read service.
  pure val JUDGES = Set("r1", "r2", "q")
  pure val HUBS = Set("h1", "h2")
  pure val NOREAD = "none"
  // "still": how many hangs of NATS servers (the list's leader, a hub server) a run has.
  pure val WKEYS = Set("close", "publish", "connect", "restore", "still")

  // A judge: whether it has a connection, at which hub, when the hub ends it (`end`), and the one second after a hub
  // stood still in which its writes still pass (`grace`); its reading of the key (`lk`: "public", "private" or none)
  // and the time of its own monotonic clock when it took it (`rat`); that clock, which stands still while the judge
  // stands still; and up to which time the messages written have reached it (`rcv`).
  type WJudge = { on: bool, hub: str, end: int, grace: int, lk: str, rat: int, clock: int, still: bool, rcv: int }
  // A hub server: whether it stands still, and since when.
  type WHub = { still: bool, from: int }
  // A message of the project, written at time `t`; `priv`: written once Dispatch's count had reached WAIT.
  type WMsg = { t: int, priv: bool }
  // `shown`: Dispatch had shown the project as private before a restore of the list; the switch has ended, and a
  // restore does not open it again (the count starts anew only while the project is "closing").
  type WEnv = {
    budget: str -> int, now: int, closed: bool, closedAt: int,
    restored: bool, keyMissing: bool, confirmed: bool, confirmedAt: int, shown: bool,
    // The last moment at which a read can show the old list; whether the list's leader stands still, and since when.
    staleUntil: int, listStill: bool, listFrom: int,
  }
  var wenv: WEnv
  var judges: str -> WJudge
  var hubs: str -> WHub
  var msgs: int -> WMsg
  var nmsg: int
  // Ghost: each judgment by the old list, as (judge, message), and those of a message written after the showing.
  var oldJudged: Set[(str, int)]
  var leaks: Set[(str, int)]

  // "restore" has one restore of the list, and "twoStill" two hangs, where the others have one.
  pure def wbudgets(p: str): str -> int =
    WKEYS.mapBy(k =>
      if (k == "restore") (if (p == "restore") 1 else 0)
      else if (k == "still") (if (p == "twoStill") 2 else 1)
      else if (k == "close") 1
      else 6)
  def wallowed(k: str): bool = wenv.budget.get(k) > 0
  def wspend(k: str): WEnv = { ...wenv, budget: wenv.budget.set(k, wenv.budget.get(k) - 1) }
  // The count begins at the closing, and after a restore at the operator's confirmation.
  def countFrom: int = if (wenv.restored and wenv.confirmedAt > wenv.closedAt) wenv.confirmedAt else wenv.closedAt
  // Dispatch shows the project as private once its count reaches WAIT; after a restore during the switch, only once the
  // operator has confirmed. The worst case: Dispatch reads the key as stored at once, and a pass of Dispatch at each
  // moment.
  def shownNow: bool = wenv.shown or
    (wenv.closed and (not(wenv.restored) or wenv.confirmed) and wenv.now - countFrom >= WAIT)
  // What a read of the list can show: unknown after a restore or a lost quorum until the operator confirms (the key
  // `synced` is gone); the old list from a leader without a quorum, or from the list's leader that stood still and
  // woke. A judge reads at the stream's leader; fault "direct-get" lets it renew its reading from a follower that lags,
  // which can still show the old list. Fault "no-synced" reads the restored list without `synced` as it is: without the
  // key, the project is public.
  def outcomes: Set[str] =
    if (wenv.restored and not(wenv.confirmed))
      (if (FAULT == "no-synced") (if (wenv.keyMissing) Set("public") else Set("private")) else Set(NOREAD))
    else if (not(wenv.closed)) Set("public")
    else if (wenv.now <= wenv.staleUntil or FAULT == "direct-get") Set("public", "private")
    else Set("private")
  def connAlive(j: str): bool =
    val me = judges.get(j)
    me.on and not(hubs.get(me.hub).still) and (wenv.now < me.end or wenv.now <= me.grace)
  // Whether j's connection at hub h was alive when h stopped: before its end, or in the second after h resumed from an
  // earlier stand-still.
  def aliveWhenStopped(j: str, h: str): bool =
    val me = judges.get(j)
    me.on and me.hub == h and (hubs.get(h).from < me.end or hubs.get(h).from <= me.grace)
  // A write passes on a live connection, or into a hub that stands still and stopped while the connection was alive:
  // it passes the write on when it resumes.
  def canPass(j: str): bool = connAlive(j) or (hubs.get(judges.get(j).hub).still and aliveWhenStopped(j, judges.get(j).hub))
  // Fault "never-ages": a reading counts however old it is.
  def readingValid(j: str): bool =
    val me = judges.get(j)
    me.lk != NOREAD and (FAULT == "never-ages" or me.clock - me.rat < UNKNOWN)
  action wkeepJudges: bool = all { judges' = judges, hubs' = hubs, msgs' = msgs, nmsg' = nmsg }
  action wkeepGhost: bool = all { oldJudged' = oldJudged, leaks' = leaks }

  pure def wenv0(p: str): WEnv = {
    budget: wbudgets(p), now: 0, closed: false, closedAt: 0,
    restored: false, keyMissing: false, confirmed: false, confirmedAt: 0, shown: false,
    staleUntil: -1, listStill: false, listFrom: 0,
  }
  action winitWith(p: str): bool = all {
    wenv' = wenv0(p),
    judges' = JUDGES.mapBy(j => { on: false, hub: "h1", end: 0, grace: -1, lk: NOREAD, rat: 0, clock: 0, still: false, rcv: -1 }),
    hubs' = HUBS.mapBy(h => { still: false, from: 0 }),
    msgs' = Map(), nmsg' = 0, oldJudged' = Set(), leaks' = Set(),
  }

  // Time passes, and each judge's monotonic clock with it, but not while the judge stands still. A hub server stands
  // still at most HOLD, and the list's leader at most LISTSTILL.
  action wtick(d: int): bool = all {
    d > 0, HUBS.forall(h => not(hubs.get(h).still) or wenv.now + d <= hubs.get(h).from + HOLD),
    not(wenv.listStill) or wenv.now + d <= wenv.listFrom + LISTSTILL,
    wenv' = { ...wenv, now: wenv.now + d },
    judges' = JUDGES.mapBy(j => val me = judges.get(j) if (me.still) me else { ...me, clock: me.clock + d }),
    hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  // Dispatch closes the project: the store's leader stores the key, and Dispatch's count begins.
  action wclose: bool = all {
    wallowed("close"),
    wenv' = { ...wspend("close"), closed: true, closedAt: wenv.now, staleUntil: wenv.now + STALE },
    wkeepJudges, wkeepGhost,
  }
  // The list's leader may hang while it still shows the old list, also in the first STALE after the closing. Each wake
  // gives STALE more.
  action listStill: bool = all {
    wallowed("still"), not(wenv.listStill),
    not(wenv.closed) or wenv.now <= wenv.staleUntil,
    wenv' = { ...wspend("still"), listStill: true, listFrom: wenv.now },
    wkeepJudges, wkeepGhost,
  }
  // A wake (and a hub's resume) clears what only its hang used, so that a search does not tell states apart by it.
  action listWake: bool = all {
    wenv.listStill,
    wenv' = { ...wenv, listStill: false, listFrom: 0,
      staleUntil: if (wenv.closed and wenv.now + STALE > wenv.staleUntil) wenv.now + STALE else wenv.staleUntil },
    wkeepJudges, wkeepGhost,
  }
  action wpublish: bool = all {
    wallowed("publish"),
    msgs' = msgs.put(nmsg, { t: wenv.now, priv: shownNow }), nmsg' = nmsg + 1,
    wenv' = wspend("publish"), judges' = judges, hubs' = hubs, wkeepGhost,
  }
  // A restore of the list (or the recovery after a lost quorum) during the wait or after it: the key comes back with its
  // time, or is missing if the backup is from before the closing. The list is unknown until the operator has confirmed
  // which projects are private; he then writes the `confirmed` key and adds a missing key.
  action wrestore(missing: bool): bool = all {
    wallowed("restore"), wenv.closed,
    wenv' = { ...wspend("restore"), restored: true, keyMissing: missing, confirmed: false, shown: shownNow },
    wkeepJudges, wkeepGhost,
  }
  action wconfirm: bool = all {
    wenv.restored, not(wenv.confirmed),
    wenv' = { ...wenv, confirmed: true, confirmedAt: wenv.now },
    wkeepJudges, wkeepGhost,
  }

  // A new connection of a judge (its start, a takeover, a reconnect) at hub h, whose clock may have stepped back by
  // `step` while the judge signed in. The judge reads the list on it before it judges anything; fault "list-carried"
  // keeps the reading of the connection before.
  action connect(j: str, h: str, step: int): bool =
    val me = judges.get(j)
    all {
      wallowed("connect"), not(me.still), not(hubs.get(h).still),
      judges' = judges.set(j, {
        ...me, on: true, hub: h, end: wenv.now + LIFE + step + CLOSING, grace: -1,
        lk: if (FAULT == "list-carried") me.lk else NOREAD,
      }),
      wenv' = wspend("connect"), hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }
  // The judge reads the list at its stream's leader, on its live connection.
  action readListAs(j: str, v: str): bool =
    val me = judges.get(j)
    all {
      not(me.still), connAlive(j), outcomes.contains(v),
      judges' = judges.set(j, { ...me, lk: v, rat: me.clock }),
      wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }
  action readList(j: str): bool = nondet v = outcomes.oneOf() readListAs(j, v)
  // The hub passes on to the judge each message written so far.
  action deliver(j: str): bool = all {
    connAlive(j),
    judges' = judges.set(j, { ...judges.get(j), rcv: wenv.now }),
    wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  // The judge judges message u at processing time by its reading. With an unknown reading it judges nothing (fan-out
  // waits before the message, a read says "try again"). The text goes out only if its write passes on the connection on
  // which it was judged.
  action judgeMsg(j: str, u: int): bool =
    val me = judges.get(j)
    val m = msgs.get(u)
    all {
      not(me.still), m.t <= me.rcv, readingValid(j), canPass(j),
      oldJudged' = if (me.lk == "public") oldJudged.union(Set((j, u))) else oldJudged,
      leaks' = if (me.lk == "public" and m.priv) leaks.union(Set((j, u))) else leaks,
      wenv' = wenv, wkeepJudges,
    }
  // A judge stands still, and its monotonic clock with it (the worst case: a machine that is paused), holding its
  // reading and its connection; then it comes back.
  action standStill(j: str): bool = all {
    not(judges.get(j).still),
    judges' = judges.set(j, { ...judges.get(j), still: true }),
    wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  action comeBack(j: str): bool = all {
    judges.get(j).still,
    judges' = judges.set(j, { ...judges.get(j), still: false }),
    wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  // A hub server stands still, at any time, also again in the second after it resumed.
  action hubStill(h: str): bool = all {
    wallowed("still"), not(hubs.get(h).still),
    hubs' = hubs.set(h, { still: true, from: wenv.now }),
    wenv' = wspend("still"), judges' = judges, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  // When it resumes, it passes on what it holds, both ways, for each connection that was alive when it stopped: also
  // the messages written while it stood still. In that second it still passes the writes of those connections before
  // its timers end the ones whose end has passed.
  action hubResume(h: str): bool =
    val hb = hubs.get(h)
    all {
      hb.still,
      hubs' = hubs.set(h, { still: false, from: 0 }),
      judges' = JUDGES.mapBy(j => val me = judges.get(j)
        if (aliveWhenStopped(j, h)) { ...me, rcv: wenv.now, grace: wenv.now } else me),
      wenv' = wenv, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }

  action wstep: bool = any {
    nondet d = Set(1, 10, STALE, UNKNOWN - 1, UNKNOWN, 2 * UNKNOWN, HOLD, LIFE).oneOf() wtick(d),
    wclose, wpublish, wconfirm, listStill, listWake,
    nondet b = Set(false, true).oneOf() wrestore(b),
    nondet j = JUDGES.oneOf() any {
      nondet h = HUBS.oneOf() nondet st = Set(0, CLOCK).oneOf() connect(j, h, st),
      readList(j), deliver(j), standStill(j), comeBack(j),
      all { nmsg > 0, nondet u = 0.to(nmsg - 1).oneOf() judgeMsg(j, u) },
    },
    nondet h = HUBS.oneOf() any { hubStill(h), hubResume(h) },
  }

  // The rule: no message written after Dispatch shows the project as private reaches a connection without the right to
  // it.
  val WrittenSecrecy: bool = leaks == Set()
  // How long after the closing the latest message was written that a judge judged by the old list (-1: none).
  def oldLatest: int = oldJudged.fold(-1, (a, p) =>
    val t = msgs.get(p._2).t - wenv.closedAt
    if (wenv.closed and t > a) t else a)
  val oldLateSeen: bool = oldLatest >= LIFE
  val restoreSeen: bool = wenv.confirmed and oldJudged != Set()
}

module wayAWrittenSim {
  import wayAWritten.*
  action init = winitWith("written")
  action initWritten = winitWith("written")
  action initRestore = winitWith("restore")
  action initTwoStill = winitWith("twoStill")
  action step = wstep
}
