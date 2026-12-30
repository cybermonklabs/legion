// -*- mode: Bluespec; -*-
module way_a_privacy_6_test {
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

  // ReadPause's case: the read service judged u3 for s2 before the closing and is paused with it after P counts as
  // private; it cannot send it on a later connection.
  run readPausedCaseTest =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(qJudge("s2", 1)).then(qPause)
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .expect(readPausedSeen and allHold)
}
