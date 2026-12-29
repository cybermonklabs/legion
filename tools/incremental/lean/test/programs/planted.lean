import LeanPlug

/-!
The plug-in with one thing left out on purpose, to show that the tests can fail: `planted FAULT CACHE`.

- `order`: what a module sees forgets the order of the imports.
- `flags`: what a module sees forgets how each module is imported.
- `empty`: what a module sees forgets the modules that declare nothing.
- `code`: what a module sees forgets the records of the modules of which it has names from the code (`givesMore`).
- `loaded`: what a module sees forgets which of its imports loaded each module (`loadedByImports`).
- `deaf`: the answer for all to a name is always the same, whatever the project gives under it.
- `deaf=KIND`: the same for the questions of one of Lake's kinds.
- `stale`: `records`, on which the answers for all rest, never changes.
- `still`: the graph below a module, on which what it sees rests, never changes.
- `blind`: what a module asks where Lean lost track of its reads, all that is below it, never changes.
- `shared`: every module gets the answers of the module that asked first.
- `trusting`: nobody looks whether a file of the toolchain was written while a module compiled.
- `runtime`: no fault of the plug-in. Between its start and the compiles, Lean's runtime became another one.
- `late`: no fault. The last write of a module comes right before the line that it ended.
- `unwaited`: the same, and the line does not wait until the clock of the file system has moved past that write.
-/

open Lean Lean.ModuleUsage Lake.Usage LeanPlug

def main (args : List String) : IO UInt32 := do
  let [fault, cache] := args | IO.eprintln "usage: planted FAULT CACHE"; return 2
  let project ← Project.load cache
  let backend := project.backend
  let deafTo (kinds : List String) : IO UInt32 :=
    let answer (q : Question) : BaseIO Digest :=
      if kinds.contains q.kind.label then return .absent else backend.records.free backend.githash q
    serve backend (forAll := return answer)
  -- what a module sees with its closure changed. Without its imports it doesn't say which of them loaded a module, from which
  -- the engine could still see what is left out
  let blurred (change : Array ClosureModule → Array ClosureModule) : IO UInt32 :=
    serve backend fun s => standpoint {s with imports := #[], closure := {s.closure with modules := change s.closure.modules}}
  let writesLate (c : Compiled) : Compiled := {c with settle := do
    c.settle
    let some (_, .arr #[.str place, .str path]) := c.outputs.find? (·.1 == "log") | throw <| IO.userError "it has no messages"
    let some (_, dir) := backend.places.find? (·.1 == place) | throw <| IO.userError s!"no place is named {place}"
    let file : System.FilePath := (dir : System.FilePath) / path
    IO.FS.writeFile file (← IO.FS.readFile file)}
  match fault with
  | "order" => blurred fun ms => ms.qsort (Name.quickLt ·.name ·.name)
  | "flags" => blurred fun ms => ms.map fun m =>
      {m with importAll := true, isExported := true, isMeta := true, irPhases := .all, hasData := true, hasIR := true}
  | "empty" => blurred fun ms => ms.filter fun m => m.loaded.head.declared.size != 0
  | "loaded" => serve backend fun s => standpoint {s with imports := #[]}
  | "code" =>
    let without (m : ClosureModule) : ClosureModule := if givesMore m then {m with hasData := true, hasIR := false} else m
    serve backend fun s => standpoint {s with closure := {s.closure with modules := s.closure.modules.map without}}
  | "deaf" => deafTo ["resolve", "const"]
  | "stale" => serve backend (digest := return .absent)
  | "still" => serve {backend with below := fun m => return (← backend.below m).map fun b => {b with graph := .absent}}
  | "blind" => serve {backend with
      below := fun m => return (← backend.below m).map fun b => {b with deep := .absent}
      run := fun m => do
        let c ← backend.run m
        return {c with below? := c.below?.map fun _ => .absent}}
  | "trusting" => serve {backend with otherLean? := pure none}
  | "runtime" => serve {project with runtimeDigest := Lake.Sha256.ofHex? ("".pushn 'a' 64)}.backend
  | "late" => serve {backend with run := fun m => return writesLate (← backend.run m)}
  | "unwaited" => serve {backend with run := fun m => return {writesLate (← backend.run m) with wait := pure ()}}
  | "shared" =>
    let first ← IO.mkRef none
    serve {backend with answerer := fun m => do
      if let some a ← first.get then return .ok a
      let a? ← backend.answerer m
      if let .ok a := a? then first.set (some a)
      return a?}
  | _ =>
    let some kind := fault.dropPrefix? "deaf=" | IO.eprintln s!"no fault is named {fault}"; return 2
    unless kinds.contains kind.toString do IO.eprintln s!"Lake has no kind {kind}"; return 2
    deafTo [kind.toString]
