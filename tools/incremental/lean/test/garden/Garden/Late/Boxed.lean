module

public import Lean

/-! What `Garden.Late.Open` and `Garden.Late.Between` hand on is wrapped here, so that no name of Lean's own shows there. -/

open Lean

public structure Garden.Late.Inner where
  positions : IndirectModUseIdxs

public structure Garden.Late.Outer where
  inner : Garden.Late.Inner
