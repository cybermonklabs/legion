import LeanPlug.Project

/-!
# One compile

Runs `lean` as `lake build` runs it, puts the outputs in their places, and reads back what the compile asked: the
questions of its trace, and the files that `lean --reads` lists beside the imports.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System

namespace LeanPlug

/-- What a compile asked of the machine, for the engine to answer. -/
inductive Used where
  | file (path : String)
  /-- A path at which it looked for a file and found nothing. -/
  | absent (path : String)
  | dir (path : String)
  deriving BEq, Hashable

structure Compiled where
  /-- Why it failed. -/
  failed? : Option String := none
  /-- The inputs that it had, as `compile M` answers them. An option or a variable in it is what Lean got. Its source is what
  the plug-in read, and Lean reads the file again: one that was another for a while shows only in the engine's own question
  about the file. -/
  identity : String := ""
  /-- Its files, each as the engine names it (`outputOf`), and its outputs that are texts. -/
  outputs : Array (String × Json) := #[]
  texts : Array (String × String) := #[]
  questions : Array (Question × Digest) := #[]
  used : Array Used := #[]
  /-- The files of other modules that it opened, for which its questions stand. -/
  inParts : Array String := #[]
  /-- Puts its files in their places and takes its record in, so that answers change. The server does this in one step with
  the line that says that the module ended. -/
  settle : IO Unit := pure ()
  /-- Waits until the clock of the file system has moved past the last change of its files (`waitForClock`). -/
  wait : IO Unit := pure ()
  /-- What was below it (`Below.deep`), where Lean lost track of what the compile read of its imports, or Lake takes no answer
  from their records (`Project.doubt?`): it then needs all of that to be the same. -/
  below? : Option Digest := none
  /-- What may be missing from the questions, each a sentence. -/
  missing : Array String := #[]
  ms : Nat := 0

/-- Waits until the clock of the file system of these files, on which `dir` is too, has moved past the last change of each. The
engine takes an output that has the time of the line that says that its module ended, or a later one, for changed by somebody
else. The clock moves in ticks of some milliseconds, so a compile's own last write can have that time. -/
def waitForClock (dir : FilePath) (files : Array FilePath) : IO Unit := do
  let times ← files.filterMapM fun file => return (← file.metadata.toBaseIO).toOption.map (·.statusChanged)
  let clock := dir / s!".clock.{← IO.Process.getPID}"
  -- The time that a file gets that is written now. It is a new one each time, as the engine's is: a kernel can give a file that
  -- somebody has looked at a finer time than the others.
  let time : IO IO.FS.SystemTime := do
    discard <| (IO.FS.removeFile clock).toBaseIO
    IO.FS.writeFile clock "now"
    return (← clock.metadata).statusChanged
  -- a clock with steps of seconds moves in this time too
  for _ in [0:3000] do
    match ← time.toBaseIO with
    | .ok now =>
      if times.all (compare · now == .lt) then break
      IO.sleep 1
    | .error _ =>
      IO.sleep 10 -- the longest tick
      break
  discard <| (IO.FS.removeFile clock).toBaseIO

/-- Whether a flag of a trace says only that Lean lost track of which data of the imports the compile read. Its result is
good while every byte below it is the same: then `lake build` leaves such a module alone too. With `sealed` it read what the
imports stored by a function of Lean's own that writes nothing down. The other flags are of what no import holds:
`recorderHeap` of the machine's memory, for example, and `incrLoaded` of files that an earlier process read. -/
def lostImports : TraceFlag → Bool
  | .heartbeats | .serverImports | .treeIncomplete | .io | .sealed => true
  | .runtime | .recorderHeap | .incrLoaded => false

/-- Whether `path`, however it is spelled, goes through a directory in which the kernel says what is there: it can be
something else for each process. -/
def ofKernel (path : String) : Bool := Id.run do
  unless path.startsWith "/" do return false
  let mut there : List String := []
  for part in path.splitOn "/" do
    if part.isEmpty || part == "." then continue
    there := if part == ".." then there.dropLast else there ++ [part]
    if ["proc", "sys", "dev"].contains (there.headD "") then return true
  return false

/-- What a compile made for itself: files and directories at random names (`mktemp`), and what it made in such a directory. What
it does with these is no input, as for Lake (`ModuleReads.classify`), unless it moves one away. -/
structure Scratch where
  /-- Each by its path, device and inode: another file can get the inode of one that is gone. -/
  made : Std.HashSet (String × String × String) := {}
  /-- The directories, each with the names that the compile made there. -/
  dirs : Std.HashMap String (Array String) := {}

/-- The directory that `path` is in, and its name there. -/
def splitPath (path : String) : String × String :=
  let file : FilePath := path
  ((file.parent.map (·.toString)).getD "", file.fileName.getD path)

/-- What the rows of a read record say that the compile made for itself. -/
def Scratch.ofRows (rows : Array (Array String)) : Scratch := Id.run do
  let mut s : Scratch := {}
  -- a directory comes before what is in it
  for r in rows.qsort (·[0]!.length < ·[0]!.length) do
    let #[path, op, _, state, dev, ino, "1", _] := r | continue
    let some path := ReadRecord.normalizePath path | continue
    let (dir, name) := splitPath path
    unless op == "mktemp" || s.dirs.contains dir do continue
    s := {s with made := s.made.insert (path, dev, ino), dirs := s.dirs.modify dir (·.push name)}
    if state.startsWith "dir:" then s := {s with dirs := s.dirs.insert path #[]}
  return s

/-- Whether this row of a read record is of something that the compile made for itself. -/
def Scratch.has (s : Scratch) (path op state dev ino : String) : Bool := Id.run do
  let some path := ReadRecord.normalizePath path | return false
  let isMade := s.made.contains (path, dev, ino)
  let isInside := s.dirs.contains (splitPath path).1
  -- the record does not say where it went. Lake takes this too for the compile's own
  if op == "rename" then return false
  if ["remove", "rmdir", "link"].contains op then return isInside || isMade
  if op == "readdir" && isMade then
    -- a list of what others put there too is an input
    let names := ((state.drop 5).toString.splitOn "/").filter (!·.isEmpty)
    return names.toArray.qsort (· < ·) == ((s.dirs[path]?).getD #[]).qsort (· < ·)
  return isMade || isInside && dev.isEmpty

/-- What the read record at `file` says that the compile used, besides the imports of `setup`, the scratch directory
`stage` and the setup file: files and directories, and what no question can stand for. -/
def readsOf (p : Project) (file : FilePath) (setup : ModuleSetup) (stage setupFile : FilePath) :
    IO (Array Used × Array String × Array String) := do
  let bad (why : String) := (#[], #[], #[why])
  let some j := (← (IO.FS.readFile file).toBaseIO).toOption >>= fun t => (Json.parse t).toOption
    | return bad "it left no list of the files that it read"
  unless (j.getObjValAs? Nat "version").toOption == some Lean.ReadRecord.version do
    return bad "its list of read files has another version"
  let .ok (rows : Array (Array String)) := j.getObjValAs? _ "reads" | return bad "its list of read files is damaged"
  let handed : Std.HashSet String := setup.importArts.foldl (init := {}) fun s _ a =>
    if a.origin? == some .toolchain then s else a.toArrays.foldl (init := s) fun s part =>
      part.foldl (init := s) (·.insert ·.toString)
  let scratch := Scratch.ofRows rows
  -- What a program does is in no list. The toolchain's solver reads the file that it is given, and tactics give it one that
  -- the compile made. Lake trusts every program of the toolchain, and `lean` or `clang` can read any file
  let solver := (p.lean.sysroot / "bin" / "cadical" |>.addExtension FilePath.exeExtension).toString
  let mut used : Std.HashSet Used := {}
  let mut parts : Std.HashSet String := {}
  let mut missing := #[]
  for r in rows do
    let #[path, op, phases, state, dev, ino, _, read] := r | return bad "its list of read files is damaged"
    if op == "getenv" then
      -- the compile's environment is fixed (`compileLeanModule`), and its identity holds each variable but these three,
      -- which name the places of the toolchain and the project
      if state != "unset" && ["LEAN_PATH", "LD_LIBRARY_PATH", "PATH"].contains path then missing := missing.push s!"it read the variable {path}"
      continue
    if path == setupFile.toString || path.startsWith (stage.toString ++ "/") || path == stage.toString then continue
    if scratch.has path op state dev ino then continue
    if handed.contains path && phases == "h" then
      parts := parts.insert (p.name path)
      continue
    if state == "varied" || read == "varied" then
      missing := missing.push s!"{path} changed while it compiled, or it asked who holds a lock on it"
      continue
    if state.startsWith "other" || ofKernel path then
      missing := missing.push s!"no question stands for what it read from {path}"
      continue
    let op := if op == "exec" && path == solver then "open" else op
    match op with
    | "open" | "digest" | "exists" | "mmap" =>
      used := used.insert (if state == "absent" then .absent (p.name path) else .file (p.name path))
    | "readdir" => used := used.insert (.dir (p.name path))
    | _ => missing := missing.push s!"no question stands for `{op}` of {path}"
  return (used.toArray, parts.toArray, missing)

/-- What the compile with the inputs `spec` asked, from its trace `qtrace` and its read record `reads`, and what may be
missing there. -/
def Project.asked (p : Project) (spec : CompileSpec) (answerer : Answerer) (below : Below) (doubt? : Option Reason)
    (stage qtrace reads setupFile : FilePath) :
    IO Compiled := do
  let trace ← ofExcept "its question trace" (Trace.decode? (← IO.FS.readBinFile qtrace))
  let mut missing := #[]
  -- the reads that no question stands for, as Lake's decision refuses them (`candidateFailure`, `searchFreeRefusal?`)
  let strict ← mayBeStrict spec
  let flags := trace.flags.filter fun (flag, _) => !(flag == .sealed && clockOnly strict trace.sealedReaders)
  for (flag, detail) in flags do
    unless lostImports flag do
      missing := missing.push s!"{flag.label}: {detail}"
  unless trace.searchFree do missing := missing.push "it could load an import through the search path"
  unless trace.runtimeDigest.map hexOfBytes == spec.runtimeDigest.map (·.hex) do
    missing := missing.push "it ran with another Lean runtime than the one that was there when this build began"
  let (used, inParts, unread) ← readsOf p reads spec.setup stage setupFile
  -- as Lake's own check (`SelfCheck`): the answers that the compile saw are the ones that the records of its imports give
  let own ← ownAnswerer answerer
  for (q, saw) in trace.questions do
    let now ← computed own q
    unless now.digest == saw do
      let saw := Lake.Usage.Answer.ofDigest saw
      missing := missing.push s!"it saw {saw.text} for {q.render}, and the records of its imports give {now.text}"
  let more ← beyond p.records {imports := spec.imports, closure := answerer.closure}
  let questions ← trace.questions.mapM fun (q, saw) => return (q, ← more.beside own q saw)
  return {
    questions, used, inParts, missing := missing ++ unread
    below? := if doubt?.isSome || flags.any (lostImports ·.1) then some below.deep else none }

/-- Compiles `m`, whose imports are settled. -/
def Project.compile (p : Project) (m : Name) : IO Compiled := do
  let start ← IO.monoMsNow
  let s ← p.current m
  let mod := s.module
  let (spec, known?) ← match ← p.toCompile s with
    | .ok r => pure r
    | .error r => return {failed? := some r.render}
  -- each process has its own, since a compile can outlive an engine that is killed, and the next one compiles here too
  let stage := stages mod.pkg / s!"{m}.{← IO.Process.getPID}"
  IO.FS.createDirAll stage
  let staged (file : FilePath) : FilePath := stage / (file.fileName.getD "out")
  let reads := stage / "reads.lean.json"
  let identity := (compileIdentity spec).hex
  let args := mod.weakLeanArgs ++ mod.leanArgs ++ #[s!"--reads={reads}", s!"--qtrace={staged mod.qtraceFile}",
    s!"--qcontrib={staged mod.qcontribFile}", s!"--qtimes={staged mod.qtimesFile}", s!"--qtrace-identity={identity}"]
  let parts : Array (String × FilePath) := #[("olean", mod.oleanFile), ("ilean", mod.ileanFile), ("c", mod.cFile)] ++
    if s.isModule then s.moduleParts else #[]
  let out (part : String) : Option FilePath := (parts.find? (·.1 == part)).map (staged ·.2)
  let arts : ModuleArtifacts := {
    lean? := mod.leanFile, olean? := out "olean", oleanServer? := out "olean.server", oleanPrivate? := out "olean.private"
    ilean? := out "ilean", irSig? := out "ir.sig", ir? := out "ir", c? := out "c" }
  let relFile : FilePath := spec.sourceName
  let act : LogIO Unit := compileLeanModule relFile relFile spec.setup mod.setupFile arts args p.ws.leanPath p.lean.lean
    (takeSlot := false) (cwd? := some mod.pkg.dir) (leanEnv := p.env)
  let (ok?, log) ← act.run?
  if ok?.isNone then
    IO.FS.removeDirAll stage
    let errors := log.entries.filter (·.level == .error) |>.map (·.message.trimAscii.toString)
    return {failed? := some ("; ".intercalate errors.toList), ms := (← IO.monoMsNow) - start}
  let changed := (← p.readSource mod).sha256 != s.sha256
  let asked : Compiled ← match known? with
    | some (answerer, below) => p.asked spec answerer below (← p.doubt? s below) stage (staged mod.qtraceFile) reads mod.setupFile
    | none => pure {missing := p.otherToolchain?.toArray}
  -- the messages, as Lake keeps them, since who keeps a module shows them again
  let logFile := mod.leanLibPath "log.json"
  IO.FS.writeFile (staged logFile) (toJson (log.filter (·.level ≥ .info))).compress
  -- not the trace: the engine has its questions, nobody reads the file again, and it is not the same after each compile
  let outputs ← (parts ++ #[("qcontrib", mod.qcontribFile), ("log", logFile)]).filterM fun (_, file) => (staged file).pathExists
  let settle : IO Unit := do
    for (_, file) in outputs do
      if let some dir := file.parent then IO.FS.createDirAll dir
      IO.FS.rename (staged file) file
    s.removeStale
    IO.FS.removeDirAll stage
    p.readRecord m
  return {asked with
    settle, wait := waitForClock (stages mod.pkg) (outputs.map (·.2)), identity, outputs := outputs.map fun (n, f) => (n, outputOf mod.pkg n f)
    missing := if changed then asked.missing.push "its source changed while it compiled" else asked.missing
    ms := (← IO.monoMsNow) - start }

end LeanPlug
