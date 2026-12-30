// -*- mode: Bluespec; -*-
module way_a_writes_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  // A stop after both rows, before m.
  run stopAfterRowsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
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
  // The place waits for every row: with s2's row not stored it stays at 0; after it, it passes u3.
  run placeWaitsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(mOr("r1")).expect(allHold and placePos(nodes.get("r1")) == 0)
  // Refused in both modes: on the owner key, and on its own key, which r2 wrote.
  run lateRowAfterCaseSingleTest =
    lateRowAfter.then(settle("r2")).expect(allHold and not(takeoverUnderWay) and bkt.keys.get("s1").num == 3)
  // Fault SW2: the late row has no condition and lowers s1's number below its newest copy.
  run rowNoConditionFaultSingleTest = lateRowAfter.then(settle("r2")).expect(NumberCurrent)
  // With m at 0, a restore of the log and a takeover: r2's tail read finds both copies. s1's row, never written, is
  // lost with the bucket's first place (R2 (1)), so r2 writes s1's missing-row gap before its copy. The gap takes a
  // number of its own: m reaches 5, the newest.
  run noAnswerRestoreCaseSingleTest =
    unansweredFirst.then(mOr("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(r2Copies("s2")).then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allButRepeat and bkt.m == 5)
  run endedWaitsCaseSingleTest = endedBetween.expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 0)

  // Fault restore-keeps-memory: the backup holds s1's copy, but not its row. After the restore r1 keeps its row as
  // written, and the bucket's row stays below the copy.
  run restoreKeepsMemoryTest =
    initProfile("mboxRestore").then(publish("A")).then(skips("r1", "s1")).then(pushAny).then(storeAny).then(takeBackup)
      .then(writeRow("r1", "s1")).then(mboxRestore).then(r1Again).expect(NumberCurrent)
}
