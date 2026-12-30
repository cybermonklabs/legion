// -*- mode: Bluespec; -*-
// The start of model way-a-private-wait with the steps that TLC searches whole, at the deep depth.
// Quint cannot flatten a named import of the model, so the first module imports it whole, and the searched module
// defines each property by its own name.
module way_a_private_wait_steps_tlc {
  import wayAWritten.* from "./way_a_written"
  action wholeInit: bool = winitRule("threeHangs", true)
  action wholeStep: bool = wstepHangsTlc
  val wholeWrittenSecrecy: bool = WrittenSecrecy
}

module way_a_private_wait_tlc {
  import way_a_private_wait_steps_tlc.*
  action init: bool = wholeInit
  action step: bool = wholeStep
  val WrittenSecrecy: bool = wholeWrittenSecrecy
}
