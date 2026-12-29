import Lean.Environment
import Lean.PrivateName

/-! The names of functions of the Lean library that are private there. They read what a module stored, and record nothing. -/

open Lean

/-- Gives all that a module stored, from its data. -/
def Garden.Raw.reader : Name := mkPrivateNameCore (`Lean ++ `Environment) (`Lean ++ `ModuleData ++ `entriesRaw)

/-- Gives what a module stored for one extension. -/
def Garden.Raw.readerOfOne : Name :=
  mkPrivateNameCore (`Lean ++ `Environment) (`Lean ++ `PersistentEnvExtension ++ `getModuleEntriesRaw)

/-- Its type. In compiled code the three types before the others are arguments too, of which nothing is left. -/
abbrev Garden.Raw.ReaderOfOne (α β σ : Type) : Type :=
  Unit → Unit → Unit → Inhabited σ → PersistentEnvExtension α β σ → Environment → ModuleHandle → OLeanLevel → Array α
