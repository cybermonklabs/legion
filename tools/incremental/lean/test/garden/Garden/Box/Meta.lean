module

meta import Garden.Box.A
public meta import Lean.Elab.Command

open Lean Elab Command

run_cmd logInfo m!"a lid for two: {Garden.Box.lid 2}"
