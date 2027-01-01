// -*- mode: Bluespec; -*-
module way_a_writes_4_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // A stop after the rows and m, before the place.
  run stopBeforePlaceCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(r2Takes)
      .then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2")).then(settle("r2")).expect(allDone)
  // The place waits for every row: with s2's row not stored it stays at 0; after it, it passes u3.
  run placeWaitsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(mOr("r1")).expect(allHold and placePos(nodes.get("r1")) == 0)
  run mNoAnswerSettledCaseSingleTest =
    unansweredFirst.then(resolve("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .then(check("r1", "s1")).then(finish("r1"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1 and bkt.pseq == 3)
  run lateCopyRestoreFaultSingleTest =
    lateCopyAfterTakeover
      .then(if (FAULT == "m-past-tail-read") writeM("r2").then(pause("r2")).then(resume("r1")).then(logRestore(3))
        .then(reconnect("r1")).then(readIds("r1")).then(takeover("r1")).then(settle("r1")) else noStep)
      .expect(NumberCurrent)
  // r1 still stores s1's row (on "single-own" refused once by the delete, then written on it); m and the place reach
  // the last copy and the log's end.
  run endedSessionCaseSingleTest =
    endedBetween.then(rowOr("r1", "s1")).then(rowOr("r1", "s1")).then(finish("r1"))
      .expect(allHold and bkt.m == 4 and bkt.pseq == 4 and bkt.keys.get("s1").num == 3 and bkt.keys.get("s2").num == 4)
}
