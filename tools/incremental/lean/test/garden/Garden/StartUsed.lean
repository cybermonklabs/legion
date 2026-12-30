import Lean.Elab.Command
import Garden.Start

open Lean Elab Command

run_cmd do
  logInfo m!"the gate starts at {← Garden.gate.get}"
