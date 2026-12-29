import Garden.Num

namespace Garden

theorem one (n : Nat) : double n + n = triple n := by rw [double_eq, triple_eq]; omega

end Garden
