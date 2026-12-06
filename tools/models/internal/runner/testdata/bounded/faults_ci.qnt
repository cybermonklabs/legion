// The fault module of the bounded fixture's ci depth (depths.ci.faults): the counter with the
// three-step fault planted, whose witness a run reaches in one step.
module faults_ci {
  var x: int

  action init = x' = 0
  action step = x' = (x + 3) % 6

  val caught_three_step = x == 3
}
