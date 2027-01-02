// -*- mode: Bluespec; -*-
// Histories of module wayA for the real loop of a slice of fan-out. A fixed history counts its steps in `turn`, which
// is no variable of the model. Each step names its replica and its session in `r` and `s`, by which the test finds them.

// The slice passes s1's list and stores s1's row. One message comes, and its copy, its row and the slice's place are
// stored. s2 has no list.
module wayAOneCopy {
  import wayA.* from "../../../../../tests/models/way-a/way_a"

  var turn: int

  action init: bool = all { turn' = 0, initProfile("tiny") }

  def sent(r: str, s: str): Set[Write] = wire.filter(w => w.rep == r and w.sess == s)
  action step: bool = all {
    turn' = turn + 1,
    any {
      all { turn == 0, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 1, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 2, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
      all { turn == 3, publish("B") },
      all { turn == 4, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 5, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 6, nondet r = Set("r1").oneOf() nondet w = sent(r, "s1").oneOf() push(w) },
      all { turn == 7, nondet r = Set("r1").oneOf() nondet w = sent(r, "s1").oneOf() storeApply(w, true, false, false) },
      all { turn == 8, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
      all { turn == 9, nondet r = Set("r1").oneOf() writeM(r) },
      all { turn == 10, nondet r = Set("r1").oneOf() writePlace(r) },
    },
  }
}

// Random orders of one owner's loop: two sessions, three messages, a change and a renewal of a list, and one answer of
// the mailboxes that is lost. Every choice comes from what is enabled, so a history ends only when nothing is left.
module wayALoopOrders {
  import wayA.* from "../../../../../tests/models/way-a/way_a"

  pure val COUNTS = Map("publish" -> 3, "follow" -> 1, "rewrite" -> 1, "lost" -> 1, "qstart" -> 1)

  action init: bool = initProfile("twoOwners")

  // No profile has these counts. "qstart", which no other step here reads, says that the first step gave them.
  action allow: bool = all {
    not(allowed("qstart")),
    env' = { ...env, budget: BUDGET_KEYS.mapBy(k => if (COUNTS.keys().contains(k)) COUNTS.get(k) else 0) },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }

  val me = nodes.get("r1")
  def waits(s: str): bool = me.pend.get(s).st != "idle"
  def unread(s: str): bool = me.sc.get(s) <= log.last
  def topicsOf(s: str): Set[str] = ent(listNum(s, log.last + 1)).topics
  val fanout = Set("r1")
  // The real writer asks the mailboxes once its answer is lost, and not while the write is under way.
  val answerless: Set[str] = SESSIONS.filter(s => waits(s) and not(wire.exists(w => w.sess == s)))
  // The real slice passes what needs no work as soon as it reads it, so the model takes those steps before a place.
  val caughtUp: bool = SESSIONS.forall(s => not(unread(s)) and not(waits(s))) and me.dirty == Set()
  action step: bool = any {
    allow,
    all {
      allowed("qstart"),
      any {
        nondet t = TOPICS.oneOf() publish(t),
        nondet s = SESSIONS.oneOf() rewrite(s),
        nondet s = SESSIONS.oneOf()
          nondet ts = Set(Set("A"), Set("B"), Set("A", "B")).exclude(Set(topicsOf(s))).oneOf() follow(s, ts),
        nondet r = fanout.oneOf() nondet s = SESSIONS.filter(s => unread(s) and not(waits(s))).oneOf() handle(r, s, false),
        nondet r = fanout.oneOf() nondet s = me.dirty.oneOf() writeRow(r, s),
        nondet r = fanout.oneOf() nondet s = answerless.oneOf() resolve(r, s),
        nondet w = wire.filter(w => w.stage == "client").oneOf() push(w),
        nondet w = wire.filter(w => w.stage == "hub").oneOf()
          nondet answered = Set(true, not(allowed("lost"))).oneOf() storeApply(w, answered, false, false),
        nondet r = fanout.oneOf() followTail(r),
        all { caughtUp, mPos(me) == mbox.last, nondet r = fanout.oneOf() writeM(r) },
        all { caughtUp, bkt.m == mbox.last, nondet r = fanout.oneOf() writePlace(r) },
      },
    },
  }
}

// A second replica takes the slice while a copy of the first one is under way and the first one's row for s2 is not
// stored. The copy lands late, and the second replica's copy of the same message is refused on it. The second replica
// stores both rows and its place, and then the first one's row is refused.
module wayALateCopy {
  import wayA.* from "../../../../../tests/models/way-a/way_a"

  var turn: int

  action init: bool = all { turn' = 0, initProfile("twoOwners") }

  def sent(r: str, s: str): Set[Write] = wire.filter(w => w.rep == r and w.sess == s)
  action step: bool = all {
    turn' = turn + 1,
    any {
      all { turn == 0, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 1, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 2, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 3, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 4, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
      all { turn == 5, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() writeRow(r, s) },
      all { turn == 6, nondet r = Set("r1").oneOf() writePlace(r) },
      all { turn == 7, publish("B") },
      all { turn == 8, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 9, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 10, nondet r = Set("r1").oneOf() nondet w = sent(r, "s1").oneOf() push(w) },
      all { turn == 11, nondet r = Set("r1").oneOf() nondet w = sent(r, "s2").oneOf() push(w) },
      all { turn == 12, nondet r = Set("r1").oneOf() nondet w = sent(r, "s2").oneOf() storeApply(w, true, false, false) },
      all { turn == 13, nondet r = Set("r1").oneOf() pause(r) },
      all { turn == 14, nondet r = Set("r2").oneOf() takeover(r) },
      all { turn == 15, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 16, nondet r = Set("r2").oneOf() nondet w = sent(r, "s1").oneOf() push(w) },
      all { turn == 17, nondet r = Set("r1").oneOf() nondet w = sent(r, "s1").oneOf() storeApply(w, true, false, false) },
      all { turn == 18, nondet r = Set("r2").oneOf() nondet w = sent(r, "s1").oneOf() storeApply(w, true, false, false) },
      all { turn == 19, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() check(r, s) },
      all { turn == 20, nondet r = Set("r2").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 21, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
      all { turn == 22, nondet r = Set("r2").oneOf() nondet s = Set("s2").oneOf() writeRow(r, s) },
      all { turn == 23, nondet r = Set("r2").oneOf() followTail(r) },
      all { turn == 24, nondet r = Set("r2").oneOf() writeM(r) },
      all { turn == 25, nondet r = Set("r2").oneOf() writePlace(r) },
      all { turn == 26, nondet r = Set("r1").oneOf() resume(r) },
      all { turn == 27, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() writeRow(r, s) },
    },
  }
}

// s1's row is gone when the second replica takes the slice. It tells s1 of the lost row before the next copy, and the
// row comes after both.
module wayALostRow {
  import wayA.* from "../../../../../tests/models/way-a/way_a"

  var turn: int

  action init: bool = all { turn' = 0, initProfile("tinyRow") }

  def sent(r: str, s: str): Set[Write] = wire.filter(w => w.rep == r and w.sess == s)
  action step: bool = all {
    turn' = turn + 1,
    any {
      all { turn == 0, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 1, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 2, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
      all { turn == 3, publish("B") },
      all { turn == 4, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 5, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 6, nondet r = Set("r1").oneOf() nondet w = sent(r, "s1").oneOf() push(w) },
      all { turn == 7, nondet r = Set("r1").oneOf() nondet w = sent(r, "s1").oneOf() storeApply(w, true, false, false) },
      all { turn == 8, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
      all { turn == 9, nondet r = Set("r1").oneOf() writeM(r) },
      all { turn == 10, nondet r = Set("r1").oneOf() writePlace(r) },
      all { turn == 11, rowBack("s1", ZERO) },
      all { turn == 12, nondet r = Set("r2").oneOf() takeover(r) },
      all { turn == 13, publish("B") },
      all { turn == 14, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() missingRowGap(r, s) },
      all { turn == 15, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 16, nondet r = Set("r2").oneOf() nondet w = sent(r, "s1").oneOf() push(w) },
      all { turn == 17, nondet r = Set("r2").oneOf() nondet w = sent(r, "s1").oneOf() storeApply(w, true, false, false) },
      all { turn == 18, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
      all { turn == 19, nondet r = Set("r2").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 20, nondet r = Set("r2").oneOf() followTail(r) },
      all { turn == 21, nondet r = Set("r2").oneOf() writeM(r) },
      all { turn == 22, nondet r = Set("r2").oneOf() writePlace(r) },
    },
  }
}

// The slice stands still at its place for 72 hours, and s1's first list and the message behind it end by their age. The
// second replica tells s1 that its row is too old to know of each copy, and that the message ended. Then it copies the
// next message.
module wayAEndedMail {
  import wayA.* from "../../../../../tests/models/way-a/way_a"

  var turn: int

  action init: bool = all { turn' = 0, initProfile("tiny") }

  def sent(r: str, s: str): Set[Write] = wire.filter(w => w.rep == r and w.sess == s)
  action step: bool = all {
    turn' = turn + 1,
    any {
      all { turn == 0, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 1, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 2, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
      all { turn == 3, publish("B") },
      all { turn == 4, nondet r = Set("r1").oneOf() writePlace(r) },
      all { turn == 5, rewrite("s1") },
      all { turn == 6, tick(MAXAGE) },
      all { turn == 7, ageLog },
      all { turn == 8, ageLog },
      all { turn == 9, nondet r = Set("r2").oneOf() reconnectAt(r, 0) },
      all { turn == 10, nondet r = Set("r2").oneOf() readIds(r) },
      all { turn == 11, nondet r = Set("r2").oneOf() takeover(r) },
      all { turn == 12, publish("B") },
      all { turn == 13, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() missingRowGap(r, s) },
      all { turn == 14, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 15, nondet r = Set("r2").oneOf() nondet w = sent(r, "s1").oneOf() push(w) },
      all { turn == 16, nondet r = Set("r2").oneOf() nondet w = sent(r, "s1").oneOf() storeApply(w, true, false, false) },
      all { turn == 17, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 18, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
      all { turn == 19, nondet r = Set("r2").oneOf() nondet w = sent(r, "s1").oneOf() push(w) },
      all { turn == 20, nondet r = Set("r2").oneOf() nondet w = sent(r, "s1").oneOf() storeApply(w, true, false, false) },
      all { turn == 21, nondet r = Set("r2").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
      all { turn == 22, nondet r = Set("r2").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 23, nondet r = Set("r2").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 24, nondet r = Set("r2").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
      all { turn == 25, nondet r = Set("r2").oneOf() followTail(r) },
      all { turn == 26, nondet r = Set("r2").oneOf() writeM(r) },
      all { turn == 27, nondet r = Set("r2").oneOf() writePlace(r) },
    },
  }
}
