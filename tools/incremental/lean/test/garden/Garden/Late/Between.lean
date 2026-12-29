module

public import Garden.Late.Boxed
import Garden.Late.Open

/-! Its importers do not load `Garden.Late.Open`. The compiler puts the code of that into `shown` only in its second phase, so
nothing that Lean checks before names it. A record of what was checked misses that use. -/

open Lean

public def Garden.Late.step (v : Garden.Late.Inner) : Std.HashMap Name (Array Nat) := Garden.Late.deep v

@[expose] public def Garden.Late.shown (w : Garden.Late.Outer) : Std.HashMap Name (Array Nat) := Garden.Late.step w.inner
