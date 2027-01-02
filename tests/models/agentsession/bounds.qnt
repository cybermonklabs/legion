// The instance the inductive, scripted, simulated and TLC checks read; the liveness model sets
// its own. 2 drivers, 2 tool calls, 2 deliveries (u1 is sent twice; u2 once), 2 lease epochs and
// 2 crashes of any part in one run. agentsession.qnt, agentsession_ind.qnt and
// agentsession_sim.qnt import it.
module bounds {
  pure val DRIVERS = Set("d1", "d2")
  pure val CALLS = Set("c1", "c2")
  pure val CALL_ORDER = List("c1", "c2")
  pure val DELIVERIES = Set("u1", "u2")
  pure val MAX_SENDS = Map("u1" -> 2, "u2" -> 1)
  pure val MAX_EPOCH = 2
  pure val MAX_CRASHES = 2
}
