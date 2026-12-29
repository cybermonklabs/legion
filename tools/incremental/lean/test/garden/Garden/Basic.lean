/-! Plants, on which everything else here rests. -/

namespace Garden

/-- A plant in the garden. -/
structure Plant where
  name : String
  height : Nat
  deriving Repr, BEq

def Plant.grow (p : Plant) (n : Nat) : Plant := {p with height := p.height + n}

theorem Plant.grow_name (p : Plant) (n : Nat) : (p.grow n).name = p.name := rfl

end Garden
