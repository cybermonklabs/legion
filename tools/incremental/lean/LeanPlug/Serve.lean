import LeanPlug.Compile

/-!
# The plug-in's side of the engine's messages

`tools/incremental/engine/src/message.rs` defines the messages. This plug-in's own questions are Lake's kinds
(`LeanPlug.keyText`), which all depend on the module that asks, and three that do not:

- `compile M`: the inputs of `M`'s compile besides its imports' contents, as Lake's compile identity.
- `sees M`: what `M` sees of the project and the toolchain (`LeanPlug.standpoint`), which is its standpoint. To find it
  takes time for each module below `M`, so it rests on:
- `graph M`: the same as found from the imports of `M` alone (`LeanPlug.Below.graph`).

The answer for all to a question of Lake's kinds is `LeanPlug.Records.free`.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System

namespace LeanPlug

def own (kind of : String) : Json := Json.mkObj [("own", .arr #[.str kind, .str of])]

def digestJson (d : Digest) : Json := if d == .absent then .bool false else .str d.hex

/-- The numbers of this plug-in's questions and facts, each said once since it started. -/
structure Numbers where
  names : Std.HashMap Question Nat := {}
  facts : Std.HashMap (Nat × Digest) Nat := {}

/-- What the engine asked, for a person who wants to know what a build cost (`LEANPLUG_COUNTS`). -/
structure Counts where
  requests : Nat := 0
  forAll : Nat := 0
  forOne : Nat := 0
  asks : Nat := 0
  /-- Nanoseconds in reading requests, in finding the units, in what is known of a module before it compiles, in making
  closures, in the answers for all, in those for one module, and in writing answers. -/
  reading : Nat := 0
  units : Nat := 0
  before : Nat := 0
  seeing : Nat := 0
  answeringAll : Nat := 0
  answeringOne : Nat := 0
  writing : Nat := 0
  /-- `answeringOne` by kind, with the number of answers. -/
  byKind : Std.HashMap String (Nat × Nat) := {}

/-- Where the units, their answers and their results come from: a project (`Project.backend`), or records of builds
that were captured (`programs/captured.lean`). -/
structure Backend where
  records : Records
  /-- The githash of the Lean that compiles, which a compile can ask for. -/
  githash : String
  /-- Reads the project again, and gives the units, each with those that it imports. -/
  units : IO (Array (Name × Array Name))
  /-- What is known to matter before a module compiles. -/
  asks : Name → IO (Array Json)
  /-- The inputs of a module's compile besides its imports' contents, if they are known. -/
  identity : Name → IO (Option String)
  /-- The files that say what a module imports. -/
  sources : Name → IO (Array String)
  /-- `Below.graph` of what a module imports, or why it may not be kept. -/
  graph : Name → IO (Except String Digest)
  /-- What a module sees, with `Closure.outside?` of it, or why it may not be kept. -/
  sees : Name → IO (Except String (Closure × Option Digest))
  /-- What answers for a module, or why it may not be kept. -/
  answerer : Name → IO (Except String Answerer)
  run : Name → IO Compiled
  finish : IO Unit := pure ()

/-- What the server keeps between requests. -/
structure Server where
  backend : Backend
  /-- What stands for all that a module sees, and what for all that the project gives under a question. A test puts a
  wrong one here. -/
  view : Closure → Option Digest → Digest
  forAll : Question → BaseIO Digest
  out : IO.FS.Stream
  lock : Std.Mutex Unit
  numbers : Std.Mutex Numbers
  counts : IO.Ref Counts
  /-- The questions that the engine gave numbers. -/
  asked : IO.Ref (Array Json)

def Server.say (s : Server) (j : Json) : IO Unit := do
  let line := j.compress ++ "\n"
  s.lock.atomically (m := IO) do s.out.putStr line; s.out.flush

/-- Runs `act`, and adds its time to the counts. -/
def Server.timed (s : Server) (add : Counts → Nat → Counts) (act : IO α) : IO α := do
  let start ← IO.monoNanosNow
  let a ← act
  let took := (← IO.monoNanosNow) - start
  s.counts.modify (add · took)
  return a

/-- What takes time for each module that `act` finds below another. -/
def Server.seeing (s : Server) (act : IO α) : IO α := s.timed (fun n t => {n with seeing := n.seeing + t}) act

def Server.units (s : Server) : IO Json := do
  let units ← s.timed (fun n t => {n with units := n.units + t}) s.backend.units
  return .arr <| units.map fun (m, needs) =>
    Json.mkObj [("unit", .str m.toString), ("asker", .str m.toString), ("standpoint", own "sees" m.toString),
      ("needs", toJson (needs.toList.eraseDups.map (·.toString)))]

/-- What is known of a module before it compiles. -/
def Server.known (s : Server) (act : IO α) : IO α := s.timed (fun n t => {n with before := n.before + t}) act

/-- An answer that changes only when one of these files does, or when a unit ends: it is read from the records of modules,
which a build writes and nobody else. -/
def restsOnMade (answer : List (String × Json)) (files : Array String := #[]) : Json :=
  Json.mkObj <| answer ++ [("complete", .bool true),
    ("rests_on", .arr <| files.map (fun f => Json.mkObj [("file", .str f)]) |>.push (Json.mkObj [("made", .null)]))]

/-- The answer to `q` of the module `asker?`, for whom `seen` answers. -/
def Server.answer (s : Server) (asker? : Option Name) (seen : IO (Except String Answerer)) (q : Json) : IO Json := do
  let (kind, of) ← match q with
    | .obj o => match o.toList with
      | [(k, v)] => pure (k, v)
      | _ => throw <| IO.userError s!"this is no question: {q.compress}"
    | _ => throw <| IO.userError s!"this is no question: {q.compress}"
  match kind, of with
  | "units", .null => return Json.mkObj [("value", ← s.units)]
  | "units", _ => return Json.mkObj [("value", .arr #[])]
  | "asks", .str m =>
    return Json.mkObj [("value", Json.mkObj [("asks", .arr (← s.known (s.backend.asks m.toName))),
      ("complete", .str "what Lean asks of a module's imports is known only once it has compiled")])]
  | "may_keep", .str m =>
    match ← s.known (s.backend.graph m.toName) with
    | .ok _ => return .str "yes"
    | .error _ => return .null
  | "own", .arr #[.str "compile", .str m] => return ((← s.known (s.backend.identity m.toName)).map Json.str).getD .null
  | "own", .arr #[.str "sees", .str m] =>
    match ← s.seeing (s.backend.sees m.toName) with
    | .ok (c, outside?) =>
      return Json.mkObj [("answer", .str (s.view c outside?).hex), ("rests_on", .arr #[own "graph" m]),
        ("complete", .bool true)]
    | .error _ => return .null
  | "own", .arr #[.str "graph", .str m] =>
    match ← s.known (s.backend.graph m.toName) with
    | .ok d => return restsOnMade [("answer", .str d.hex)] (← s.backend.sources m.toName)
    | .error _ => return .null
  | "own", .arr #[.str kind, .str key] =>
    let some q := ofText? kind key | return .null
    if asker?.isNone then
        let d ← s.timed (fun n t => {n with answeringAll := n.answeringAll + t}) (s.forAll q)
        return restsOnMade [("by_asker", .bool true), ("answer", digestJson d)]
    let .ok a ← seen | return .null
    let (d?, text) ← s.timed (fun n t =>
      let (k, ns) := n.byKind.getD kind (0, 0)
      {n with answeringOne := n.answeringOne + t, byKind := n.byKind.insert kind (k + 1, ns + t)}) (answerFor a q)
    return restsOnMade [("answer", d?.elim .null digestJson), ("text", .str text)]
  | _, _ => return .null

/-- The numbers of these facts. What has none yet is said first, in the order of the numbers. -/
def Server.facts (s : Server) (questions : Array (Question × Digest)) : IO (Array Nat) :=
  s.numbers.atomically (m := IO) do
    let mut known ← get
    let mut names := #[]
    let mut facts := #[]
    let mut out := Array.emptyWithCapacity questions.size
    for (q, d) in questions do
      let name ← match known.names[q]? with
        | some n => pure n
        | none =>
          let n := known.names.size
          known := {known with names := known.names.insert q n}
          names := names.push (own q.kind.label (keyText q))
          pure n
      match known.facts[(name, d)]? with
      | some n => out := out.push n
      | none =>
        let n := known.facts.size
        known := {known with facts := known.facts.insert (name, d) n}
        facts := facts.push (.arr #[toJson name, if d == unvouchedDigest then .null else digestJson d])
        out := out.push n
    unless names.isEmpty do s.say <| Json.mkObj [("names", .arr names)]
    unless facts.isEmpty do s.say <| Json.mkObj [("facts", .arr facts)]
    set known
    return out

def Server.ran (s : Server) (m : Name) (c : Compiled) : IO Unit := do
  let base := [("unit", Json.str m.toString), ("took_ms", toJson c.ms)]
  s.counts.modify fun n => {n with asks := n.asks + c.questions.size}
  if let some why := c.failed? then
    s.say <| Json.mkObj [("ran", Json.mkObj <| base ++ [("ended", .str "failed"), ("word", .str why)])]
    return
  let file (f : String) : Json := Json.mkObj [("file", .str f)]
  let used := c.used.map fun
    | .file f => file f
    | .dir d => Json.mkObj [("dir", .str d)]
  let facts := (← s.facts c.questions).map toJson
  -- the files of its imports, which whoever watches the process sees it open: all of its questions together stand for
  -- all of them, since a question that found nothing speaks of each
  let opened := c.inParts.map file
  let whole := (← IO.getEnv "LEANPLUG_WHOLE_FILES").isSome
  let parts := if whole || opened.isEmpty then #[] else
    #[Json.mkObj [("files", toJson c.inParts), ("asked", .arr facts)]]
  let asked := used ++ if whole then facts ++ opened else if opened.isEmpty then facts else opened
  let outputs := c.outputs.map (fun (n, f) => (n, Json.mkObj [("path", .str f.toString)])) ++
    c.texts.map fun (n, t) => (n, Json.mkObj [("text", .str t)])
  s.say <| Json.mkObj [("ran", Json.mkObj <| base ++ [("ended", .str "done"),
    ("asked", .arr asked), ("parts", .arr parts),
    ("complete", if c.missing.isEmpty then .bool true else .str ("; ".intercalate c.missing.toList)),
    -- `lean --reads` lists what the process read, started and connected to, `readsOf` puts what no question stands for
    -- in `missing`, and `unsupported?` refuses native code, which could do more than Lean can list
    ("observed_by", .str "plug-in"),
    ("outputs", Json.mkObj outputs.toList)])]

/-- Compiles these modules, one after the other, and says how each ended. -/
def Server.run (s : Server) (id : Nat) (units : Array Name) : IO Unit := do
  for m in units do
    s.ran m (← try s.backend.run m catch e => pure {failed? := some (toString e)})
  s.say <| Json.mkObj [("done", toJson id)]

def Project.backend (p : Project) : Backend := {
  records := p.records, githash := p.lean.githash, finish := p.save, run := p.compile
  units := do
    let sources ← p.readSources
    for (m, _) in ← p.records.held.get do
      unless sources.contains m do p.records.put m none
    p.graph.forget
    for (m, _) in sources do p.readRecord m
    let names := (sources.toArray.map (·.1)).qsort Name.quickLt
    return names.map fun m => (m, ((sources[m]?).elim #[] (·.imports)).map (·.module) |>.filter sources.contains)
  asks := fun m => do
    return #[Json.mkObj [("file", .str (p.name (← p.current m).module.leanFile))], own "compile" m.toString]
  identity := fun m => return some (compileIdentity (p.inputs (← p.current m))).hex
  sources := fun m => return #[p.name (← p.current m).module.leanFile]
  graph := fun m => return (← p.mayKeep (← p.current m)).map (·.graph) |>.mapError (·.render)
  sees := fun m => return (← p.seen (← p.current m)).map (fun s => (s.closure, s.outside?)) |>.mapError (·.render)
  answerer := fun m => return (← p.answerer (← p.current m)).map (·.2) |>.mapError (·.render) }

/-- Answers requests until the input ends. -/
def serve (backend : Backend) (view : Closure → Option Digest → Digest := standpoint)
    (forAll : Question → BaseIO Digest := backend.records.free backend.githash) : IO UInt32 := do
  let s : Server := {
    backend, view, forAll, out := ← IO.getStdout, lock := ← Std.Mutex.new (), numbers := ← Std.Mutex.new {}
    counts := ← IO.mkRef {}, asked := ← IO.mkRef #[] }
  s.say <| Json.mkObj [("plugin", Json.mkObj [("speaks", 3), ("name", .str "lean"),
    ("version", .str s!"4, questions {Trace.version}, records {Contrib.version}"), ("takes", 64), ("numbers", .bool true)])]
  let stdin ← IO.getStdin
  let mut running : Array (Task (Except IO.Error Unit)) := #[]
  repeat
    let line ← stdin.getLine
    if line.isEmpty then break
    try
      let request ← s.timed (fun n t => {n with reading := n.reading + t}) (ofExcept "a request" (Json.parse line))
      if let .ok (.arr names) := request.getObjVal? "names" then
        s.asked.modify (· ++ names)
      else if let .ok a := request.getObjVal? "answer" then
        let asker? := (a.getObjValAs? String "asker").toOption.map (·.toName)
        let numbered ← s.asked.get
        let questions ← ofExcept "a request" (a.getObjValAs? (Array Json) "questions")
        -- the closure of who asks, made once and only if a question needs it
        let made ← IO.mkRef none
        let seen : IO (Except String Answerer) := do
          if let some a ← made.get then return a
          let a ← match asker? with
            | some m => s.seeing (s.backend.answerer m)
            | none => pure (.error "nobody asks")
          made.set (some a)
          return a
        let answers ← questions.mapM fun q => do
          let q ← match q with
            | .num n => match numbered[n.mantissa.toNat]? with
              | some q => pure q
              | none => throw <| IO.userError s!"the engine gave no question the number {n}"
            | q => pure q
          s.answer asker? seen q
        s.timed (fun n t => {n with writing := n.writing + t}) (s.say <| Json.mkObj [("answers", .arr answers)])
        s.counts.modify fun n => {n with
          requests := n.requests + 1
          forAll := n.forAll + if asker?.isNone then questions.size else 0
          forOne := n.forOne + if asker?.isSome then questions.size else 0}
      else
        let r ← ofExcept "a request" (request.getObjVal? "run")
        let id ← ofExcept "a request" (r.getObjValAs? Nat "id")
        let units ← ofExcept "a request" (r.getObjValAs? (Array Json) "units")
        let units ← units.mapM fun u => ofExcept "a request" (u.getObjValAs? String "unit")
        running := running.push (← IO.asTask (prio := .dedicated) (s.run id (units.map (·.toName))))
    catch e => s.say <| Json.mkObj [("failed", .str (toString e))]
  for t in running do IO.ofExcept (← IO.wait t)
  if let some file ← IO.getEnv "LEANPLUG_COUNTS" then
    let n ← s.counts.get
    let known ← s.numbers.atomically (m := BaseIO) get
    let line := Json.mkObj [("requests", toJson n.requests), ("for_all", toJson n.forAll), ("for_one", toJson n.forOne),
      ("reading_ms", toJson (n.reading / 1000000)), ("units_ms", toJson (n.units / 1000000)),
      ("before_ms", toJson (n.before / 1000000)), ("seeing_ms", toJson (n.seeing / 1000000)), ("answering_all_ms", toJson (n.answeringAll / 1000000)),
      ("answering_one_ms", toJson (n.answeringOne / 1000000)), ("writing_ms", toJson (n.writing / 1000000)),
      ("one_by_kind", Json.mkObj <| n.byKind.toList.map fun (k, c, ns) => (k, .arr #[toJson c, toJson (ns / 1000000)])),
      ("asks_of_runs", toJson n.asks), ("questions", toJson known.names.size), ("facts", toJson known.facts.size)]
    let h ← IO.FS.Handle.mk file .append
    h.putStrLn line.compress
  s.backend.finish
  return 0

end LeanPlug
