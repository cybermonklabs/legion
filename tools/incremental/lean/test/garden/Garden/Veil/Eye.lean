module

public meta import Lean.Elab.Command
meta import Garden.Veil.Mid

/-! Looks by hand for a name of a module of which only the code is loaded. -/

open Lean Elab Command

run_cmd logInfo m!"seen: {((← getEnv).getModuleIdxFor? `Garden.Veil.seen).isSome}"
