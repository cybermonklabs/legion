// -*- mode: Bluespec; -*-
module way_a_privacy_5_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // W6: r1 judged u3 for s2 before the closing; its connection ends before the client sent the copy, and the client
  // sends it on the next connection after P counts as private.
  run clientResendTest =
    initProfile("lateCopy").then(s2GetsU3).then(close).then(waitOut).then(barrier("r1"))
      .then(if (FAULT == "client-resend") pushAny.then(storeAny) else noStep)
      .expect(LateCopySecrecy)

  // Fault W11, the wait of 1,100 s: the latest late copy is stored 5 s before the empty write, and its live push
  // reaches s2 after P counts as private.
  run livePushLateFindingTest =
    latestCopy.then(storeAny).then(tick(1))
      .then(if (FAULT == "wait-1100") barrier("r1").then(forwardAny).then(forwardAny).then(deliverAny) else noStep)
      .expect(LiveSecrecy)
  // The latest such delivery under fault W11: the live push held to the end of each hop reaches s2 5 s before the
  // landing's sum, 785 s + QUEUE after the empty write.
  run livePushLatestFindingTest =
    latestCopy.then(storeAny).then(tick(1))
      .then(if (FAULT == "wait-1100") barrier("r1").then(tick(HOLD - 1)).then(forwardAny).then(tick(HOLD))
        .then(forwardAny).then(tick(QUEUE)).then(deliverAny) else noStep)
      .expect(LiveSecrecy)
}
