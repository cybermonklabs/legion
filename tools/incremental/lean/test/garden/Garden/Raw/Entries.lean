import Lean
import Garden.Raw.Plot
import Garden.Raw.Reader

/-! Reads what a module stored, past all records, by a function whose name is made while this compiles. But `moduleData` records
that this read all declarations, so an edit of any import shows there too. -/

open Lean Meta

run_cmd do
  let env ← getEnv
  let read ← unsafe evalConst (ModuleData → Array (Name × Array EnvExtensionEntry)) Garden.Raw.reader
  let some plot := env.getModuleIdx? `Garden.Raw.Plot | throwError "it is not loaded"
  let stored := (read env.header.moduleData[plot.toNat]!).find? (·.1 == ``simpExtension)
  logInfo m!"the plot stored {(stored.map (·.2.size)).getD 0} simp rules"
