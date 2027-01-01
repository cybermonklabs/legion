// -*- mode: Bluespec; -*-
module way_a_writes_5_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  // m lies just below the lowest copy whose row waits: after s1's row alone, m = 1, below s2's copy (2); r2's tail
  // read from 2 finds s2's copy.
  run mBelowWaitingCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone and bkt.m == 2)
  run placeAfterRowsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writePlace("r1")).expect(allHold and bkt.pseq == 3)
  // With m at 0, a restore of the log and a takeover: r2's tail read finds both copies. s1's row, never written, is
  // lost with the bucket's first place (R2 (1)), so r2 writes s1's missing-row gap before its copy. The gap takes a
  // number of its own: m reaches 5, the newest.
  run noAnswerRestoreCaseSingleTest =
    unansweredFirst.then(mOr("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(r2Copies("s2")).then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allButRepeat and bkt.m == 5)

  // Fault restore-keeps-memory: the backup holds s1's copy, but not its row. After the restore r1 keeps its row as
  // written, and the bucket's row stays below the copy.
  run restoreKeepsMemoryTest =
    initProfile("mboxRestore").then(publish("A")).then(skips("r1", "s1")).then(pushAny).then(storeAny).then(takeBackup)
      .then(writeRow("r1", "s1")).then(mboxRestore).then(r1Again).expect(NumberCurrent)
}
