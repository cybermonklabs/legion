import Garden.Same.AxiomA
import Garden.Same.AxiomB
import Garden.Same.Holder
import Garden.Same.Last
import Garden.Same.Under

/-! Lean takes the two axioms together here only because `Garden.Same.Holder` imports both too, after the theorem. -/

theorem Garden.used_both : Garden.fair 0 := Garden.same
