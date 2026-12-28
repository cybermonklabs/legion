module

public meta import Lean.Elab.Command
meta import Garden.Veil.Mid

/-! Prints what a module imports of which only the code is loaded. -/

open Lean Elab Command

run_cmd
  let header := (← getEnv).header
  let some inner := (← getEnv).getModuleHandle? `Garden.Veil.Inner | throwError "it is not loaded"
  logInfo m!"imports: {(header.importsOf inner).map (·.module)}"
