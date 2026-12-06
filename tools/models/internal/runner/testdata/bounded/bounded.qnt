// A counter for the tests of properties[].quint, the checks a property runs from its own
// initializer and step (tests/models/README.md). From init it counts 0, 2, 4 and back to 0, so it
// never reaches 3. inductiveInit starts it at any value but 3, and from 1 the step reaches 3 in one
// step. Each property of the tests names a definition of its own, each the same predicate.
module bounded {
  var x: int

  action init = x' = 0
  action inductiveInit = nondet v = 0.to(5).oneOf() all { v != 3, x' = v }
  action emptyInit = all { false, x' = 0 }

  action step = x' = (x + 2) % 6
  action stay = x' = x
  // Enabled at 0 alone, so from any other start no step is enabled.
  action fromZero = all { x == 0, x' = 2 }

  val noThree = x != 3
  temporal neverThree = always(noThree)
  // TLC from inductiveInit: staying never reaches 3, so this holds, where step breaks it.
  temporal neverThreeStaying = always(noThree)

  // Apalache, from inductiveInit: one step of step reaches 3, no step reaches nothing, stay never.
  val noThreeInOneStep = noThree
  val noThreeAtStart = noThree
  val noThreeWhenStaying = noThree
  val noThreeFromZero = noThree
  // Apalache, from init, three steps of step.
  val noThreeCounting = noThree
  // TLC, from inductiveInit.
  val noThreeFromAnyStart = noThree
  val noThreeStaying = noThree
  val oneReachedFromAnyStart = x == 1
  // Apalache start controls: a violation of false is a state, so it shows the start has one.
  val someStart = false
  val someEmptyStart = false
  val noThreeFromNothing = noThree
  // Fault observations: noThree again, under a name of its own, sampled beside it; and, from
  // inductiveInit, a hold that the start already breaks, a baseline that does not pass.
  val noThreeSampled = noThree
  val noOne = x != 1
}
