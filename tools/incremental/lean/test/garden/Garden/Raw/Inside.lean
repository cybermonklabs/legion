module

public import Lean.Environment
import all Lean.Environment

/-! Opens the module of the Lean library that reads what a module stored, past all records. -/

/-- How many simp rules a module stored. -/
@[inline] public def Garden.Raw.rules (data : Lean.ModuleData) : Nat :=
  match data.entriesRaw.find? (·.1 == `Lean.Meta.simpExtension) with
  | some (_, entries) => entries.size
  | none => 0
