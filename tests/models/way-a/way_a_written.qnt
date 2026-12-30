// -*- mode: Bluespec; -*-
// The privacy rule, with Dispatch's own count: no message that is written after Dispatch shows the project as private
// reaches a connection without the right to it. A message written before may arrive late. Dispatch counts WAIT (1,800
// s) on its own monotonic clock from the moment it has read the key as stored at the list's leader; at the earliest
// that is the closing, and after a restore of the list the operator's confirmation. A restart of Dispatch starts the
// count again, later, so it is left out; no NATS time is used. Every read of the list is at the leader
// (`STREAM.MSG.GET`) and takes `synced` with the key; a list without `synced` (after a restore, until the operator
// confirms) is unknown. Each judge (a fan-out slice owner, the read service) judges at processing time by its reading
// of the key; a reading not renewed within UNKNOWN is unknown, and then the judge judges nothing that the list decides.
// The live-push holds are ordinary delays of texts whose messages were written before, so they are left out. Hangs: the
// list's leader may hang whenever it still shows the old list, including the first stale window after closing; each
// wake gives STALE more. A hub may hang again in its grace second. The "still" budget bounds hangs, not distinct
// servers.
module wayAWritten {
  import waFault.* from "./way_a_fault"

  // One step of time is one second. The parts, by their names in the design and in the 480 s margin.
  pure val LIFE = 600    // natsgrant.MailLoginLife: the hub ends each connection of a judge after 10 minutes,
  pure val CLOCK = 60    // later by a step back of the hub server's clock while the judge signs in;
  pure val CLOSING = 25  // the last writes of a closing connection, rounding, late timers.
  pure val STALL = 240   // A hub server's machine stands still,
  pure val HANG = 155    // or the server hangs until its health check stops it, and then passes on what it holds.
  pure val HOLD = STALL + HANG
  pure val HOLDLONG = 480 // A hub server's hang in profile "threeHangs480", as long as the list's leader's.
  pure val STALE = 20    // A leader without a quorum shows the old key up to and including 20 s after the closing,
  pure val LISTSTILL = 480 // and the list's leader that stood still since before the closing, as long as 8 minutes,
                           // shows it for 20 s after it wakes.
  pure val UNKNOWN = 60  // A reading not renewed within 60 s by the judge's monotonic clock is unknown.
  // The leader-at-closing order's last moment: it wakes and shows the old list; a judge signs in then, its hub's clock
  // stepped back, reads it, stands still with it and judges a message written in its connection's last second. A first
  // hang at the end of the closing's STALE reaches STALE later.
  pure val LAST = LISTSTILL + STALE + LIFE + CLOCK + CLOSING - 1
  // Fault "wait-short" waits until LAST; "wait-two-short" until LAST + HOLD (the leader-at-closing then hub order).
  // "old-count" uses the store's two times: 1,200 s, shortened by a change to a leader whose clock leads.
  pure val WAIT =
    if (FAULT == "wait-short") LAST else if (FAULT == "wait-two-short") LAST + HOLD
    else if (FAULT == "old-count") 1200 else 1800
  // The lead of a new store leader's clock over the old one's that a change of leader may bring (the old count only).
  pure val MAXLEAD = 60
  // Two owners of one slice (a takeover is a new connection of the other one) and the read service.
  pure val JUDGES = Set("r1", "r2", "q")
  pure val HUBS = Set("h1", "h2")
  pure val NOREAD = "none"
  // "still": how many hangs of NATS servers (the list's leader, a hub server) a run has; "short": how many more of at
  // most SHORT, which Dispatch may not see.
  pure val WKEYS = Set("close", "publish", "connect", "lead", "restore", "still", "short")
  // Dispatch's count of hangs, in the runs that set `rule`. Dispatch asks STREAM.INFO every 2 s, and a server stops
  // being `current` once it has been silent over NOTE s: Dispatch sees a hang at the earliest NOTE + 1 s after it began
  // and at the latest NOTE + 2 s after, and a hang of SHORT s or less may end unseen. Each hang seen during the switch
  // counts, whichever server; each seen hang still going on when the count begins (the closing) or begins again counts
  // as one of that count; at the third the WAIT begins again from that moment. A stretch with no answer would count as
  // all three; that only adds restarts, so it is left out. Fault "late-note": a server stops being `current` once
  // silent over 60 s. Fault "ongoing-not-counted": a hang going on when the count begins or begins again does not
  // count. Fault "servers-not-hangs": the WAIT begins again only once each server (the list's leader and both hubs) was
  // seen silent in the count.
  pure val NOTE = if (FAULT == "late-note") 60 else 10
  pure val SHORT = NOTE + 2
  pure val LIST = "list" // the list's leader, as one of the servers that Dispatch watches
  pure val SERVERS = Set(LIST).union(HUBS)

  // A judge: whether it has a connection, at which hub, when the hub ends it (`end`), and the one second after a hub
  // stood still in which its writes still pass (`grace`); its reading of the key (`lk`: "public", "private" or none)
  // and the time of its own monotonic clock when it took it (`rat`); that clock, which stands still while the judge
  // stands still; and up to which time the messages written have reached it (`rcv`).
  type WJudge = { on: bool, hub: str, end: int, grace: int, lk: str, rat: int, clock: int, still: bool, rcv: int }
  // A hub server: whether it stands still, since when, for at most how long, and whether Dispatch has seen it silent.
  type WHub = { still: bool, from: int, max: int, seen: bool }
  // A message of the project, written at time `t`; `priv`: written once Dispatch's count had reached WAIT; `due`: the
  // moment at which Dispatch's count as it stood at the write shows the project as private (NOEDGE: no count).
  type WMsg = { t: int, priv: bool, due: int }
  // `lead`: how far the clock of the store's current leader runs ahead of real time; the old leader's runs right.
  // `shown`: Dispatch had shown the project as private before a restore of the list; the switch has ended, and a
  // restore does not open it again (the count starts anew only while the project is "closing").
  type WEnv = {
    profile: str, budget: str -> int, now: int, closed: bool, closedAt: int, keyAt: int, lead: int,
    restored: bool, keyMissing: bool, confirmed: bool, confirmedAt: int, shown: bool,
    // The last moment at which a read can show the old list; whether the list's leader stands still, since when, for
    // at most how long, and whether Dispatch has seen it silent.
    staleUntil: int, listStill: bool, listFrom: int, listMax: int, listSeen: bool,
    // Dispatch's count of hangs: whether the run has it, the hangs counted since the count began, the servers counted
    // (fault "servers-not-hangs" only), and when the WAIT last began again (-1: never).
    rule: bool, hangs: int, silent: Set[str], restartAt: int,
  }
  var wenv: WEnv
  var judges: str -> WJudge
  var hubs: str -> WHub
  var msgs: int -> WMsg
  var nmsg: int
  // Ghost: each judgment by the old list, as (judge, message), and those of a message written after the showing.
  var oldJudged: Set[(str, int)]
  var leaks: Set[(str, int)]

  // "near" and "nearTwo" start at the closing with the list's leader standing still since then; "nearTwo" lets a hub
  // server or the leader stand still once more. The hang profiles, for wstepHangs, have one message and one connection
  // (a leak is one message judged on one connection) and two hangs ("twoHangs"), three ("threeHangs", "threeHangs480"
  // with a hub's hang of HOLDLONG), or two and two more of at most SHORT ("hangsShort").
  // "hangsShort20" is the separate no-answer variant: up to 20 s unseen, two short hangs.
  pure val HANGPROFILES = Set("twoHangs", "threeHangs", "threeHangs480", "hangsShort", "hangsShort20")
  pure def wbudgets(p: str): str -> int =
    WKEYS.mapBy(k =>
      if (k == "restore") (if (p == "restore") 1 else 0)
      else if (k == "still")
        (if (p == "twoStill" or p == "twoHangs" or p == "hangsShort" or p == "hangsShort20") 2
         else if (p == "threeHangs" or p == "threeHangs480") 3 else if (p == "near") 0 else 1)
      else if (k == "short") (if (p == "hangsShort" or p == "hangsShort20") 2 else 0)
      else if (k == "close") (if (p == "near" or p == "nearTwo") 0 else 1)
      else if (k == "lead") (if (FAULT == "old-count" and p != "near" and p != "nearTwo") 1 else 0)
      else if (HANGPROFILES.contains(p)) 1
      else 6)
  def wallowed(k: str): bool = wenv.budget.get(k) > 0
  def wspend(k: str): WEnv = { ...wenv, budget: wenv.budget.set(k, wenv.budget.get(k) - 1) }
  def storeNow: int = wenv.now + wenv.lead
  // The count begins at the closing, after a restore at the operator's confirmation, and again at each third hang.
  def countFrom: int =
    val start = if (wenv.restored and wenv.confirmedAt > wenv.closedAt) wenv.confirmedAt else wenv.closedAt
    if (wenv.restartAt > start) wenv.restartAt else start
  // Dispatch shows the project as private once its count reaches WAIT; after a restore during the switch, only once the
  // operator has confirmed. The worst case: Dispatch reads the key as stored at once, and a pass of Dispatch at each
  // moment.
  def shownNow: bool = wenv.shown or (wenv.closed and (not(wenv.restored) or wenv.confirmed) and
    (if (FAULT == "old-count") storeNow - wenv.keyAt >= WAIT else wenv.now - countFrom >= WAIT))
  // The moment at which Dispatch's count as it stands shows the project as private (NOEDGE: no count runs).
  def dueNow: int =
    if (wenv.closed and not(wenv.restored and not(wenv.confirmed)))
      (if (FAULT == "old-count") wenv.keyAt + WAIT - wenv.lead else countFrom + WAIT)
    else NOEDGE
  def hubHold: int = if (wenv.profile == "threeHangs480") HOLDLONG else HOLD
  // 10 s until not current plus up to 10 s without an answer may leave a hang unseen.
  def unseenLimit: int = if (wenv.profile == "hangsShort20") 20 else SHORT
  def hanging(s: str): bool = if (s == LIST) wenv.listStill else hubs.get(s).still
  def hangFrom(s: str): int = if (s == LIST) wenv.listFrom else hubs.get(s).from
  def seen(s: str): bool = if (s == LIST) wenv.listSeen else hubs.get(s).seen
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

  pure def wenv0(p: str, r: bool): WEnv = {
    profile: p, budget: wbudgets(p), now: 0, closed: false, closedAt: 0, keyAt: 0, lead: 0,
    restored: false, keyMissing: false, confirmed: false, confirmedAt: 0, shown: false,
    staleUntil: -1, listStill: false, listFrom: 0, listMax: LISTSTILL, listSeen: false,
    rule: r, hangs: 0, silent: Set(), restartAt: -1,
  }
  // Profile p, with Dispatch's count of hangs if r.
  action winitRule(p: str, r: bool): bool = all {
    wenv' = if (p == "near" or p == "nearTwo")
        { ...wenv0(p, r), closed: true, staleUntil: STALE, listStill: true }
      else wenv0(p, r),
    judges' = JUDGES.mapBy(j => { on: false, hub: "h1", end: 0, grace: -1, lk: NOREAD, rat: 0, clock: 0, still: false, rcv: -1 }),
    hubs' = HUBS.mapBy(h => { still: false, from: 0, max: HOLD, seen: false }),
    msgs' = Map(), nmsg' = 0, oldJudged' = Set(), leaks' = Set(),
  }
  action winitWith(p: str): bool = winitRule(p, false)

  // Time passes, and each judge's monotonic clock with it, but not while the judge stands still; with `held`, every
  // judge stands still through it and comes back at its end. Each server stands still at most its hang's `max`; with
  // the rule, a hang that Dispatch has not seen lasts past its NOTE + 2nd second only once Dispatch has seen it.
  action wtickBy(d: int, held: bool): bool = all {
    d > 0, HUBS.forall(h => not(hubs.get(h).still) or wenv.now + d <= hubs.get(h).from + hubs.get(h).max),
    not(wenv.listStill) or wenv.now + d <= wenv.listFrom + wenv.listMax,
    not(wenv.rule) or SERVERS.forall(s => not(hanging(s)) or seen(s) or wenv.now + d <= hangFrom(s) + unseenLimit),
    wenv' = { ...wenv, now: wenv.now + d },
    judges' = if (held) judges else JUDGES.mapBy(j => val me = judges.get(j) if (me.still) me else { ...me, clock: me.clock + d }),
    hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  action wtick(d: int): bool = wtickBy(d, false)
  // Dispatch closes the project: the store's leader stores the key at its own time. Dispatch's count begins, and each
  // hang that Dispatch sees going on counts.
  action wclose: bool =
    val on = if (FAULT == "ongoing-not-counted") Set() else SERVERS.filter(s => hanging(s) and seen(s))
    all {
      wallowed("close"),
      wenv' = { ...wspend("close"), closed: true, closedAt: wenv.now, keyAt: storeNow, staleUntil: wenv.now + STALE,
        hangs: on.size(), silent: if (FAULT == "servers-not-hangs") on else Set() },
      wkeepJudges, wkeepGhost,
    }
  // The list's leader may hang while it still shows the old list, also in the first STALE after the closing; a hang of
  // budget "short" lasts at most SHORT. Each wake gives STALE more.
  action listStillFor(k: str): bool = all {
    wallowed(k), not(wenv.listStill),
    not(wenv.closed) or wenv.now <= wenv.staleUntil,
    wenv' = { ...wspend(k), listStill: true, listFrom: wenv.now, listMax: if (k == "short") unseenLimit else LISTSTILL,
      listSeen: false },
    wkeepJudges, wkeepGhost,
  }
  action listStill: bool = listStillFor("still")
  // A wake (and a hub's resume) clears what only its hang used, so that a search does not tell states apart by it.
  action listWake: bool = all {
    wenv.listStill,
    wenv' = { ...wenv, listStill: false, listFrom: 0, listMax: LISTSTILL, listSeen: false,
      staleUntil: if (wenv.closed and wenv.now + STALE > wenv.staleUntil) wenv.now + STALE else wenv.staleUntil },
    wkeepJudges, wkeepGhost,
  }
  action wpublish: bool = all {
    wallowed("publish"),
    msgs' = msgs.put(nmsg, { t: wenv.now, priv: shownNow, due: dueNow }), nmsg' = nmsg + 1,
    wenv' = wspend("publish"), judges' = judges, hubs' = hubs, wkeepGhost,
  }
  // The store's leader changes to a server whose clock leads by `l` seconds.
  action leaderChange(l: int): bool = all { wallowed("lead"), wenv' = { ...wspend("lead"), lead: l }, wkeepJudges, wkeepGhost }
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
    wenv' = { ...wenv, confirmed: true, confirmedAt: wenv.now, keyAt: if (wenv.keyMissing) storeNow else wenv.keyAt },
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
  // The searches' sign-in: a new connection of j at h on which j reads v at once.
  action connectRead(j: str, h: str, step: int, v: str): bool =
    val me = judges.get(j)
    all {
      wallowed("connect"), not(me.still), not(hubs.get(h).still), outcomes.contains(v),
      judges' = judges.set(j, { ...me, on: true, hub: h, end: wenv.now + LIFE + step + CLOSING, grace: -1, lk: v, rat: me.clock }),
      wenv' = wspend("connect"), hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }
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
  // The searches' message on a live connection: it is written, and j takes it and judges it at once.
  action publishJudged(j: str): bool =
    val me = judges.get(j)
    all {
      wallowed("publish"), not(me.still), connAlive(j), readingValid(j),
      msgs' = msgs.put(nmsg, { t: wenv.now, priv: shownNow, due: dueNow }), nmsg' = nmsg + 1,
      judges' = judges.set(j, { ...me, rcv: wenv.now }),
      oldJudged' = if (me.lk == "public") oldJudged.union(Set((j, nmsg))) else oldJudged,
      leaks' = if (me.lk == "public" and shownNow) leaks.union(Set((j, nmsg))) else leaks,
      wenv' = wspend("publish"), hubs' = hubs,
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
  // A hub server stands still, at any time, also again in the second after it resumed; a hang of budget "short" lasts
  // at most SHORT.
  action hubStillFor(h: str, k: str): bool = all {
    wallowed(k), not(hubs.get(h).still),
    hubs' = hubs.set(h, { still: true, from: wenv.now, max: if (k == "short") unseenLimit else hubHold, seen: false }),
    wenv' = wspend(k), judges' = judges, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  action hubStill(h: str): bool = hubStillFor(h, "still")
  // When it resumes, it passes on what it holds, both ways, for each connection that was alive when it stopped: also
  // the messages written while it stood still. In that second it still passes the writes of those connections before
  // its timers end the ones whose end has passed: the race that the design's 8 minutes cover.
  action hubResume(h: str): bool =
    val hb = hubs.get(h)
    all {
      hb.still,
      hubs' = hubs.set(h, { still: false, from: 0, max: HOLD, seen: false }),
      judges' = JUDGES.mapBy(j => val me = judges.get(j)
        if (aliveWhenStopped(j, h)) { ...me, rcv: wenv.now, grace: wenv.now } else me),
      wenv' = wenv, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }
  // Dispatch sees that server s, which hangs, is no longer `current`. During the switch the hang counts; at the third
  // the WAIT begins again now, and each seen hang still going on counts as one of the new count.
  action notice(s: str): bool =
    val counting = wenv.closed and not(shownNow)
    val sv = wenv.silent.union(Set(s))
    val again = counting and (if (FAULT == "servers-not-hangs") sv == SERVERS else wenv.hangs + 1 >= 3)
    val first = if (FAULT == "ongoing-not-counted") Set() else SERVERS.filter(x => hanging(x) and (seen(x) or x == s))
    all {
      wenv.rule, hanging(s), not(seen(s)), wenv.now >= hangFrom(s) + NOTE + 1,
      wenv' = { ...wenv, listSeen: wenv.listSeen or s == LIST,
        hangs: if (again) first.size() else if (counting) wenv.hangs + 1 else wenv.hangs,
        silent: if (FAULT != "servers-not-hangs") Set() else if (again) first else if (counting) sv else wenv.silent,
        restartAt: if (again) wenv.now else wenv.restartAt },
      hubs' = if (s == LIST) hubs else hubs.set(s, { ...hubs.get(s), seen: true }),
      judges' = judges, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }

  action wstep: bool = any {
    nondet d = Set(1, 10, STALE, UNKNOWN - 1, UNKNOWN, 2 * UNKNOWN, HOLD, LIFE).oneOf() wtick(d),
    wclose, wpublish, wconfirm, listWake,
    nondet k = Set("still", "short").oneOf() listStillFor(k),
    nondet s = SERVERS.oneOf() notice(s),
    nondet l = Set(MAXLEAD / 2, MAXLEAD).oneOf() leaderChange(l),
    nondet b = Set(false, true).oneOf() wrestore(b),
    nondet j = JUDGES.oneOf() any {
      nondet h = HUBS.oneOf() nondet st = Set(0, CLOCK).oneOf() connect(j, h, st),
      readList(j), deliver(j), standStill(j), comeBack(j),
      all { nmsg > 0, nondet u = 0.to(nmsg - 1).oneOf() judgeMsg(j, u) },
    },
    nondet h = HUBS.oneOf() any { nondet k = Set("still", "short").oneOf() hubStillFor(h, k), hubResume(h) },
  }

  // Timer edges: a server's hang end, the last stale second, each connection's last second, Dispatch's showing, and
  // the seconds in which Dispatch may see a hang it has not seen yet; with `full`, also the second after the stale
  // window, each connection's end, and each reading's last valid second for a running judge.
  def timerEdges(full: bool): Set[int] =
    val on = JUDGES.filter(j => judges.get(j).on)
    val unseen = if (wenv.rule) SERVERS.filter(s => hanging(s) and not(seen(s))) else Set()
    Set(
      if (wenv.listStill) wenv.listFrom + wenv.listMax else -1,
      wenv.staleUntil,
      if (dueNow == NOEDGE) -1 else dueNow,
    ).union(on.map(j => judges.get(j).end - 1))
      .union(if (full) Set(wenv.staleUntil + 1).union(on.map(j => judges.get(j).end))
        .union(JUDGES.filter(j => judges.get(j).lk != NOREAD and not(judges.get(j).still))
          .map(j => wenv.now + UNKNOWN - 1 - (judges.get(j).clock - judges.get(j).rat))) else Set())
      .union(HUBS.filter(h => hubs.get(h).still).map(h => hubs.get(h).from + hubs.get(h).max))
      .union(unseen.map(s => hangFrom(s) + NOTE + 1)).union(unseen.map(s => hangFrom(s) + unseenLimit))
      .map(t => t - wenv.now).filter(d => d > 0)
  def edges: Set[int] = timerEdges(true)
  // The step to the next such moment, never past one.
  def nextEdge(full: bool): Set[int] =
    val es = timerEdges(full)
    if (es == Set()) Set() else Set(es.fold(NOEDGE, (a, x) => if (x < a) x else a))
  // Time moves by one second or to the next such moment.
  action wstepEdges: bool = any {
    nondet d = Set(1).union(nextEdge(true)).oneOf() wtick(d),
    wpublish, listWake, listStill,
    nondet j = JUDGES.oneOf() any {
      nondet h = HUBS.oneOf() nondet st = Set(0, CLOCK).oneOf() connect(j, h, st),
      readList(j), deliver(j), standStill(j), comeBack(j),
      all { nmsg > 0, nondet u = 0.to(nmsg - 1).oneOf() judgeMsg(j, u) },
    },
    nondet h = HUBS.oneOf() any { hubStill(h), hubResume(h) },
  }
  // The search of the hang profiles, with time moving by one of `times`. One judge, r1, acts, on h1, and only h1 and
  // the list's leader hang: judges act neither on each other nor on the servers, the hubs are alike, and a hang of a
  // hub without r1's connection only adds to Dispatch's count. So does a hang of the leader after r1 has signed in, and
  // one of h1 that cannot hold r1's connection past its end. r1 stands still whenever time passes, so its reading
  // never ages, which covers each order of its stand-stills. It signs in only while the leader can show the old list,
  // on a hub whose clock stepped back by CLOCK, and reads the old list at once (a later end allows all that an earlier
  // one does, and a later reading needs a later sign-in). A message is written only while r1 can take it, and r1
  // judges it as soon as it reaches it: a later message is no less after the showing, and a later judgment changes
  // nothing. So each choice left out makes no leak and no later old judgment that these do not. The search ends at
  // r1's judgment: with one message, nothing after it changes what the search measures.
  def holdsR1(k: str): bool =
    val me = judges.get("r1")
    val longest = if (k == "short") unseenLimit else hubHold
    me.on and me.hub == "h1" and ((wenv.now < me.end and wenv.now + longest >= me.end) or wenv.now <= me.grace)
  action wstepHangsBy(times: Set[int]): bool = all {
    oldJudged == Set(),
    any {
      nondet d = times.oneOf() wtickBy(d, true),
      wclose, listWake, hubResume("h1"),
      nondet k = Set("still", "short").oneOf() any {
        all { not(judges.get("r1").on), listStillFor(k) },
        all { holdsR1(k), hubStillFor("h1", k) },
      },
      nondet s = Set(LIST, "h1").oneOf() notice(s),
      connectRead("r1", "h1", CLOCK, "public"),
      publishJudged("r1"),
      all { judges.get("r1").lk == "public", hubs.get("h1").still, aliveWhenStopped("r1", "h1"), wpublish },
      all { nmsg > 0, judgeMsg("r1", nmsg - 1) },
    },
  }
  // For the simulator: by one second or to the next timer's edge, as wstepEdges.
  action wstepHangs: bool = wstepHangsBy(Set(1).union(nextEdge(true)))
  // For TLC: to any of those moments that time can reach (`wtickBy` stops it at each hang's end and at each second by
  // which Dispatch must have seen a hang), so that the search of every order of events on those moments ends.
  action wstepHangsTlc: bool = wstepHangsBy(timerEdges(false))
  pure val NOEDGE = 1000000

  // The decided rule: no message written after Dispatch shows the project as private reaches a connection without the
  // right to it.
  val WrittenSecrecy: bool = leaks == Set()
  // How long after the closing the latest message was written that a judge judged by the old list (-1: none).
  def oldLatest: int = oldJudged.fold(-1, (a, p) =>
    val t = msgs.get(p._2).t - wenv.closedAt
    if (wenv.closed and t > a) t else a)
  val oldLateSeen: bool = oldLatest >= LIFE
  val restoreSeen: bool = wenv.confirmed and oldJudged != Set()
  // Reach probes for the leader-at-closing orders: LAST for its one hang, LAST + HOLD for it then the hub.
  // Repeated leader hangs can exceed these probes; the maximum probes below cover every order.
  val OldBeforeLast: bool = oldLatest < LAST
  val OldNotAfterLast: bool = oldLatest <= LAST
  val OldBeforeTwo: bool = oldLatest < LAST + HOLD
  val OldNotAfterTwo: bool = oldLatest <= LAST + HOLD
  val OldBefore1700: bool = oldLatest < 1700
  // How long before Dispatch's count, as it stood at the write, would have shown the project as private the message was
  // written that a judge judged by the old list with the least such time (NOEDGE: none); 0 or less for a leak.
  def oldSlack: int = oldJudged.fold(NOEDGE, (a, p) => val m = msgs.get(p._2) if (m.due - m.t < a) m.due - m.t else a)
  // Maxima: the leader hangs first at the end of the closing's STALE and again at the end of each wake's STALE.
  // A judge signs in at the end of the last and judges a message written in its connection's last second.
  // Two hangs: 1,704 s; three: 2,204 s; two long and two unseen SHORT hangs: 1,768 s.
  // With "late-note", two seen and one unseen 62-s hang reach 1,786 s, leaving 14 s.
  pure val TWOLAST = LAST + LISTSTILL + 2 * STALE
  pure val THREELAST = TWOLAST + LISTSTILL + STALE
  pure val UNSEENLAST = TWOLAST + 2 * (SHORT + STALE)
  pure val LATESLACK = WAIT - (TWOLAST + SHORT + STALE)
  val OldBeforeTwoHangs: bool = oldLatest < TWOLAST
  val OldNotAfterTwoHangs: bool = oldLatest <= TWOLAST
  val OldBeforeThree: bool = oldLatest < THREELAST
  val OldNotAfterThree: bool = oldLatest <= THREELAST
  val OldBeforeUnseen: bool = oldLatest < UNSEENLAST
  val OldNotAfterUnseen: bool = oldLatest <= UNSEENLAST
  val SlackAboveLate: bool = oldSlack > LATESLACK
  val SlackNotBelowLate: bool = oldSlack >= LATESLACK
  // Every property and probe of the hang profiles, named so that TLC's modules compile them.
  val hangChecks: bool = WrittenSecrecy and OldBeforeTwoHangs and OldNotAfterTwoHangs and OldBeforeThree and
    OldNotAfterThree and OldBeforeUnseen and OldNotAfterUnseen and SlackAboveLate and SlackNotBelowLate and
    OldBeforeTwo and OldNotAfterTwo and OldBefore1700
}

module wayAWrittenSim {
  import wayAWritten.*
  action init = winitWith("written")
  action initWritten = winitWith("written")
  action initRestore = winitWith("restore")
  action initTwoStill = winitWith("twoStill")
  action step = wstep
}

// The edge-driven search of module wayAWritten: it starts at the closing with the list's leader standing still since
// then, and time moves by one second or to the next timer's edge. In "nearTwo" the leader may stand still again.
module wayAWrittenNear {
  import wayAWritten.*
  action init = winitWith("near")
  action initNear = winitWith("near")
  action initNearTwo = winitWith("nearTwo")
  action step = wstepEdges
}

// The hang profiles of module wayAWritten by wstepHangs: without Dispatch's count of hangs (the latest moment each
// reaches) and with it (any leak).
module wayAWrittenHangsSim {
  import wayAWritten.*
  action init = winitRule("threeHangs", true)
  action initTwo = winitRule("twoHangs", false)
  action initThree = winitRule("threeHangs", false)
  action initThree480 = winitRule("threeHangs480", false)
  action initRule = winitRule("threeHangs", true)
  action initRule480 = winitRule("threeHangs480", true)
  action initShort = winitRule("hangsShort", true)
  action step = wstepHangs
}

// The same for TLC, which starts from `init`, with wstepHangsTlc: one module for each.
module wayAWrittenTwoTlc {
  import wayAWritten.*
  action init = winitRule("twoHangs", false)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}

module wayAWrittenThreeTlc {
  import wayAWritten.*
  action init = winitRule("threeHangs", false)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}

module wayAWrittenThree480Tlc {
  import wayAWritten.*
  action init = winitRule("threeHangs480", false)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}

module wayAWrittenRuleTlc {
  import wayAWritten.*
  action init = winitRule("threeHangs", true)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}

module wayAWrittenRule480Tlc {
  import wayAWritten.*
  action init = winitRule("threeHangs480", true)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}

module wayAWrittenShortTlc {
  import wayAWritten.*
  action init = winitRule("hangsShort", true)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
