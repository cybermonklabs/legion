// -*- mode: Bluespec; -*-
// Module wayABehind: a session that is behind and its mark, in their smallest form (the mark is written again to the
// session's last written copy; "The same comparison is made for each mark" and "A new session's mark says that it is
// new"). One session S is behind from the log's start: its mark, under a key of its own, holds the place from which its
// copies are owed and the list of topics that counted there. The old-log reader goes through the log in order and keeps
// its place, its list and the copies that it has read but not yet written in memory only. It writes each copy, then the
// session's row, as single writes. It may rewrite the mark, place and list together, to the row's message and the list
// in force there. A stop drops its memory; the next owner reads from the mark, applies each change of the list on the
// way, and adds no copy of a message that is not above the one in the row. The log removes its first entries by age at
// any time, and a server that lost its files can lead, which begins after the log's last number. At S's turn, a place
// below the log's first number gets S the gap entry, written like a copy, and the reader goes on at the first number,
// but only after a look at the slice's own place that came after its reading of the first number and showed no sign; a
// sign stops every write. S's mark says that S is new until its first copy is written; a new session hears of the gap
// only if its turn comes more than ten minutes after its first list was stored (by the log leader's clock). Once the
// reader has passed the log's end with every copy and row written, the session has caught up and its mark is deleted.
// Not modelled: the slice and its other sessions, the write of the mark when the session falls behind, passes and their
// window, two owners writing at once, the answers of the owner condition (the lower number, 10071), time but for "ten
// minutes after S's first list", and the renewal of S's list (its newest list is always in the log). Faults: MK1
// rewrites the mark to the reader's read place, MK2 lets the next owner start at the row's message with the mark's
// list, MK3 compares no mark with the first number, MK4 tells a new session of no gap, MK5 goes on at the first number
// with no look at the slice's place after its reading.
module wayABehind {
  import waFault.* from "./way_a_fault"

  pure val N = 5
  pure val L0 = Set("A")
  pure val STOPS = 2
  pure val AGES = 3
  // A log entry: a message of one topic ("msg"), or S's whole list of topics ("list").
  type LEnt = { kind: str, topics: Set[str] }
  // The session's row: its newest copy's number and that copy's place in the log (for a gap entry, the last number
  // that ended unread).
  type Row = { num: int, place: int }
  type Mark = { on: bool, place: int, list: Set[str] }
  // The reader's memory: whether it runs, the last place it read, the list in force there, the places read and not
  // yet copied, the number of the last copy that it knows, and the log's first number that it read below its place
  // and that waits for the look at the slice's place (0: none).
  // `top`: the place of the newest copy that a refusal showed it (0: none); the reader reads nothing at or below it.
  type Rd = { up: bool, pos: int, list: Set[str], buf: List[int], known: int, seen: int, top: int }

  var log: List[LEnt]
  // S's mailbox: the log place of each copy, in the order of their numbers; a gap entry stands as -g, where g is the
  // last number that ended unread.
  var mbox: List[int]
  var row: Row
  var mark: Mark
  var rd: Rd
  var stops: int
  // The log's first number at its leader.
  var first: int
  // S's mark says that S came as a new session, not behind by a move or a full store.
  var fresh: bool
  // More than ten minutes have passed since S's first list was stored. The model's only clock; HOUR, the place's
  // hourly rewrite, plays no part here.
  var waited: bool
  // A server that lost its files leads: the slice's own place lies below the first number and is young, so the look
  // at it shows the sign.
  var lost: bool
  // The sign stands: nothing more is written.
  var signed: bool
  // Ghost: the log's first number by age alone, and that number when the ten minutes passed (0: not yet).
  var aged: int
  var pre: int

  pure val ENTS: Set[LEnt] = Set(
    { kind: "msg", topics: Set("A") }, { kind: "msg", topics: Set("B") },
    { kind: "list", topics: Set("A", "B") }, { kind: "list", topics: Set("A") },
  )
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def pl(x: int): int = if (x < 0) 0 - x else x
  // S's list after the entries up to place p.
  pure def listAt(l: List[LEnt], p: int): Set[str] =
    range(0, p).foldl(L0, (acc, i) => if (l[i].kind == "list") l[i].topics else acc)
  // S is owed the message at place p if it follows its topic by the list in force there.
  pure def owed(l: List[LEnt], p: int): bool = l[p - 1].kind == "msg" and l[p - 1].topics.subseteq(listAt(l, p))
  pure def inList(xs: List[int], p: int): bool = xs.indices().exists(i => xs[i] == p)
  // A gap entry in xs tells that place p ended unread.
  pure def tells(xs: List[int], p: int): bool = xs.indices().exists(i => xs[i] < 0 and p <= 0 - xs[i])
  def copied(p: int): bool = inList(mbox, p)
  def lastPlace: int = if (mbox.length() == 0) 0 else pl(mbox[mbox.length() - 1])
  // Where the next owner starts reading after a stop.
  def startAt: int = if (FAULT == "start-at-row") row.place else mark.place

  action unchangedAll = all {
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, first' = first, fresh' = fresh,
    waited' = waited, lost' = lost, signed' = signed, aged' = aged, pre' = pre,
  }
  action keepWorld = all { log' = log, first' = first, fresh' = fresh, waited' = waited, lost' = lost, aged' = aged, pre' = pre }

  action initWith(l: List[LEnt], f: bool): bool = all {
    log' = l, mbox' = [], row' = { num: 0, place: 0 }, mark' = { on: true, place: 0, list: L0 },
    rd' = { up: true, pos: 0, list: L0, buf: [], known: 0, seen: 0, top: 0 }, stops' = 0, first' = 1, fresh' = f,
    waited' = false, lost' = false, signed' = false, aged' = 1, pre' = 0,
  }
  action init =
    nondet es = 1.to(N).setOfMaps(ENTS).oneOf()
    nondet f = Set(false, true).oneOf()
    initWith(range(1, N + 1).foldl([], (acc, i) => acc.append(es.get(i))), f)

  // The log removes its first entry by its age.
  action age: bool = all {
    aged <= AGES, aged' = aged + 1, first' = max2(first, aged + 1),
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, fresh' = fresh, waited' = waited,
    lost' = lost, signed' = signed, pre' = pre,
  }
  // A server that lost its files leads: it begins after the log's last number.
  action lose: bool = all {
    not(lost), first' = N + 1, lost' = true,
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, fresh' = fresh, waited' = waited,
    signed' = signed, aged' = aged, pre' = pre,
  }
  // More than ten minutes pass after S's first list was stored.
  action tenMinutes: bool = all {
    fresh, not(waited), waited' = true, pre' = aged,
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, first' = first, fresh' = fresh,
    lost' = lost, signed' = signed, aged' = aged,
  }

  // The reader goes on at the first number f that it read: S gets the gap entry, unless S is new and its turn comes
  // within the ten minutes (fault MK4: whenever S is new), or S's row has reached the last number that ended. Fault MK3
  // writes no gap entry.
  def isNew: bool = fresh and row.num == 0
  def onAt(f: int): Rd =
    val g = f - 1
    val tell = (not(isNew) or (waited and FAULT != "new-never-told")) and row.place < g and FAULT != "mark-not-compared"
    { ...rd, pos: g, list: listAt(log, g), buf: if (tell) rd.buf.append(0 - g) else rd.buf, seen: 0 }
  // The reader reads the next entry: a list changes its list; a message of a topic on it, above the row's message,
  // waits to be copied. An entry below the log's first number has ended: the reader notes the first number and waits
  // for the look at the slice's place (fault MK5 goes on at once).
  action read: bool =
    val p = rd.pos + 1
    val e = log[p - 1]
    val adds = e.kind == "msg" and e.topics.subseteq(rd.list) and p > row.place
      and (FAULT == "refusal-drops-first-only" or p > rd.top)
    all {
      rd.up, not(signed), rd.seen == 0, rd.pos < N,
      rd' =
        if (p < first) (if (FAULT == "gap-without-look") onAt(first) else { ...rd, seen: first })
        else { ...rd, pos: p, list: if (e.kind == "list") e.topics else rd.list, buf: if (adds) rd.buf.append(p) else rd.buf },
      mbox' = mbox, row' = row, mark' = mark, stops' = stops, signed' = signed, keepWorld,
    }
  // The look at the slice's own place, after the reading: a sign stops every write; else the reader goes on.
  action look: bool = all {
    rd.up, not(signed), rd.seen > 0,
    if (lost) all { signed' = true, rd' = rd } else all { signed' = false, rd' = onAt(rd.seen) },
    mbox' = mbox, row' = row, mark' = mark, stops' = stops, keepWorld,
  }
  // A copy or a gap entry, on the condition that the last copy is the one the reader knows. A refusal reads the copy
  // that stands there, and every waiting copy at or below it counts as there already (the design's skip: nothing that
  // is not above the newest copy is written); else the copy is sent again on it. Fault MK6 "refusal-drops-first-only"
  // drops only the first waiting copy, and the next one is written again.
  pure def notAbove(buf: List[int], top: int): List[int] = buf.select(x => pl(x) > top)
  action writeCopy: bool =
    val p = rd.buf.head()
    all {
      rd.up, not(signed), rd.buf.length() > 0,
      if (mbox.length() == rd.known) all { mbox' = mbox.append(p), rd' = { ...rd, buf: rd.buf.tail(), known: rd.known + 1 } }
      else all { mbox' = mbox, rd' = { ...rd, known: mbox.length(), top: max2(rd.top, lastPlace),
        buf: if (FAULT == "refusal-drops-first-only") (if (lastPlace >= pl(p)) rd.buf.tail() else rd.buf)
          else notAbove(rd.buf, lastPlace) } },
      row' = row, mark' = mark, stops' = stops, signed' = signed, keepWorld,
    }
  // The row, after its copy.
  action writeRow: bool = all {
    rd.up, not(signed), rd.known > row.num, rd.known <= mbox.length(),
    row' = { num: rd.known, place: pl(mbox[rd.known - 1]) },
    mbox' = mbox, mark' = mark, rd' = rd, stops' = stops, signed' = signed, keepWorld,
  }
  // The rewrite of the mark (at most once a minute; time is not modelled): place and list together, to the row's
  // message and the list in force there. Fault MK1 takes the reader's read place and list.
  action rewriteMark: bool =
    val nm = if (FAULT == "mark-to-read-place") { ...mark, place: rd.pos, list: rd.list }
      else { ...mark, place: row.place, list: listAt(log, row.place) }
    all {
      rd.up, not(signed), mark.on, nm != mark, mark' = nm,
      mbox' = mbox, row' = row, rd' = rd, stops' = stops, signed' = signed, keepWorld,
    }
  action stop: bool = all {
    rd.up, stops < STOPS, rd' = { ...rd, up: false }, stops' = stops + 1,
    mbox' = mbox, row' = row, mark' = mark, signed' = signed, keepWorld,
  }
  // The next owner reads the mark and the row, and goes on from the mark with its list.
  action start: bool = all {
    not(rd.up), mark.on, rd' = { up: true, pos: startAt, list: mark.list, buf: [], known: row.num, seen: 0, top: 0 },
    mbox' = mbox, row' = row, mark' = mark, stops' = stops, signed' = signed, keepWorld,
  }
  // Caught up: the reader has passed the log's end, and every copy and its row are written. The mark is deleted.
  action catchUp: bool = all {
    rd.up, not(signed), mark.on, rd.pos == N, rd.buf.length() == 0, row.num == mbox.length(),
    mark' = { ...mark, on: false },
    mbox' = mbox, row' = row, rd' = rd, stops' = stops, signed' = signed, keepWorld,
  }
  action idle: bool = all { not(mark.on) or signed, unchangedAll }
  action step = any { read, look, writeCopy, writeRow, rewriteMark, stop, start, catchUp, age, lose, tenMinutes, idle }

  // No owed message is left that no owner copies or tells any more: each one is copied, or told by a gap entry or by
  // the sign, or ended by age before a new session's ten minutes passed, or waits in the running reader's memory, or lies
  // above the place from which the running reader or the next owner goes on. (The names start with "Behind" so that
  // `--match=Behind$` picks the runs alone.)
  val BehindNoLoss: bool = 1.to(N).forall(p => not(owed(log, p)) or copied(p) or tells(mbox, p) or signed
    or (fresh and p < (if (waited) pre else aged)) or (
      if (not(mark.on)) false
      else if (rd.up) inList(rd.buf, p) or tells(rd.buf, p) or p > rd.pos
      else p > max2(startAt, row.place)))
  val BehindNoRepeat: bool = mbox.indices().forall(i => mbox.indices().forall(j => i == j or mbox[i] != mbox[j]))
  val BehindOrder: bool = mbox.indices().forall(i => mbox.indices().forall(j => i >= j or pl(mbox[i]) < pl(mbox[j])))
  // A new session hears of a gap before its first copy only once the ten minutes have passed.
  val BehindNoEarlyGap: bool = not(fresh) or waited or mbox.indices().forall(i =>
    mbox[i] >= 0 or mbox.indices().exists(j => j < i and mbox[j] >= 0))
  // A gap entry tells only numbers that ended by age, never what a server that lost its files no longer has.
  val BehindNoGapForLoss: bool = mbox.indices().forall(i => mbox[i] >= 0 or 0 - mbox[i] < aged)
  val behindChecks: bool = BehindNoLoss and BehindNoRepeat and BehindOrder and BehindNoEarlyGap and BehindNoGapForLoss

  // Observations: a stop after the mark moved; a stop between a copy and its row; a stop with a change of the list
  // between the mark's place and the row's message; a session that caught up after a stop; a gap entry; the sign.
  val movedStopSeen: bool = not(rd.up) and mark.place > 0
  val copyRowStopSeen: bool = not(rd.up) and mbox.length() > row.num
  val addedBetweenSeen: bool = not(rd.up) and range(mark.place, row.place).foldl(false, (acc, i) =>
    acc or (log[i].kind == "list" and log[i].topics != mark.list))
  val caughtUpSeen: bool = not(mark.on) and stops > 0
  val agedGapSeen: bool = mbox.indices().exists(i => mbox[i] < 0)
  val lostSignSeen: bool = signed
  val noMovedStop: bool = not(movedStopSeen)
  val noCopyRowStop: bool = not(copyRowStopSeen)
  val noAddedBetween: bool = not(addedBetweenSeen)
  val noCaughtUp: bool = not(caughtUpSeen)
  val noAgedGap: bool = not(agedGapSeen)
  val noLostSign: bool = not(lostSignSeen)
}
