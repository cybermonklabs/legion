// -*- mode: Bluespec; -*-
// Scripted runs of the lost bucket with the read service's heartbeat (profile "tinyLost"): list at 1, A at 2, its
// repeat at 3; 72 hours; age removes 1 and A; the bucket comes back empty; r1 starts at a lost place; s1's heartbeat is
// answered. On the form the answer names a gap with a time, which covers A. Fault VB2 notes the bucket's identity first
// after s1's list, here after the loss: no gap, and A is lost. At a sign-in instead of the heartbeat the page names the
// same gap; fault SV5 hands it out before the comparison.
module way_a_tiny_lost_test {
  import wayA.* from "./way_a"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  action lostBucket: bool =
    initProfile("tinyLost").then(publish("A")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog).then(ageLog)
      .then(bucketLoss)
  action heard: bool =
    reconnect("r1").then(readIds("r1")).then(takeover("r1")).then(heartbeat("s1")).then(hbAnswer("s1"))
  // tinyLost-v140c's case: the bucket is lost before age removes A, so A ends while the bucket holds no place and
  // fan-out no longer knows it; r1 starts at a lost place and copies B before s1 hears of A (decision (a)); s1's
  // heartbeat then names a gap with a time, which covers A.
  action pushOne = all { wire.exists(w => w.stage == "client"), nondet w = wire.filter(x => x.stage == "client").oneOf() push(w) }
  action storeOne =
    all { wire.exists(w => w.stage == "hub"), nondet w = wire.filter(x => x.stage == "hub").oneOf() storeApply(w, true, false, false) }
  run bucketHeardCaseTest = lostBucket.then(heard).expect(AtLeastOnce and timeGapSeen and bkt.pseq == 2)
  run bidNotedLateFaultTest =
    lostBucket.then(if (FAULT == "bid-after-list") noteBid("s1").then(heard) else noStep).expect(AtLeastOnce)
  run signInCaseTest = lostBucket.then(signIn("s1"))
    .expect(AtLeastOnce and ServiceGapFirst and timeGapSeen and ghost.noted == Set(("s1", -1)))
  run pageBeforeBidFaultTest = lostBucket.then(signIn("s1")).expect(ServiceGapFirst)
  run bucketThenAgeCaseTest =
    initProfile("tinyLost").then(publish("A")).then(publish("B")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog)
      .then(bucketLoss).then(ageLog).then(reconnect("r1")).then(readIds("r1")).then(takeover("r1"))
      .then(handle("r1", "s1", false)).then(pushOne).then(storeOne)
      .then(all { GapEntryFirst, heartbeat("s1") }).then(hbAnswer("s1"))
      .expect(GapEntryFirst and ServiceGapFirst and RecordKeepsGap and AtLeastOnce and timeGapSeen
        and mbox.copies.size() == 1)
}
