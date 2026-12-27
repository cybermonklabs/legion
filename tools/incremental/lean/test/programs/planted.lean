import LeanPlug

/-!
The plug-in with one thing left out on purpose, to show that the tests can fail: `planted FAULT CACHE`.

- `order`: what a module sees forgets the order of the imports.
- `empty`: what a module sees forgets the modules that declare nothing.
- `deaf`: the answer for all to a name is always the same, whatever the project gives under it.
-/

open Lean Lean.ModuleUsage Lake.Usage

def main (args : List String) : IO UInt32 := do
  let [fault, cache] := args | IO.eprintln "usage: planted FAULT CACHE"; return 2
  let backend ← (← LeanPlug.Project.load cache).backend
  match fault with
  | "order" => LeanPlug.serve backend fun c =>
      LeanPlug.standpoint {c with modules := c.modules.qsort (Name.quickLt ·.name ·.name)}
  | "empty" => LeanPlug.serve backend fun c =>
      LeanPlug.standpoint {c with modules := c.modules.filter fun m => !m.loaded.contrib.consts.isEmpty}
  | "deaf" => LeanPlug.serve backend (forAll := fun q =>
      if q.kind == .resolve || q.kind == .const then return .absent else backend.records.free backend.githash q)
  | _ => IO.eprintln s!"no fault is named {fault}"; return 2
