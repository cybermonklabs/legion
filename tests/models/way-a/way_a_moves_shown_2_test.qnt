// -*- mode: Bluespec; -*-
module way_a_moves_shown_2_test {
  import wayAMoves.* from "./way_a_moves"
  import wayAMovesRuns.* from "./way_a_moves_runs"

  // Fault "fanout-place" (M1): the old side begins after fan-out's place, past copy 6, which the session had not
  // finished.
  run fanoutPlaceTest = thereBackAgain.expect(VAllShown)
  // Fault "came-with-ignored": the late copy counts, fan-out takes 4 and 5 as there already, and 4 is never shown.
  run cameWithIgnoredTest = lateAfterMove.expect(VAllShown)
  // Fault RS3 "row-present-change": the row takes the session's present change from the late copy of 5; fan-out skips 4
  // and 5, and 4 is never shown.
  run rowPresentChangeTest = lateAfterMove.expect(VAllShown)
  // Fault RS1 row-of-earlier-stay: fan-out's skip takes the first stay's copies of 4 and 5 as there already, which the
  // read service passes over; 4 and 5 are never shown.
  run rowOfEarlierStayTest = overBackOver.expect(VAllShown)
}
