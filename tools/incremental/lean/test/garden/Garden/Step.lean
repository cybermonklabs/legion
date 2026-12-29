namespace Garden

/-! A lemma that a block of `as_aux_lemma` in `Garden.StepUsed` uses. -/

theorem step (n : Nat) : n + 0 = n := Nat.add_zero n

end Garden
