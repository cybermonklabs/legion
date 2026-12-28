import Garden.Same.Fair

/-! A theorem that two others state as an axiom. Lean takes the three together only if this one comes first. -/

theorem Garden.same : Garden.fair 0 := (rfl : 0 = 0)
