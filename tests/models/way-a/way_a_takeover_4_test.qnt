// -*- mode: Bluespec; -*-
module way_a_takeover_4_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  // N2: r1 sends u3 for s2 while P is public and pauses; a hub server holds the copy. r2 takes over, passes s2's list
  // and writes s2's row, and its follower stops after 5 s; the copy lands 4 minutes later. P closes, r2 passes u3 for
  // s2, and no write covers the copy.
  run shortFollowTest =
    initProfile("takeoverClose").then(s2GetsU3).then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(writeRow("r2", "s2")).then(tick(STALL))
      .then(storeAny).then(close).then(readList("r2", false)).then(handle("r2", "s2", false)).then(tick(LIFE))
      .then(tick(LIFE)).then(reconnect("r2")).then(readIds("r2"))
      .expect(NumberCurrent)
  // Under the new identity r1 goes back to the restored keys and place, and copies u3 again.
  run quorumReturnCaseTest =
    quorumReturn
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(allHold and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1 and bkt.pseq == 3)
  // Fault T2: under the same identity r1 goes on from memory and writes its place past u3, whose copies are gone.
  run sameIdentityTest = quorumReturn.then(wk("r1")).expect(AtLeastOnce)
}
