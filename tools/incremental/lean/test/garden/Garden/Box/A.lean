module

/-! A file of the module system: importers see `lid` and not how it is computed. -/

namespace Garden.Box

def screws : Nat := 4

public def lid (n : Nat) : Nat := n * screws

public theorem lid_zero : lid 0 = 0 := by simp [lid]

end Garden.Box
