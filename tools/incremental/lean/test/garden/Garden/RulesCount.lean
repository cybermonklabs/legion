import Lean.Elab.Command
import Garden.Rules

/-! Compile-time code that reads the whole set of simp rules, and names none of them. -/

open Lean Elab Command

run_cmd do
  let rules ← liftCoreM Meta.getSimpTheorems
  let count : Nat := rules.lemmaNames.fold (fun n _ => n + 1) 0
  logInfo m!"{count} simp rules"
