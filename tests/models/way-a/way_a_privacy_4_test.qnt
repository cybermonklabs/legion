// -*- mode: Bluespec; -*-
module way_a_privacy_4_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // W5: a stream without quorum takes r1's copy of u3 for s2; with no empty write at the end of the wait, P counts as
  // private while the copy waits, and the stream stores it after.
  run noBarrierTest =
    initProfile("noQuorum").then(s2GetsU3).then(pushAny).then(takeAny).then(close).then(waitOut)
      .then(if (FAULT == "no-barrier") barrier("r1").then(storeAny) else noStep)
      .expect(LateCopySecrecy)

  // V3, the stale read up to and including 20 s: the latest late copy is stored at c + 1100 s, and its latest live
  // push reaches the session in the same step as the empty write, with nothing to order them. (On the read service's
  // path the latest text arrives at c + 1100 s, long before the empty write.)
  run staleAtTwentyTest =
    (if (FAULT == "stale-inclusive") latestCopyAt(116).then(storeAny).then(pushHeldToTheEnd).then(barrier("r1"))
      .then(deliverAny) else latestCopy)
      .expect(LiveSecrecy)
  // The read service's latest late text reaches its session at c + 1095 s, long before the empty write.
  run latestTextCaseTest =
    latestText.then(deliverAny).then(tick(FULL_WAIT - STORE_WAIT + 1)).then(r1Again).then(barrier("r1"))
      .expect(allHold and priv.counted and env.now == priv.closedAt + FULL_WAIT)
}
