

















module wayAHours {
  const HOUR: int
  const ASK: int
  const SPARE: int
  const BACK: int
  const LIFE: int
  const TEN: int
  const LATE: int
  const ANSWER: int
  const BEHIND: int
  const AHEAD: int
  const OWN_BEHIND: int
  const OWN_AHEAD: int
  const AFTER: bool
  const ALL: bool

  type State = {
    lost: bool,
    newAge: int,
    gapAge: int,
    placeA: int, afterA: bool,
    placeB: int, afterB: bool,
    overB: bool,
    gone: bool,
    up: bool,
    readAge: int,
    owes: bool, reaches: bool,
  }
  var st: State

  pure val CLOCKS = Set(0 - OWN_BEHIND, OWN_AHEAD)
  pure val SERVERS = Set(0 - BEHIND, AHEAD)
  pure val WAITS = Set(0, ANSWER)


  pure val PLACE_OLD = ASK * HOUR + ANSWER + OWN_BEHIND + 1
  pure val GAP_OLD = SPARE * HOUR + ANSWER + OWN_BEHIND + 1
  pure val READ_OLD = HOUR + LATE + 1
  pure val NEW_OLD = LIFE * HOUR + 1

  pure val YOUNGEST = 0 - AHEAD
  pure val PLACE_AGES = if (ALL) YOUNGEST.to(PLACE_OLD) else Set(YOUNGEST, YOUNGEST + TEN, PLACE_OLD)
  pure val GAP_AGES = if (ALL) YOUNGEST.to(GAP_OLD) else Set(YOUNGEST, GAP_OLD)

  pure def older(age: int, ticks: int, cap: int): int = if (age + ticks < cap) age + ticks else cap


  pure def seen(age: int, clock: int, wait: int): int = age + clock - (if (AFTER) 0 else wait)
  def spares(after: bool, clock: int, wait: int): bool = after and seen(st.gapAge, clock, wait) <= SPARE * HOUR
  def placeAsks(age: int, after: bool, clock: int, wait: int): bool =
    seen(age, clock, wait) > ASK * HOUR and not(spares(after, clock, wait))
  def asks(clock: int, wait: int): bool = or {
    not(st.gone) and placeAsks(st.placeA, st.afterA, clock, wait),
    placeAsks(st.placeB, st.afterB, clock, wait),
  }

  def beginsEarly: bool = not(st.gone) or not(st.overB)



  def silent: bool = and {
    st.gone, not(st.owes), CLOCKS.exists(clock => WAITS.exists(wait => not(asks(clock, wait)))),
  }

  action loses = {
    nondet ageA = PLACE_AGES.oneOf()
    nondet ageB = PLACE_AGES.oneOf()
    nondet gap = GAP_AGES.oneOf()
    all {
      not(st.lost),
      st' = { ...st, lost: true, newAge: BEHIND, gapAge: gap,
        placeA: ageA, afterA: ageA == PLACE_OLD or ageA >= gap + TEN,
        placeB: ageB, afterB: ageB == PLACE_OLD or ageB >= gap + TEN,
      },
    }
  }


  action passes = {
    nondet ticks = Set(1, HOUR, 10 * HOUR).oneOf()
    all {
      st.lost,
      st' = { ...st,
        newAge: older(st.newAge, ticks, NEW_OLD), gapAge: older(st.gapAge, ticks, GAP_OLD),
        placeA: if (st.gone) 0 else older(st.placeA, ticks, PLACE_OLD),
        placeB: older(st.placeB, ticks, PLACE_OLD), readAge: older(st.readAge, ticks, READ_OLD),
      },
    }
  }



  action readsTimes = {
    nondet clock = CLOCKS.oneOf()
    nondet wait = WAITS.oneOf()
    all {
      st.lost, not(st.owes),
      st' = { ...st, up: true, readAge: wait, owes: asks(clock, wait), reaches: asks(clock, wait) and beginsEarly },
    }
  }


  action writesB = {
    nondet clock = SERVERS.oneOf()
    all {
      st.up, not(st.owes), st.readAge <= HOUR + LATE,
      st' = { ...st, placeB: 0 - clock, afterB: false, overB: LIFE * HOUR + st.newAge + clock > BACK * HOUR },
    }
  }
  action stops = all {
    st.up, st' = { ...st, up: false, readAge: READ_OLD, owes: false, reaches: false },
  }


  action writesA = all {
    st.lost, not(st.gone), st.newAge + AHEAD > LIFE * HOUR,
    st' = { ...st, gone: true, placeA: 0, afterA: false },
  }

  action init = all {
    st' = {
      lost: false, newAge: 0, gapAge: 0, placeA: 0, afterA: false, placeB: 0, afterB: false, overB: false, gone: false,
      up: false, readAge: READ_OLD, owes: false, reaches: false,
    },
  }
  action step = all {
    not(silent),
    any { loses, passes, readsTimes, writesB, stops, writesA },
  }

  val NoSilentLoss = not(silent)

  val GapReachesBack = not(st.owes and not(st.reaches))
  val WellFormed = and {
    st.owes implies st.up, st.reaches implies st.owes, st.up or st.readAge == READ_OLD,
    st.gone implies st.newAge + AHEAD > LIFE * HOUR,
    st.newAge >= 0, st.newAge <= NEW_OLD, st.gapAge >= YOUNGEST, st.gapAge <= GAP_OLD,
    Set(st.placeA, st.placeB).forall(age => age >= YOUNGEST and age <= PLACE_OLD),
    st.readAge >= 0, st.readAge <= READ_OLD,
  }





  val NeverWroteSpared = not(and {
    not(st.gone), st.up, not(st.owes), st.newAge > ASK * HOUR + BEHIND, st.placeB <= BEHIND,
    st.placeA == PLACE_OLD, CLOCKS.forall(clock => spares(st.afterA, clock, 0)),
  })

  val NeverToldByOwnAge = not(st.gone and st.owes)
}




module hoursForm {
  import wayAHours(HOUR = 1, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 0, LATE = 0, ANSWER = 0, BEHIND = 0,
    AHEAD = 0, OWN_BEHIND = 0, OWN_AHEAD = 0, AFTER = false, ALL = true).*
}

module hoursSpare47 {
  import wayAHours(HOUR = 1, ASK = 24, SPARE = 47, BACK = 120, LIFE = 72, TEN = 0, LATE = 0, ANSWER = 0, BEHIND = 0,
    AHEAD = 0, OWN_BEHIND = 0, OWN_AHEAD = 0, AFTER = false, ALL = true).*
}

module hoursSpare48 {
  import wayAHours(HOUR = 1, ASK = 24, SPARE = 48, BACK = 120, LIFE = 72, TEN = 0, LATE = 0, ANSWER = 0, BEHIND = 0,
    AHEAD = 0, OWN_BEHIND = 0, OWN_AHEAD = 0, AFTER = false, ALL = true).*
}

module hoursBack119 {
  import wayAHours(HOUR = 1, ASK = 24, SPARE = 46, BACK = 119, LIFE = 72, TEN = 0, LATE = 0, ANSWER = 0, BEHIND = 0,
    AHEAD = 0, OWN_BEHIND = 0, OWN_AHEAD = 0, AFTER = false, ALL = true).*
}

module hoursBack118 {
  import wayAHours(HOUR = 1, ASK = 24, SPARE = 46, BACK = 118, LIFE = 72, TEN = 0, LATE = 0, ANSWER = 0, BEHIND = 0,
    AHEAD = 0, OWN_BEHIND = 0, OWN_AHEAD = 0, AFTER = false, ALL = true).*
}






module tensForm {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 1, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 1, OWN_AHEAD = 0, AFTER = false, ALL = false).*
}

module tensSpare47 {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 47, BACK = 120, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 1, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 1, OWN_AHEAD = 0, AFTER = false, ALL = false).*
}

module tensBack119 {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 119, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 1, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 1, OWN_AHEAD = 0, AFTER = false, ALL = false).*
}

module tensBehind20 {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 1, BEHIND = 2,
    AHEAD = 0, OWN_BEHIND = 2, OWN_AHEAD = 0, AFTER = false, ALL = false).*
}

module tensBehind30 {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 1, BEHIND = 3,
    AHEAD = 0, OWN_BEHIND = 3, OWN_AHEAD = 0, AFTER = false, ALL = false).*
}


module tensAhead10 {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 1, BEHIND = 1,
    AHEAD = 1, OWN_BEHIND = 1, OWN_AHEAD = 1, AFTER = false, ALL = false).*
}

module tensAhead20 {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 1, BEHIND = 1,
    AHEAD = 2, OWN_BEHIND = 1, OWN_AHEAD = 2, AFTER = false, ALL = false).*
}

module tensAnswer20 {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 2, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 1, OWN_AHEAD = 0, AFTER = false, ALL = false).*
}

module tensAnswer30 {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 3, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 1, OWN_AHEAD = 0, AFTER = false, ALL = false).*
}

module tensAnswer30After {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 1, ANSWER = 3, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 1, OWN_AHEAD = 0, AFTER = true, ALL = false).*
}


module tensLate20After {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 2, ANSWER = 3, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 1, OWN_AHEAD = 0, AFTER = true, ALL = false).*
}

module tensLate20Before {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 2, ANSWER = 2, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 1, OWN_AHEAD = 0, AFTER = false, ALL = false).*
}

module tensLate40After {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 46, BACK = 120, LIFE = 72, TEN = 1, LATE = 4, ANSWER = 3, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 1, OWN_AHEAD = 0, AFTER = true, ALL = false).*
}







module wide40Before {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 40, BACK = 120, LIFE = 72, TEN = 1, LATE = 12, ANSWER = 12, BEHIND = 0,
    AHEAD = 1, OWN_BEHIND = 6, OWN_AHEAD = 6, AFTER = false, ALL = false).*
}

module wide40BeforeBehind {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 40, BACK = 120, LIFE = 72, TEN = 1, LATE = 12, ANSWER = 12, BEHIND = 1,
    AHEAD = 0, OWN_BEHIND = 6, OWN_AHEAD = 6, AFTER = false, ALL = false).*
}

module wide40After {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 40, BACK = 120, LIFE = 72, TEN = 1, LATE = 12, ANSWER = 12, BEHIND = 0,
    AHEAD = 1, OWN_BEHIND = 6, OWN_AHEAD = 6, AFTER = true, ALL = false).*
}

module wide41Before {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 41, BACK = 120, LIFE = 72, TEN = 1, LATE = 12, ANSWER = 12, BEHIND = 0,
    AHEAD = 1, OWN_BEHIND = 6, OWN_AHEAD = 6, AFTER = false, ALL = false).*
}

module wide42After {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 42, BACK = 120, LIFE = 72, TEN = 1, LATE = 12, ANSWER = 12, BEHIND = 0,
    AHEAD = 1, OWN_BEHIND = 6, OWN_AHEAD = 6, AFTER = true, ALL = false).*
}

module wide43After {
  import wayAHours(HOUR = 6, ASK = 24, SPARE = 43, BACK = 120, LIFE = 72, TEN = 1, LATE = 12, ANSWER = 12, BEHIND = 0,
    AHEAD = 1, OWN_BEHIND = 6, OWN_AHEAD = 6, AFTER = true, ALL = false).*
}
