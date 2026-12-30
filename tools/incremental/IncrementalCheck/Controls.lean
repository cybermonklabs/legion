import IncrementalCheck.Audit
import Lean.Elab.Command

/-! Shows that `refusals` can refuse: it is run on one declaration of each kind that it is for, and on two that are
right. No other file imports this one. -/

open Lean Elab Command

namespace IncrementalCheck.Controls

def right (n : Nat) : Nat := n + 1

/-- A definition by well-founded recursion, which Lean compiles by a way of its own. -/
def rightLoop (n : Nat) : Nat := if n < 10 then n else rightLoop (n / 2)

set_option warn.sorry false in
theorem unproved : ∀ n : Nat, n = n + 1 := sorry

theorem usesUnproved : (0 : Nat) = 1 := unproved 0

axiom assumed : ∀ n : Nat, n = n + 1

theorem usesAssumed : (0 : Nat) = 1 := assumed 0

theorem compiled : 2 ^ 10 = 1024 := by native_decide

partial def endless (n : Nat) : Nat := endless (n + 1)

unsafe def withoutRules (n : Nat) : Nat := unsafeCast n

@[implemented_by withoutRules]
def replaced (n : Nat) : Nat := n + 1

@[extern "lean_nat_succ"]
def foreign (n : Nat) : Nat := n

opaque hidden (n : Nat) : Nat

/-- Fails unless `refusals` gives exactly these reasons. -/
def expect (name : Name) (reasons : List String) : CoreM Unit := do
  let why ← refusals name
  unless why = reasons do throwError "{name}: {why}, not {reasons}"

run_cmd liftCoreM do
  expect ``right []
  expect ``rightLoop []
  expect ``unproved ["it needs the axiom sorryAx"]
  expect ``usesUnproved ["it needs the axiom sorryAx"]
  expect ``usesAssumed [s!"it needs the axiom {``assumed}"]
  unless (← refusals ``compiled).length = 1 do throwError "native_decide is not refused"
  expect ``endless ["it is partial"]
  expect ``withoutRules ["it needs the axiom lcProof", "it is unsafe"]
  expect ``replaced [s!"it runs as {``withoutRules}"]
  expect ``foreign ["it is extern"]
  expect ``hidden ["it is opaque"]

end IncrementalCheck.Controls
