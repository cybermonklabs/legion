// -*- mode: Bluespec; -*-
module way_a_privacy_4_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // W3: the read service serves on a connection without an end; it judges u3 for s2 before the closing, pauses, and
  // sends after P counts as private.
  run endlessConnectionTest =
    initProfile("readPause").then(s2GetsU3).then(pushAny).then(storeAny).then(tick(LIFE))
      .then(if (FAULT == "endless-ok") qConnect(true).then(qRead(false)).then(qJudge("s2", 1)).then(qPause)
        .then(close).then(tick(FULL_WAIT)).then(r1Again).then(barrier("r1")).then(qResume).then(sendAny)
          .then(deliverAny) else noStep)
      .expect(LiveSecrecy)

  // V3, the stale read up to and including 20 s: the latest late copy is stored at c + 1100 s, and its latest live
  // push reaches the session in the same step as the empty write, with nothing to order them. (On the read service's
  // path the latest text arrives at c + 1100 s, long before the empty write.)
  run staleAtTwentyTest =
    (if (FAULT == "stale-inclusive") latestCopyAt(116).then(storeAny).then(pushHeldToTheEnd).then(barrier("r1"))
      .then(deliverAny) else latestCopy)
      .expect(LiveSecrecy)
}
