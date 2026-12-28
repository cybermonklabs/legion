module

import Lean
meta import Lean
import Garden.Late.Before
import Garden.Late.Used
import Garden.Late.Between

/-! Stores at which place among all loaded modules `Garden.Late.Used` stands. -/

open Lean

def Garden.Late.place (env : Environment) : Nat :=
  ((Garden.Late.shown ⟨⟨indirectModUseExt.getState env⟩⟩)[`Garden.Late.used]?.getD #[]).foldl (· + ·) 0

#eval show CoreM Unit from do
  let n := Garden.Late.place (← getEnv)
  addDecl <| .defnDecl {
    name := `Garden.Late.stored, levelParams := [], type := mkConst ``Nat, value := mkNatLit n, hints := .abbrev, safety := .safe }
  logInfo m!"stored place {n}"
