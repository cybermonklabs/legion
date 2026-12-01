/// Exhaustive depth bounds count every transition, including stutters: the race's minimality and the
/// bounded exhaustive check of the safety properties.
module race_bounds {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)).* from "./merge_window"
  var depth: int

  action boundedInit = all { init, depth' = 0 }
  action boundedStep(limit: int): bool = any {
    all { depth < limit, step, depth' = depth + 1 },
    all { depth == limit, state' = state, depth' = depth },
  }
  action depthZero = boundedStep(0)
  action depthOne = boundedStep(1)
  action depthTwo = boundedStep(2)
  action depthThree = boundedStep(3)
}
