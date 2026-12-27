import LeanPlug.Captured

/-!
# Captured builds as a plug-in

`captured TOOLCHAIN CACHE CONTRIBS TRACES MANIFEST UNITS`: the plug-in for one captured commit. Its units are the modules
that the file `UNITS` names, one a line. It answers from the commit's contribution records, and to run a module is to
give the trace that the capture has of its compile. So two runs of the engine on two neighbouring commits, with one
store, decide a real change as the engine decides it, with no compile.
-/

open Lean Lean.ModuleUsage Lake.Usage System LeanPlug

def main (args : List String) : IO UInt32 := do
  let [toolchain, cache, contribs, traces, manifest, units] := args
    | IO.eprintln "usage: captured TOOLCHAIN CACHE CONTRIBS TRACES MANIFEST UNITS"; return 2
  let (tool, githash, finish) ← openTool toolchain cache
  let tree ← readManifest manifest
  let w ← World.load tool contribs tree
  finish
  let named := (← IO.FS.readFile units).splitOn "\n" |>.filter (!·.isEmpty) |>.map (·.toName)
  let units := named.toArray.filter tree.contains
  let known : Std.HashSet Name := units.foldl (·.insert ·) {}
  let answerers ← IO.mkRef ({} : Std.HashMap Name Answerer)
  let trace (m : Name) : IO ByteArray := IO.FS.readBinFile (FilePath.mk traces / s!"{(tree.getD m {}).trace}.qtrace")
  let identity (m : Name) : IO String := do
    match ← decodeFileHead (FilePath.mk traces / s!"{(tree.getD m {}).trace}.qtrace") Trace.decodeHead? with
    | .ok h => return hexOfBytes h.identity
    | .error e => throw <| IO.userError s!"the trace of {m}: {e}"
  serve {
    records := w.records, githash
    units := return units.map fun m => (m, ((w.headers[m]?).elim #[] (·.imports)).map (·.module) |>.filter known.contains)
    asks := fun m => return #[own "compile" m.toString]
    identity := fun m => some <$> identity m
    seen := fun m => do
      if let some a := (← answerers.get)[m]? then return .ok a
      let a ← w.answerer m githash
      answerers.modify (·.insert m a)
      return .ok a
    run := fun m => do
      let t ← ofExcept s!"the trace of {m}" (Trace.decode? (← trace m))
      return {
        questions := t.questions, texts := #[("olean", (tree.getD m {}).olean)]
        missing := t.flags.map fun (f, why) => s!"{f.label}: {why}" } }
