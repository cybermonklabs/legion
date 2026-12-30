// -*- mode: Bluespec; -*-
module way_a_privacy_3_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // Fault 10: with no wait, the empty write comes at the closing itself; r1's copy of u3 for s2, judged while P was
  // public and still on its way, is stored after it.
  run noWaitTest =
    initProfile("lateCopy").then(s2GetsU3).then(close)
      .then(if (FAULT == "no-wait") barrier("r1").then(pushAny).then(storeAny) else noStep)
      .expect(LateCopySecrecy)

  // W10: with a wait 5 s short of the landing's sum, the empty write comes while the latest live push of
  // the latest late copy still waits in the slow session's queue.
  run liveShortTest =
    latestCopy.then(storeAny).then(pushHeldToTheEnd)
      .then(if (FAULT == "live-short") barrier("r1").then(deliverAny) else noStep)
      .expect(LiveSecrecy)
  // The read service's latest late text reaches its session at c + 1095 s, long before the empty write.
  run latestTextCaseTest =
    latestText.then(deliverAny).then(tick(FULL_WAIT - STORE_WAIT + 1)).then(r1Again).then(barrier("r1"))
      .expect(allHold and priv.counted and env.now == priv.closedAt + FULL_WAIT)
}
