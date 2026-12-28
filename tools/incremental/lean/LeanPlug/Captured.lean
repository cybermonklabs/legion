import LeanPlug.Serve

/-!
# Builds that were captured

A capture holds, for each commit, a manifest (a line for each file: its path, size and SHA-256) and the records of every
module by their SHA-256. This reads one commit's state from them, with no source and no `.olean`.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System

namespace LeanPlug

/-- A module's files in a manifest, by SHA-256. -/
structure Captured where
  trace : String := ""
  contrib : String := ""
  olean : String := ""

def readManifest (path : FilePath) : IO (Std.HashMap Name Captured) := do
  let mut out : Std.HashMap Name Captured := {}
  for line in (← IO.FS.readFile path).splitOn "\n" do
    let [file, _, sha] := line.splitOn "\t" | continue
    let some i := (file.splitOn "lib/lean/")[1]? | continue
    let set (ext : String) (f : Captured → Captured) (out : Std.HashMap Name Captured) : Std.HashMap Name Captured :=
      match i.dropSuffix? ext with
      | none => out
      | some stem =>
        let name := (stem.toString.splitOn "/").foldl Name.str .anonymous
        out.insert name (f (out.getD name {}))
    out := set ".qtrace" ({· with trace := sha}) (set ".qcontrib" ({· with contrib := sha}) (set ".olean" ({· with olean := sha}) out))
  return out

/-- One state of the project: the records and the headers of the modules that were built, with all that they import. -/
structure World where
  tool : Tool
  records : Records
  headers : Std.HashMap Name Header
  graph : Graph

def World.load (tool : Tool) (contribs : FilePath) (tree : Std.HashMap Name Captured) : IO World := do
  let records ← Records.new tool.memo tool.records
  let mut headers : Std.HashMap Name Header := {}
  let mut loaded := #[]
  for (m, e) in tree do
    if e.contrib.isEmpty then continue
    let path := contribs / s!"{e.contrib}.qcontrib"
    let c ← match ← ((private% Lake.Build.Usage.Decide Lake.Usage.Memo.loadContrib) tool.memo path).run with
      | .ok c => pure c
      | .error r => throw <| IO.userError r.render
    unless c.contrib.module == m do throw <| IO.userError s!"{path} is the record of {c.contrib.module}, not of {m}"
    let f (part : String) : FilePath := s!"{m}.{part}"
    let files := if c.contrib.isModule then .module (f "olean") (f "olean.server") (f "olean.private") (f "ir.sig") (f "ir")
      else .legacy (f "olean")
    headers := headers.insert m {imports := c.contrib.imports, files, contrib := path}
    loaded := loaded.push (m, c)
  -- a module that failed has no record, and what is above it was not built again
  repeat
    let lost ← headers.toArray.filterMapM fun (m, h) => do
      for i in h.imports do
        unless headers.contains i.module || (← tool.memo.toolchainModule? tool.libDir tool.exact? i.module).isSome do return some m
      return none
    if lost.isEmpty then break
    headers := lost.foldl (·.erase ·) headers
  loaded := loaded.filter fun (m, _) => headers.contains m
  let outside := headers.fold (init := ({} : Std.HashSet Name)) fun s _ h =>
    h.imports.foldl (init := s) fun s i => if headers.contains i.module then s else s.insert i.module
  tool.addTo records outside.toArray fun _ => return none
  for (m, c) in loaded do records.put m c
  return {tool, records, headers, graph := ← Graph.new}

/-- What is below `m`. The capture has no toolchain and no `.olean` to check a record against, so nothing is refused. -/
def World.below (w : World) (m : Name) : IO Below := do
  let held ← w.records.held.get
  let nodes : Nodes := {
    inProject := fun m => return w.headers.contains m
    node? := fun m => return (held[m]?).map fun h =>
      {isModule := h.loaded.contrib.isModule, imports := h.loaded.contrib.imports, content := h.hex} }
  let some h := held[m]? | throw <| IO.userError s!"no record of {m}"
  w.graph.imported nodes (({} : Enc).str "leanplug" |>.str "graph" |>.bool h.loaded.contrib.isModule) h.loaded.contrib.imports

def World.closure (w : World) (m : Name) : IO Closure := do
  let some h := w.headers[m]? | throw <| IO.userError s!"no module {m}"
  let some held := (← w.records.held.get)[m]? | throw <| IO.userError s!"no record of {m}"
  let isModule := held.loaded.contrib.isModule
  let arts ← w.tool.importArts m (UsagePlan.importerLevel isModule) h.imports (w.headers[·]?)
  let setup : ModuleSetup := {name := m, isModule, importArts := arts, importArtsComplete := true}
  let source : ContribSource := fun n => do
    match (← w.records.held.get)[n]? with
    | some held => return held.loaded
    | none => w.tool.record arts n
  Closure.ofSetup setup source h.imports isModule

/-- The imports of `m`. -/
def World.imports (w : World) (m : Name) : Array Import := (w.headers[m]?).elim #[] (·.imports)

def World.answerer (w : World) (m : Name) (githash : String) : IO Answerer := do
  let c ← w.closure m
  w.records.answerer c githash (c.outside? w.tool.exact?)

/-- The toolchain at `root` with its index from `cache`, its githash, and what keeps the index for the next run. -/
def openTool (root cache : FilePath) : IO (Tool × String × IO Unit) := do
  let man ← ofExcept "the toolchain's manifest" <| ← Toolchain.readManifest root
  let store ← Store.ofDir (cache / "usage" / "v1") "."
  let index ← ToolchainIndex.load store.root root (.ok man) store.memo
  let tool ← Tool.new store.memo root man.exact?
  return (tool, man.githash, saveIndex store.root index store.memo)

end LeanPlug
