// -*- mode: Bluespec; -*-
module way_a_privacy_3_test {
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

  // W10: with a wait 5 s short of the landing's sum, the empty write comes while the latest live push of
  // the latest late copy still waits in the slow session's queue.
  run liveShortTest =
    latestCopy.then(storeAny).then(pushHeldToTheEnd)
      .then(if (FAULT == "live-short") barrier("r1").then(deliverAny) else noStep)
      .expect(LiveSecrecy)

  // The wait leaves nothing spare: the latest late copy is stored at c + 1095 s, and its live push, held to the end
  // of each hop, reaches s2 5 s before the empty write. The 5 s are the step's rounding of "less than 20 s" for the
  // stale leader's read.
  run latestCopyCaseTest =
    latestCopy.then(storeAny).then(pushHeldToTheEnd).then(deliverAny).then(tick(1)).then(barrier("r1"))
      .expect(allHold and priv.counted and env.now == priv.closedAt + FULL_WAIT
        and mbox.copies.exists(c => c.st == priv.closedAt + STORE_WAIT - 1))
}
