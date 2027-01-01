// -*- mode: Bluespec; -*-
// A sign-in after a loss of the log's start (profile "tinyLoss"): A at 2; the start, with s1's list and A, is lost; r1
// goes on past it; s1 signs in. The service finds no list, stores the list at 3, notes the gap up to 2 and names it on
// the page, which covers A (a sign-in that does not read the list breaks AtLeastOnce here).
module way_a_tiny_loss_test {
  import wayA.* from "./way_a"

  action pushOne = all { wire.exists(w => w.stage == "client"),
    nondet w = wire.filter(x => x.stage == "client").oneOf() push(w) }
  action storeOne = all { wire.exists(w => w.stage == "hub"),
    nondet w = wire.filter(x => x.stage == "hub").oneOf() storeApply(w, true, false, false) }
  // A gap that the read service has only noted: the loss of the log's start takes s1's list; A at 2 ends by age unread;
  // r1 goes on; s1's heartbeat finds no list, stores it at 3 and notes the gap up to 2; B at 4 is copied and stored
  // before the answer comes. The noted gap covers A.
  action gapNoted: bool = initProfile("tinyLoss").then(loseStart).then(publish("A")).then(tick(MAXAGE)).then(ageLog)
    .then(reconnect("r1")).then(readIds("r1")).then(handle("r1", "s1", false)).then(heartbeat("s1"))
    .then(publish("B")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushOne).then(storeOne)
  run signInAfterLossCaseTest =
    initProfile("tinyLoss").then(publish("A")).then(tick(MAXAGE)).then(loseStart).then(reconnect("r1"))
      .then(readIds("r1")).then(handle("r1", "s1", false)).then(handle("r1", "s2", false))
      .then(if (MODE == "batch") writeKeys("r1") else writePlace("r1")).then(signIn("s1"))
      .expect(AtLeastOnce and ServiceGapFirst and ghost.told.exists(g => g._1 == "s1" and g._3 == 2) and log.last == 3
        and bkt.pseq == 2)
  run gapNotedCaseTest = gapNoted.expect(GapEntryFirst and ServiceGapFirst and RecordKeepsGap
    and mbox.copies.size() == 1 and ghost.noted == Set(("s1", 2)) and ghost.told == Set())
  // Fault "noted-one-low": the noted gap reaches 1, not 2, so it does not cover A, and GapEntryFirst breaks.
  run gapNotedLowFaultTest = gapNoted.expect(GapEntryFirst)
  // Fault SV4 "gap-only-in-answer": the gap is noted but not kept in the record, so RecordKeepsGap breaks; a noted gap
  // that is not in the record cannot use the exception.
  run gapNotedOnlyInAnswerFaultTest = gapNoted.expect(RecordKeepsGap)
  // B before any noted gap: with no heartbeat, no list of s1 stands again after the loss (a rewrite needs a standing
  // list, and the profile has no follow), so fan-out knows no list of s1 and copies nothing for it.
  run noListNoCopyCaseTest = initProfile("tinyLoss").then(loseStart).then(publish("A")).then(tick(MAXAGE)).then(ageLog)
    .then(reconnect("r1")).then(readIds("r1")).then(handle("r1", "s1", false)).then(publish("B"))
    .then(handle("r1", "s1", false))
    .expect(nodes.get("r1").lst.get("s1") == NOLIST and wire == Set() and mbox.copies == Set() and GapEntryFirst)
}
