import Garden.Num

namespace Garden

theorem unfold_left (n : Nat) (h : n = 0) : double n = 0 := by simp [double, h]

end Garden
