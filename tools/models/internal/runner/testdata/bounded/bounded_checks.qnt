// The entry of one property alone (properties[].quint.main): no stage names this file, so its
// typecheck, copy and selection come from that property.
module bounded_checks {
  import bounded.* from "./bounded"

  action checksInit = nondet v = 0.to(5).oneOf() all { v != 3, x' = v }
  action checksStep = step

  val noThreeChecked = x != 3
}
