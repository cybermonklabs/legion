import Garden.Step

/-! A block of `as_aux_lemma` with a `let` in scope. The lemma that it makes holds the value of the `let`, and its proof
holds what `Garden.step` states, in the `have`. -/

namespace Garden

theorem step_used (x : Nat) : let z := 2; z + x + 0 = z + x := by
  intro z
  as_aux_lemma =>
    have h := step (z + x)
    exact h

end Garden
