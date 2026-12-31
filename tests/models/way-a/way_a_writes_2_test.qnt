// -*- mode: Bluespec; -*-
module way_a_writes_2_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"

  // A stop after s1's row.
  run stopAfterOneRowCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2"))
      .then(settle("r2")).expect(allDone)
  // m between the rows: under SW4 it covers s2's copy too, and in the form it stops below it. Rule B finds s2's copy
  // either way, so this order is a case run in both.
  run mBetweenRowsCaseSingleTest =
    copied.then(writeRow("r1", "s1")).then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  // Refused in both modes: on the owner key, and on its own key, which r2 wrote.
  run lateRowAfterCaseSingleTest =
    lateRowAfter.then(settle("r2")).expect(allHold and not(takeoverUnderWay) and bkt.keys.get("s1").num == 3)
  // Fault SW2: the late row has no condition and lowers s1's number below its newest copy.
  run rowNoConditionFaultSingleTest = lateRowAfter.then(settle("r2")).expect(NumberCurrent)
  run lateCopyReadCaseSingleTest =
    lateCopyAfterTakeover.then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1)
}
