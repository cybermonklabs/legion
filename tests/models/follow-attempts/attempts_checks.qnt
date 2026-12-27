// -*- mode: Bluespec; -*-
/// The instances of attempts that the checks run. README.md says what each budget is for.

/// The smallest bounds that reach each scripted run and each planted fault.
module attempts_small {
  import attempts(BUDGET = 4) as M from "./attempts"
  action init = M::init
  action step = M::step
  val followsAsWanted = M::followsAsWanted
  val nothingLandsLate = M::nothingLandsLate
  observation strayWhileSettled = M::strayWhileSettled
  observation settledAtTheEnd = M::settledAtTheEnd
  temporal everyChangeEnds = M::everyChangeEnds
}

/// The bounds of the temporal check, whose states TLC has to hold in memory.
module attempts_ends {
  import attempts(BUDGET = 3) as M from "./attempts"
  action init = M::init
  action step = M::step
  temporal everyChangeEnds = M::everyChangeEnds
}

/// The bounds of the random search.
module attempts_ci {
  import attempts(BUDGET = 6) as M from "./attempts"
  action init = M::init
  action step = M::step
  val followsAsWanted = M::followsAsWanted
  val nothingLandsLate = M::nothingLandsLate
  observation strayWhileSettled = M::strayWhileSettled
  observation settledAtTheEnd = M::settledAtTheEnd
  temporal everyChangeEnds = M::everyChangeEnds
}
