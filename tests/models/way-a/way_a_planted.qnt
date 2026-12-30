// -*- mode: Bluespec; -*-
module wayAPlanted {
  var n: int
  def repeated(x: int): bool = x > 3
  action init = n' = 0
  action step = all { not(repeated(n)), n' = n + 1 }
}
