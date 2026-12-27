import Lean.Elab.Command
import Garden.Num

/-! Compile-time code that runs out of heartbeats and goes on. After that Lean does not say what of the imports counted. -/

open Lean Elab Command

run_cmd liftCoreM do
  tryCatchRuntimeEx (Core.throwMaxHeartbeat `Garden `maxHeartbeats 1) fun _ =>
    logInfo m!"Lean gave up, and two threes are {Garden.double 3}"
