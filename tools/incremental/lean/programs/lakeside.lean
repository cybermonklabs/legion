import Lake
import Lake.Load.Workspace
import LeanPlug.Install

/-!
# `lakeside CACHE`: what Lake knows of the project in the current directory, for the plug-in in Rust

It reads one line of JSON for each request on standard input and writes one line of JSON for each reply. It ends when its
input ends. Three requests:

- `{"load": null}`: everything that does not depend on the content of a source or on another module's record. The
  project and its toolchain, each library with what its modules share, and each module that `lake build` could reach:
  its name, library and files. A module is listed under the library in which Lake finds it (`Workspace.findModule?`),
  or under the library of the default target that names it, as `lake build` takes it. The toolchain's modules with their
  imports are in a file below `CACHE`, made once for each toolchain.
- `{"load": "short"}`: the same for a reader that forms most values of the modules itself. Two long texts stand behind the line
  of JSON, and it says how many bytes each has (`behind`): the list of the toolchain's files, and the modules, each on a line of
  its own (`linesOf`). A check compares the two.
- Either of them with `"build": [target, …]` also says what `lake build` builds for these targets (`named`), which a person gives
  on the command line, and which of them are neither a module nor a library (`named_others`).
- `{"headers": [path, …]}`: the header of each source, by Lean's own reader (`Lean.parseImports'`), with the SHA-256 and
  size of the text that it read.

A reply that failed is `{"error": text}`. Nothing here compiles or decides: the plug-in does that, with Lake's rules.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System LeanPlug

namespace LakeSide

/-- The format of the file of the toolchain's modules. -/
def graphVersion : Nat := 2

/-- The components of a module's name as the compile identity holds them (`Lake.Usage.componentsJson`): strings as
strings, numbers as numbers. -/
def componentsOf (n : Name) : Json :=
  .arr <| n.components.toArray.map fun
    | .str _ s => .str s
    | .num _ k => toJson k
    | .anonymous => .null

/-- `path` from the project's root, or whole where it is not below it. -/
def relName (root : FilePath) (path : FilePath) : String :=
  let r := root.toString ++ "/"
  if path.toString.startsWith r then (path.toString.drop r.length).toString else path.toString

/-- Where the compiles of a package write, each in a directory of its own, before their files are put in place. -/
def stages (pkg : Package) : FilePath := pkg.buildDir / "leanplug"

/-- The file or directory that `key`, which the library `lib` needs, stands for. The engine asks for it itself where a
compile reads it. Every other target has to be built first. -/
def inputPath? (ws : Workspace) (lib : LeanLib) (key : PartialBuildKey) : Option FilePath := do
  let (p, t) ← match key with
    | .packageTarget p t | .facet (.packageTarget p t) _ => some (p, t)
    | _ => none
  let pkg ← if p.isAnonymous then some lib.pkg else ws.findPackageByName? p
  (pkg.findConfigTarget? InputFile.configKind t).map InputFile.path <|>
    (pkg.findConfigTarget? InputDir.configKind t).map InputDir.path

/-- The two directories in which `pkg` has the files of its modules, each with the name of its place
(`tools/incremental/engine/src/place.rs`). The settings `buildDir`, `leanLibDir` and `irDir` move them. Lake finds a
result whatever the directory is, and with places the engine does too. -/
def placesOf (pkg : Package) : Array (String × FilePath) :=
  #[(s!"lib {pkg.keyName}", pkg.leanLibDir), (s!"ir {pkg.keyName}", pkg.irDir)]

/-- What `lake build` builds when it is given no target: the modules of its libraries and the roots of its programs,
each with the library that the target names, and what it makes beside modules. -/
def defaults (ws : Workspace) : IO (Array Lake.Module × Array String) := do
  let root := ws.root
  let mut mods := #[]
  let mut others := #[]
  for t in root.defaultTargets do
    if let some lib := root.findLeanLib? t then
      mods := mods ++ (← lib.getModuleArray)
      others := others ++ (lib.defaultFacets.filter (· != LeanLib.leanArtsFacet)).map fun f => s!"{f} of {t}"
    else if let some exe := root.findLeanExe? t then
      mods := mods.push exe.root
      others := others.push s!"the program {t}"
    else if (root.findTargetDecl? t).isSome then
      others := others.push t.toString
    else if let some m := root.findTargetModule? t then
      mods := mods.push m
    else
      throw <| IO.userError s!"package '{root.baseName}' has no target '{t}', which it names as a default target"
  return (mods, others)

/-- What `lake build` builds for the targets `specs` of a command line, where each names a module, by its name or its source, or
a library: Lake asks for a target first, then for a package, then for a module (`resolveTargetInWorkspace`). The others are
given back as they came. Lake itself builds those, or says what is wrong with them. -/
def named (ws : Workspace) (specs : Array String) : IO (Array Lake.Module × Array String) := do
  let mut mods := #[]
  let mut others := #[]
  for spec in specs do
    let isModule := spec.startsWith "+"
    let word := if isModule then (spec.drop 1).toString else spec
    if word.isEmpty || word.any (fun c => c == ':' || c == '@' || c == '+') then
      others := others.push spec
      continue
    if !isModule then
      if let some path ← resolvePath? word then
        unless ← path.isDir do
          match ws.findModuleBySrc? path with
          | some m => mods := mods.push m
          | none => others := others.push spec
          continue
    if word.contains '/' then
      others := others.push spec
      continue
    let name := if isModule then word.toName else stringToLegalOrSimpleName word
    if !isModule then
      if let some ⟨pkg, _⟩ := ws.findTargetDecl? name then
        match pkg.findLeanLib? name with
        | some lib =>
          mods := mods ++ (← lib.getModuleArray)
          others := others ++ (lib.defaultFacets.filter (· != LeanLib.leanArtsFacet)).map fun f => s!"{f} of {spec}"
        | none => others := others.push spec
        continue
      if (ws.findPackageByName? name).isSome then
        others := others.push spec
        continue
    match ws.findTargetModule? name with
    | some m => mods := mods.push m
    | none => others := others.push spec
  return (mods, others)

/-- Why the plug-in does not compile a module of this library as Lake does, as far as the configuration says. -/
def unsupported? (ws : Workspace) (m : Lake.Module) : Option String :=
  if !m.dynlibs.isEmpty || !m.plugins.isEmpty then some "its library loads native code that it names itself"
  else if m.shouldPrecompileImports && !m.pkg.externLibs.isEmpty then
    some "its package has external libraries, which its compile loads"
  else if !m.lib.extraDepTargets.isEmpty || !m.pkg.extraDepTargets.isEmpty ||
      !m.lib.config.needs.all fun key => (inputPath? ws m.lib key).isSome then
    some "its library needs targets that `lake build` builds first, and this plug-in builds modules alone"
  else if let some file := [m.oleanFile, m.cFile].find? fun file => (FilePath.mk (relName ws.root.dir file)).isAbsolute then
    some s!"its package is at {m.pkg.dir} and would write {file}, and the engine keeps only files below the project"
  else none

/-- A file that this library needs and that is not there. `lake build` compiles none of its modules then. What a compile reads
of such a file is in its record like any other read, so nothing else hangs on it. -/
def lacks? (ws : Workspace) (m : Lake.Module) : IO (Option String) := do
  for key in m.lib.config.needs do
    if let some path := inputPath? ws m.lib key then
      unless ← path.pathExists do return some s!"its library needs {path}, which is not there"
  return none

/-- Each file and directory that this library needs (`inputPath?`), with whether it is a directory. Native code that a
compile runs can read them, and no record of the compile says so: the plug-in asks for them for each module that loads
such code. -/
def needsOf (ws : Workspace) (lib : LeanLib) : Array Json :=
  lib.config.needs.filterMap fun key => do
    let path ← inputPath? ws lib key
    let (p, t) ← match key with
      | .packageTarget p t | .facet (.packageTarget p t) _ => some (p, t)
      | _ => none
    let pkg ← if p.isAnonymous then some lib.pkg else ws.findPackageByName? p
    let isDir := (pkg.findConfigTarget? InputFile.configKind t).isNone
    return Json.arr #[toJson path.toString, toJson isDir]

/-- Why the plug-in does not build the native code of this library as Lake does: objects or libraries that it links
beside its modules' own, or the LLVM backend. -/
def nativeUnsupported? (lib : LeanLib) : Option String :=
  if !lib.moreLinkObjs.isEmpty || !lib.moreLinkLibs.isEmpty || !lib.pkg.externLibs.isEmpty then
    some "its native code links other objects or libraries"
  else if Lean.Internal.hasLLVMBackend () then some "its native code is made by the LLVM backend"
  else none

/-- What the native code of a library is (`LeanLib.recBuildShared`, `Module.recBuildDynlib`): its switches, its shared
library, the modules from which `localModules` starts (`LeanLib.getModuleArray`), and the arguments of its compiles
and links. -/
def nativeOf (lib : LeanLib) : IO Json := do
  let roots := (← lib.getModuleArray).map (·.name.toString)
  return Json.mkObj [
    ("precompile_modules", toJson lib.precompileModules), ("precompile_imports", toJson lib.precompileImports),
    ("should_precompile", toJson lib.shouldPrecompile), ("is_plugin", toJson lib.isPlugin),
    ("lib_name", toJson lib.libName), ("shared_file", toJson lib.sharedLibFile.toString), ("roots", toJson roots),
    ("weak_leanc_args", toJson lib.weakLeancArgs), ("leanc_args", toJson lib.leancArgs),
    ("link_args", toJson (lib.weakLinkArgs ++ lib.linkArgs)), ("unsupported", toJson (nativeUnsupported? lib))]

/-- What the toolchain's native compiles and links use (`LeanInstall`, `nativeSpawnArgs`): the C compiler, its flags,
the flags of a shared library's link, and the environment of a native action, `PATH` first. -/
def toolsOf (lean : LeanInstall) : IO Json := do
  let env ← ccEnv
  let path := if env.any (·.1 == "PATH") then #[] else #[("PATH", defaultNativePath)]
  return Json.mkObj [
    ("cc", toJson lean.cc.toString), ("cc_flags", toJson lean.ccFlags), ("link_flags", toJson (lean.ccLinkFlags true)),
    ("include_dir", toJson lean.includeDir.toString), ("lean_lib_dir", toJson lean.leanLibDir.toString),
    ("env", Json.arr ((path ++ env).map fun (k, v) => Json.arr #[toJson k, toJson v]))]

/-- The flags of a compile of `m` as Lake's `Module.compileFlags` gives them, for a source that has the `module` header or
not. -/
def compileFlags (m : Lake.Module) (isModule : Bool) (srcArg : String) : Array String :=
  let args := m.weakLeanArgs ++ m.leanArgs ++ #["--reads=reads.json", "--qkeys=qkeys", "--qcontrib=qcontrib",
    "--qtimes=qtimes", srcArg, "-o", "olean", "-i", "ilean"]
  let args := if isModule && m.postponeCompile then args else args ++ #["-c", "c"]
  let args := if Lean.Internal.hasLLVMBackend () then args ++ #["-b", "bc"] else args
  args ++ #["--setup", "setup.json", "--json"]

/-- What `load` says of the toolchain. All of it comes from the toolchain's manifest. -/
structure ToolchainFacts where
  compilerDigest : Lake.Sha256
  coreContribDigest : Lake.Sha256
  /-- The digest of the whole manifest. -/
  digest : String
  /-- See `toolchainOf`. -/
  files : Option String
  /-- See `toolchainFile`. -/
  graph : FilePath
  graphSha : String

/-- What a module's compile identity holds that only its library and the toolchain decide. -/
structure Facts where
  compilerDigest : Lake.Sha256
  coreContribDigest : Lake.Sha256
  runtimeDigest : Option Lake.Sha256
  githash : String
  sysroot : FilePath
  /-- The environment of a compile, as Lake's `compileSpec` holds it: without `LEAN_PATH`. -/
  env : Array (String × String)
  leanPath : System.SearchPath

/-- The keys of a compile identity that the source decides, which the plug-in puts in itself. -/
def ownKeys : Array String := #["module", "source", "source_name", "is_module", "prelude", "imports", "lean_flags"]

/-- `j` without the keys `ks`. -/
def without (j : Json) (ks : Array String) : Json :=
  match j with
  | .obj kvs => Json.mkObj <| kvs.foldl (init := []) fun acc k v => if ks.contains k then acc else (k, v) :: acc
  | j => j

/-- The compile identity of a compile of `m` (`Lake.Usage.identityJson`) without the keys that its source decides, and
the flags as the identity holds them for a source without and with the `module` header. -/
def identityOf (facts : Facts) (m : Lake.Module) : Json × Array String × Array String :=
  let sourceName := (FilePath.join "." (relPathFrom m.pkg.dir m.leanFile)).toString
  let static : StaticSetup :=
    {name := m.name, level := .legacy, package? := m.pkg.id?, options := m.leanOptions}
  let spec : CompileSpec := {
    module := m.name, sourcePath := m.leanFile, sourceName, source := {sha256 := facts.compilerDigest, size := 0}
    isModule := false, isPrelude := false, precompile := m.shouldPrecompile, imports := #[]
    setup := static.toSetup {} #[] #[], leanPath := facts.leanPath.toArray, leanFlags := compileFlags m false sourceName
    env := (facts.env.push ("LEAN_PATH", facts.leanPath.toString)).qsort (·.1 < ·.1), plugins := #[], dynlibs := #[]
    compilerDigest := facts.compilerDigest, coreContribDigest := facts.coreContribDigest
    toolchainGithash := facts.githash, toolchainDigest := facts.compilerDigest.hex, release := Lean.versionStringCore
    toolchainRoot := facts.sysroot, runtimeDigest := facts.runtimeDigest, platform := System.Platform.target
    contribDigests := {} }
  let sources := #[m.leanFile.toString, sourceName]
  (without (identityJson spec) ownKeys, normalizeFlags (compileFlags m false sourceName) sources,
    normalizeFlags (compileFlags m true sourceName) sources)

/-- What the name and the library of a module decide. -/
structure Values where
  name : String
  /-- The parts of the name, where each of them is a text. -/
  parts : Option (List String)
  /-- Its path below a directory of outputs, without an ending. -/
  path : String
  source : String
  /-- The source as the compiler gets it. -/
  sourceName : String
  dynlib : String
  deriving BEq

/-- The values of `m`, each as Lake forms it. -/
def valuesOf (m : Lake.Module) : Values where
  name := m.name.toString
  parts := m.name.components.mapM fun
    | .str _ s => some s
    | _ => none
  path := "/".intercalate (m.name.components.map (·.toString (escape := false)))
  source := m.leanFile.toString
  sourceName := (FilePath.join "." (relPathFrom m.pkg.dir m.leanFile)).toString
  dynlib := m.dynlibName

/-- What stands before the name in the values of the modules of a library. -/
structure Before where
  source : String
  sourceName : String
  dynlib : String

/-- Lake says it with the values of a module that has the name `X`. -/
def beforeOf (lib : LeanLib) : Before :=
  let x := valuesOf {lib, name := `X}
  let before (text ending : String) := (text.dropEnd ending.length).toString
  {source := before x.source "X.lean", sourceName := before x.sourceName "X.lean", dynlib := before x.dynlib "X"}

/-- The values that the plug-in forms of a module's name where it is told no more (`Module::formed` in `src/project.rs`).
Both have to do the same with the same texts. -/
def formed (before : Before) (name : String) : Values :=
  let parts := name.splitOn "."
  let path := "/".intercalate parts
  let dynlib := before.dynlib ++ "_".intercalate (parts.map (·.replace "_" "__"))
  {name, parts := some parts, path, source := before.source ++ path ++ ".lean",
    sourceName := before.sourceName ++ path ++ ".lean", dynlib}

/-- Why nobody can say in which library a build takes `m`: a target names it in another library than Lake's search, and which
one `lake build` takes depends on the names of the modules that import it (`Project.clash?`). -/
def clash? (ws : Workspace) (facts : Facts) (m : Lake.Module) : Option String := do
  let other ← ws.findModule? m.name
  guard (other.lib.name != m.lib.name || other.pkg.baseName != m.pkg.baseName)
  guard (other.leanFile != m.leanFile || (identityOf facts other).1.compress != (identityOf facts m).1.compress ||
    other.weakLeanArgs ++ other.leanArgs != m.weakLeanArgs ++ m.leanArgs)
  some s!"{m.lib.name} and {other.lib.name} both have it and compile it in different ways, and which one `lake build` takes depends on the names of the modules that import it"

/-- These modules, each with the place of its library. A line has the name and that place where the plug-in forms the values of
Lake itself, which this finds out for each module. Every other one has an empty line, and stands whole in the second part. -/
def linesOf (ws : Workspace) (facts : Facts) (befores : Array Before) (isWhole : Bool) (modules : Array (Lake.Module × Nat)) :
    String × Array Json := Id.run do
  let mut lines := ""
  let mut whole := #[]
  for (m, lib) in modules do
    let values := valuesOf m
    let clash := clash? ws facts m
    let several := decide ((ws.findModules m.name).size > 1)
    let isFormed := !isWhole && !several && clash.isNone && values.name.all (fun c => c != '\t' && c != '\n') &&
      befores[lib]?.any (values == formed · values.name)
    if isFormed then
      lines := lines ++ values.name ++ "\t" ++ toString lib ++ "\n"
    else
      lines := lines.push '\n'
      whole := whole.push <| Json.mkObj [
        ("name", toJson values.name), ("lib", toJson lib), ("components", componentsOf m.name), ("path", toJson values.path),
        ("source", toJson values.source), ("source_name", toJson values.sourceName), ("clash", toJson clash),
        ("several", toJson several), ("dynlib", toJson values.dynlib)]
  return (lines, whole)

/-- An import as the replies give it. -/
def importJson (i : Import) : Json :=
  Json.mkObj [("module", toJson i.module), ("all", toJson i.importAll), ("public", toJson i.isExported),
    ("meta", toJson i.isMeta)]

/-- The toolchain's modules, each on a line: its name, `1` if it has the `module` header, and its imports in the order of
its header, each as its flags (`a` for `all`, `p` for public, `m` for `meta`, or `-`), a colon and its name. From the
head of each module's contribution record (`Contrib.decodeHead?`), which `Lake.Usage.Closure` reads too. A module is on a
line exactly where the manifest lists its `.olean`, which is what a setup asks of a toolchain module
(`toolchainBoundaryListed`): a toolchain whose manifest lists an `.olean` without its record, or the reverse, is refused.
Somebody can have overwritten a record. Then its module stands there without imports, and the second value is false. -/
def toolchainLines (root : FilePath) (man : Toolchain.Manifest) : IO (String × Bool) := do
  let mut out := ""
  let mut isWhole := true
  let mut records : Std.HashSet String := {}
  for path in man.paths do
    unless path.startsWith "lib/lean/" && path.endsWith ".qcontrib" do continue
    let read ← (IO.FS.readBinFile (root / path)).toBaseIO
    let head? := read.toOption.bind fun bytes => (Contrib.decodeHead? bytes).toOption
    let some head := head?.filter fun head => Lake.Usage.toolchainRel head.module "qcontrib" == path
      | let rel := ((path.drop "lib/lean/".length).dropEnd ".qcontrib".length).toString
        records := records.insert s!"lib/lean/{rel}.olean"
        out := out ++ rel.replace "/" "." ++ "\t0\n"
        isWhole := false
        continue
    records := records.insert (Lake.Usage.toolchainRel head.module "olean")
    let flags (i : Import) : String :=
      let f := (if i.importAll then "a" else "") ++ (if i.isExported then "p" else "") ++ (if i.isMeta then "m" else "")
      if f.isEmpty then "-" else f
    let imports := head.imports.toList.map fun i => s!"{flags i}:{i.module}"
    out := out ++ "\t".intercalate ([head.module.toString, if head.isModule then "1" else "0"] ++ imports) ++ "\n"
  let oleans := man.paths.filter fun path => path.startsWith "lib/lean/" && path.endsWith ".olean"
  if let some path := oleans.find? (!records.contains ·) then
    throw <| IO.userError s!"the manifest of the toolchain at {root} lists {path} without its record"
  unless oleans.size == records.size do
    throw <| IO.userError s!"the manifest of the toolchain at {root} lists a record without its .olean"
  return (out, isWhole)

/-- The file of the toolchain's modules below `cache`, for the toolchain whose compiler and core records have these
digests, made if it is not there or does not hold what its first line says: never an empty one. Its first line names
the format and the SHA-256 of the lines after it. -/
def toolchainFile (cache root : FilePath) (man : Toolchain.Manifest) (compilerDigest coreContribDigest : Lake.Sha256) :
    IO (FilePath × String) := do
  let dir := cache / "lakeside"
  let file := dir / s!"toolchain-{compilerDigest.hex}-{coreContribDigest.hex}.txt"
  if let .ok text ← (IO.FS.readFile file).toBaseIO then
    match text.splitOn "\n" with
    | first :: rest =>
      let body := "\n".intercalate rest
      if first == s!"lakeside toolchain {graphVersion} {(sha256Bytes body.toUTF8).hex}" && !body.isEmpty then
        return (file, (sha256Bytes body.toUTF8).hex)
    | [] => pure ()
  let (body, isWhole) ← toolchainLines root man
  if body.isEmpty then throw <| IO.userError s!"the toolchain at {root} lists no module records"
  let digest := (sha256Bytes body.toUTF8).hex
  -- The name that it had above is that of the whole toolchain.
  let file := if isWhole then file else dir / "toolchain-in-part.txt"
  IO.FS.createDirAll dir
  let tmp := dir / s!"{file.fileName.getD "toolchain"}.{← IO.Process.getPID}.tmp"
  IO.FS.writeFile tmp s!"lakeside toolchain {graphVersion} {digest}\n{body}"
  IO.FS.rename tmp file
  return (file, digest)

/-- The modules below the directory `dir` of the sources of a module `n`, with their whole names, as
`Lean.forEachModuleInDir` gives them and in its order, and whether the file of each is there: a link can lead to nothing.
One look at each file says that and whether it is a directory. The directories down to the depth `threads` have a thread
each. -/
partial def modulesBelow (dir : FilePath) (n : Name) (threads : Nat) : IO (Array (Name × Bool)) := do
  let parts ← (← dir.readDir).mapM fun entry => do
    let is ← entry.path.metadata.toBaseIO
    if is matches .ok {type := .dir, ..} then
      let below := modulesBelow entry.path (n ++ Name.mkSimple entry.fileName) (threads - 1)
      if threads > 0 then IO.asTask below else return .pure (.ok (← below))
    else if entry.path.extension == some "lean" then
      let name := Name.mkSimple (FilePath.withExtension entry.fileName "").toString
      return .pure (.ok #[(n ++ name, is matches .ok _)])
    else
      return .pure (.ok #[])
  parts.foldlM (init := #[]) fun found part => return found ++ (← IO.ofExcept part.get)

/-- The modules that `lake build` could reach: those that the default targets name, with the library of that target,
and below each root and pattern of each library every source file whose module Lake finds in that library. -/
def modulesOf (ws : Workspace) (named : Array Lake.Module) : IO (Array Lake.Module) := do
  let mut seen : Std.HashSet Name := {}
  let mut out := #[]
  for m in named do
    unless seen.contains m.name do
      seen := seen.insert m.name
      out := out.push m
  for pkg in ws.packages do
    for lib in pkg.leanLibs do
      let patterns := lib.config.globs.map fun
        | .one n | .submodules n | .andSubmodules n => n
      let mut found : Array (Name × Option Bool) := #[]
      -- A pattern is often one of the roots too, and gives nothing new then.
      for n in (lib.config.roots ++ patterns).toList.eraseDups do
        found := found.push (n, none)
        let dir := modToFilePath lib.srcDir n ""
        if ← dir.isDir then found := found ++ (← modulesBelow dir n (threads := 2)).map fun (m, isThere) => (m, some isThere)
      for (n, isThere?) in found do
        if seen.contains n then continue
        let some m := ws.findModule? n | continue
        unless m.lib.name == lib.name && m.pkg.baseName == pkg.baseName do continue
        -- What was seen counts for this package's file only: another one can have the same name.
        let isThere ← match isThere? with
          | some isThere => if m.pkg.wsIdx == pkg.wsIdx then pure isThere else m.leanFile.pathExists
          | none => m.leanFile.pathExists
        unless isThere do continue
        seen := seen.insert n
        out := out.push m
  return out

/-- The manifest of the toolchain at `root`, and the stamp of each of its files (`Toolchain.verifiedLines`) where each has the
one that it had when it was compared with the manifest: that is what Lake asks before it reuses a result. Where one has another
stamp, whoever asks `lakeside` finds out what changed. -/
def toolchainOf (root dir : FilePath) : IO (Toolchain.Manifest × Option String) := do
  let run (args : IO.Process.SpawnArgs) : IO IO.Process.Output := IO.Process.output {args with stdin := .null}
  let verified := root / Toolchain.verifiedFile
  if ← verified.pathExists then
    let text ← IO.FS.readFile verified
    if let .ok man ← Toolchain.admitText root verified text then return (man, some text)
  -- Nobody compared the files yet.
  else if let .ok pin ← Toolchain.admitPinned root dir run then return (pin.manifest, some pin.text)
  match ← Toolchain.readManifest root with
  | .ok man => return (man, none)
  | .error why => throw <| IO.userError s!"the toolchain at {root} has no manifest that can be read: {why}"

/-- What `load` says of the toolchain at `root`. It hangs on nothing of the project. -/
def toolchainFacts (cache root : FilePath) : IO ToolchainFacts := do
  let (man, files) ← toolchainOf root (cache / "toolchain-verified")
  let some compilerDigest := Sha256.ofHex? man.digest
    | throw <| IO.userError "the compiler's digest is no SHA-256"
  let coreContribDigest := Lake.Usage.coreContribDigest man.paths man.exact?
  let (graph, graphSha) ← toolchainFile cache root man compilerDigest coreContribDigest
  let digest := (({} : Enc).varray man.paths fun e file => e.str file |>.str ((man.exact? file).getD "")).finish
  return {compilerDigest, coreContribDigest, digest := digest.hex, files, graph, graphSha}

/-- The reply to `load`. -/
def load (cache : FilePath) (isWhole : Bool) (specs : Array String) : IO (Json × Array String) := do
  let dir ← IO.currentDir
  let lakeEnv ← envOf
  let lean := lakeEnv.lean
  -- The toolchain's thousands of files are looked at while Lake loads the project.
  let toolchain ← IO.asTask (prio := .dedicated) (toolchainFacts cache lean.sysroot)
  let (ws?, log) ← (loadWorkspace {lakeEnv, wsDir := dir}).captureLog
  let some ws := ws?
    | throw <| IO.userError s!"Lake cannot load the project: {"; ".intercalate (log.entries.map (·.message)).toList}"
  let root := ws.root.dir
  let declared ← compileEnvOf lakeEnv.leanEnv lean.sysroot
  let env := withCompilePath declared lean.lean
  -- the measurement of the runtime with its stamps, which each compile takes in place of hashing it again
  let stamps := ws.root.buildDir / "leanplug" / "runtime.stamps"
  IO.FS.createDirAll (ws.root.buildDir / "leanplug")
  let runtime ← BaseIO.asTask (prio := .dedicated) (measureRuntime lean.lean env stamps)
  let (targets, others) ← defaults ws
  let (named, namedOthers) ← named ws specs
  let modules ← modulesOf ws (targets ++ named)
  let toolchain ← IO.ofExcept (← IO.wait toolchain)
  let runtimeDigest := (← IO.wait runtime).bind Sha256.ofHex?
  let facts : Facts := {
    compilerDigest := toolchain.compilerDigest, coreContribDigest := toolchain.coreContribDigest, runtimeDigest
    githash := lean.githash, sysroot := lean.sysroot, env, leanPath := ws.leanPath }
  -- each library once, with what its modules share, from its first module
  let mut libs : Array Json := #[]
  let mut libIndex : Std.HashMap (String × Name) Nat := {}
  let mut befores : Array Before := #[]
  let mut placed : Array (Lake.Module × Nat) := #[]
  for m in modules do
    let key := (m.pkg.baseName.toString, m.lib.name)
    let index ← match libIndex[key]? with
      | some i => pure i
      | none =>
        let (identity, flags, flagsModule) := identityOf facts m
        let lib := m.lib
        let before := beforeOf lib
        befores := befores.push before
        libs := libs.push <| Json.mkObj [
          ("package", toJson m.pkg.baseName.toString), ("name", toJson lib.name.toString),
          ("project", toJson (m.pkg.baseName == ws.root.baseName)), ("package_dir", toJson m.pkg.dir.toString),
          ("package_id", toJson m.pkg.id?), ("package_there", toJson (m.pkg.origName.toString (escape := false))),
          ("lib_dir", toJson m.pkg.leanLibDir.toString),
          ("ir_dir", toJson m.pkg.irDir.toString), ("stages", toJson (stages m.pkg).toString),
          ("lean_args", toJson (m.weakLeanArgs ++ m.leanArgs)), ("options", toJson m.leanOptions),
          ("in_server", toJson (importsAtServerLevel true m.leanOptions (m.weakLeanArgs ++ m.leanArgs))),
          ("elab_in_server", toJson (m.leanOptions.values.find? `Elab.inServer matches some (.ofBool true))),
          ("postpone_compile", toJson m.postponeCompile), ("unsupported", toJson (unsupported? ws m <|> (← lacks? ws m))),
          ("needs", Json.arr (needsOf ws lib)),
          ("before", Json.mkObj [("source", toJson before.source), ("source_name", toJson before.sourceName),
            ("dynlib", toJson before.dynlib)]),
          ("identity", identity), ("identity_flags", toJson flags), ("identity_flags_module", toJson flagsModule),
          ("native", ← nativeOf lib)]
        libIndex := libIndex.insert key (libs.size - 1)
        pure (libs.size - 1)
    placed := placed.push (m, index)
  -- Lake's functions form each value of each module here, so several threads share the modules.
  let size := placed.size / 4 + 1
  let parts := (Array.range 4).map fun at_ => Task.spawn (prio := .dedicated) fun _ =>
    linesOf ws facts befores isWhole (placed.extract (at_ * size) ((at_ + 1) * size))
  let lines := parts.foldl (init := "") fun lines part => lines ++ part.get.1
  let mods := parts.flatMap (·.get.2)
  let programs := ws.packages.foldl (init := #[]) fun acc pkg =>
    pkg.leanExes.foldl (init := acc) fun acc exe =>
      if (ws.findModules exe.config.root).isEmpty then acc.push (toJson exe.config.root.toString) else acc
  -- By which names a library takes an import for its own (`LeanLib.isBuildableModule`), whether or not the file is there.
  let claims := ws.packages.flatMap fun pkg => pkg.leanLibs.map fun lib =>
    let globs := lib.config.globs.map fun
      | .one n => #["one", n.toString] | .submodules n => #["below", n.toString] | .andSubmodules n => #["all", n.toString]
    Json.mkObj [("dir", toJson lib.srcDir.toString), ("roots", toJson (lib.config.roots.map (·.toString))),
      ("globs", toJson globs)]
  let nativePlaces := ws.packages.map fun pkg => (s!"native {pkg.keyName}", pkg.sharedLibDir)
  let places := (ws.packages.flatMap placesOf ++ nativePlaces) |>.filterMap fun (name, d) =>
    let rel := relName root d
    if (FilePath.mk rel).isAbsolute then none else some (Json.arr #[toJson name, toJson rel])
  -- The files that Lake loaded the project from: the configuration of each package, and its manifest where it has one.
  let loaded ← ws.packages.foldlM (init := (#[] : Array String)) fun files pkg => do
    let files := files.push pkg.configFile.toString
    return if (← pkg.manifestFile.pathExists) then files.push pkg.manifestFile.toString else files
  let behind := if isWhole then #[] else #[("modules", lines)] ++ (toolchain.files.map (("toolchain_files", ·))).toArray
  let reply := Json.mkObj [
    ("behind", toJson (behind.map fun (name, text) => (name, text.utf8ByteSize))),
    ("root", toJson root.toString), ("lean", toJson lean.lean.toString), ("sysroot", toJson lean.sysroot.toString),
    ("githash", toJson lean.githash), ("lean_path", toJson ws.leanPath.toString),
    ("env", Json.arr (env.map fun (k, v) => Json.arr #[toJson k, toJson v])),
    ("compiler_digest", toJson toolchain.compilerDigest.hex), ("core_contrib_digest", toJson toolchain.coreContribDigest.hex),
    ("runtime_digest", toJson (runtimeDigest.map (·.hex))),
    ("runtime_stamps", toJson (if ← stamps.pathExists then some stamps.toString else none)),
    ("toolchain_digest", toJson toolchain.digest), ("toolchain_files", toJson (if isWhole then toolchain.files else none)),
    ("toolchain_graph", toJson toolchain.graph.toString), ("toolchain_graph_sha256", toJson toolchain.graphSha),
    ("places", Json.arr places),
    ("targets", toJson (targets.map (·.name.toString))), ("others", toJson others),
    ("named", toJson (named.map (·.name.toString))), ("named_others", toJson namedOthers), ("programs", Json.arr programs),
    ("claims", Json.arr claims), ("libs", Json.arr libs), ("modules", Json.arr mods), ("native", ← toolsOf lean),
    ("loaded", toJson loaded)]
  return (reply, behind.map (·.2))

/-- The reply to `headers`. -/
def headers (paths : Array String) : IO Json := do
  let one (path : String) : IO Json := do
    try
      let text ← IO.FS.readFile path
      let bytes := text.toUTF8
      match ← (Lean.parseImports' text path).toBaseIO with
      | .error e => return Json.mkObj [("path", toJson path), ("error", toJson (toString e))]
      | .ok header => return Json.mkObj [
        ("path", toJson path), ("sha256", toJson (sha256Bytes bytes).hex), ("size", toJson bytes.size),
        ("module", toJson header.isModule), ("imports", Json.arr (header.imports.map importJson))]
    catch e => return Json.mkObj [("path", toJson path), ("error", toJson s!"{path} can't be read: {e}")]
  return Json.mkObj [("headers", Json.arr (← paths.mapM one))]

end LakeSide

def main (args : List String) : IO UInt32 := do
  let [cache] := args | IO.eprintln "usage: lakeside CACHE"; return 2
  let stdin ← IO.getStdin
  let stdout ← IO.getStdout
  repeat
    let line ← stdin.getLine
    if line.isEmpty then break
    let (reply, behind) ← try
        let j ← IO.ofExcept (Json.parse line)
        if let .ok what := j.getObjVal? "load" then
          LakeSide.load cache (isWhole := what != .str "short") ((j.getObjValAs? (Array String) "build").toOption.getD #[])
        else if let .ok paths := j.getObjValAs? (Array String) "headers" then pure (← LakeSide.headers paths, #[])
        else pure (Json.mkObj [("error", toJson s!"no such request: {line.trimAscii}")], #[])
      catch e => pure (Json.mkObj [("error", toJson (toString e))], #[])
    stdout.putStr (reply.compress.push '\n')
    behind.forM stdout.putStr
    stdout.flush
  return 0
