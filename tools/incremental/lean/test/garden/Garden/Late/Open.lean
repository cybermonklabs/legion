module

public import Garden.Late.Boxed
import all Lean.ExtraModUses

/-! Opens a module of the Lean library, and hands on what is private there. -/

open Lean

@[inline] public def Garden.Late.raw (s : IndirectModUseIdxs) : Std.HashMap Name (Array Nat) := s.positions

@[expose] public def Garden.Late.deep (v : Garden.Late.Inner) : Std.HashMap Name (Array Nat) := Garden.Late.raw v.positions
