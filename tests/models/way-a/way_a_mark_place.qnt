













module wayAMarkPlace {



  pure val MARK_RULE = "as-stored"
  pure val MESSAGES = 6
  pure val STOPS = 2


  type LogEntry = { uid: int, due: bool }
  type Named = { seq: int, uid: int }
  type Mark = { on: bool, from: int }



  type Reader = {
    up: bool, next: int, behind: bool, back: int, skip: int, top: Named, read: int -> int, looked: bool, lower: bool,
  }

  var log: List[LogEntry]
  var copies: List[Named]
  var place: Named
  var mark: Mark
  var reader: Reader
  var sign: bool

  type Used = { uid: int, cuts: int, stops: int, byNumber: Set[int] }
  var used: Used

  pure def highest(cs: List[Named]): Named = cs.foldl({ seq: 0, uid: 0 }, (a, c) => if (c.seq >= a.seq) c else a)
  def other(n: Named): bool = n.seq > log.length() or log[n.seq - 1].uid != n.uid
  def counted: int = if (MARK_RULE != "as-stored" and mark.from > place.seq) place.seq + 1 else mark.from
  pure def noting(r: Reader, p: int, u: int): Reader =
    { ...r, looked: false, read: if (r.read.keys().contains(p)) r.read else r.read.put(p, u) }

  def hasCopy(u: int): bool = copies.indices().exists(i => copies[i].uid == u)
  def passes(p: int): Used =
    if (log[p - 1].due and p <= reader.skip and not(hasCopy(log[p - 1].uid)))
      { ...used, byNumber: used.byNumber.union(Set(log[p - 1].uid)) } else used


  action init: bool = all {
    log' = [{ uid: 1, due: false }, { uid: 2, due: false }], copies' = [], place' = { seq: 2, uid: 2 },
    mark' = { on: false, from: 0 },
    reader' = {
      up: true, next: 3, behind: false, back: 0, skip: 0, top: { seq: 0, uid: 0 }, read: Map(2 -> 2), looked: false,
      lower: false,
    },
    sign' = false, used' = { uid: 2, cuts: 0, stops: 0, byNumber: Set() },
  }

  action publish(due: bool): bool = all {
    used.uid < MESSAGES + 2, log' = log.append({ uid: used.uid + 1, due: due }), used' = { ...used, uid: used.uid + 1 },
    copies' = copies, place' = place, mark' = mark, reader' = reader, sign' = sign,
  }

  action reads(late: bool): bool =
    val p = reader.next
    val e = log[p - 1]
    val r = noting(reader, p, e.uid)
    val wants = e.due and p > reader.skip and not(reader.behind)
    all {
      reader.up, not(sign), p <= log.length(), wants or not(late),
      reader' = if (not(wants)) { ...r, next: p + 1 }
        else if (late) { ...r, next: p + 1, behind: true, back: p }
        else { ...r, next: p + 1, skip: p },
      copies' = if (wants and not(late)) copies.append({ seq: p, uid: e.uid }) else copies,
      mark' = if (wants and late) { on: true, from: p } else mark,
      log' = log, place' = place, sign' = sign, used' = passes(p),
    }

  action readsBack: bool =
    val p = reader.back
    val e = log[p - 1]
    val copied = e.due and p > reader.skip
    all {
      reader.up, not(sign), reader.behind, p < reader.next, p <= log.length(),
      reader' = { ...noting(reader, p, e.uid), back: p + 1, skip: if (copied) p else reader.skip },
      copies' = if (copied) copies.append({ seq: p, uid: e.uid }) else copies,
      log' = log, place' = place, mark' = mark, sign' = sign, used' = passes(p),
    }
  action marksAnew: bool = all {
    reader.up, not(sign), reader.behind, mark.from != reader.back,
    mark' = { on: true, from: reader.back }, reader' = { ...reader, lower: false },
    log' = log, copies' = copies, place' = place, sign' = sign, used' = used,
  }
  action caughtUp: bool = all {
    reader.up, not(sign), reader.behind, reader.back == reader.next,
    mark' = { on: false, from: 0 }, reader' = { ...reader, behind: false, lower: false },
    log' = log, copies' = copies, place' = place, sign' = sign, used' = used,
  }
  action looks: bool =
    val wrong = other(place) or (reader.top.seq > place.seq and other(reader.top))
      or reader.read.keys().exists(n => n > place.seq and other({ seq: n, uid: reader.read.get(n) }))
    all {
      reader.up, not(sign), not(reader.looked), sign' = wrong, reader' = { ...reader, looked: not(wrong) },
      log' = log, copies' = copies, place' = place, mark' = mark, used' = used,
    }
  action placed: bool =
    val p = reader.next - 1
    all {
      reader.up, not(sign), reader.looked, p > place.seq, MARK_RULE != "from-place-stored" or not(reader.lower),
      place' = { seq: p, uid: reader.read.get(p) }, reader' = { ...reader, looked: false },
      log' = log, copies' = copies, mark' = mark, sign' = sign, used' = used,
    }
  action stops: bool = all {
    reader.up, used.stops < STOPS, reader' = { ...reader, up: false }, used' = { ...used, stops: used.stops + 1 },
    log' = log, copies' = copies, place' = place, mark' = mark, sign' = sign,
  }

  action starts: bool =
    val top = highest(copies)
    all {
      not(reader.up), not(sign),
      reader' = {
        up: true, next: place.seq + 1, behind: mark.on, back: if (mark.on) counted else 0, skip: top.seq, top: top,
        read: Map(place.seq -> place.uid), looked: false, lower: mark.on and counted != mark.from,
      },
      sign' = (top.seq > 0 and other(top)),
      log' = log, copies' = copies, place' = place, mark' = mark, used' = used,
    }

  action cuts(k: int): bool = all {
    used.cuts == 0, k >= 2, k < log.length(), log' = log.slice(0, k), used' = { ...used, cuts: 1 },
    copies' = copies, place' = place, mark' = mark, reader' = reader, sign' = sign,
  }

  action step: bool = any {
    nondet due = Set(false, true).oneOf() publish(due),
    nondet late = Set(false, true).oneOf() reads(late),
    readsBack, marksAnew, caughtUp, looks, placed, stops, starts,
    nondet k = Set(2, 3, 4, 5).oneOf() cuts(k),
  }



  def owed(q: int): bool =
    if (reader.up) reader.behind and q >= reader.back else mark.on and q >= counted
  def silent(q: int): bool =
    log[q - 1].due and not(hasCopy(log[q - 1].uid)) and not(owed(q)) and not(sign) and not(other(place))
  val NoSilentLoss: bool = 1.to(place.seq).forall(q => q > log.length() or not(silent(q)))


  val NoMarkLoss: bool =
    1.to(place.seq).forall(q => q > log.length() or not(silent(q)) or used.byNumber.contains(log[q - 1].uid))
  val NoSecondCopy: bool =
    copies.indices().forall(i => copies.indices().forall(j => i == j or copies[i].uid != copies[j].uid))
  val SignOnlyAfterCut: bool = not(sign) or used.cuts > 0
  val markChecks: bool = NoMarkLoss and NoSecondCopy and SignOnlyAfterCut


  val markAbovePlaceSeen: bool = not(reader.up) and mark.on and mark.from > place.seq
  val markAfterCutSeen: bool = markAbovePlaceSeen and used.cuts > 0
  val copiedBelowMarkSeen: bool = reader.up and reader.lower and copies.length() > 0 and highest(copies).seq > place.seq
  val signSeen: bool = sign





  action diedAfterMark: bool =
    init.then(publish(false)).then(publish(true)).then(reads(false)).then(reads(true)).then(stops)
      .then(cuts(2)).then(publish(true)).then(publish(true)).then(starts)
  action mainReads: bool = reads(false).then(reads(false)).then(looks)

  run markLosesOne =
    diedAfterMark.then(mainReads).then(placed).then(readsBack).then(caughtUp)
      .expect(not(NoSilentLoss) and not(NoMarkLoss) and not(sign) and place.seq == 4 and copies == [{ seq: 4, uid: 6 }])

  run markFromPlaceGivesBoth =
    diedAfterMark.then(mainReads).then(readsBack).then(readsBack).then(caughtUp).then(looks).then(placed)
      .expect(markChecks and NoSilentLoss and not(sign) and place.seq == 4
        and copies == [{ seq: 3, uid: 5 }, { seq: 4, uid: 6 }])


  run markLowNotStoredLosesOne =
    diedAfterMark.then(mainReads).then(placed).then(stops).then(starts).then(readsBack).then(caughtUp)
      .expect(not(NoSilentLoss) and not(NoMarkLoss) and not(sign) and copies == [{ seq: 4, uid: 6 }])

  run markStoredFirst = diedAfterMark.then(mainReads).then(placed.fail())
  run markStoredGivesBoth =
    diedAfterMark.then(mainReads).then(marksAnew).then(placed).then(stops).then(starts).then(readsBack).then(readsBack)
      .then(caughtUp)
      .expect(markChecks and NoSilentLoss and not(sign) and copies == [{ seq: 3, uid: 5 }, { seq: 4, uid: 6 }])


  action diedAfterCopy: bool =
    init.then(publish(true)).then(publish(true)).then(reads(false)).then(reads(true)).then(stops)
  action untilCaughtUp: bool = if (reader.back < reader.next) readsBack else idle
  action idle: bool = all {
    log' = log, copies' = copies, place' = place, mark' = mark, reader' = reader, sign' = sign, used' = used,
  }
  run markNoSecondCopy =
    diedAfterCopy.then(starts).then(mainReads).then(untilCaughtUp).then(untilCaughtUp).then(caughtUp)
      .expect(markChecks and NoSilentLoss and not(sign) and copies == [{ seq: 3, uid: 3 }, { seq: 4, uid: 4 }])
  run markCopyShowsLoss =
    diedAfterCopy.then(cuts(2)).then(publish(true)).then(publish(true)).then(starts).expect(markChecks and sign)
}
