module

public import Lean.Environment
import Garden.Raw.Inside

/-! Its importers do not load `Garden.Raw.Inside`, but they compile its code. -/

@[inline] public def Garden.Raw.rulesOf (data : Lean.ModuleData) : Nat := Garden.Raw.rules data
