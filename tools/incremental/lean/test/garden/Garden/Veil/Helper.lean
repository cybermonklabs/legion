module

public meta import Lean.Elab.Command
meta import Garden.Veil.Mid

/-! Looks by hand for a name that `Garden.Veil.Mid` has for itself alone. -/

open Lean Elab Command

run_cmd logInfo m!"helper: {((← getEnv).getModuleIdxFor? (mkPrivateNameCore `Garden.Veil.Mid `Garden.Veil.helper)).isSome}"
