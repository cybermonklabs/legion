// -*- mode: Bluespec; -*-

/// Who writes a merge-state record's read interest, and on whose clock a read is judged due.
///
/// One topic subscription (record "T", the topic record) reaches one canonical pull request
/// (record "C"), as every subscription does in production: the listener's Subscriptions marks each
/// topic TopicOnly, the scan writes the topic record and every canonical record whose topic folds to
/// it, and Dispatch's reader resolves the topic record into canonical records. Each process has its
/// own clock: real time `now`, plus a fixed offset per listener and for the reader. Time moves in
/// units of five seconds, Dispatch's pass interval.
///
/// Every writer of interest in the design `before` (cybermonklabs/legion pull request #14785 at
/// 986bf66a) is here: the scan's renewal (scanOne) and departure (departOne, its revision capture and
/// its guarded write), the head, close and base-push webhooks (setInterest, with the revision they
/// read before the sessions), and the reader's topic resolution (which copies the topic record's
/// deadline into the canonical record), together with the reader's grace (InterestSkew) and its
/// claim-time clamp (Record.Take).
///
/// The design `after` keeps interest as explicit state (subscribed or ended) that only the scan
/// writes, and only on change: the scan checks each listed record against the sessions it reads at
/// the write, as main's scanOne does. Webhooks and the reader owe reads and never write it. A webhook
/// that saw no session holds the read it owes until a scan writes the record again (HOLD). Each scan
/// ends with one heartbeat write; the reader treats the listeners as stopped when it has seen no
/// heartbeat revision change for STOP units of its own clock, and attributes a change it sees to its
/// previous look, the earliest moment the write can have happened. The model takes a scan's sessions
/// read and its record write as one step, as it does for main.
///
/// `g.mainUntil` is a ghost of main (15f332bf) on the same schedule with one clock: a 90-second lease
/// each scan renews, each webhook sets (or ends, when it saw no session), and topic resolution
/// copies. `callsWithinMainInterest` holds when each GitHub call the design makes is one main's
/// interest would also allow.
module interest_clocks {
  /// "before" (986bf66a) or "after" (the round-D design).
  const DESIGN: str
  /// The listener processes that scan.
  const LISTENERS: Set[int]
  /// The offsets a listener's clock and the reader's clock may have from real time, in units.
  const LOFFSETS: Set[int]
  const ROFFSETS: Set[int]
  /// after: a webhook that saw no session holds the read it owes until a scan writes the record.
  const HOLD: bool
  /// The premise that a scan finishes within SCAN_MAX units of its start.
  const SCAN_BOUNDED: bool
  const MAX_NOW: int
  const MAX_TOGGLES: int
  const MAX_WEBHOOKS: int
  const MAX_STOPS: int
  /// The longest step of time with nothing between (1 where the reader's looks matter).
  const MAX_JUMP: int
  /// The bound each design states on claims after its listeners' last completed scan, in units:
  /// before, the lease and its grace (11 minutes, docs/.../merge-state-reads.md at 986bf66a);
  /// after, STOP.
  const STOP_BOUND: int

  pure val SCAN = 6        // ScanInterval, 30 s
  pure val SCAN_MAX = 5    // the premise on a scan's duration, 25 s
  pure val CLAIM = 6       // ClaimWait, 30 s
  pure val LADDER = 6      // LadderWait, 30 s
  pure val ANSWER = 5      // a query's deadline inside its claim, 25 s
  pure val LIFE = 120      // before: InterestLife, 10 min
  pure val HALF = 60       // before: a scan renews once less than half is left
  pure val GRACE = 12      // before: InterestSkew, 1 min
  pure val STOP = 13       // after: the reader's stopped-listener bound N, 65 s (12 to 13 hold)
  pure val MAIN_LEASE = 18 // main: 3 * ScanInterval, 90 s
  pure val NONE = -1000
  /// before: a record with no deadline (InterestUntil 0), which keeps reads due.
  pure val UNSET = -2000

  type Entry = {
    kept: bool, rev: int, owed: bool, inflight: bool, fresh: bool,
    claimUntil: int, claimAt: int, ladder: int,
    until: int, interest: str, awaits: bool, obs: int, resolved: bool,
  }

  pure val noEntry: Entry = {
    kept: false, rev: 0, owed: false, inflight: false, fresh: false,
    claimUntil: NONE, claimAt: NONE, ladder: NONE,
    until: UNSET, interest: "", awaits: false, obs: 0, resolved: false,
  }

  type Scan = {
    phase: str, start: int, next: int, stopped: bool,
    snap: bool, epoch: int, listed: Set[str], listedUntil: str -> int,
    todo: Set[str], departed: Set[str], captured: str -> int, scanned: Set[str],
    // ghost: whether this scan read a session when it wrote (or checked) C, and in which epoch
    posEpoch: int, wroteC: bool,
  }

  pure val idleScan: Scan = {
    phase: "idle", start: NONE, next: 0, stopped: false,
    snap: false, epoch: 0, listed: Set(), listedUntil: Map(),
    todo: Set(), departed: Set(), captured: Map(), scanned: Set(),
    posEpoch: 0, wroteC: false,
  }

  type Reader = {
    lastRev: int, prevLook: int, changeAt: int,
    resolving: bool, captured: int, mainCaptured: int,
  }

  pure val noReader: Reader = {
    lastRev: NONE, prevLook: NONE, changeAt: NONE,
    resolving: false, captured: UNSET, mainCaptured: NONE,
  }

  type Webhook = { phase: str, kind: str, interested: bool, captured: int }

  pure val idleWebhook: Webhook = { phase: "idle", kind: "", interested: false, captured: 0 }

  type Env = {
    session: bool, epoch: int, toggles: int, webhooks: int, stops: int,
    loff: int -> int, roff: int,
  }

  /// endedBy: whether the latest scan check of each record found no session (a canonical record
  /// created after its topic's check takes the topic's answer); reachedC: whether a completed scan
  /// checked C with the current session.
  type Ghost = {
    endedBy: str -> bool, lastDone: int, reachedC: bool,
    mainUntil: str -> int,
    badDepart: bool, badStop: bool, badMain: bool,
    readSubscribed: bool, held: bool, stoppedRefused: bool,
  }

  var now: int
  var env: Env
  var rec: str -> Entry
  /// after: the heartbeat key's revision (0: no heartbeat yet)
  var hb: int
  var lst: int -> Scan
  var rd: Reader
  var wh: Webhook
  var g: Ghost

  // ----- the reader's judgment -----

  /// after: the reader reads the heartbeat revision at its clock t. A changed revision is attributed
  /// to the previous look; the first revision it ever reads proves nothing.
  pure def look(r: Reader, rev: int, t: int): Reader =
    if (r.lastRev == rev) { ...r, prevLook: t }
    else if (r.lastRev == NONE) { ...r, lastRev: rev, prevLook: t }
    else { ...r, lastRev: rev, changeAt: r.prevLook, prevLook: t }

  pure def live(r: Reader, t: int): bool = r.changeAt != NONE and t - r.changeAt < STOP

  /// The values time has made stale say nothing more, so the model forgets them (each comparison
  /// against them gives the same answer as against NONE): an attributed change STOP or more ago, and
  /// a captured lease of main already past.
  pure def expire(r: Reader, n: int, t: int): Reader = {
    ...r,
    changeAt: if (r.changeAt != NONE and t - r.changeAt >= STOP) NONE else r.changeAt,
    mainCaptured: if (r.mainCaptured <= n) NONE else r.mainCaptured,
  }

  /// before: Record.interestLive at 986bf66a, the stored deadline plus the reader's grace.
  pure def interestLive(until: int, t: int): bool = until == UNSET or t < until + GRACE

  pure def ready(x: Entry, t: int): bool =
    x.kept and x.owed and not(x.inflight) and t >= x.ladder and t >= x.claimUntil

  /// Record.Due for a canonical record at the reader's clock t, with the reader's looks r.
  pure def due(x: Entry, r: Reader, t: int): bool =
    ready(x, t) and (
      if (DESIGN == "before") interestLive(x.until, t)
      else x.interest == "subscribed" and not(x.awaits) and live(r, t)
    )

  /// The topic record is due for resolution under the same interest rule.
  pure def topicDue(x: Entry, r: Reader, t: int): bool =
    ready(x, t) and not(x.resolved) and (
      if (DESIGN == "before") interestLive(x.until, t)
      else x.interest == "subscribed" and live(r, t)
    )

  /// Only the design before compares bucket revisions; the design after never reads them, so the
  /// model does not count them there.
  pure def bump(x: Entry): int = if (DESIGN == "before") x.rev + 1 else x.rev

  pure def owe(x: Entry): Entry = { ...x, kept: true, owed: true, fresh: false }

  val allStopped = LISTENERS.forall(l => lst.get(l).stopped)

  /// The ghost record of one GitHub call (a merge-state claim of C or a resolution of T) at now.
  def called(x: str): Ghost = {
    ...g,
    badDepart: g.badDepart or g.endedBy.get(x),
    badStop: g.badStop or (g.lastDone != NONE and now >= g.lastDone + STOP_BOUND),
    badMain: g.badMain or now >= g.mainUntil.get(x),
    readSubscribed: g.readSubscribed or (x == "C" and env.session),
  }

  // ----- environment -----

  action join = all {
    not(env.session), env.toggles < MAX_TOGGLES,
    env' = { ...env, session: true, epoch: env.epoch + 1, toggles: env.toggles + 1 },
    g' = { ...g, endedBy: Map("T" -> false, "C" -> false) },
    now' = now, rec' = rec, hb' = hb, lst' = lst, rd' = rd, wh' = wh,
  }

  action leave = all {
    env.session, env.toggles < MAX_TOGGLES,
    env' = { ...env, session: false, toggles: env.toggles + 1 },
    g' = { ...g, reachedC: false },
    now' = now, rec' = rec, hb' = hb, lst' = lst, rd' = rd, wh' = wh,
  }

  /// A listener stops for good, abandoning a scan it is in.
  action stop(l: int): bool = all {
    not(lst.get(l).stopped), env.stops < MAX_STOPS,
    lst' = lst.set(l, { ...idleScan, stopped: true }),
    env' = { ...env, stops: env.stops + 1 },
    now' = now, rec' = rec, hb' = hb, rd' = rd, wh' = wh, g' = g,
  }

  /// Time passes d units with nothing between.
  action tickBy(d: int): bool = {
    val n = now + d
    all {
      d >= 1, n <= MAX_NOW,
      // The listener's ticker: a due scan starts before time passes it.
      LISTENERS.forall(l => lst.get(l).stopped or lst.get(l).phase == "scan" or lst.get(l).next >= n),
      SCAN_BOUNDED implies LISTENERS.forall(l =>
        lst.get(l).stopped or lst.get(l).phase != "scan" or n - lst.get(l).start <= SCAN_MAX),
      // A query answers or fails within its deadline.
      not(rec.get("C").inflight) or n - rec.get("C").claimAt <= ANSWER,
      now' = n,
      // after: the reader looks at the heartbeat on each pass.
      rd' = if (DESIGN == "after") expire(look(rd, hb, n + env.roff), n, n + env.roff) else expire(rd, n, n + env.roff),
      rec' = rec.keys().mapBy(x => {
        val r = rec.get(x)
        { ...r, ladder: if (r.ladder <= n + env.roff) NONE else r.ladder }
      }),
      g' = { ...g, mainUntil: g.mainUntil.keys().mapBy(x => if (g.mainUntil.get(x) <= n) NONE else g.mainUntil.get(x)) },
      env' = env, hb' = hb, lst' = lst, wh' = wh,
    }
  }

  action tick = {
    nondet d = 1.to(MAX_JUMP).oneOf()
    tickBy(d)
  }

  // ----- the listener's scan -----

  action scanStart(l: int): bool = {
    val s = lst.get(l)
    val listed = Set("T", "C").filter(x => rec.get(x).kept)
    val snap = env.session
    all {
      not(s.stopped), s.phase == "idle", s.next <= now,
      lst' = lst.set(l, { ...s,
        phase: "scan", start: now, snap: snap, epoch: env.epoch, listed: listed,
        listedUntil: rec.keys().mapBy(x => rec.get(x).until),
        todo: if (DESIGN == "before") (if (snap) Set("T").union(listed.intersect(Set("C"))) else Set())
              else (if (snap) listed.union(Set("T")) else listed),
        departed: Set(), captured: Map(),
        posEpoch: 0, wroteC: false,
      }),
      now' = now, env' = env, rec' = rec, hb' = hb, rd' = rd, wh' = wh, g' = g,
    }
  }

  /// before: the records the scan reached through the subscriptions it listed.
  pure def reached(s: Scan): Set[str] = if (s.snap) Set("T").union(s.listed.intersect(Set("C"))) else Set()

  /// before: Listener.scanOne at 986bf66a. It asks the sessions again; with none it returns.
  action scanOne(l: int, x: str): bool = {
    val s = lst.get(l)
    val r = rec.get(x)
    val lt = now + env.loff.get(l)
    val joined = r.obs != env.epoch
    val owes = not(r.kept) or joined or not(s.scanned.contains(x))
    val left = r.until - lt
    val renews = r.until == UNSET or left < HALF or left > LIFE + GRACE
    all {
      DESIGN == "before", not(s.stopped), s.phase == "scan", s.todo.contains(x),
      if (env.session) all {
        rec' = if (not(r.kept) and x == "C") rec
          else if (not(joined) and not(owes) and not(renews)) rec
          else rec.set(x, {
            ...(if (owes) owe(r) else r),
            kept: true, rev: bump(r), until: lt + LIFE, obs: env.epoch,
            resolved: if (owes) false else r.resolved,
          }),
        lst' = lst.set(l, { ...s, todo: s.todo.exclude(Set(x)), scanned: s.scanned.union(Set(x)),
          posEpoch: env.epoch, wroteC: s.wroteC or x == "C" }),
        g' = { ...g, mainUntil: g.mainUntil.set(x, now + MAIN_LEASE), endedBy: g.endedBy.set(x, false) },
      } else all {
        rec' = rec,
        lst' = lst.set(l, { ...s, todo: s.todo.exclude(Set(x)) }),
        g' = { ...g, endedBy: g.endedBy.set(x, true) },
      },
      now' = now, env' = env, hb' = hb, rd' = rd, wh' = wh,
    }
  }

  /// before: the departure loop's candidates: listed, unreached, with a live listed deadline.
  def departable(l: int, x: str): bool = {
    val s = lst.get(l)
    val lt = now + env.loff.get(l)
    s.listed.contains(x) and not(reached(s).contains(x)) and s.listedUntil.get(x) != UNSET
      and interestLive(s.listedUntil.get(x), lt)
  }

  /// before: departOne's revision capture and sessions lookup.
  action departCapture(l: int, x: str): bool = {
    val s = lst.get(l)
    val r = rec.get(x)
    all {
      DESIGN == "before", not(s.stopped), s.phase == "scan", s.todo == Set(),
      departable(l, x), not(s.departed.contains(x)), not(s.captured.keys().contains(x)),
      lst' = lst.set(l,
        if (not(r.kept)) { ...s, departed: s.departed.union(Set(x)) }
        else if (env.session) { ...s, departed: s.departed.union(Set(x)) }
        else { ...s, captured: s.captured.put(x, r.rev) }),
      g' = if (r.kept) { ...g, endedBy: g.endedBy.set(x, not(env.session)) } else g,
      now' = now, env' = env, rec' = rec, hb' = hb, rd' = rd, wh' = wh,
    }
  }

  /// before: departOne's write, only on the revision it captured and while the deadline is live.
  action departWrite(l: int, x: str): bool = {
    val s = lst.get(l)
    val r = rec.get(x)
    val lt = now + env.loff.get(l)
    all {
      DESIGN == "before", not(s.stopped), s.phase == "scan",
      s.captured.keys().contains(x), not(s.departed.contains(x)),
      rec' = if (r.kept and r.rev == s.captured.get(x) and r.until != UNSET and interestLive(r.until, lt))
          rec.set(x, { ...r, rev: bump(r), until: lt - GRACE })
        else rec,
      lst' = lst.set(l, { ...s, departed: s.departed.union(Set(x)) }),
      now' = now, env' = env, hb' = hb, rd' = rd, wh' = wh, g' = g,
    }
  }

  /// after: the scan checks one listed record (or the topic record of a subscription it listed)
  /// against the sessions it reads at the write, as main's scanOne does, and writes the interest
  /// only on change: subscribed with a session, ended without one. A topic record with no session
  /// is deleted.
  action scanWrite(l: int, x: str): bool = {
    val s = lst.get(l)
    val r = rec.get(x)
    val reach = env.session
    val want = if (reach) "subscribed" else "ended"
    val joined = reach and r.obs != env.epoch
    val owes = reach and (not(r.kept) or joined or not(s.scanned.contains(x)))
    val changed = r.interest != want or (reach and (r.awaits or owes))
    val checks = r.kept or x == "T"
    all {
      DESIGN == "after", not(s.stopped), s.phase == "scan", s.todo.contains(x),
      rec' =
        if (x == "T" and not(reach)) (if (r.kept) rec.set(x, noEntry) else rec)
        else if (not(r.kept) and x == "C") rec
        else if (not(changed)) rec
        else rec.set(x, {
          ...(if (owes) owe(r) else r),
          kept: true, interest: want,
          awaits: if (reach) false else r.awaits,
          obs: if (reach) env.epoch else r.obs,
          resolved: if (owes) false else r.resolved,
        }),
      lst' = lst.set(l, { ...s, todo: s.todo.exclude(Set(x)),
        scanned: if (reach) s.scanned.union(Set(x)) else s.scanned,
        posEpoch: if (x == "C" and reach and r.kept) env.epoch else s.posEpoch,
        wroteC: s.wroteC or (x == "C" and reach and r.kept) }),
      g' = if (not(checks)) g
        else { ...g,
          mainUntil: if (reach) g.mainUntil.set(x, now + MAIN_LEASE) else g.mainUntil,
          endedBy: g.endedBy.set(x, not(reach)),
        },
      now' = now, env' = env, hb' = hb, rd' = rd, wh' = wh,
    }
  }

  /// The scan ends: before prunes a topic record whose interest lapsed; after writes the heartbeat.
  action scanEnd(l: int): bool = {
    val s = lst.get(l)
    val lt = now + env.loff.get(l)
    val t = rec.get("T")
    all {
      not(s.stopped), s.phase == "scan", s.todo == Set(),
      DESIGN == "after" or Set("T", "C").forall(x =>
        not(departable(l, x)) or s.departed.contains(x)),
      rec' = if (DESIGN == "before" and t.kept and t.until != UNSET and not(interestLive(t.until, lt)))
          rec.set("T", noEntry) else rec,
      hb' = if (DESIGN == "after") hb + 1 else hb,
      lst' = lst.set(l, { ...idleScan, scanned: s.scanned, next: if (now < s.start + SCAN) s.start + SCAN else now }),
      g' = { ...g,
        lastDone: now,
        reachedC: g.reachedC or (env.session and s.posEpoch == env.epoch and s.wroteC),
      },
      now' = now, env' = env, rd' = rd, wh' = wh,
    }
  }

  // ----- webhooks (head push, close, base push), in listener 1 -----

  /// One webhook stands for the three kinds. A close writes interest and owes a read as a head push
  /// does, in both designs. A base push writes as a head push does on a record that exists and
  /// writes nothing otherwise, so a head push's traces include each of its traces.
  action whStart = {
    val c = rec.get("C")
    all {
      wh.phase == "idle", env.webhooks < MAX_WEBHOOKS,
      wh' = { phase: "read", kind: "head", interested: env.session, captured: if (c.kept) c.rev else 0 },
      env' = { ...env, webhooks: env.webhooks + 1 },
      now' = now, rec' = rec, hb' = hb, lst' = lst, rd' = rd, g' = g,
    }
  }

  action whWrite = {
    val c = rec.get("C")
    val lt = now + env.loff.get(1)
    val writes = c.kept or wh.interested
    val base = if (c.kept) c else noEntry
    all {
      wh.phase == "read",
      rec' = if (not(writes)) rec else rec.set("C", {
        ...owe(base),
        rev: bump(base),
        until: if (DESIGN != "before") base.until
          else if (wh.interested) (if (base.until == UNSET or base.until < lt + LIFE) lt + LIFE else base.until)
          else if (base.rev == wh.captured) lt - GRACE
          else base.until,
        awaits: base.awaits or (DESIGN == "after" and HOLD and not(wh.interested)),
      }),
      g' = if (not(writes)) g
        else { ...g, mainUntil: g.mainUntil.set("C", if (wh.interested) now + MAIN_LEASE else now),
                     endedBy: if (c.kept) g.endedBy else g.endedBy.set("C", g.endedBy.get("T")),
                     held: g.held or (DESIGN == "after" and HOLD and not(wh.interested) and base.interest == "subscribed") },
      wh' = idleWebhook,
      now' = now, env' = env, hb' = hb, lst' = lst, rd' = rd,
    }
  }

  // ----- Dispatch's reader -----

  action claim = {
    val t = now + env.roff
    val r1 = if (DESIGN == "after") look(rd, hb, t) else rd
    val c = rec.get("C")
    any {
      all {
        due(c, r1, t),
        rec' = rec.set("C", { ...c, rev: bump(c), inflight: true, fresh: true, claimUntil: t + CLAIM, claimAt: now,
          until: if (DESIGN == "before" and c.until > t + LIFE) t + LIFE else c.until }),
        rd' = r1,
        g' = called("C"),
        now' = now, env' = env, hb' = hb, lst' = lst, wh' = wh,
      },
      // ghost: the reader refuses an owed read of a subscribed record because it judges the
      // listeners stopped
      all {
        DESIGN == "after", allStopped, ready(c, t), c.interest == "subscribed", not(c.awaits),
        not(live(r1, t)), not(g.stoppedRefused),
        g' = { ...g, stoppedRefused: true },
        rd' = r1,
        now' = now, env' = env, rec' = rec, hb' = hb, lst' = lst, wh' = wh,
      },
    }
  }

  /// A claim that leaves the record as it was: it records the GitHub call a claim would start now.
  /// Claims and answers write no interest, no heartbeat and no ghost of main, so every moment a claim
  /// can start in a trace with claims is a moment a probe can start in a trace without them; an
  /// instance that takes probes for claims checks a superset of the calls.
  action claimProbe = {
    val t = now + env.roff
    val r1 = if (DESIGN == "after") look(rd, hb, t) else rd
    all {
      due(rec.get("C"), r1, t),
      rd' = r1, g' = called("C"),
      now' = now, env' = env, rec' = rec, hb' = hb, lst' = lst, wh' = wh,
    }
  }

  action answer(final: bool): bool = {
    val c = rec.get("C")
    val t = now + env.roff
    all {
      c.inflight,
      rec' = rec.set("C", { ...c, rev: bump(c), inflight: false, claimUntil: NONE, claimAt: NONE, fresh: false,
        owed: if (c.fresh and final) false else c.owed,
        ladder: if (c.fresh and not(final)) t + LADDER else if (c.fresh) NONE else c.ladder }),
      now' = now, env' = env, hb' = hb, lst' = lst, rd' = rd, wh' = wh, g' = g,
    }
  }

  /// The reader resolves the topic record (a GitHub catalog read). At 986bf66a it then rereads the
  /// topic record and carries the deadline it holds now (currentInterest); here that is one step.
  action resolveStart = {
    val t = now + env.roff
    val r1 = if (DESIGN == "after") look(rd, hb, t) else rd
    val tr = rec.get("T")
    all {
      not(rd.resolving), topicDue(tr, r1, t),
      rd' = { ...r1, resolving: true, captured: tr.until, mainCaptured: g.mainUntil.get("T") },
      g' = called("T"),
      now' = now, env' = env, rec' = rec, hb' = hb, lst' = lst, wh' = wh,
    }
  }

  /// The reader writes the canonical record the resolution named, and marks the topic resolved.
  action resolveWrite = {
    val c = rec.get("C")
    val base = if (c.kept) c else noEntry
    val tr = rec.get("T")
    all {
      rd.resolving,
      rec' = rec
        .set("C", { ...owe(base), rev: bump(base),
          until: if (DESIGN == "before") (if (base.until == UNSET or base.until < rd.captured) rd.captured else base.until)
                 else base.until })
        .set("T", if (tr.kept) { ...tr, rev: bump(tr), resolved: true } else tr),
      rd' = { ...rd, resolving: false, captured: UNSET, mainCaptured: NONE },
      g' = { ...g,
        mainUntil: g.mainUntil.set("C",
          if (g.mainUntil.get("C") < rd.mainCaptured) rd.mainCaptured else g.mainUntil.get("C")),
        endedBy: if (c.kept) g.endedBy else g.endedBy.set("C", g.endedBy.get("T")),
      },
      now' = now, env' = env, hb' = hb, lst' = lst, wh' = wh,
    }
  }

  // ----- the system -----

  pure val initGhost: Ghost = {
    endedBy: Map("T" -> false, "C" -> false), lastDone: NONE, reachedC: false,
    mainUntil: Map("T" -> NONE, "C" -> NONE),
    badDepart: false, badStop: false, badMain: false,
    readSubscribed: false, held: false, stoppedRefused: false,
  }

  /// The system at time 0 with the given clock offsets and first scan times.
  action initWith(loff: int -> int, roff: int, first: int -> int): bool = all {
    now' = 0,
    env' = { session: false, epoch: 0, toggles: 0, webhooks: 0, stops: 0, loff: loff, roff: roff },
    rec' = Map("T" -> noEntry, "C" -> noEntry),
    hb' = 0,
    lst' = LISTENERS.mapBy(l => { ...idleScan, next: first.get(l) }),
    rd' = if (DESIGN == "after") look(noReader, 0, roff) else noReader,
    wh' = idleWebhook,
    g' = initGhost,
  }

  action init = {
    nondet loff = LISTENERS.setOfMaps(LOFFSETS).oneOf()
    nondet roff = ROFFSETS.oneOf()
    nondet first = LISTENERS.setOfMaps(0.to(SCAN - 1)).oneOf()
    initWith(loff, roff, first)
  }

  action step = any {
    tick, join, leave, whStart, whWrite, claim, answer(true), answer(false), resolveStart, resolveWrite,
    nondet l = LISTENERS.oneOf()
    nondet x = Set("T", "C").oneOf()
    any { scanStart(l), scanEnd(l), stop(l), scanOne(l, x), departCapture(l, x), departWrite(l, x), scanWrite(l, x) },
  }

  // ----- properties -----

  /// D1, D2: once a scan's check of a record found no session, no GitHub call for that record starts
  /// until a session joins. A canonical record created after its topic record's check (by a webhook
  /// or a resolution) counts as checked with the topic's answer.
  val departureEndsReads = not(g.badDepart)

  /// D3: no GitHub call starts STOP_BOUND or more after the listeners' last completed scan.
  val claimsStopAfterTheListeners = not(g.badStop)

  /// D4: while a listener scans on time, a read owed on a record a completed scan checked with its
  /// current session (and no webhook holds) is due.
  val subscribedReadsStayDue = {
    val t = now + env.roff
    val c = rec.get("C")
    val r1 = if (DESIGN == "after") look(rd, hb, t) else rd
    val premise = LISTENERS.exists(l => not(lst.get(l).stopped)) and env.session and g.reachedC and ready(c, t) and not(c.awaits)
    premise implies due(c, r1, t)
  }

  /// Calls: each GitHub call starts while main's interest on the same schedule allows it.
  val callsWithinMainInterest = not(g.badMain)

  // ----- witnesses -----

  val readWhileSubscribed = g.readSubscribed
  val departureObserved = g.endedBy.get("C") and rec.get("C").kept and rec.get("C").interest == "ended"
  val heldWebhookRead = g.held
  val stoppedListenersRefused = g.stoppedRefused
}
