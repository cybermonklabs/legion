// -*- mode: Bluespec; -*-
module way_a_privacy_3_test {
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
