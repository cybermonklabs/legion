import D
import Lean

open Lean Elab Term

def X.two : UInt32 := D.fn 2

/-- `D.fn 2` as the interpreter runs it: 4 where the compile loads the native code of `D`, and 0 where the interpreter
finds no code for `D.fn` and says so. -/
elab "d_two%" : term => do
  let v ← try unsafe evalConst UInt32 ``X.two catch _ => pure 0
  return mkNatLit v.toNat

def X.value : Nat := d_two%

#eval X.value
