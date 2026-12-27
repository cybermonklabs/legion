import Lean.Elab.Command
import Garden.StartMore

open Lean Elab Command

run_cmd do
  logInfo m!"the gate stands at {← Garden.gate.get}"
