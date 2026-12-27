// -*- mode: Bluespec; -*-
/// The instances of lists that the checks run. README.md says what each budget is for.

/// The smallest bounds that reach each scripted run and each planted fault.
module lists_small {
  import lists(ONE = 4, TWO = 3) as M from "./lists"
  action init = M::init
  action step = M::step
  val noFollowEndsInSilence = M::noFollowEndsInSilence
  val everyFollowStands = M::everyFollowStands
  val droppedTopicsStayGone = M::droppedTopicsStayGone
  observation settledAtTheEnd = M::settledAtTheEnd
  observation settledAfterBothMoves = M::settledAfterBothMoves
}

/// The bounds of the random search.
module lists_ci {
  import lists(ONE = 6, TWO = 6) as M from "./lists"
  action init = M::init
  action step = M::step
  val noFollowEndsInSilence = M::noFollowEndsInSilence
  val everyFollowStands = M::everyFollowStands
  val droppedTopicsStayGone = M::droppedTopicsStayGone
  observation settledAtTheEnd = M::settledAtTheEnd
  observation settledAfterBothMoves = M::settledAfterBothMoves
}
