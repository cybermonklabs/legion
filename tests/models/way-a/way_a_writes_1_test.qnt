// -*- mode: Bluespec; -*-
module way_a_writes_1_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // A stop after the copies, before any row.
  run stopAfterCopiesCaseSingleTest =
    copied.then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2")).then(settle("r2")).expect(allDone)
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
  run mBeforeRestoreFaultSingleTest =
    (if (FAULT == "m-before-row") restoredAfterM.then(settle("r2")) else copiedIn("singleCases")).expect(NumberCurrent)
  // A late row of the former owner, before r2 writes that row: on the owner condition it is refused and r1 stops; on
  // its own key's revision it is stored (the same number), and r2's write of that row is refused and finds it.
  run lateRowCaseSingleTest =
    copied.then(r2Takes).then(resume("r1")).then(writeRow("r1", "s1")).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  // m stays at 0 until the follower has read the late copy; then s1's row and m = 2.
  run lateCopyTailCaseSingleTest = lateCopyAfterTakeover.then(mOr("r2")).expect(allHold and bkt.m == 0)
}
