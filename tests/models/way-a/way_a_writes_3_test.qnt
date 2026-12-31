// -*- mode: Bluespec; -*-
module way_a_writes_3_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // A stop after both rows, before m.
  run stopAfterRowsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  // A stop after the place: r2 starts above u3.
  run stopAfterPlaceCaseSingleTest =
    copied.then(finish("r1")).then(r2Takes).then(finish("r2")).then(settle("r2")).expect(allDone)
  // m stays at 0, the number that r1 knew when it sent s1's write; once the write is settled, m reaches 2.
  run mNoAnswerCaseSingleTest = unansweredFirst.then(mOr("r1")).expect(allHold and bkt.m == 0)
  // Fault SW5: m passes the copy without an answer (2). After a restore of the log and a takeover, r2's tail read
  // starts at 3, and s1's number stays behind its copy, which names the old identity. The place cannot pass u3
  // instead: s1's place stays at u3 while its write waits.
  run noAnswerRestoreFaultSingleTest =
    unansweredFirst
      .then(if (FAULT == "m-past-unanswered") writeM("r1").then(logRestore(3)).then(reconnect("r2"))
        .then(readIds("r2")).then(takeover("r2")).then(settle("r2")) else noStep)
      .expect(NumberCurrent)
  run endedWaitsCaseSingleTest = endedBetween.expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 0)
}
