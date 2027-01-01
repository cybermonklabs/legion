// -*- mode: Bluespec; -*-
// The way back. X goes back:
// - The old side serves X under its own name alone, from right after the last message that X finished (fan-out's place
//   if nothing is unfinished), never before X's last sign-in over a handover. Where a handover stands over X, it begins
//   at the end's own place and serves only once the end stands. It serves only after the letter.
// - The count takes everything unread that the old side does not bring, over every mailbox that X reads, its own
//   included: all mail of others, and X's own below the old side's start. It is good only once fan-out has passed the
//   end: the read service answers "not known yet" before that, and the tool asks again for at most a minute, then
//   writes what it has. Without a good count the letter says "there may be unread mail of sessions that you replaced",
//   unless the tool can show from the log that X has none. Where the end covers a handover, the letter also names the
//   session that the mail went to and since when.
// - After X's end, a handover that leads to X ends the chain before it.
// Sessions A, B and X; one slice, whose copies may lag; the chain as it stands at each message's place; each mailbox is
// read, from one handled place, by the present session at its chain's end. Left out: rights, renewals, ageing, marks,
// a restore, a handover or sign-in between the tool's reading and the end, and the "only count" request before the
// start.
module wayAWayBack {
  import waFault.* from "./way_a_fault"

  // A log entry: a session's own list, a handover to `to`, an end by a move back, or a direct message to `sess`.
  type BEnt = { kind: str, sess: str, to: str }
  // The letter: given, a complete count (the messages), the names covered without a count or all of them ("there may
  // be"), and where the end covers a handover, the session that the mail went to and since when.
  type BWord = { given: bool, counted: Set[int], cover: Set[str], coverAll: bool, wentTo: str, since: int }
  type B = {
    log: int -> BEnt, last: int,
    fp: int, fanUp: bool,                   // fan-out's next place in the log; whether it keeps up
    box: str -> List[int], hd: str -> int,  // each mailbox's copies (the messages' places) and its handled place
    dlv: Set[(int, str)],                   // (message, agent) delivered, from a mailbox or by the old side
    mover: str,                             // "" until the tool reads for the move back
    reads: Set[str],                        // the mailboxes that the mover read at the tool's reading, its own included
    hpos: int,                              // the handover that stood over the mover at the reading (0: none)
    mayHave: bool,                          // the tool cannot show from the log that the mover has none
    ostart: int, op: int,                   // the old side's start (-1: it waits for the end) and its next place
    endAt: int,                             // the end's place (-1: owed)
    asks: int, word: BWord,
  }
  var wb: B

  pure val BS = Set("A", "B", "X")
  pure val NOWORD: BWord = { given: false, counted: Set(), cover: Set(), coverAll: false, wentTo: "", since: 0 }
  pure val MAXASKS = 6 // one minute of answers after 10 s each
  pure def bmax(a: int, b: int): int = if (a > b) a else b
  def bent(p: int): BEnt = wb.log.get(p)
  // n's entry that counts at place q: its newest list, handover or end below q (0: none).
  def entryAt(n: str, q: int): int =
    1.to(q - 1).fold(0, (a, p) => if (p > a and bent(p).sess == n and bent(p).kind != "msg") p else a)
  def kindOf(e: int): str = if (e == 0) "none" else bent(e).kind
  // Where an end by a move ends a chain, the copy goes into the mailbox of the session that the message names, for a
  // chain of every length. Faults: "link-before-dead" copies to the link before the dead one (rule 3's older reading);
  // "after-end-to-h" into the mailbox of the session that went back; "after-end-nobody" nowhere.
  def atEnd(start: str, cur: str, nxt: str): str =
    if (FAULT == "after-end-to-h") nxt else if (FAULT == "after-end-nobody") "" else if (FAULT == "link-before-dead") cur
    else start
  // The mailbox that a message of n at place q goes to (rule 7), "" for none (n is back on the old path: the
  // listener's). A handover leads on to its target's entry; a handover older than it, or an end by a move, ends the
  // chain before it (rule 3). With three sessions a third handover leads back to an older entry.
  def chainEnd(n: str, q: int): str =
    val e0 = entryAt(n, q)
    val t1 = if (kindOf(e0) == "hand") bent(e0).to else n
    val e1 = entryAt(t1, q)
    val t2 = if (kindOf(e1) == "hand") bent(e1).to else t1
    val e2 = entryAt(t2, q)
    if (kindOf(e0) == "mend") ""
    else if (kindOf(e0) != "hand") n
    else if (kindOf(e1) == "mend") atEnd(n, n, t1)
    else if (kindOf(e1) != "hand") t1
    else if (e1 < e0) n
    else if (kindOf(e2) == "mend") atEnd(n, t1, t2)
    else if (kindOf(e2) != "hand") t2
    else if (e2 < e1) (if (FAULT == "link-before-dead") t1 else n)
    else t2
  // The chain by its handovers alone, whatever the ends.
  def rawNext(n: str, q: int): str = if (kindOf(entryAt(n, q)) == "hand") bent(entryAt(n, q)).to else n
  def reachesTo(n: str, x: str, q: int): bool = n != x and (rawNext(n, q) == x or rawNext(rawNext(n, q), q) == x)
  def lastBefore(n: str, x: str, q: int): str =
    if (n != x and rawNext(n, q) == x) n else if (reachesTo(n, x, q)) rawNext(n, q) else ""
  // Who reads mailbox y now: the session at its chain's end while it is present on the new path; nobody where the chain
  // ends at a replaced session, or at the mover, whose last new-path connection ended before the tool's reading.
  def reader(y: str): str =
    val r = chainEnd(y, wb.last + 1)
    if (r == "" or r == wb.mover) "" else if (kindOf(entryAt(r, wb.last + 1)) != "list") "" else r
  def copyMsg(bx: str -> List[int], e: BEnt, p: int): str -> List[int] =
    if (e.kind == "msg" and chainEnd(e.sess, p) != "") bx.set(chainEnd(e.sess, p), bx.get(chainEnd(e.sess, p)).append(p))
    else bx
  def unreadIn(y: str): Set[int] = wb.box.get(y).indices().filter(i => i >= wb.hd.get(y)).map(i => wb.box.get(y)[i])
  def unreadOver(ys: Set[str]): Set[int] = ys.fold(Set(), (s, y) => s.union(unreadIn(y)))
  def holders(p: int): Set[str] = BS.filter(y => wb.box.get(y).indices().exists(i => wb.box.get(y)[i] == p))
  def lastFinished(x: str): int = if (wb.hd.get(x) == 0) 0 else wb.box.get(x)[wb.hd.get(x) - 1]
  // x's last sign-in over a handover, as the log shows it (0: none).
  def signinOver(x: str): int =
    1.to(wb.last).fold(0, (a, p) =>
      if (p > a and bent(p).sess == x and bent(p).kind == "list" and kindOf(entryAt(x, p)) == "hand") p else a)

  action binit: bool = wb' = {
    log: Map(1 -> { kind: "list", sess: "A", to: "" }, 2 -> { kind: "list", sess: "B", to: "" },
      3 -> { kind: "list", sess: "X", to: "" }),
    last: 3, fp: 4, fanUp: true, box: BS.mapBy(s => []), hd: BS.mapBy(s => 0), dlv: Set(), mover: "", reads: Set(),
    hpos: 0, mayHave: false, ostart: -1, op: -1, endAt: -1, asks: 0, word: NOWORD,
  }
  // An entry lands at the log's end; a fan-out that keeps up copies it at once.
  action bappend(e: BEnt): bool =
    val q = wb.last + 1
    val sync = wb.fanUp and wb.fp == q
    wb' = { ...wb, log: wb.log.put(q, e), last: q, fp: if (sync) q + 1 else wb.fp,
      box: if (sync) copyMsg(wb.box, e, q) else wb.box }
  action bfan1: bool = all { wb.fp <= wb.last, wb' = { ...wb, fp: wb.fp + 1, box: copyMsg(wb.box, bent(wb.fp), wb.fp) } }
  action bfanAll: bool = wb' = { ...wb, fp: wb.last + 1, fanUp: true,
    box: range(wb.fp, wb.last + 1).foldl(wb.box, (bx, p) => copyMsg(bx, bent(p), p)) }
  action bfanStop: bool = all { wb.fanUp, wb' = { ...wb, fanUp: false } }
  action bfanUp: bool = all { not(wb.fanUp), wb' = { ...wb, fanUp: true } }
  action bmsg(n: str): bool = bappend({ kind: "msg", sess: n, to: "" })
  // A handover of s to h (rule 2): over s's own list, to a session present on the new path; neither is the mover once
  // the tool has read.
  action bhand(s: str, h: str): bool = all {
    s != h, s != wb.mover, h != wb.mover,
    kindOf(entryAt(s, wb.last + 1)) == "list", kindOf(entryAt(h, wb.last + 1)) == "list",
    bappend({ kind: "hand", sess: s, to: h }),
  }
  // A sign-in of s over a handover (rule 5), or on the new path again after a move back.
  action bsignin(s: str): bool = all {
    s != wb.mover, kindOf(entryAt(s, wb.last + 1)) != "list", bappend({ kind: "list", sess: s, to: "" }),
  }
  // Another session goes back; its own move is not checked here.
  action bbackOther(s: str): bool = all {
    s != wb.mover, kindOf(entryAt(s, wb.last + 1)) == "list", bappend({ kind: "mend", sess: s, to: "" }),
  }
  // The present session at mailbox y's chain's end handles its next copy.
  action bread(y: str): bool = all {
    reader(y) != "", wb.hd.get(y) < wb.box.get(y).length(),
    wb' = { ...wb, hd: wb.hd.set(y, wb.hd.get(y) + 1),
      dlv: wb.dlv.union(Set((wb.box.get(y)[wb.hd.get(y)], reader(y)))) },
  }
  // The tool's reading for x's move back. Fault "old-from-receipt" begins at x's own last receipt, below its last
  // sign-in over a handover; fault "old-before-end" serves without waiting for the end where a handover stands; fault
  // "wait-if-leads" waits only where the handover leads somewhere now.
  action btoolRead(x: str): bool =
    val q = wb.last + 1
    val e = entryAt(x, q)
    val stands = kindOf(e) == "hand"
    val start0 = if (wb.hd.get(x) < wb.box.get(x).length()) lastFinished(x) + 1 else wb.fp
    val si = signinOver(x)
    val waits = stands and FAULT != "old-before-end" and (FAULT != "wait-if-leads" or chainEnd(x, q) != x)
    val st = if (waits) -1 else if (FAULT == "old-from-receipt") start0 else bmax(start0, si)
    all {
      wb.mover == "", kindOf(e) == "list" or stands,
      wb' = { ...wb, mover: x, reads: BS.filter(y => chainEnd(y, q) == x).union(Set(x)), hpos: if (stands) e else 0,
        mayHave: stands or si > 0 or 1.to(wb.last).exists(p => bent(p).kind == "hand" and bent(p).to == x),
        ostart: st, op: st },
    }
  // The read service writes the end at the tool's request; where the old side waits, it begins at the end's place.
  action bend: bool =
    val q = wb.last + 1
    val sync = wb.fanUp and wb.fp == q
    all {
      wb.mover != "", wb.endAt < 0,
      wb' = { ...wb, log: wb.log.put(q, { kind: "mend", sess: wb.mover, to: "" }), last: q,
        fp: if (sync) q + 1 else wb.fp, endAt: q,
        ostart: if (wb.ostart < 0) q else wb.ostart, op: if (wb.ostart < 0) q else wb.op },
    }
  // What the count takes: each copy unread in a mailbox that the mover read, of a message below the end, of another
  // session or the mover's own below the old side's start. Faults: "own-before-signin" takes the mover's own only below
  // its last sign-in over a handover; "count-own-name" takes the mover's own alone; "count-others-only" leaves the
  // mover's own out; "count-own-mailbox" looks for each session's mail in its own mailbox only; "count-direct-only"
  // leaves out the mailboxes that lead to the mover through an older link.
  def owedHere(p: int): bool = p < wb.endAt and (bent(p).sess != wb.mover or p < wb.ostart)
  def taken: Set[int] =
    if (FAULT == "own-before-signin")
      unreadOver(wb.reads).filter(p => p < wb.endAt and (bent(p).sess != wb.mover or p < signinOver(wb.mover)))
    else if (FAULT == "count-own-name") unreadOver(wb.reads).filter(p => owedHere(p) and bent(p).sess == wb.mover)
    else if (FAULT == "count-others-only") unreadOver(wb.reads).filter(p => owedHere(p) and bent(p).sess != wb.mover)
    else if (FAULT == "count-own-mailbox")
      wb.reads.fold(Set(), (s, y) => s.union(unreadIn(y).filter(p => owedHere(p) and bent(p).sess == y)))
    else if (FAULT == "count-direct-only")
      unreadOver(wb.reads.filter(y => y == wb.mover or rawNext(y, wb.endAt) == wb.mover)).filter(owedHere)
    else unreadOver(wb.reads).filter(owedHere)
  // The tool asks for the count. A good count needs the end and fan-out past it; else the read service answers "not
  // known yet" and the tool asks again, for at most a minute, and then writes what it has. Faults:
  // "count-before-passed" takes a count before fan-out passed the end as complete; "no-word" gives no letter at all;
  // "no-word-uncounted" none without a count; "uncounted-leads-only" names only the sessions that lead to the mover
  // now; "no-went-to" leaves out where the mail went.
  action bask(can: bool): bool =
    val q = wb.last + 1
    val complete = can and wb.endAt >= 0 and (wb.fp > wb.endAt or FAULT == "count-before-passed")
    val went = if (wb.hpos > 0 and FAULT != "no-went-to") bent(wb.hpos).to else ""
    val since = if (wb.hpos > 0 and FAULT != "no-went-to") wb.hpos else 0
    all {
      wb.mover != "", not(wb.word.given),
      if (not(complete) and can and wb.endAt >= 0 and wb.asks < MAXASKS) wb' = { ...wb, asks: wb.asks + 1 }
      else wb' = { ...wb, asks: wb.asks + 1, word:
        if (FAULT == "no-word") { ...NOWORD, given: true }
        else if (complete) { ...NOWORD, given: true, counted: taken, wentTo: went, since: since }
        else if (FAULT == "no-word-uncounted" or not(wb.mayHave)) { ...NOWORD, given: true }
        else if (FAULT == "uncounted-leads-only")
          { ...NOWORD, given: true, cover: BS.filter(y => reachesTo(y, wb.mover, q)), wentTo: went, since: since }
        else { ...NOWORD, given: true, coverAll: true, wentTo: went, since: since } },
    }
  // The old side delivers the log in order from its start, after the letter, under the mover's name alone; fault
  // "old-other-names" also serves the sessions whose mailboxes the mover read.
  def oldServes(p: int): bool =
    bent(p).kind == "msg" and (bent(p).sess == wb.mover or (FAULT == "old-other-names" and wb.reads.contains(bent(p).sess)))
  action bold: bool = all {
    wb.op >= 0, wb.op <= wb.last, wb.word.given,
    wb' = { ...wb, op: wb.op + 1, dlv: if (oldServes(wb.op)) wb.dlv.union(Set((wb.op, wb.mover))) else wb.dlv },
  }
  action boldAll: bool = all {
    wb.mover != "",
    wb' = if (wb.op < 0 or not(wb.word.given)) wb else { ...wb, op: wb.last + 1,
      dlv: wb.dlv.union(wb.op.to(wb.last).filter(p => oldServes(p)).map(p => (p, wb.mover))) },
  }

  // No message reaches two agents.
  val NoTwoAgents: bool = wb.dlv.forall(d => wb.dlv.forall(e => d._1 != e._1 or d._2 == e._2))
  // No silent loss on the way back: once the letter is out, the end stands and fan-out has passed it, each copy unread
  // in a mailbox that the mover read, of another session or its own below the old side's start, is counted in or
  // covered by the letter; where the end covers a handover, the letter names the session that the mail went to and
  // since when.
  def heard(p: int): bool = wb.word.coverAll or wb.word.counted.contains(p) or wb.word.cover.contains(bent(p).sess)
  val WordCovers: bool =
    not(wb.word.given and wb.endAt >= 0 and wb.fp > wb.endAt and wb.ostart >= 0) or and {
      unreadOver(wb.reads).filter(owedHere).forall(heard),
      wb.hpos == 0 or (wb.word.wentTo == bent(wb.hpos).to and wb.word.since == wb.hpos),
    }
  // Rule 3's older reading, kept as fault "link-before-dead": after the end, a message whose chain led to the mover lies
  // in the mailbox of the session whose handover leads to the mover.
  def afterEndChecked(p: int): bool =
    wb.endAt >= 0 and p > wb.endAt and p < wb.fp and bent(p).kind == "msg" and reachesTo(bent(p).sess, wb.mover, p)
  val AfterEndRule3: bool =
    1.to(wb.last).forall(p => not(afterEndChecked(p)) or holders(p) == Set(lastBefore(bent(p).sess, wb.mover, p)))
  // The rule: "a message whose chain reaches a session on the old path lies in the mailbox of the session that it
  // names, and nowhere else".
  val AfterEndOwn: bool = 1.to(wb.last).forall(p => not(afterEndChecked(p)) or holders(p) == Set(bent(p).sess))
  // A message after the end is not stranded once a session on its chain has signed in since: it reached one of them,
  // or lies unread in a mailbox that such a session reads.
  def chainSince(p: int): Set[str] =
    Set(bent(p).sess, rawNext(bent(p).sess, p), rawNext(rawNext(bent(p).sess, p), p)).exclude(Set(wb.mover))
  def backSince(s: str, p: int): bool =
    entryAt(s, wb.last + 1) > p and kindOf(entryAt(s, wb.last + 1)) == "list"
  def reachableAfterEnd(p: int): bool = or {
    not(chainSince(p).exists(s => backSince(s, p))),
    chainSince(p).exists(s => wb.dlv.contains((p, s))),
    holders(p).exists(y => unreadIn(y).contains(p) and chainSince(p).contains(reader(y)) and backSince(reader(y), p)),
  }
  val AfterEndReachable: bool = 1.to(wb.last).forall(p => not(afterEndChecked(p)) or reachableAfterEnd(p))
  val WayBackHolds: bool = NoTwoAgents and WordCovers and AfterEndOwn and AfterEndReachable
  // A handover written while its holder's list does not stand (dead end: the holder died in between), so that it can
  // lead to an entry older than itself. The model's other handover needs the holder's list.
  action bhandNoList(s: str, h: str): bool = all {
    s != h, s != wb.mover, h != wb.mover, kindOf(entryAt(s, wb.last + 1)) == "list",
    bappend({ kind: "hand", sess: s, to: h }),
  }
  // Observations for the search: a move back over a standing handover reached its letter, and a complete count with
  // mail in it.
  val handoverBackSeen: bool = wb.hpos > 0 and wb.endAt >= 0 and wb.word.given and wb.fp > wb.endAt
  val countedSeen: bool = wb.word.counted != Set() and wb.fp > wb.endAt
}

// The search of module wayAWayBack: any order of messages, handovers, sign-ins, other sessions' moves back, a lagging
// fan-out, reads and one move back with its count, up to 13 log entries.
module wayAWayBackSim {
  import wayAWayBack.*
  action init = binit
  action step = any {
    all { wb.last < 13, any {
      nondet n = BS.oneOf() bmsg(n),
      nondet s = BS.oneOf() nondet h = BS.oneOf() bhand(s, h),
      nondet s = BS.oneOf() bsignin(s),
      nondet s = BS.oneOf() bbackOther(s),
      bend,
    } },
    nondet x = BS.oneOf() btoolRead(x),
    bfan1, bfanStop, bfanUp,
    nondet y = BS.oneOf() bread(y),
    nondet c = Set(true, false).oneOf() bask(c),
    bold,
    wb' = wb,
  }
}
