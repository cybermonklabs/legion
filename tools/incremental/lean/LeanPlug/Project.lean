import Lake
import Lake.Load.Workspace
import LeanPlug.Toolchain

/-!
# A Lake project without Lake's build

Lake loads the project's configuration and says which modules there are, how each is compiled and where its files go.
Everything here is Lake's own data: the setup and the identity of a compile are the ones that `lake build` makes, so a
module compiled through the engine has the bytes that `lake build` gives it. What Lake does not do here is to order, to
decide, to store or to restore.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System

namespace LeanPlug

/-- A module of the project as its source file is now. -/
structure Source where
  module : Lake.Module
  sha256 : Lake.Sha256
  size : Nat
  imports : Array Import
  isModule : Bool

structure Project where
  ws : Workspace
  records : Records
  store : Store
  admission : Except (FilePath × String) Admission
  tool : Tool
  compilerDigest : Lake.Sha256
  coreContribDigest : Lake.Sha256
  runtimeDigest : Option Lake.Sha256
  env : Array (String × String)
  /-- The toolchain's index as it was found. -/
  index : ToolchainIndexState
  sources : IO.Ref (Std.HashMap Name Source)

def Project.lean (p : Project) : LeanInstall := p.ws.lakeEnv.lean

/-- `path` as the engine names it: below the root, or whole. -/
def Project.name (p : Project) (path : FilePath) : String :=
  let root := p.ws.root.dir.toString ++ "/"
  if path.toString.startsWith root then (path.toString.drop root.length).toString else path.toString

/-- Loads the project in the current directory, and admits its toolchain, once. `cache` is where the toolchain's index
and its verification are kept between runs. -/
def Project.load (cache : FilePath) : IO Project := do
  let dir ← IO.currentDir
  let (elan?, lean?, lake?) ← findInstall?
  let some lean := lean? | throw <| IO.userError "no Lean toolchain is found"
  let lake := lake?.getD (LakeInstall.ofLean lean)
  let lakeEnv ← match ← (Env.compute lake lean elan?).toBaseIO with
    | .ok e => pure e
    | .error e => throw <| IO.userError s!"Lake's environment: {e}"
  let (ws?, log) ← (loadWorkspace {lakeEnv, wsDir := dir}).captureLog
  let some ws := ws?
    | throw <| IO.userError s!"Lake cannot load the project: {"; ".intercalate (log.entries.map (·.message)).toList}"
  let store ← Store.ofDir (cache / "usage" / "v1") dir
  let env := (← compileEnvOf lakeEnv.leanEnv lean.sysroot).push ("PATH", leanCompilePath lean.lean)
  let runtime ← BaseIO.asTask (prio := .dedicated) (measureRuntime lean.lean env)
  let run (args : IO.Process.SpawnArgs) : IO IO.Process.Output := IO.Process.output {args with stdin := .null}
  let pin ← Toolchain.admitPinned lean.sysroot (cache / "usage" / "toolchain-verified") run
  let manifest := match pin with
    | .ok pin => .ok pin.manifest
    | .error (file, why) => .error s!"{file}: {why}"
  let man ← ofExcept "the toolchain's manifest" <| ← Toolchain.readManifest lean.sysroot
  let some compilerDigest := Sha256.ofHex? (← ofExcept "the compiler's digest" <| ← Toolchain.readCompilerDigest lean.sysroot)
    | throw <| IO.userError "the compiler's digest is no SHA-256"
  let index ← ToolchainIndex.load store.root lean.sysroot manifest store.memo
  let tool ← Tool.new store.memo lean.sysroot man.exact?
  return {
    ws, store, tool, admission := Admission.ofStart pin, compilerDigest, env
    records := ← Records.new store.memo tool.records
    coreContribDigest := Lake.Usage.coreContribDigest man.paths man.exact?
    runtimeDigest := (← IO.wait runtime).bind Sha256.ofHex?
    index, sources := ← IO.mkRef {} }

/-- Reads the source of `m`, if it changed since it was last read. -/
def Project.readSource (p : Project) (m : Lake.Module) : IO Source := do
  let sha256 ← p.store.memo.sha256File m.leanFile
  if let some s := (← p.sources.get)[m.name]? then
    if s.sha256 == sha256 then return s
  let text ← IO.FS.readFile m.leanFile
  let header ← Lean.parseImports' text m.leanFile.toString
  return {module := m, sha256, size := text.utf8ByteSize, imports := header.imports, isModule := header.isModule}

/-- The modules of the project's libraries, with every module of the workspace that they import. -/
def Project.readSources (p : Project) : IO (Std.HashMap Name Source) := do
  let mut todo := #[]
  for lib in p.ws.root.leanLibs do todo := todo ++ (← lib.getModuleArray)
  let mut out : Std.HashMap Name Source := {}
  repeat
    let some m := todo.back? | break
    todo := todo.pop
    if out.contains m.name then continue
    let s ← p.readSource m
    out := out.insert m.name s
    for i in s.imports do
      if let some m := p.ws.findModule? i.module then todo := todo.push m
  p.sources.set out
  let outside := out.fold (init := ({} : Std.HashSet Name)) fun s _ src =>
    src.imports.foldl (init := s) fun s i => if out.contains i.module then s else s.insert i.module
  p.tool.addTo p.records outside.toArray
  return out

/-- Keeps the toolchain's index for the next run, if this one read more of the toolchain than was in it. -/
def Project.save (p : Project) : IO Unit :=
  discard <| ToolchainIndex.save p.store.root p.index p.store.memo

def Project.source (p : Project) (m : Name) : IO Source := do
  let some s := (← p.sources.get)[m]? | throw <| IO.userError s!"the project has no module {m}"
  return s

/-- The files of a module that its importers load. -/
def files (s : Source) : UsagePlan.SlotFiles FilePath :=
  let m := s.module
  if s.isModule then .module m.oleanFile m.oleanServerFile m.oleanPrivateFile m.irSigFile m.irFile
  else .legacy m.oleanFile

/-- The setup that `lake build` gives the compile of `s` (`Lake.mkModuleSetup`). -/
def Project.setup (p : Project) (s : Source) : IO ModuleSetup := do
  let sources ← p.sources.get
  let m := s.module
  let options := m.leanOptions
  let level := UsagePlan.importerLevel s.isModule
    (UsagePlan.importsAtServerLevel s.isModule options (m.weakLeanArgs ++ m.leanArgs))
  let arts ← p.tool.importArts m.name level s.imports fun n => (sources[n]?).map fun s =>
    {imports := s.imports, files := files s, contrib := s.module.qcontribFile}
  let static : UsagePlan.StaticSetup := {name := m.name, level, package? := m.pkg.id?, options}
  return {static.toSetup arts #[] #[] with importArtsComplete := true}

/-- Why this plug-in does not compile `m` as Lake does, if it does not. -/
def unsupported? (s : Source) : Option String :=
  let m := s.module
  if m.shouldPrecompile || m.shouldPrecompileImports then some "its library is compiled to native code that Lean loads"
  else if !m.dynlibs.isEmpty || !m.plugins.isEmpty then some "its library loads native code"
  else if s.isModule && m.postponeCompile then some "its code is generated by a second program"
  else none

/-- What `lake build` writes of the compile of `s` (`Lake.Module.compileSpec`). -/
def Project.spec (p : Project) (s : Source) : IO CompileSpec := do
  let m := s.module
  let setup ← p.setup s
  let sourceName := (FilePath.join "." (relPathFrom m.pkg.dir m.leanFile)).toString
  let mut contribDigests : NameMap Lake.Sha256 := {}
  let held ← p.records.held.get
  for (n, a) in setup.importArts do
    let d? := if a.origin? == some .toolchain then p.tool.exact? (toolchainRel n "qcontrib") >>= Sha256.ofHex?
      else (held[n]?).map (·.loaded.sha256)
    if let some d := d? then contribDigests := contribDigests.insert n d
  let flags := m.weakLeanArgs ++ m.leanArgs ++ #["--reads=reads.json", "--qtrace=qtrace", "--qcontrib=qcontrib",
    "--qtimes=qtimes", sourceName, "-o", "olean", "-i", "ilean", "-c", "c", "--setup", "setup.json", "--json"]
  let leanPath := p.ws.leanPath
  return {
    module := m.name, sourcePath := m.leanFile, sourceName, source := {sha256 := s.sha256, size := s.size}
    isModule := s.isModule
    isPrelude := !(s.imports[0]? == some {module := `Init} && s.imports[1]? == some {module := `Init, isMeta := true})
    precompile := false, imports := s.imports, setup, leanPath := leanPath.toArray, leanFlags := flags
    env := (p.env.push ("LEAN_PATH", leanPath.toString)).qsort (·.1 < ·.1), plugins := #[], dynlibs := #[]
    compilerDigest := p.compilerDigest, coreContribDigest := p.coreContribDigest, toolchainGithash := p.lean.githash
    toolchainDigest := p.compilerDigest.hex, release := Lean.versionStringCore, toolchainRoot := p.lean.sysroot
    runtimeDigest := p.runtimeDigest, platform := System.Platform.target, contribDigests }

/-- What a module sees now, or why that cannot be said. The records of the modules that it sees are read again if their
files changed. -/
def Project.closure (p : Project) (s : Source) : IO (Except Reason (CompileSpec × Closure)) := do
  let refuse (rule : Rule) (detail : String) := .error {rule, detail}
  let adm ← match p.admission with
    | .ok adm => pure adm
    | .error (file, why) => return refuse .toolchainUnverified s!"{file}: {why}"
  if let some why := unsupported? s then return refuse .ineligible why
  if p.runtimeDigest.isNone then return refuse (.uncacheable .runtime) "a mapping of the runtime was not matched"
  let spec ← p.spec s
  let failure ← IO.mkRef none
  match ← (Closure.ofSetup spec.setup (contribSource spec p.store failure) spec.imports spec.isModule).toBaseIO with
  | .error e => return .error ((← failure.get).getD {rule := .binding, detail := toString e})
  | .ok c =>
    match ← (checkClosure spec p.store adm c .disk (← mayBeStrict spec)).run with
    | .ok () => return .ok (spec, c)
    | .error r => return .error r

/-- Reads the record of module `m` again if its file changed. -/
def Project.readRecord (p : Project) (m : Name) : IO Unit := do
  let s ← p.source m
  match ← ((private% Lake.Build.Usage.Decide Lake.Usage.Memo.loadContrib) p.store.memo s.module.qcontribFile).run with
  | .ok loaded => p.records.put m loaded
  | .error _ => p.records.put m none

def Project.answerer (p : Project) (spec : CompileSpec) (c : Closure) : BaseIO Answerer :=
  Answerer.ofClosure c spec.toolchainGithash p.store.memo p.tool.exact?

end LeanPlug
