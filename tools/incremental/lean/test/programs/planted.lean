import LeanPlug

/-!
The plug-in with one thing left out on purpose, to show that the tests can fail: `planted FAULT CACHE`.

- `order`: what a module sees forgets the order of the imports.
- `empty`: what a module sees forgets the modules that declare nothing.
- `deaf`: the answer for all to a name is always the same, whatever the project gives under it.
- `still`: the graph below a module, on which what it sees rests, never changes.
- `shared`: every module gets the answers of the module that asked first.
-/

open Lean Lean.ModuleUsage Lake.Usage

def main (args : List String) : IO UInt32 := do
  let [fault, cache] := args | IO.eprintln "usage: planted FAULT CACHE"; return 2
  let backend := (← LeanPlug.Project.load cache).backend
  match fault with
  | "order" => LeanPlug.serve backend fun c =>
      LeanPlug.standpoint {c with modules := c.modules.qsort (Name.quickLt ·.name ·.name)}
  | "empty" => LeanPlug.serve backend fun c =>
      LeanPlug.standpoint {c with modules := c.modules.filter fun m => !m.loaded.contrib.consts.isEmpty}
  | "deaf" => LeanPlug.serve backend (forAll := return fun q =>
      if q.kind == .resolve || q.kind == .const then return .absent else backend.records.free backend.githash q)
  | "still" => LeanPlug.serve {backend with graph := fun m => return (← backend.graph m).map fun _ => .absent}
  | "shared" =>
    let first ← IO.mkRef none
    LeanPlug.serve {backend with answerer := fun m => do
      if let some a ← first.get then return .ok a
      let a? ← backend.answerer m
      if let .ok a := a? then first.set (some a)
      return a?}
  | _ => IO.eprintln s!"no fault is named {fault}"; return 2
