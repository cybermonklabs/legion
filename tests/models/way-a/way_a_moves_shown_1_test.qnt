// -*- mode: Bluespec; -*-
module way_a_moves_shown_1_test {
  import wayAMoves.* from "./way_a_moves"
  import wayAMovesRuns.* from "./way_a_moves_runs"

  // Fault "copies-past-end" breaks VAllShown in the same steps.
  run thereBackAgainCopiesPastEndTest =
    thereBackAgain.expect(VAllShown)
  run recordFirstTest = readOrder.expect(VAllShown)
  // Fault "library-takes-late": fan-out keeps the rule, but the library hands the late copy of 5 to the host before 4.
  run libraryTakesLateTest = lateAfterMove.expect(VOrder)
  // Fault "slice-place" (T1): F is the slice's place, and 3 and 4 are never shown.
  run slicePlaceTest = backOwed.expect(VAllShown)
  // Fault RS2 mark-of-earlier-stay: F is the old mark (4), and the old side begins at 5; 4 is never shown.
  run quickBackMarkTest = quickBack.expect(VAllShown)
  // Fault RS2: the new owner keeps the standing mark (4), and 4 is never copied.
  run ownerBackMarkTest = ownerBack.expect(VAllShown)
}
