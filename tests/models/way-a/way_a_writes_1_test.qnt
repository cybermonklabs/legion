// -*- mode: Bluespec; -*-
module way_a_writes_1_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // A stop after s1's row.
  run stopAfterOneRowCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2"))
      .then(settle("r2")).expect(allDone)
  // m lies just below the lowest copy whose row waits: after s1's row alone, m = 1, below s2's copy (2); r2's tail
  // read from 2 finds s2's copy.
  run mBelowWaitingCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone and bkt.m == 2)
  run mBeforeRestoreFaultSingleTest =
    (if (FAULT == "m-before-row") restoredAfterM.then(settle("r2")) else copiedIn("singleCases")).expect(NumberCurrent)
  // A stop after the place: r2 starts above u3.
  run stopAfterPlaceCaseSingleTest =
    copied.then(finish("r1")).then(r2Takes).then(finish("r2")).then(settle("r2")).expect(allDone)
  // A late row of the former owner, before r2 writes that row: on the owner condition it is refused and r1 stops; on
  // its own key's revision it is stored (the same number), and r2's write of that row is refused and finds it.
  run lateRowCaseSingleTest =
    copied.then(r2Takes).then(resume("r1")).then(writeRow("r1", "s1")).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  run mNoAnswerSettledCaseSingleTest =
    unansweredFirst.then(resolve("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .then(check("r1", "s1")).then(finish("r1"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1 and bkt.pseq == 3)
  run lateCopyReadCaseSingleTest =
    lateCopyAfterTakeover.then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1)
  run lateCopyRestoreFaultSingleTest =
    lateCopyAfterTakeover
      .then(if (FAULT == "m-past-tail-read") writeM("r2").then(pause("r2")).then(resume("r1")).then(logRestore(3))
        .then(reconnect("r1")).then(readIds("r1")).then(takeover("r1")).then(settle("r1")) else noStep)
      .expect(NumberCurrent)
}
