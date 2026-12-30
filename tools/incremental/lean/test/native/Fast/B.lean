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

/-- 1, since `0 / 0` is NaN, which is not equal to itself; but 0 where the C code of this module is compiled with
`-ffinite-math-only`, under which the C compiler takes the comparison to be true. So a flag of the C compiler alone changes
what a compile that runs this code gives, and no Lean code changes with it. -/
elab "nan_seen% " n:num : term => do
  let w := n.getNat.toFloat / n.getNat.toFloat
  return mkNatLit (if w == w then 0 else 1)

end Fast
