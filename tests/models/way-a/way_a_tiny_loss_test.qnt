// -*- mode: Bluespec; -*-
// A sign-in after a loss of the log's start (profile "tinyLoss"): A at 2; the start, with s1's list and A, is lost; r1
// goes on past it; s1 signs in. The service finds no list, stores the list at 3, notes the gap up to 2 and names it on
// the page, which covers A (a sign-in that does not read the list breaks AtLeastOnce here).
module way_a_tiny_loss_test {
  import wayA.* from "./way_a"

  run signInAfterLossCaseTest =
    initProfile("tinyLoss").then(publish("A")).then(tick(MAXAGE)).then(loseStart).then(reconnect("r1"))
      .then(readIds("r1")).then(handle("r1", "s1", false)).then(handle("r1", "s2", false))
      .then(if (MODE == "batch") writeKeys("r1") else writePlace("r1")).then(signIn("s1"))
      .expect(AtLeastOnce and ServiceGapFirst and ghost.told.exists(g => g._1 == "s1" and g._3 == 2) and log.last == 3
        and bkt.pseq == 2)
}
