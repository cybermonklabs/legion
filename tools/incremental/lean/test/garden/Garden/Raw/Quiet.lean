import Lean
import Garden.Raw.Plot
import Garden.Raw.Reader

/-! As `Garden.Raw.Entries`, but nothing that this asks on the way changes with what the module stored. -/

open Lean Meta

abbrev Garden.Raw.SimpReader : Type :=
  ReaderOfOne (ScopedEnvExtension.Entry SimpEntry) (ScopedEnvExtension.Entry SimpEntry)
    (ScopedEnvExtension.StateStack SimpEntry SimpEntry SimpTheorems)

run_cmd do
  let env ← getEnv
  let some plot := env.getModuleHandle? `Garden.Raw.Plot | throwError "it is not loaded"
  let read ← unsafe evalConst Garden.Raw.SimpReader Garden.Raw.readerOfOne
  logInfo m!"the plot stored {(read () () () inferInstance simpExtension.ext env plot .exported).size} simp rules"
