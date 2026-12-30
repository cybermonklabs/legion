// -*- mode: Bluespec; -*-
module way_a_privacy_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // W2: r1 judged u3 for s2 before the closing; just before its connection ends it sends the copy, and the hub server
  // stands still for 240 s. With a wait of the connection's life plus the stale leader's time, the empty write comes
  // first.
  run waitWithoutMarginTest =
    initProfile("lateCopy").then(s2GetsU3).then(close).then(tick(STALL)).then(tick(STALL)).then(tick(MIN)).then(pushAny)
      .then(tick(MIN)).then(r1Again).then(tick(LEADER))
      .then(if (FAULT == "wait-without-margin") barrier("r1").then(storeAny) else noStep)
      .expect(LateCopySecrecy)

  // W9: with a wait 5 s short of the store's sum, the empty write comes at c + 1095 s, and the latest late copy is
  // stored after it; the latest late text reaches its session after it.
  run marginShortTest =
    latestCopy.then(if (FAULT == "margin-short") barrier("r1").then(storeAny) else noStep).expect(LateCopySecrecy)
  run marginShortReadTest =
    latestText.then(if (FAULT == "margin-short") barrier("r1").then(deliverAny) else noStep).expect(LiveSecrecy)
}
