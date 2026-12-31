// -*- mode: Bluespec; -*-
// Module wayAStays: stays, refusals and gaps in their smallest form (a copy counts only if it was "made in the
// session's present stay"). Session S holds copies of an earlier stay up to K in its mailbox and has moved again: the
// present stay (stay 2) owes every message above its start place SP. Its writer reads the log from SP, keeps the
// messages to copy in memory, and writes each on the condition that the mailbox holds as many entries as it knows. A
// refused write reads the mailbox and takes the refusal floor from the present stay alone: its newest entry that gives
// one, a copy by its source or a gap by its last lost number. A gap with no number gives none, so the floor comes from
// the newest present-stay copy or numbered gap below it (none: no floor); an earlier stay's entry gives only the next
// write's condition. The subagent gap (direct mail before the session's first list) carries no number and sets no
// floor. Nothing at or below the floor is read or written. Within one stay, with copies alone, this is module
// wayABehind's refusal rule: the floor is the newest copy's place (wayABehind's `lastPlace`), every waiting copy at or
// below it is dropped, and the reader reads nothing at or below it; `singleStayCaseStaysTest` repeats wayABehind's
// `refusedEarlyCaseBehindTest` here. Other writers' entries land at any time, two at most: a former owner of the
// present stay writes its next copy in order, a gap with no number, or a gap that names the next message as its last
// lost number, or a gap comes whose header names no valid stay, which counts as an earlier stay's. As one of these two,
// the writer's own copy can be stored while its answer is lost. The subagent gap comes once. The writer may stop once;
// the next owner starts at the start place, knowing no entry and no floor. Not modelled: the row (the subagent
// gap gives it no number), ageing, topics. Faults: SF1 "floor-from-earlier-stay" takes the floor from an earlier stay's
// entry too; SF2 "subagent-gap-number" gives the subagent gap the number of the present stay's next owed message, which
// then sets a floor; SF3 "gap-loses-copy-floor" takes the floor from the mailbox's newest entry alone, so a gap with no
// number leaves none.
module wayAStays {
  import waFault.* from "./way_a_fault"

  pure val N = 5
  pure val K = 4
  pure val SP = 2
  // A mailbox entry: a copy of message `src`, a gap ("gap", its last lost number in `src`, 0: none) or the subagent
  // gap ("sub"), and the stay that wrote it, 0 where its header names no valid one.
  type MEnt = { kind: str, src: int, stay: int }
  // The writer: the last place it read, the messages to copy, the mailbox entries it knows, and the refusal floor.
  type Wr = { pos: int, buf: List[int], known: int, top: int }
  var mbox: List[MEnt]
  var wr: Wr
  var subbed: bool
  var lates: int
  var stops: int

  pure val FRESH: Wr = { pos: SP, buf: [], known: 0, top: 0 }
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def gives(e: MEnt): bool =
    e.kind == "copy" or (e.kind == "gap" and e.src > 0) or (e.kind == "sub" and FAULT == "subagent-gap-number")
  pure def floorOf(mb: List[MEnt]): int =
    mb.foldl(0, (f, e) =>
      if (gives(e) and (e.stay == 2 or FAULT == "floor-from-earlier-stay")) e.src
      else if (FAULT == "gap-loses-copy-floor") 0
      else f)
  pure def stayCopyPlaces(mb: List[MEnt]): Set[int] = mb.indices().filter(i => mb[i].kind == "copy" and mb[i].stay == 2)
  pure def stayCopies(mb: List[MEnt]): Set[int] = stayCopyPlaces(mb).map(i => mb[i].src)
  // The last lost number that the present stay's gaps tell of, 0: none.
  pure def gapTold(mb: List[MEnt]): int =
    mb.foldl(0, (f, e) => if (e.kind == "gap" and e.stay == 2) max2(f, e.src) else f)
  // A former owner of the present stay copies in order from the start place, and goes on behind its numbered gap.
  def nextOwn: int = max2(gapTold(mbox), stayCopies(mbox).fold(SP, (a, x) => max2(a, x))) + 1
  // The present stay's first owed message with no copy yet.
  def nextOwed: int = (SP + 1).to(N).filter(p => not(stayCopies(mbox).contains(p))).fold(N, (a, p) => if (p < a) p else a)

  action initWith(mb: List[MEnt]): bool = all { mbox' = mb, wr' = FRESH, subbed' = false, lates' = 0, stops' = 0 }
  action init = initWith(range(1, K + 1).foldl([], (l, p) => l.append({ kind: "copy", src: p, stay: 1 })))
  action read: bool =
    val p = wr.pos + 1
    all {
      wr.pos < N, wr' = { ...wr, pos: p, buf: if (p > wr.top) wr.buf.append(p) else wr.buf },
      mbox' = mbox, subbed' = subbed, lates' = lates, stops' = stops,
    }
  action writeCopy: bool =
    val p = wr.buf.head()
    val t = max2(wr.top, floorOf(mbox))
    all {
      wr.buf.length() > 0,
      if (mbox.length() == wr.known)
        all { mbox' = mbox.append({ kind: "copy", src: p, stay: 2 }), wr' = { ...wr, buf: wr.buf.tail(), known: wr.known + 1 } }
      else all { mbox' = mbox, wr' = { ...wr, known: mbox.length(), top: t, buf: wr.buf.select(x => x > t) } },
      subbed' = subbed, lates' = lates, stops' = stops,
    }
  action restart: bool = all { stops < 1, stops' = stops + 1, wr' = FRESH, mbox' = mbox, subbed' = subbed, lates' = lates }
  action lateCopy: bool = all {
    lates < 2, nextOwn <= N, mbox' = mbox.append({ kind: "copy", src: nextOwn, stay: 2 }), lates' = lates + 1,
    wr' = wr, subbed' = subbed, stops' = stops,
  }
  action lateGap: bool = all {
    lates < 2, mbox' = mbox.append({ kind: "gap", src: 0, stay: 2 }), lates' = lates + 1, wr' = wr, subbed' = subbed,
    stops' = stops,
  }
  action subGap: bool = all {
    not(subbed), subbed' = true,
    mbox' = mbox.append({ kind: "sub", src: if (FAULT == "subagent-gap-number") nextOwed else 0, stay: 2 }),
    wr' = wr, lates' = lates, stops' = stops,
  }
  action numberedGap(stay: int): bool = all {
    lates < 2, nextOwn <= N, mbox' = mbox.append({ kind: "gap", src: nextOwn, stay: stay }), lates' = lates + 1,
    wr' = wr, subbed' = subbed, stops' = stops,
  }
  // The writer's copy is stored, and the writer does not hear of it.
  action unheardCopy: bool = all {
    lates < 2, wr.buf.length() > 0, mbox.length() == wr.known,
    mbox' = mbox.append({ kind: "copy", src: wr.buf.head(), stay: 2 }), lates' = lates + 1, wr' = wr, subbed' = subbed,
    stops' = stops,
  }
  action step = any {
    read, writeCopy, restart, lateCopy, lateGap, subGap, numberedGap(2), numberedGap(0), unheardCopy,
  }

  // Each message that the present stay owes and that its writer has passed is copied in the present stay, waits in the
  // writer's memory, or is told of by a numbered gap of the present stay.
  val BehindNoLossInStay: bool = (SP + 1).to(N).forall(p =>
    p > wr.pos or wr.buf.indices().exists(i => wr.buf[i] == p) or stayCopies(mbox).contains(p) or p <= gapTold(mbox))
  // No message has two copies in the present stay.
  val NoRepeatInStay: bool = stayCopies(mbox).size() == stayCopyPlaces(mbox).size()
}
