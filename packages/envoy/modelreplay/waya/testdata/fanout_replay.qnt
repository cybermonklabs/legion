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
