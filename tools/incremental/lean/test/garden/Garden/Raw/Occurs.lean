import Lean
import Garden.Raw.Plot

/-! Plain code of a tactic, which the Lean library has too. -/

open Lean Elab

def Garden.Raw.occurs (m : MVarId) (e : Expr) : Tactic.TacticM Bool := occursCheck m e
