// -*- mode: Bluespec; -*-
/// The instances of attempts_named that the checks run. README.md says what each budget is for.

/// The smallest bounds that reach each scripted run and each planted fault.
module attempts_named_small {
  import attempts_named(ONE = 3, TWO = 3) as M from "./attempts_named"
  action init = M::init
  action step = M::step
  val followsAsWanted = M::followsAsWanted
  val nothingLandsLate = M::nothingLandsLate
  observation strayWhileSettled = M::strayWhileSettled
  observation settledAtTheEnd = M::settledAtTheEnd
  temporal everyChangeEnds = M::everyChangeEnds
}

/// The bounds of the temporal check, whose states TLC has to hold in memory.
module attempts_named_ends {
  import attempts_named(ONE = 3, TWO = 2) as M from "./attempts_named"
  action init = M::init
  action step = M::step
  temporal everyChangeEnds = M::everyChangeEnds
}

/// The bounds of the random search.
module attempts_named_ci {
  import attempts_named(ONE = 6, TWO = 5) as M from "./attempts_named"
  action init = M::init
  action step = M::step
  val followsAsWanted = M::followsAsWanted
  val nothingLandsLate = M::nothingLandsLate
  observation strayWhileSettled = M::strayWhileSettled
  observation settledAtTheEnd = M::settledAtTheEnd
  temporal everyChangeEnds = M::everyChangeEnds
}
