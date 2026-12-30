// -*- mode: Bluespec; -*-
module way_a_writes_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }
  // A stop after the copies, before any row.
  run stopAfterCopiesCaseSingleTest =
    copied.then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2")).then(settle("r2")).expect(allDone)
  // A stop after s1's row.
  run stopAfterOneRowCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2"))
      .then(settle("r2")).expect(allDone)
  // A stop after both rows, before m.
  run stopAfterRowsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  // A stop after the rows and m, before the place.
  run stopBeforePlaceCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(r2Takes)
      .then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2")).then(settle("r2")).expect(allDone)
  // m lies just below the lowest copy whose row waits: after s1's row alone, m = 1, below s2's copy (2); r2's tail
  // read from 2 finds s2's copy.
  run mBelowWaitingCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone and bkt.m == 2)
  // m below s2's waiting copy, then a restore of the log and a takeover: r2's tail read finds s2's copy, and r2 copies
  // u3 again for both under the new identity. s2's row, never written, is lost with the bucket's first place (R2 (1)),
  // so r2 writes s2's missing-row gap before its copy. The gap takes a number of its own: m reaches 5, the newest.
  run mRestoreCaseSingleTest =
    copiedIn("singleCases").then(writeRow("r1", "s1")).then(writeM("r1")).then(logRestore(3)).then(reconnect("r2"))
      .then(readIds("r2")).then(takeover("r2")).then(r2Copies("s1"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(missingRowGap("r2", "s2"))
      .then(handle("r2", "s2", false)).then(pushAny).then(storeAny).then(followTail("r2"))
      .then(finish("r2"))
      .then(settle("r2")).expect(allButRepeat and bkt.m == 5 and bkt.pseq == 3)
  // m between the rows: under SW4 it covers s2's copy too, and in the form it stops below it. Rule B finds s2's copy
  // either way, so this order is a case run in both.
  run mBetweenRowsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  run mBeforeRestoreFaultSingleTest =
    (if (FAULT == "m-before-row") restoredAfterM.then(settle("r2")) else copiedIn("singleCases")).expect(NumberCurrent)
  // A stop after the place: r2 starts above u3.
  run stopAfterPlaceCaseSingleTest =
    copied.then(finish("r1")).then(r2Takes).then(finish("r2")).then(settle("r2")).expect(allDone)
  // The place waits for every row: with s2's row not stored it stays at 0; after it, it passes u3.
  run placeWaitsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(mOr("r1")).expect(allHold and placePos(nodes.get("r1")) == 0)
  run placeAfterRowsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writePlace("r1")).expect(allHold and bkt.pseq == 3)
  // A late row of the former owner, before r2 writes that row: on the owner condition it is refused and r1 stops; on
  // its own key's revision it is stored (the same number), and r2's write of that row is refused and finds it.
  run lateRowCaseSingleTest =
    copied.then(r2Takes).then(resume("r1")).then(writeRow("r1", "s1")).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  // Refused in both modes: on the owner key, and on its own key, which r2 wrote.
  run lateRowAfterCaseSingleTest =
    lateRowAfter.then(settle("r2")).expect(allHold and not(takeoverUnderWay) and bkt.keys.get("s1").num == 3)
  // Fault SW2: the late row has no condition and lowers s1's number below its newest copy.
  run rowNoConditionFaultSingleTest = lateRowAfter.then(settle("r2")).expect(NumberCurrent)
  // m stays at 0, the number that r1 knew when it sent s1's write; once the write is settled, m reaches 2.
  run mNoAnswerCaseSingleTest = unansweredFirst.then(mOr("r1")).expect(allHold and bkt.m == 0)
  run mNoAnswerSettledCaseSingleTest =
    unansweredFirst.then(resolve("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .then(check("r1", "s1")).then(finish("r1"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1 and bkt.pseq == 3)
  // With m at 0, a restore of the log and a takeover: r2's tail read finds both copies. s1's row, never written, is
  // lost with the bucket's first place (R2 (1)), so r2 writes s1's missing-row gap before its copy. The gap takes a
  // number of its own: m reaches 5, the newest.
  run noAnswerRestoreCaseSingleTest =
    unansweredFirst.then(mOr("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(r2Copies("s2")).then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allButRepeat and bkt.m == 5)
  // Fault SW5: m passes the copy without an answer (2). After a restore of the log and a takeover, r2's tail read
  // starts at 3, and s1's number stays behind its copy, which names the old identity. The place cannot pass u3
  // instead: s1's place stays at u3 while its write waits.
  run noAnswerRestoreFaultSingleTest =
    unansweredFirst
      .then(if (FAULT == "m-past-unanswered") writeM("r1").then(logRestore(3)).then(reconnect("r2"))
        .then(readIds("r2")).then(takeover("r2")).then(settle("r2")) else noStep)
      .expect(NumberCurrent)
  // m stays at 0 until the follower has read the late copy; then s1's row and m = 2.
  run lateCopyTailCaseSingleTest = lateCopyAfterTakeover.then(mOr("r2")).expect(allHold and bkt.m == 0)
  run lateCopyReadCaseSingleTest =
    lateCopyAfterTakeover.then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1)
  run lateCopyRestoreFaultSingleTest =
    lateCopyAfterTakeover
      .then(if (FAULT == "m-past-tail-read") writeM("r2").then(pause("r2")).then(resume("r1")).then(logRestore(3))
        .then(reconnect("r1")).then(readIds("r1")).then(takeover("r1")).then(settle("r1")) else noStep)
      .expect(NumberCurrent)
  run endedWaitsCaseSingleTest = endedBetween.expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 0)
  // r1 still stores s1's row (on "single-own" refused once by the delete, then written on it); m and the place reach
  // the last copy and the log's end.
  run endedSessionCaseSingleTest =
    endedBetween.then(rowOr("r1", "s1")).then(rowOr("r1", "s1")).then(finish("r1"))
      .expect(allHold and bkt.m == 4 and bkt.pseq == 4 and bkt.keys.get("s1").num == 3 and bkt.keys.get("s2").num == 4)
}
