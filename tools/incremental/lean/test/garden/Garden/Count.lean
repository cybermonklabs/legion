import Lean.Elab.Command
import Garden.Tools

/-! Compile-time code that looks at the list of imports itself. -/

open Lean Elab Command

run_cmd do
  let ours := (← getEnv).allImportedModuleNames.filter (·.getRoot == `Garden)
  logInfo m!"imports of the garden: {ours.size}, the last of them {ours.back!}"
