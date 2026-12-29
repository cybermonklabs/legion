import Garden.Attr
import Garden.Num

namespace Garden

@[garden_simps] theorem double_zero : double 0 = 0 := rfl

@[garden_simps] theorem double_succ (n : Nat) : double (n + 1) = double n + 2 := by
  unfold double; omega

@[simp] theorem triple_zero : triple 0 = 0 := rfl

end Garden
