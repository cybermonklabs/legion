import Lake
import LeanPlug.Index

/-!
# `answers TOOLCHAIN JOBS [plain]`: the full records of compiles, answered over the records of today

For `leanplug run --check`. Each line on standard input is one module as JSON: its name, whether it begins with `module`,
whether it may ask for a strict record (`usage.strict`), its imports, the setup file that its compile would get today, the record
of what it gives to others (`.qcontrib`) if it has a result, and full records of its compiles (`.qtrace`: each question with the
digest of its answer), each with the short record of the same compile (`.qkeys`), if there is one. Lake's own `Answerer`
answers each question over the closure that this setup names, and nothing here asks how the plug-in decided.

For each module it writes one line, in any order. It says in `doubts` why a compile above this module can meet something there
that no record says, if it can: for a compile that may not ask for a strict record, and for one that may. For each full record: the identity of its compile, how many questions it has
(`asked`), whether it has a short one (`has_keys`), and
- `other`: those with another answer today, each with the recorded answer and today's;
- `unlisted`: those that the short record does not hold, so that no decision by it could look at them;
- `unanswered`: those of which nobody can say whether the answer is the same. The compile or Lake had only the mark that stands
  for an answer that nothing vouches for. Or one module declares the name and another one has it only as compiled code: the
  answer is of the one that comes first, so it can be the same though the other one changed (`Lake.Usage.Answer.ambiguous?`),
  and Lake keeps no module by it;
- `partly`: why its answers are not all that it rests on, if they are not. The compile read something that no question stands for,
  or a record of a module that it loads says so. Lake keeps no such module either.
It writes `error` in place of all that where a module can't be looked at. It ends when its input does.

With `plain`, Lake fills its index itself (`LeanPlug.Index`), for a comparison of the two: the replies have to be the same.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System LeanPlug

namespace Answers

/-- One module, as it is asked about. -/
structure Request where
  /-- The name as it was given. -/
  name : String
  isModule : Bool
  /-- Whether its compile may be one that also records what depends on the clock (`Lake.Usage.mayBeStrict`). -/
  isStrict : Bool
  imports : Array Import
  setup : FilePath
  /-- What it gives to others today, if it has a result. -/
  record? : Option FilePath
  /-- Full records, each with the short one of the same compile. -/
  records : Array (FilePath × Option FilePath)

def Request.of (line : String) : Except String Request := do
  let j ← Json.parse line
  let records ← (← j.getObjValAs? (Array Json) "records").mapM fun r => do
    return (⟨← r.getObjValAs? String "trace"⟩, (← r.getObjValAs? (Option String) "keys").map FilePath.mk)
  return {
    name := ← j.getObjValAs? String "module"
    isModule := ← j.getObjValAs? Bool "isModule"
    isStrict := ← j.getObjValAs? Bool "isStrict"
    imports := ← j.getObjValAs? (Array Import) "imports"
    setup := ⟨← j.getObjValAs? String "setup"⟩
    record? := (← j.getObjValAs? (Option String) "record").map FilePath.mk
    records }

/-- The toolchain, by its manifest. -/
structure Tool where
  root : FilePath
  manifest : Lean.Toolchain.Manifest
  store : Store
  /-- Whether Lake fills its index itself. -/
  isPlain : Bool

/-- The compile of a module, as far as its closure depends on it: the rest is for its identity, which nobody asks here. -/
def specOf (t : Tool) (r : Request) (setup : ModuleSetup) : CompileSpec :=
  let none : Lake.Sha256 := sha256Bytes .empty
  { module := r.name.toName, sourcePath := "", sourceName := "", source := ⟨none, 0⟩, isModule := r.isModule, isPrelude := false
    precompile := false, imports := r.imports, setup, leanPath := #[], leanFlags := #[], env := #[], plugins := #[]
    dynlibs := #[], compilerDigest := none, coreContribDigest := none, toolchainGithash := t.manifest.githash
    toolchainDigest := "", release := "", toolchainRoot := t.root, runtimeDigest := Option.none, platform := "" }

def told (q : Question) (more : List (String × Json)) : Json :=
  Json.mkObj (("question", toJson q.render) :: more)

/-- Why a compile above the module `name`, whose record begins with `head`, can meet there what no record says. `isStrict` is of
that compile. -/
def doubt? (isStrict : Bool) (name : Name) (head : ContribHead) : Option String :=
  if head.sealedRead && !clockOnly isStrict head.sealedReaders then some s!"{name} read past the records"
  else if !head.complete then some s!"the record of {name} is not complete"
  else none

/-- Why a module with these imports can hand on what no record says, though its own compile read nothing of that. -/
def opens? (closure : Closure) (importer : Name) (imports : Array Import) : Option String :=
  let isSealed (m : Name) := (closure.find? m).elim (Lean.sealedDataModules.contains m) (·.loaded.head.sealedInternals)
  (imports.find? fun i => i.importAll && isSealed i.module).map fun i =>
    s!"{importer} opens {i.module}, whose internals no record names"

/-- Why what the records of this closure say is not all that a compile can read of it, as `Lake.Usage.checkClosure` finds it. -/
def partlyBelow? (r : Request) (closure : Closure) : Option String :=
  closure.modules.findSome? (fun cm => doubt? r.isStrict cm.name cm.loaded.head) <|>
    opens? closure r.name.toName r.imports <|>
    (closure.modules.filter (·.origin == .workspace)).findSome? fun cm => opens? closure cm.name cm.loaded.head.imports

def orThrow (what : FilePath) : Except String α → IO α
  | .ok a => return a
  | .error e => throw <| IO.userError s!"{what}: {e}"

/-- Why a compile above this module can meet there what no record says: one that may not ask for a strict record, and one that
may. Lake looks only at the modules that a compile loads. But one of those can hold code of a module that it does not load, so
whoever asks has to look at all that is below. -/
def doubts (r : Request) (closure : Closure) : IO (Array (Option String)) := do
  let some record := r.record? | return #[none, none]
  let head ← orThrow record (Contrib.decodeHead? (← IO.FS.readBinFile record))
  let name := r.name.toName
  return #[false, true].map fun isStrict => doubt? isStrict name head <|> opens? closure name r.imports

/-- Why the questions of this full record are not all that its compile read (`Lake.Usage.flagFailure?`). -/
def partly? (r : Request) (trace : Trace) : Option String :=
  let isExcused := clockOnly r.isStrict trace.sealedReaders
  (trace.flags.find? fun (flag, _) => flag != .sealed || !isExcused).map fun (flag, detail) => s!"{flag.label}: {detail}"

/-- What today's answers say of one full record. -/
def compare (answerer : Answerer) (trace : Trace) (asked? : Option Asked) (partly : Option String) : IO Json := do
  let mut other := #[]
  let mut unlisted := #[]
  let mut unanswered := #[]
  for (q, d) in trace.questions do
    if let some asked := asked? then
      unless asked.asks q do unlisted := unlisted.push (toJson q.render)
    let now ← answerer.answer q
    let both (now : String) := [("then", toJson (Lake.Usage.Answer.ofRecorded q d).text), ("now", toJson now)]
    if now.holds d then
      if let some why := now.ambiguous? then
        unanswered := unanswered.push (told q (both s!"of the first of two modules: {why}"))
      continue
    -- the mark is on both sides, or Lake has no way to answer
    if now.digest == unvouchedDigest && (d == unvouchedDigest || now.text.startsWith "unanswered") then
      unanswered := unanswered.push (told q (both now.text))
    else
      other := other.push (told q (both now.text))
  return Json.mkObj [("identity", toJson (bytesHex trace.identity)), ("asked", toJson trace.questions.size),
    ("has_keys", toJson asked?.isSome), ("other", .arr other), ("unlisted", .arr unlisted), ("unanswered", .arr unanswered),
    ("partly", toJson partly)]

/-- Puts what the modules of this closure give into the index of `memo`, each in the views that `Memo.indexClosure` puts there.
`Answerer` would do it too, one view after the other, which takes minutes for the modules of Lean itself. -/
def index (memo : Memo) (closure : Closure) (records : Array Contrib) : BaseIO Unit := do
  let indexed ← memo.indexed.get
  for isExported in [false, true] do
    let new := (closure.modules.zip records).filterMap fun (cm, contrib) => do
      guard (cm.isExported == isExported)
      let hex := cm.loaded.sha256.hex
      let views := #[cm.loadedView, cm.irView] ++ (cm.viewFor .publicConst).toArray
      let views := views.filter fun v => !indexed.contains s!"{hex}:{itemsKey v isExported}"
      guard !views.isEmpty
      return {module := cm.name, hex, contrib, views : Whole}
    unless new.isEmpty do memo.addViews new (itemsKey · isExported) isExported

/-- The fields of the reply for one module. -/
def look (t : Tool) (r : Request) : IO (List (String × Json)) := do
  let spec := specOf t r (← ModuleSetup.load r.setup)
  let failure ← IO.mkRef none
  let seen ← IO.mkRef {}
  let contrib (spec : CompileSpec) := ContribSource.once (contribSource spec t.store failure) seen
  let memo := t.store.memo
  let (_, closure) ← spec.closure memo t.root t.manifest.exact? contrib
  let doubts := ("doubts", toJson (← doubts r closure))
  if r.records.isEmpty then return [doubts, ("records", .arr #[])]
  let records ← match ← (memo.wholeClosure closure).run with
    | .ok records => pure records
    | .error reason => throw <| IO.userError reason.render
  unless t.isPlain do index memo closure records
  let answerer ← Answerer.ofClosure closure records t.manifest.githash memo t.manifest.exact?
  let below := partlyBelow? r closure
  let found ← r.records.mapM fun (trace, keys?) => do
    let full ← orThrow trace (Trace.decode? (← IO.FS.readBinFile trace))
    unless full.module == r.name.toName do throw <| IO.userError s!"{trace} is the record of {full.module}"
    let keys? ← keys?.mapM fun file => do
      let keys ← orThrow file (Keys.decode? (← IO.FS.readBinFile file))
      unless keys.identity == full.identity do throw <| IO.userError s!"{file} is of another compile than {trace}"
      return keys
    let searched := if keys?.all (·.searchFree) then none else some "it could load an import by a search in directories"
    compare answerer full (keys?.map Asked.of) (partly? r full <|> searched <|> below)
  return [doubts, ("records", .arr found)]

end Answers

open Answers

def main (args : List String) : IO UInt32 := do
  let (root, jobs, isPlain) ← match args with
    | [root, jobs] => pure (root, jobs, false)
    | [root, jobs, "plain"] => pure (root, jobs, true)
    | _ => IO.eprintln "usage: answers TOOLCHAIN JOBS [plain] < MODULES"; return 2
  let root ← IO.FS.realPath root
  let manifest ← IO.ofExcept (← Lean.Toolchain.readManifest root)
  -- nothing is stored: this gives only the tables that all modules share
  let t : Tool := {root, manifest, store := ← Store.ofDir root root, isPlain}
  let input ← Std.Mutex.new (← IO.getStdin)
  let out ← Std.Mutex.new (← IO.getStdout)
  let work : IO Unit := do
    repeat
      let line ← input.atomically (m := IO) do (← get).getLine
      if line.isEmpty then break
      let r ← IO.ofExcept (Request.of line)
      let name := ("module", toJson r.name)
      let reply ← match ← (look t r).toBaseIO with
        | .ok found => pure (Json.mkObj (name :: found))
        | .error e => pure (Json.mkObj [name, ("error", toJson (toString e))])
      out.atomically (m := IO) do
        (← get).putStrLn reply.compress
        (← get).flush
  let threads ← (Array.range (max 1 (jobs.toNat?.getD 1))).mapM fun _ => IO.asTask (prio := .dedicated) work
  for thread in threads do IO.ofExcept (← IO.wait thread)
  return 0
