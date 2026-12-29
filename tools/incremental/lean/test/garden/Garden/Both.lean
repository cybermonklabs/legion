import Garden.Unfold
import Garden.UnfoldToo

namespace Garden

theorem both : double 0 = 0 ∧ double 1 = 2 := ⟨unfold_left 0 rfl, unfold_right 1 rfl⟩

end Garden
