module

import Lean
import Garden.Raw.Leaf
import Garden.Raw.Around

/-! Reads what a module stored, past all records, by code that comes from two modules below. -/

open Lean

def Garden.Raw.rulesIn (env : Environment) : Option Nat :=
  (env.getModuleIdx? `Garden.Raw.Leaf).map fun leaf => Garden.Raw.rulesOf env.header.moduleData[leaf.toNat]!

#eval show CoreM Unit from do logInfo m!"the leaf stored {Garden.Raw.rulesIn (← getEnv)} simp rules"
