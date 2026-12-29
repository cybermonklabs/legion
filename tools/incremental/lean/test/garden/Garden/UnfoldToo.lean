import Garden.Num

namespace Garden

theorem unfold_right (n : Nat) (h : n = 1) : double n = 2 := by simp [double, h]

end Garden
