import Lake
import LeanPlug.Sees

/-!
# The toolchain, and the setup of a compile

What a module loads from the toolchain and from its own project, as `lake build` hands it to `lean`. This is Lake's own
walk (`Lake.walkSlots`, `Lake.mkModuleSetup`) over data that the caller has.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System

namespace LeanPlug

/-- The toolchain's modules and their records. -/
structure Tool where
  memo : Memo
  root : FilePath
  /-- The SHA-256 that the toolchain's manifest lists for a file. -/
  exact? : String → Option String
  /-- The toolchain modules that are in the index. -/
  indexed : IO.Ref (Std.HashSet Name)
  /-- Their records, by SHA-256 (`Records.toolchain`). -/
  records : IO.Ref (Std.HashSet String)
  /-- The entries of the toolchain modules that some set of imports reaches. -/
  reached : IO.Ref (Std.HashMap (Array Name) (NameMap ImportArtifacts))
  /-- Why the toolchain's modules may not be read, by Lake's own check, if so. -/
  refusal : IO.Ref (Option Reason)

def Tool.new (memo : Memo) (root : FilePath) (exact? : String → Option String) : BaseIO Tool :=
  return {memo, root, exact?, indexed := ← IO.mkRef {}, records := ← IO.mkRef {}, reached := ← IO.mkRef {}, refusal := ← IO.mkRef none}

def Tool.libDir (t : Tool) : FilePath := t.root / "lib" / "lean"

def ofExcept (what : String) : Except String α → IO α
  | .ok a => return a
  | .error e => throw <| IO.userError s!"{what}: {e}"

/-- The record at `path`, whole. -/
def _root_.Lake.Usage.Memo.held (memo : Memo) (path : FilePath) : IO Held := do
  let act : ExceptT Reason IO Held := do
    let loaded ← (private% Lake.Build.Usage.Decide Lake.Usage.Memo.loadContrib) memo path
    return {loaded, contrib := ← memo.whole loaded, hex := loaded.sha256.hex}
  match ← act.run with
  | .ok held => return held
  | .error r => throw <| IO.userError r.render

/-- The record of a toolchain module, of which the memo then has the whole. -/
def Tool.record (t : Tool) (arts : NameMap ImportArtifacts) (m : Name) : IO LoadedContrib := do
  let some path := (arts.find? m).bind (·.contrib?) | throw <| IO.userError s!"the toolchain has no record of {m}"
  let some sha256 := t.exact? (toolchainRel m "qcontrib") >>= Sha256.ofHex?
    | throw <| IO.userError s!"the toolchain's manifest lists no record of {m}"
  let act : ExceptT Reason IO LoadedContrib := do
    let loaded ← (private% Lake.Build.Usage.Decide Lake.Usage.Memo.loadToolchain) t.memo (t.libDir / path) sha256
    -- not `Memo.whole`, which reads one record after the other
    discard <| (private% Lake.Build.Usage.Delta Lake.Usage.Memo.readWhole) t.memo loaded
    return loaded
  match ← act.run with
  | .ok loaded => return loaded
  | .error r => throw <| IO.userError r.render

/-- The entries of the toolchain modules that `roots` reach, as Lake's `toolchainImportArts` finds them. -/
def Tool.arts (t : Tool) (roots : Array Name) : IO (NameMap ImportArtifacts) := do
  let key := (roots.qsort Name.quickLt).eraseReps
  if let some arts := (← t.reached.get)[key]? then return arts
  let mut todo := key
  let mut out : NameMap ImportArtifacts := {}
  repeat
    let some n := todo.back? | break
    todo := todo.pop
    if out.contains n then continue
    let some tm ← t.memo.toolchainModule? t.libDir t.exact? n
      | throw <| IO.userError s!"no module of the project or the toolchain is named {n}"
    out := out.insert n {toArrays := tm.arts, contrib? := tm.contrib?, origin? := some .toolchain}
    todo := todo ++ tm.imports.map (·.module)
  t.reached.modify (·.insert key out)
  return out

/-- Puts the toolchain modules that `roots` reach into the index of `r`, so that it knows which names of the project the
toolchain declares too, and checks each of them with `check` (`Lake.Usage.checkClosure`). -/
def Tool.addTo (t : Tool) (r : Records) (roots : Array Name) (check : Closure → IO (Option Reason)) : IO Unit := do
  -- a name that nobody has fails the module that imports it (`Tool.arts`), and no other
  let new ← roots.filterM fun n => return !n.isAnonymous && (← t.memo.toolchainModule? t.libDir t.exact? n).isSome
  if ← new.allM fun n => return (← t.indexed.get).contains n then return
  let arts ← t.arts new
  let setup : ModuleSetup := {name := `toolchain, importArts := arts, importArtsComplete := true}
  let names := arts.foldl (init := #[]) fun names n _ => names.push n
  let part := names.size / 32 + 1
  let read ← (Array.range 32).mapM fun i => IO.asTask (prio := .dedicated) do
    for n in names.extract (i * part) ((i + 1) * part) do discard <| t.record arts n
  for r in read do IO.ofExcept (← IO.wait r)
  let c ← Closure.ofSetup setup (fun m => t.record arts m) (new.map ({module := ·})) false
  r.addToolchain c
  let why? ← check c
  t.refusal.modify (· <|> why?)
  t.indexed.modify fun s => c.modules.foldl (init := s) (·.insert ·.name)

/-- The header of a module as its importers follow it. -/
structure Header where
  imports : Array Import
  files : SlotFiles FilePath
  contrib : FilePath

/-- The entries of the project modules that the imports `imports` of the module `self` reach, each with the parts that
Lake hands a compile. `headers` gives those modules. -/
def ownArts (self : Name) (level : ImporterLevel) (imports : Array Import) (headers : Name → Option Header) :
    NameMap ImportArtifacts :=
  let target (i : Import) : Option Name := (headers i.module).map fun _ => i.module
  let walk : SlotWalk Id Name Import ImportArtifacts := {
    name := id, imports := fun m => pure ((headers m).elim #[] (·.imports)), target
    importAll := (·.importAll), isExported := (·.isExported), isMeta := (·.isMeta)
    slot := fun m all => pure <| .ofArrays <| (headers m).elim #[] (·.files.slot all)
    kind := fun arts => slotKind arts.toArrays
    hand := fun h arts =>
      match h.rows? arts.olean?.toArray arts.oleanServer?.toArray arts.irSig?.toArray arts.irParts with
      | some rows => .ofArrays rows
      | none => arts }
  let found := Id.run <| walkSlots walk level .build <|
    imports.filterMap fun i => DirectImport.ofMention? self i (target i)
  found.foldl (init := {}) fun arts n a =>
    arts.insert n {a with contrib? := (headers n).map (·.contrib), origin? := some .workspace}

/-- Every module that the module `self` with these imports loads, as `lake build` hands it: the project's, which
`headers` gives, and the toolchain's. -/
def Tool.importArts (t : Tool) (self : Name) (level : ImporterLevel) (imports : Array Import)
    (headers : Name → Option Header) : IO (NameMap ImportArtifacts) := do
  let own := ownArts self level imports headers
  let outside (roots : Std.HashSet Name) (is : Array Import) : Std.HashSet Name :=
    is.foldl (init := roots) fun roots i => if (headers i.module).isSome then roots else roots.insert i.module
  let roots := own.foldl (init := outside {} imports) fun roots n _ => (headers n).elim roots (outside roots ·.imports)
  return own.foldl (init := ← t.arts roots.toArray) fun arts n a => arts.insert n a

/-- The files of the toolchain at `root`, each with the stamp that it has in `text`, the text of a `.verified` file. -/
def stampsIn (root : FilePath) (text : String) : Array (FilePath × String) :=
  (text.splitOn "\n").toArray.filterMap fun line =>
    let fields := line.splitOn "\t"
    if fields.length < 6 then none else some (root / (fields[5]! : String), "\t".intercalate (fields.take 5))

/-- One of these files that has another stamp now. -/
def rewritten? (stamps : Array (FilePath × String)) : IO (Option FilePath) := do
  let part := stamps.size / 16 + 1
  let looks ← (Array.range 16).mapM fun i => IO.asTask do
    for (file, stamp) in stamps.extract (i * part) ((i + 1) * part) do
      if (← Toolchain.stampOf file) != some stamp then return some file
    return none
  return (← looks.mapM fun look => do IO.ofExcept (← IO.wait look)).findSome? id

/-- What is known of the toolchain when the plug-in starts. -/
structure Admitted where
  /-- The toolchain for Lake's checks, or the file that stands against it, and why. -/
  admission : Except (FilePath × String) Admission
  manifest : Except String Toolchain.Manifest
  /-- Why it is another toolchain than its manifest says, if it is. `lake build` then compiles every module and keeps none. -/
  other? : Option String := none
  /-- The stamps that its files had, if they are the ones of the manifest. -/
  stamps : Array (FilePath × String) := #[]

/-- As `Admission.ofStart` makes it. -/
def admissionOf (root : FilePath) (m : Toolchain.Manifest) : Admission :=
  (private% Lake.Build.Usage.Store Lake.Usage.Admission.mk) root m.exact? <| Thunk.mk fun _ =>
    m.paths.foldl (init := {}) fun all p => if p.endsWith ".qcontrib" then (m.exact? p).elim all (all.insert · p) else all

/-- Admits the toolchain at `root`, whose manifest is `listed`. Lake trusts no file that has another stamp than it had when all
files were compared with the manifest, until somebody runs `lean --verify-toolchain`. But a file that was written again can
have the bytes that it had, so then this compares all files again, and keeps their new stamps in `dir`: once for each time
that one was written. `dir` also keeps the name of a file with other bytes, which is looked at first the next time. -/
def admit (root dir : FilePath) (listed : Toolchain.Manifest) : IO Admitted := do
  let real := (← (IO.FS.realPath root).toBaseIO).toOption.getD root
  let (stamps, other) := (dir / s!"{hash real.toString}.again", dir / s!"{hash real.toString}.other")
  let refused (file : FilePath) (why : String) : Admitted := {admission := .error (file, why), manifest := .error s!"{file}: {why}"}
  let refusedOrOther (file : FilePath) (why : String) : IO Admitted := do
    let some sha256 := listed.exact? (file.toString.drop (root.toString.length + 1)).toString | return refused file why
    let isOther ← match ← (Toolchain.fileSha256 file).toBaseIO with
      | .ok now => pure (Toolchain.hex now != sha256)
      | .error _ => pure !(← file.pathExists)
    unless isOther do return refused file why
    IO.FS.createDirAll dir
    -- below the root, which has another name for whoever comes by another link
    IO.FS.writeFile other (file.toString.drop (root.toString.length + 1)).toString
    return {refused file why with other? := some s!"{file} is not the file that the toolchain's manifest lists"}
  if let .ok file ← (IO.FS.readFile other).toBaseIO then
    let found ← refusedOrOther (root / file) "it is not the file that the manifest lists"
    if found.other?.isSome then return found
    -- another plug-in that starts now may have removed it
    discard (IO.FS.removeFile other).toBaseIO
  let run (args : IO.Process.SpawnArgs) : IO IO.Process.Output := IO.Process.output {args with stdin := .null}
  let first ← Toolchain.admitPinned root dir run
  let (file, why) ← match first with
    | .ok pin => return {admission := Admission.ofStart first, manifest := .ok pin.manifest, stamps := stampsIn root pin.text}
    | .error e => pure e
  let again (text : String) : IO (Except (FilePath × String) Admitted) := do
    return (← Toolchain.admitText root stamps text).map fun m =>
      {admission := .ok (admissionOf root m), manifest := .ok m, stamps := stampsIn root text}
  if let .ok text ← (IO.FS.readFile stamps).toBaseIO then
    if let .ok admitted ← again text then return admitted
  let found ← refusedOrOther file why
  if found.other?.isSome then return found
  match ← Toolchain.verifiedLines root run with
  | .error (file, why) => refusedOrOther file why
  | .ok lines =>
    IO.FS.createDirAll dir
    Toolchain.writeVerified lines stamps
    match ← again ("\n".intercalate lines.toList ++ "\n") with
    | .ok admitted => return admitted
    | .error (file, why) => return refused file why

end LeanPlug
