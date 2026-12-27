import LeanPlug.Captured

/-!
# Captured builds as a plug-in

`captured TOOLCHAIN CACHE CONTRIBS TRACES MANIFEST UNITS`: the plug-in for one captured commit. Its units are the modules
that the file `UNITS` names, one a line, as far as `TRACES` has the trace of their compile. It answers from the commit's contribution records, and to run a module is to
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
  let file (m : Name) : FilePath := FilePath.mk traces / s!"{(tree.getD m {}).trace}.qtrace"
  let units ← named.toArray.filterM fun m => do return tree.contains m && (← (file m).pathExists)
  let known : Std.HashSet Name := units.foldl (·.insert ·) {}
  let recent : Recent Closure ← IO.mkRef #[]
  let answerers : Recent Answerer ← IO.mkRef #[]
  let closure (m : Name) : IO Closure := do recent.get m (← w.below m).deep (w.closure m)
  let identity (m : Name) : IO String := do
    match ← decodeFileHead (file m) Trace.decodeHead? with
    | .ok h => return hexOfBytes h.identity
    | .error e => throw <| IO.userError s!"the trace of {m}: {e}"
  serve {
    records := w.records, githash
    units := return units.map fun m => (m, ((w.headers[m]?).elim #[] (·.imports)).map (·.module) |>.filter known.contains)
    asks := fun m => return #[own "compile" m.toString]
    identity := fun m => some <$> identity m
    graph := fun m => return .ok (← w.below m).graph
    sources := fun _ => return #[]
    sees := fun m => do let c ← closure m; return .ok (c, c.outside? tool.exact?)
    answerer := fun m => do
      return .ok (← answerers.get m (← w.below m).deep do w.records.answerer (← closure m) githash tool.exact?)
    run := fun m => do
      let t ← ofExcept s!"the trace of {m}" (Trace.decode? (← IO.FS.readBinFile (file m)))
      return {
        questions := t.questions, texts := #[("olean", (tree.getD m {}).olean)]
        -- as `Project.compile` does, for a module that is not strict, which the capture does not say
        missing := ((private% Lake.Build.Usage.Decide Lake.Usage.refusingFlags) false t).map fun (f, why) => s!"{f.label}: {why}" } }
