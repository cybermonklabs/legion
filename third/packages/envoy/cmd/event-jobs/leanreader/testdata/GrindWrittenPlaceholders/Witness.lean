import Lean

theorem grindWrittenSorry : (3 : Nat) = 5 := by
  grind => sorry

theorem grindWrittenAdmit : (7 : Nat) = 9 := by
  grind => admit

theorem grindHiddenTrace : (11 : Nat) = 13 := by grind?

abbrev grindLiteralText : String := "grind => sorry, grind => admit, grind?"
