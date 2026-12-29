module

public import Garden.Box.A

namespace Garden.Box

public def twoLids (n : Nat) : Nat := lid n + lid n

public theorem twoLids_zero : twoLids 0 = 0 := by simp [twoLids, lid_zero]

end Garden.Box
