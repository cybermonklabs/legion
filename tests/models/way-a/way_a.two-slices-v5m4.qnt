










module wayATwoSlices {
  const N: int
  const ASK: int
  const SPARE: int
  const BACK: int
  const CAP: int
  const FAULT: str
  const DATES: bool
  const SLEEP: str

  pure val SIDES = Set("A", "B")
  pure val NUMBERS = 1.to(N)
  pure val ENDED = 6
  pure val NONE = -1


  type Place = { start: int, place: int, lost: Set[int], age: int, over: bool }

  type Owner = { up: bool, checked: bool, pos: int, lost: Set[int], recent: bool }
  type State = {
    ages: int -> int, last: int,
    freshFrom: int,
    young: bool,
    former: int,
    cut: int,
    places: str -> Place, owners: str -> Owner,
    hot: Set[str],
    had: int,
    target: int,
    owed: bool,
    open: bool,
    lostAge: int,
    owes: bool,
    reaches: bool,
    debt: bool,
    gapAge: int,
    late: bool,
    after: str -> bool,
    due: bool,
    chain: bool,
  }
  var st: State

  pure def smaller(a: int, b: int): int = if (a < b) a else b
  pure def bigger(a: int, b: int): int = if (a > b) a else b
  pure val DOWN: Owner = { up: false, checked: false, pos: 0, lost: Set(), recent: false }



  def firstLeft: int = 1 + NUMBERS.filter(n => n <= st.last and st.ages.get(n) == ENDED).size()


  def shows(ns: Set[int]): Set[int] = ns.filter(n => n >= firstLeft)
  def endsWrong(s: str): Set[int] = {
    val r = st.places.get(s)
    shows(r.lost.filter(n => n == r.start or n == r.place))
  }

  def sumOver(s: str): bool =
    firstLeft > st.places.get(s).start + (if (FAULT == "start-ends-sum") 0 else 1)
  def sumWrong(s: str): bool = not(sumOver(s)) and st.places.get(s).lost.exists(n => n > st.places.get(s).start)
  def memoryWrong(s: str): bool = shows(st.owners.get(s).lost) != Set()
  def differs(s: str): bool = endsWrong(s) != Set() or sumWrong(s) or memoryWrong(s)
  def formerAnswers: bool = st.young and st.former > 0

  def aboveStart(s: str): int = st.places.get(s).start + 1
  def freshAbove(s: str): bool = aboveStart(s) <= st.last and aboveStart(s) >= st.freshFrom
  def oldAbove(s: str): bool = aboveStart(s) <= st.last and aboveStart(s) < st.freshFrom



  def spared(p: str, hours: int): bool =
    st.gapAge != NONE and st.after.get(p) and 12 * st.gapAge + hours < SPARE
  def ageAsks(p: str, hours: int): bool =
    FAULT != "by-ended-mail" and (FAULT != "own-place" or p == "B") and
      12 * st.places.get(p).age + hours >= ASK and (st.late or not(spared(p, hours)))
  def endedAsks(hours: int): bool = firstLeft > aboveStart("B") and not(spared("B", hours))
  def asks(hours: int): bool = SIDES.exists(p => ageAsks(p, hours)) or endedAsks(hours)



  def inTime(hours: int): bool = {
    val byAge = SIDES.exists(p => ageAsks(p, hours)) and SIDES.exists(p => not(st.places.get(p).over))
    val byEnded = endedAsks(hours) and st.places.get("B").start < st.target
    not(DATES) or st.cut == 0 or byAge or byEnded
  }



  def begins(hours: int): bool =
    if (FAULT == "since-of-one-cause" and st.cut > 0 and endedAsks(hours)) st.places.get("B").start < st.target
    else inTime(hours)

  def sentEarly: bool = st.reaches or st.debt
  def debtStays: bool = not(Set("rewrite-drops-owed-gap", "later-gap-ends-debt").contains(FAULT))




  def answered(early: bool): State = {
    val late = FAULT == "since-of-one-cause" and not(early)
    if (early or late or FAULT == "later-gap-spares")
      { ...st, gapAge: 0, late: late, after: SIDES.mapBy(_ => true) }
    else st
  }





  def nothingOwed(s: str): bool =
    s == "A" or FAULT == "place-before-gaps" or (not(st.owes) and (st.debt or not(endedAsks(0))) and not(st.due))

  def mayWriteOn(s: str): bool =
    if (FAULT == "old-mail-only") not(oldAbove(s))
    else if (FAULT == "new-mail-spares-look") freshAbove(s)
    else if (FAULT == "young-look") true
    else st.owners.get(s).recent and (FAULT == "old-mail-free" or not(oldAbove(s)))

  def written(startAt: int, placeAt: int, ns: Set[int]): Place =
    { start: startAt, place: placeAt, lost: ns, age: 0, over: DATES and st.cut > 0 and 12 * st.lostAge > BACK }
  def gapAfterWrite(s: str): int = if (SIDES.exists(p => p != s and st.after.get(p))) st.gapAge else NONE



  action publish = all {
    st.last < N,
    st' = { ...st, last: st.last + 1, ages: st.ages.set(st.last + 1, 0) },
  }


  action loses(first: int, lostOne: int): bool = {
    val recorded = SIDES.exists(s => lostOne <= st.places.get(s).place)
    all {
      st.cut == 0, first >= firstLeft, first <= st.last,
      lostOne >= first, lostOne <= st.last, lostOne > st.had,
      st' = { ...st,
        cut: first, target: lostOne, former: st.last, last: first - 1, young: true,
        ages: NUMBERS.mapBy(n => if (n < first) st.ages.get(n) else ENDED), freshFrom: smaller(st.freshFrom, first),
        places: SIDES.mapBy(s => {
          val r = st.places.get(s)
          { ...r, lost: NUMBERS.filter(n => n >= first and n >= r.start and n <= r.place) }
        }),
        owners: SIDES.mapBy(s => {
          val o = st.owners.get(s)
          { ...o, lost: NUMBERS.filter(n => n >= first and n >= st.places.get(s).start and n <= o.pos) }
        }),
        had: 0, owed: recorded, open: not(recorded), lostAge: if (DATES) st.ages.get(lostOne) else 0,
      },
    }
  }

  action leadChanges = all { not(st.young), st' = { ...st, young: true, former: 0 } }




  action takes(s: str): bool = {
    val unchecked = FAULT == "takeover-writes-unchecked"
    val asked = s == "B" and asks(0)
    all {
      not(st.owners.get(s).up),
      unchecked or formerAnswers or endsWrong(s) == Set(),
      st' = { ...st,
        owners: st.owners.set(s, {
          up: true, checked: not(unchecked), pos: st.places.get(s).place, lost: Set(), recent: st.hot.contains(s),
        }),
        owes: st.owes or asked, reaches: st.reaches or (asked and begins(0)),
      },
    }
  }
  action checks(s: str): bool = all {
    st.owners.get(s).up, not(st.owners.get(s).checked), formerAnswers or endsWrong(s) == Set(),
    st' = { ...st, owners: st.owners.setBy(s, o => { ...o, checked: true }) },
  }

  action stops(s: str): bool = all {
    st.owners.get(s).up,
    st' = { ...st, owners: st.owners.set(s, DOWN),
      owes: st.owes and s == "A", reaches: st.reaches and s == "A", due: st.due and s == "A" },
  }

  action reads(s: str, stale: bool): bool = {
    val o = st.owners.get(s)
    val n = bigger(o.pos + 1, firstLeft)
    val copies = s == "B" and not(st.debt)
    val copied = stale and copies and n == st.target
    all {
      o.checked,
      if (stale) formerAnswers and n >= st.cut and n <= st.former else n <= st.last,
      st' = { ...st,
        owners: st.owners.set(s, { ...o, pos: n, lost: if (stale) o.lost.union(Set(n)) else o.lost }),
        had: if (copies and st.cut == 0) bigger(st.had, n) else st.had,
        owed: st.owed and not(copied), open: st.open and not(copied),
      },
    }
  }

  action settles(s: str): bool = {
    val o = st.owners.get(s)
    all {
      o.checked, not(st.young), nothingOwed(s), firstLeft <= o.pos + 1, not(differs(s)),
      st' = { ...st,
        places: st.places.set(s, written(o.pos, o.pos, Set())),
        owners: st.owners.set(s, { ...o, lost: Set(), recent: true }),
        hot: st.hot.union(Set(s)), after: st.after.set(s, false), gapAge: gapAfterWrite(s),
      },
    }
  }


  action moves(s: str): bool = {
    val o = st.owners.get(s)
    val r = st.places.get(s)
    val ns = r.lost.union(o.lost)
    val records = (s == "A" or st.debt) and st.open and ns.contains(st.target)
    all {
      o.checked, st.young, nothingOwed(s), mayWriteOn(s), formerAnswers or not(differs(s)),
      st' = { ...st,
        places: st.places.set(s, written(r.start, o.pos, ns)),
        hot: st.hot.union(Set(s)), after: st.after.set(s, false), gapAge: gapAfterWrite(s),
        owed: st.owed or records, open: st.open and not(records),
      },
    }
  }


  action rewrites(s: str): bool = {
    val r = st.places.get(s)
    val o = st.owners.get(s)
    all {
      Set("old-mail-only", "new-mail-spares-look", "takeover-writes-unchecked").contains(FAULT),
      o.up, nothingOwed(s), mayWriteOn(s),
      st' = { ...st,
        places: st.places.set(s, written(r.start, r.place, r.lost)),
        hot: st.hot.union(Set(s)), after: st.after.set(s, false), gapAge: gapAfterWrite(s),
        chain: st.chain or (s == "A" and not(o.checked)),
      },
    }
  }



  action readsTimes = {
    val asked = asks(0)
    all {
      st.owners.get("B").up, asked or st.due,
      st' = { ...st, owes: st.owes or asked, reaches: st.reaches or (asked and begins(0)), due: false },
    }
  }


  action tells = {
    val early = sentEarly
    all {
      st.owners.get("B").up, st.owes or st.debt, st.cut == 0 or not(early),
      st' = { ...answered(early), owes: false, reaches: false, debt: false,
        had: if (st.cut == 0) bigger(st.had, st.owners.get("B").pos) else st.had,
      },
    }
  }




  action refuses = all {
    st.owes,
    st' = { ...st, owes: false, reaches: false,
      debt: if (FAULT == "refused-gap-forgotten") st.debt or st.cut == 0 or st.places.get("B").start < st.target
        else sentEarly,
    },
  }

  action marksAgain = all {
    st.owners.get("B").up, st.debt, st' = { ...st, debt: FAULT != "rewrite-drops-owed-gap" },
  }



  action otherGap = all {
    st.owners.get("B").up,
    st' = if (FAULT == "later-gap-spares") answered(false)
      else if (FAULT == "later-gap-ends-debt") { ...st, debt: false } else st,
  }




  action windowsEnd = all {
    st.young or st.hot != Set() or st.freshFrom <= st.last or SIDES.exists(s => st.owners.get(s).recent),
    st' = { ...st, young: false, former: 0, hot: Set(), freshFrom: st.last + 1, open: false,
      owners: SIDES.mapBy(s => { ...st.owners.get(s), recent: false }) },
  }

  action halfDay(relay: bool): bool = {
    val awake = st.owners.get("B").up and SLEEP == "none"
    val asked = awake and asks(11)
    val nextGap = if (st.gapAge == NONE or 12 * (st.gapAge + 1) >= SPARE) NONE else st.gapAge + 1
    all {
      not(st.young), st.hot == Set(), st.freshFrom > st.last, SIDES.forall(s => not(st.owners.get(s).recent)),
      not(relay) or (st.chain and not(st.owners.get("A").up) and not(oldAbove("A"))),
      st' = { ...st,
        ages: NUMBERS.mapBy(n => if (n <= st.last) smaller(st.ages.get(n) + 1, ENDED) else ENDED),
        places: SIDES.mapBy(s => {
          val r = st.places.get(s)
          { ...r, age: if (relay and s == "A") 0 else smaller(r.age + 1, CAP) }
        }),
        gapAge: nextGap,
        after: SIDES.mapBy(s => nextGap != NONE and st.after.get(s) and not(relay and s == "A")),
        owes: st.owes or asked, reaches: st.reaches or (asked and begins(11)),
        due: SLEEP == "reads-first" and st.owners.get("B").up,
        lostAge: if (DATES and st.cut > 0) smaller(st.lostAge + 1, BACK / 12 + 1) else 0,
        chain: relay,
      },
    }
  }




  action init = all {
    st' = {
      ages: NUMBERS.mapBy(n => if (n == 1) 0 else ENDED), last: 1, freshFrom: 1, young: false, former: 0, cut: 0,
      places: SIDES.mapBy(_ => { start: 1, place: 1, lost: Set(), age: 0, over: false }),
      owners: SIDES.mapBy(_ => DOWN), hot: SIDES,
      had: 1, target: 0, owed: false, open: false, lostAge: 0,
      owes: false, reaches: false, debt: false, gapAge: NONE, late: false, after: SIDES.mapBy(_ => false),
      due: false, chain: false,
    },
  }
  action sliceStep = {
    nondet s = SIDES.oneOf()
    any {
      takes(s), checks(s), stops(s), reads(s, false), reads(s, true), settles(s), moves(s), rewrites(s),
    }
  }
  action loss = {
    nondet first = NUMBERS.oneOf()
    nondet lostOne = NUMBERS.oneOf()
    loses(first, lostOne)
  }
  action step = all {


    st.cut == 0 or ((st.owed or st.open) and not(st.debt and debtStays)),
    any {
      publish, loss, leadChanges, sliceStep, readsTimes, tells, refuses, marksAgain, otherGap, windowsEnd,
      halfDay(false), halfDay(true),
    },
  }






  val NoSilentLoss = not(and {
    st.owed, not(st.young), st.owners.get("B").up, not(st.owes and st.reaches), not(st.debt),
    not(asks(0) and inTime(0)), SIDES.forall(s => not(differs(s))),
  })


  val GapReachesBack = not(and { st.owed, not(st.young), st.owes, not(sentEarly) })

  val WellFormed = SIDES.forall(s => {
    val r = st.places.get(s)
    val o = st.owners.get(s)
    val placeFits = r.start >= 1 and r.start <= r.place and r.place <= N
    val lostFits = r.lost.forall(n => n >= r.start and n <= r.place)
    val ownerFits = if (o.up) o.pos >= r.place and o.pos <= N else o == DOWN
    placeFits and lostFits and ownerFits and (st.owes implies st.owners.get("B").up)
  })




  val NeverOwedAfterThreeDays = not(and {
    st.owed, st.owes, st.places.get("A").age >= ENDED, st.places.get("B").place >= st.target,
  })
  val NeverCompared = not(and { st.owed, not(st.young), st.owners.get("A").up, differs("A") })

  val NeverPlacedOverDebt = not(st.debt and st.cut == 0 and st.places.get("B").place > st.had)
}

module twoForm3 {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "none", DATES = false,
    SLEEP = "none").*
}
module twoForm4 {
  import wayATwoSlices(N = 4, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "none", DATES = false,
    SLEEP = "none").*
}
module twoSpare47 {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 47, BACK = 120, CAP = 2, FAULT = "none", DATES = false,
    SLEEP = "none").*
}
module twoSpare69 {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 69, BACK = 120, CAP = 2, FAULT = "none", DATES = false,
    SLEEP = "none").*
}
module twoAsk71 {
  import wayATwoSlices(N = 3, ASK = 71, SPARE = 71, BACK = 120, CAP = 6, FAULT = "none", DATES = false,
    SLEEP = "none").*
}
module twoOwnPlace {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "own-place", DATES = false,
    SLEEP = "none").*
}
module twoByEndedMail {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "by-ended-mail", DATES = false,
    SLEEP = "none").*
}
module twoStartEndsSum {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "start-ends-sum", DATES = false,
    SLEEP = "none").*
}
module twoPlaceBeforeGaps {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "place-before-gaps", DATES = false,
    SLEEP = "none").*
}
module twoOldMailOnly {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "old-mail-only", DATES = false,
    SLEEP = "none").*
}
module twoNewMailSparesLook {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "new-mail-spares-look", DATES = false,
    SLEEP = "none").*
}
module twoTakeoverWritesUnchecked {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "takeover-writes-unchecked",
    DATES = false, SLEEP = "none").*
}
module twoOldMailFree {
  import wayATwoSlices(N = 4, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "old-mail-free", DATES = false,
    SLEEP = "none").*
}
module twoYoungLook {
  import wayATwoSlices(N = 4, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "young-look", DATES = false,
    SLEEP = "none").*
}
module twoSleep {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "none", DATES = false,
    SLEEP = "may-write").*
}
module twoSleepReadsFirst {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "none", DATES = false,
    SLEEP = "reads-first").*
}
module twoSince72 {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 72, CAP = 2, FAULT = "none", DATES = true, SLEEP = "none").*
}
module twoSince120 {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "none", DATES = true, SLEEP = "none").*
}
module twoReached {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 6, FAULT = "none", DATES = false,
    SLEEP = "none").*
}
module twoLaterGapSpares {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "later-gap-spares", DATES = false,
    SLEEP = "none").*
}
module twoRefusedGapForgotten {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "refused-gap-forgotten", DATES = false,
    SLEEP = "none").*
}
module twoRewriteDropsOwedGap {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "rewrite-drops-owed-gap",
    DATES = false, SLEEP = "none").*
}
module twoSinceOfOneCause {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "since-of-one-cause", DATES = false,
    SLEEP = "none").*
}
module twoLaterGapEndsDebt {
  import wayATwoSlices(N = 3, ASK = 24, SPARE = 46, BACK = 120, CAP = 2, FAULT = "later-gap-ends-debt", DATES = false,
    SLEEP = "none").*
}
