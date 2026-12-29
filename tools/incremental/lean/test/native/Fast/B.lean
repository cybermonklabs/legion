import Fast.A
import Lean

open Lean Elab Tactic

namespace Fast

initialize counter : IO.Ref Nat ← IO.mkRef 7

/-- Closes `True` after it computes a sum. -/
elab "sum_to " n:num : tactic => do
  let v := sumTo n.getNat
  logInfo m!"sum {v}"
  evalTactic (← `(tactic| trivial))

/-- The sum as a literal. -/
elab "sum_lit% " n:num : term => do
  return mkNatLit (sumTo n.getNat)

/-- The value of `counter` as a literal. -/
elab "counter%" : term => do
  return mkNatLit (← counter.get)

end Fast
