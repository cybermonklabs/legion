// -*- mode: Bluespec; -*-
module way_a_refusal_3_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  // Fault 3: a refusal counted as done drops u6 for s1, and then for s2; the slice's place passes u6.
  run refusalDoneTest =
    agedOutU6.then(handle("r1", "s2", false)).then(pushAny).then(storeAny).then(wk("r1")).expect(AtLeastOnce)

  // F1: the stream is full when r1's copy of u3 for s1 arrives. Taken as refused for good, the copy is passed; once
  // room returns, s2's copy is stored and the slice's place passes u3, which s1 does not hold.
  run fullForGoodTest =
    initProfile("allMeet").then(publish("B")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s1", false)).then(pushAny).then(fill).then(storeAny).then(room)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny)
      .then(storeAny).then(wk("r1"))
      .expect(AtLeastOnce)

  // The hub's build answers an error for an index that cannot be loaded: r1's write of u4 waits, with its condition,
  // until the index is repaired, and is then stored after copy 1.
  run lostIndexCaseTest =
    indexLostU4.then(repair).then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .expect(allHold and copiesOf("s1").size() == 2 and ghost.alerts == 0)

  // Rights' case: s2's copies under two hashes, r1's late copy under the old one and r2's under the new one.
  run rightsCaseTest =
    initProfile("rights")
      .then(s2GetsU3).then(pushAny).then(pause("r1"))
      .then(close)
      .then(takeover("r2")).then(readList("r2", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(rehash("s2")).then(publish("B"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(storeAny)
      .then(pushAny).then(storeAny).then(check("r2", "s2"))
      .then(resend("r2", "s2")).then(pushAny).then(storeAny)
      .expect(rightsChangeSeen and allHold)
}
