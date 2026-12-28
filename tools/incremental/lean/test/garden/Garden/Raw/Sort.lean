import Lean
import Garden.Raw.Plot

/-! Plain code, as in `Garden.Raw.Strings`: a copy of the sort that the Lean library has. -/

def Garden.Raw.sorted (lt : Nat → Nat → Bool) (xs : Array Nat) : Array Nat := xs.qsort lt

#guard Garden.Raw.sorted (· < ·) #[2, 1] == #[1, 2]
