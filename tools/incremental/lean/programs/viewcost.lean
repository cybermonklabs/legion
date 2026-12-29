import LeanPlug.Captured

/-!
# What it costs to find what each module sees

`viewcost TOOLCHAIN CACHE CONTRIBS MANIFEST`: for every module of a captured commit, one after the other in one thread,
the time of the two ways to say what it sees: from its imports alone (`Graph.imported`), and by its whole closure, step
for step. It also checks that two modules with one graph have one standpoint.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System LeanPlug

def main (args : List String) : IO UInt32 := do
  let [toolchain, cache, contribs, manifest] := args
    | IO.eprintln "usage: viewcost TOOLCHAIN CACHE CONTRIBS MANIFEST"; return 2
  let (tool, githash, finish) ← openTool toolchain cache
  let tree ← readManifest manifest
  let r0 ← IO.monoNanosNow
  for (_, e) in tree do
    unless e.contrib.isEmpty do
      discard <| ((private% Lake.Build.Usage.Decide Lake.Usage.Memo.loadContrib) tool.memo
        (FilePath.mk contribs / s!"{e.contrib}.qcontrib")).run
  let t0 ← IO.monoNanosNow
  -- the toolchain's index is kept for the next run, and made anew by each new build of this program: time the second run
  tool.addTo (← Records.new tool.memo tool.records) #[`Init, `Lean] fun _ => return none
  finish
  let t1 ← IO.monoNanosNow
  let w ← World.load tool contribs tree
  let t2 ← IO.monoNanosNow
  w.records.index
  let names := (w.headers.toArray.map (·.1)).qsort Name.quickLt
  let start ← IO.monoNanosNow
  let mut graphs := #[]
  for m in names do graphs := graphs.push (← w.below m).graph
  let below := (← IO.monoNanosNow) - start
  IO.println s!"{names.size} records read and decoded in {(t0 - r0) / 1000000} ms, the toolchain's index took {(t1 - t0) / 1000000} ms, the records {(t2 - t1) / 1000000} ms to take in and {(start - t2) / 1000000} ms to index; the graph of all in {below / 1000000} ms"
  (← IO.getStdout).flush
  let mut entries := 0
  let mut largest := 0
  let mut files := 0
  let mut walk := 0
  let mut answerer := 0
  let mut view := 0
  let mut seen : Std.HashMap String String := {}
  let mut other := 0
  for m in names, graph in graphs do
    let some h := w.headers[m]? | continue
    let some held := (← w.records.held.get)[m]? | continue
    let isModule := held.loaded.contrib.isModule
    let t0 ← IO.monoNanosNow
    let arts ← w.tool.importArts m (UsagePlan.importerLevel isModule) h.imports (w.headers[·]?)
    let t1 ← IO.monoNanosNow
    let setup : ModuleSetup := {name := m, isModule, importArts := arts, importArtsComplete := true}
    let all ← w.records.held.get
    let c ← Closure.ofSetup setup (fun n => match all[n]? with
      | some held => return held.loaded
      | none => w.tool.record arts n) h.imports isModule
    let t2 ← IO.monoNanosNow
    let a ← w.records.answerer c githash (c.outside? w.tool.exact?)
    let t3 ← IO.monoNanosNow
    let point := (standpoint {imports := w.imports m, closure := c, outside? := a.outside?}).hex
    let t4 ← IO.monoNanosNow
    match seen[graph.hex]? with
    | none => seen := seen.insert graph.hex point
    | some p => if p != point then other := other + 1
    entries := entries + c.modules.size
    largest := max largest c.modules.size
    files := files + (t1 - t0)
    walk := walk + (t2 - t1)
    answerer := answerer + (t3 - t2)
    view := view + (t4 - t3)
  let s (ns : Nat) : String := s!"{ns / 1000000} ms"
  let points := seen.fold (init := ({} : Std.HashSet String)) fun s _ p => s.insert p
  IO.println s!"{entries} entries in the closures, the largest {largest}; {seen.size} graphs, {points.size} standpoints; {other} modules with the graph of another one and not its standpoint"
  IO.println s!"files of the imports {s files}, Lake's walk {s walk}, Lake's answerer {s answerer}, the digest {s view}"
  IO.println s!"by closure in all {s (files + walk + answerer + view)}, {(files + walk + answerer + view) / (max names.size 1) / 1000} µs for each module"
  return if other == 0 then 0 else 1
