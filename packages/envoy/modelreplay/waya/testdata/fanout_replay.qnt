// -*- mode: Bluespec; -*-
// Histories of module wayA for the real loop of a slice of fan-out.

// The smallest one: the slice passes s1's list and stores s1's row, one message comes, and its copy, its row and the
// slice's place are stored. s2 has no list.
module wayAOneCopy {
  import wayA.* from "../../../../../tests/models/way-a/way_a"

  action init: bool = initProfile("tiny")

  val me = nodes.get("r1")
  def at(s: str): int = me.sc.get(s)
  action step: bool = any {
    all { log.last == 1, at("s1") == 1, nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
    all { log.last == 1, at("s1") == 2, at("s2") == 1, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
    all { log.last == 1, at("s2") == 2, me.dirty.contains("s1"), nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
    all { log.last == 1, at("s2") == 2, me.dirty == Set(), publish("B") },
    all { log.last == 2, at("s1") == 2, wire == Set(), nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() handle(r, s, false) },
    all { log.last == 2, wire != Set(), at("s2") == 2, nondet r = Set("r1").oneOf() nondet s = Set("s2").oneOf() handle(r, s, false) },
    all { at("s2") == 3, wire != Set(), nondet w = wire.oneOf() any { push(w), storeApply(w, true, false, false) } },
    all { at("s2") == 3, mbox.last == 1, me.dirty.contains("s1"), nondet r = Set("r1").oneOf() nondet s = Set("s1").oneOf() writeRow(r, s) },
    all { me.dirty == Set(), mbox.last == 1, bkt.m == 0, nondet r = Set("r1").oneOf() writeM(r) },
    all { bkt.m == 1, nondet r = Set("r1").oneOf() writePlace(r) },
  }
}

// Random orders of one owner's loop: two sessions, three messages, and one answer of the mailboxes that is lost.
module wayALoopOrders {
  import wayA.* from "../../../../../tests/models/way-a/way_a"

  action init: bool = initProfile("twoOwners")

  val me = nodes.get("r1")
  def waits(s: str): bool = me.pend.get(s).st != "idle"
  // The real slice passes what needs no work as soon as it reads it, so the model takes those steps before a place.
  val caughtUp: bool = SESSIONS.forall(s => me.sc.get(s) > log.last and not(waits(s))) and me.dirty == Set()
  action step: bool = any {
    nondet t = TOPICS.oneOf() publish(t),
    nondet r = Set("r1").oneOf() nondet s = SESSIONS.oneOf() any {
      handle(r, s, false), writeRow(r, s),
      // The real writer asks the mailboxes once its answer is lost, and not while the write is under way.
      all { not(wire.exists(w => w.sess == s)), resolve(r, s) },
    },
    all { wire != Set(), nondet w = wire.oneOf() any {
      push(w),
      nondet answered = Set(true, false).oneOf() storeApply(w, answered, false, false),
    } },
    nondet r = Set("r1").oneOf() followTail(r),
    all { caughtUp, mPos(me) == mbox.last, nondet r = Set("r1").oneOf() writeM(r) },
    all { caughtUp, bkt.m == mbox.last, nondet r = Set("r1").oneOf() writePlace(r) },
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
