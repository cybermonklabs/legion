import Lean.Elab.Command
import Garden.Doc

/-! Compile-time code that reads the docstring of an import. -/

open Lean Elab Command

run_cmd do
  let some doc ← findDocString? (← getEnv) `Garden.sow | throwError "no docstring"
  logInfo m!"sow: {doc}"
