// A grid of two counters for the test of a TLC run that continues from its checkpoint: each step
// moves one counter, and each state has sixteen copies of each of its successors, so TLC spends
// minutes on its 25 million states, past its first checkpoint a minute in.
module grid {
  var x: int
  var y: int

  action init = all { x' = 0, y' = 0 }
  action step = nondet k = 0.to(15).oneOf() any {
    all { k >= 0, x < 5000, x' = x + 1, y' = y },
    all { k >= 0, y < 5000, x' = x, y' = y + 1 }
  }

  val inGrid = x <= 5000 and y <= 5000
}
