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
    all { log.last == 1, at("s1") == 1, handle("r1", "s1", false) },
    all { log.last == 1, at("s1") == 2, at("s2") == 1, handle("r1", "s2", false) },
    all { log.last == 1, at("s2") == 2, me.dirty.contains("s1"), writeRow("r1", "s1") },
    all { log.last == 1, at("s2") == 2, me.dirty == Set(), publish("B") },
    all { log.last == 2, at("s1") == 2, wire == Set(), handle("r1", "s1", false) },
    all { log.last == 2, wire != Set(), at("s2") == 2, handle("r1", "s2", false) },
    all { at("s2") == 3, wire != Set(), nondet w = wire.oneOf() any { push(w), storeApply(w, true, false, false) } },
    all { at("s2") == 3, mbox.last == 1, me.dirty.contains("s1"), writeRow("r1", "s1") },
    all { me.dirty == Set(), mbox.last == 1, bkt.m == 0, writeM("r1") },
    all { bkt.m == 1, writePlace("r1") },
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
    nondet t = TOPICS.oneOf() all { me.dirty == Set(), publish(t) },
    nondet s = SESSIONS.oneOf() any { handle("r1", s, false), resolve("r1", s), writeRow("r1", s) },
    all { wire != Set(), nondet w = wire.oneOf() any {
      push(w),
      nondet answered = Set(true, false).oneOf() storeApply(w, answered, false, false),
    } },
    all { caughtUp, bkt.m < mbox.last, writeM("r1") },
    all { caughtUp, bkt.m == mbox.last, writePlace("r1") },
  }
}
