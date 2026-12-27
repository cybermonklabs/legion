import LeanPlug.Compile

/-!
# The plug-in's side of the engine's messages

`tools/incremental/engine/src/message.rs` defines the messages. This plug-in's own questions are Lake's kinds
(`LeanPlug.keyText`), which all depend on the module that asks, and four that do not:

- `compile M`: the inputs of `M`'s compile besides its imports' contents, as Lake's compile identity.
- `sees M`: what `M` sees of the project and the toolchain (`LeanPlug.standpoint`), which is its standpoint. To find it
  takes time for each module below `M`, so it rests on:
- `graph M`: the same as found from the imports of `M` alone (`LeanPlug.Below.graph`).
- `records`: which records the project has (`LeanPlug.Records.digest`).

The answer for all to a question of Lake's kinds is `LeanPlug.Records.free`. It rests on `records`.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System

namespace LeanPlug

def own (kind of : String) : Json := Json.mkObj [("own", .arr #[.str kind, .str of])]

def digestJson (d : Digest) : Json := if d == .absent then .bool false else .str d.hex

/-- A question of the engine, read once: it asks most of them many times, by their numbers. -/
inductive Ask where
  | units
  /-- The units that a unit makes, of which Lean has none. -/
  | unitsOf
  | asks (m : Name)
  | mayKeep (m : Name)
  | compile (m : Name)
  | sees (m : Name)
  | graph (m : Name)
  | records
  | lake (q : Question)
  /-- One that this plug-in does not know, from another version of it. -/
  | unknown

def Ask.ofJson (q : Json) : Except String Ask := do
  let .obj o := q | throw s!"this is no question: {q.compress}"
  let [(kind, of)] := o.toList | throw s!"this is no question: {q.compress}"
  return match kind, of with
    | "units", .null => .units
    | "units", _ => .unitsOf
    | "asks", .str m => .asks m.toName
    | "may_keep", .str m => .mayKeep m.toName
    | "own", .arr #[.str "compile", .str m] => .compile m.toName
    | "own", .arr #[.str "sees", .str m] => .sees m.toName
    | "own", .arr #[.str "graph", .str m] => .graph m.toName
    | "own", .arr #[.str "records", _] => .records
    | "own", .arr #[.str kind, .str key] => (ofText? kind key).elim .unknown .lake
    | _, _ => .unknown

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
  closures, in the answers for all, in those for one module, in writing answers, in the compiles, and in saying what they
  asked. Where threads work side by side, it is the sum of their times. -/
  reading : Nat := 0
  units : Nat := 0
  before : Nat := 0
  seeing : Nat := 0
  answeringAll : Nat := 0
  answeringOne : Nat := 0
  writing : Nat := 0
  compiling : Nat := 0
  telling : Nat := 0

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
  /-- What stands for all that a module sees, what for all that the project gives under a question, made for each thread that
  asks, and what for all the records of the project. A test puts a wrong one here. -/
  view : Closure → Option Digest → Digest
  forAll : BaseIO (Question → BaseIO Digest)
  digest : BaseIO Digest
  out : IO.FS.Stream
  lock : Std.Mutex Unit
  numbers : Std.Mutex Numbers
  counts : IO.Ref Counts
  /-- The questions that the engine gave numbers. -/
  asked : IO.Ref (Array Ask)
  /-- How many requests to run are not done. -/
  running : IO.Ref Nat
  /-- Held while a request is answered, and while a module ends: the engine takes an answer to be of the state after the
  `ran` lines that came before it, and of no later one. -/
  still : Std.Mutex Unit

def Server.sayLine (s : Server) (line : String) : IO Unit :=
  s.lock.atomically (m := IO) do s.out.putStr (line.push '\n'); s.out.flush

def Server.say (s : Server) (j : Json) : IO Unit := s.sayLine j.compress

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

/-- What an answer rests on that changes only when a unit ends: it is read from the records of modules, which a build
writes and nobody else. -/
def made : Json := Json.mkObj [("made", .null)]

/-- What stands for all that an answer for all reads. -/
def records : Json := own "records" ""

/-- The answer to a question that is not one of Lake's kinds. -/
def Server.answer (s : Server) : Ask → IO Json
  | .units => return Json.mkObj [("value", ← s.units)]
  | .unitsOf => return Json.mkObj [("value", .arr #[])]
  | .asks m =>
    return Json.mkObj [("value", Json.mkObj [("asks", .arr (← s.known (s.backend.asks m))),
      ("complete", .str "what Lean asks of a module's imports is known only once it has compiled")])]
  | .mayKeep m => return match ← s.known (s.backend.graph m) with | .ok _ => .str "yes" | .error _ => .null
  | .compile m => return ((← s.known (s.backend.identity m)).map Json.str).getD .null
  | .sees m => do
    let .ok (c, outside?) ← s.seeing (s.backend.sees m) | return .null
    return Json.mkObj [("answer", .str (s.view c outside?).hex), ("complete", .bool true),
      ("rests_on", .arr #[own "graph" m.toString])]
  | .graph m => do
    let .ok d ← s.known (s.backend.graph m) | return .null
    let files := (← s.backend.sources m).map fun f => Json.mkObj [("file", .str f)]
    return Json.mkObj [("answer", .str d.hex), ("complete", .bool true), ("rests_on", .arr (files.push made))]
  | .records => return Json.mkObj [("answer", .str (← s.digest).hex),
      ("complete", .bool true), ("rests_on", .arr #[made])]
  | .lake _ | .unknown => return .null

/-- The end of an answer to one of Lake's kinds, which rests on this. There are so many that they are written as text. -/
def restsOn (what : Json) : String := s!",\"complete\":true,\"rests_on\":[{what.compress}]}"

/-- The texts that these give, side by side, with a comma between them. -/
def sideBySide (parts : Array (IO String)) : IO String := do
  let texts ← if parts.size ≤ 1 then parts.mapM id else
    (← parts.mapM (IO.asTask ·)).mapM fun t => do IO.ofExcept (← IO.wait t)
  return ",".intercalate texts.toList

/-- `answer` for each of these, in parts of `size`: an engine asks tens of thousands at once. For each part `start` makes
what its thread alone uses. -/
def inParts (asks : Array α) (size : Nat) (start : IO β) (answer : β → String → α → IO String) : Array (IO String) :=
  (Array.range ((asks.size + size - 1) / size)).map fun i => do
    let b ← start
    let mut line := ""
    for q in asks.extract (i * size) ((i + 1) * size) do
      unless line.isEmpty do line := line.push ','
      line ← answer b line q
    return line

/-- How many questions of Lake's kinds one thread answers. -/
def answersAtOnce : Nat := 2048

def Server.lakeAnswers (s : Server) (asker? : Option Name) (asks : Array Question) : IO String := do
  let some asker := asker?
    | let rests := restsOn records
      let parts := inParts asks answersAtOnce s.forAll fun forAll line q => do
        return line ++ "{\"by_asker\":true,\"answer\":" ++ (digestJson (← forAll q)).compress ++ rests
      sideBySide (parts.map (s.timed (fun n t => {n with answeringAll := n.answeringAll + t})))
  match ← s.seeing (s.backend.answerer asker) with
  | .error _ => return ",".intercalate (asks.toList.map fun _ => "null")
  | .ok a =>
    let rests := restsOn made
    let parts := inParts asks answersAtOnce (ownAnswerer a) fun a line q => do
      let (d?, text) ← answerFor a q
      return line ++ "{\"answer\":" ++ (d?.elim Json.null digestJson).compress ++ ",\"text\":" ++
        (Json.str text).compress ++ rests
    sideBySide (parts.map (s.timed (fun n t => {n with answeringOne := n.answeringOne + t})))

/-- The answers to these questions of `asker?`, or of all, with a comma between them. What takes time for each module is
found side by side. -/
def Server.answers (s : Server) (asker? : Option Name) (asks : Array Ask) : IO String := do
  let mut parts : Array (IO String) := #[]
  let mut lake := #[]
  for ask in asks do
    if let .lake q := ask then lake := lake.push q
    else
      unless lake.isEmpty do parts := parts.push (s.lakeAnswers asker? lake)
      lake := #[]
      match ask with
      | .sees _ | .compile _ => parts := parts.push (return (← s.answer ask).compress)
      | _ =>
        let answer := (← s.answer ask).compress
        parts := parts.push (pure answer)
  unless lake.isEmpty do parts := parts.push (s.lakeAnswers asker? lake)
  sideBySide parts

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
  let failed (why : String) := Json.mkObj [("ran", Json.mkObj <| base ++ [("ended", .str "failed"), ("word", .str why)])]
  if let some why := c.failed? then
    s.say (failed why)
    return
  let file (f : String) : Json := Json.mkObj [("file", .str f)]
  let used := c.used.map fun
    | .file f => file f
    | .absent f => .arr #[file f, .bool false]
    | .dir d => Json.mkObj [("dir", .str d)]
  -- another closure changes the list of its modules, and the engine asks in this order until an answer differs
  let (first, others) := c.questions.partition fun (q, _) => q.kind.ofClosure && q.kind != .module
  let facts := (← s.facts (first ++ others)).map toJson
  -- the files of its imports that it opened: all of its questions together stand for all of them, since a question that
  -- found nothing speaks of each
  let parts := if c.inParts.isEmpty then #[] else
    #[Json.mkObj [("files", toJson c.inParts), ("asked", .arr facts)]]
  let asked := if c.inParts.isEmpty then used ++ facts else used
  let outputs := c.outputs.map (fun (n, f) => (n, Json.mkObj [("path", .str f.toString)])) ++
    c.texts.map fun (n, t) => (n, Json.mkObj [("text", .str t)])
  let done := Json.compress <| Json.mkObj [("ran", Json.mkObj <| base ++ [("ended", .str "done"),
    ("asked", .arr asked), ("parts", .arr parts),
    ("complete", if c.missing.isEmpty then .bool true else .str ("; ".intercalate c.missing.toList)),
    -- `lean --reads` lists what the process read, started and connected to, `readsOf` puts what no question stands for
    -- in `missing`, and `unsupported?` refuses native code, which could do more than Lean can list
    ("observed_by", .str "plug-in"),
    ("outputs", Json.mkObj outputs.toList)])]
  s.still.atomically (m := IO) do
    s.sayLine (← try c.settle; pure done catch e => pure (failed (toString e)).compress)

/-- Compiles these modules, one after the other, and says how each ended. -/
def Server.run (s : Server) (id : Nat) (units : Array Name) : IO Unit := do
  for m in units do
    let c ← s.timed (fun n t => {n with compiling := n.compiling + t}) do
      try s.backend.run m catch e => pure {failed? := some (toString e)}
    s.timed (fun n t => {n with telling := n.telling + t}) (s.ran m c)
  s.running.modify (· - 1)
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
    (forAll : BaseIO (Question → BaseIO Digest) := return (← backend.records.own).free backend.githash)
    (digest : BaseIO Digest := backend.records.digest backend.githash) : IO UInt32 := do
  let s : Server := {
    backend, view, forAll, digest, out := ← IO.getStdout, lock := ← Std.Mutex.new (), numbers := ← Std.Mutex.new {}
    counts := ← IO.mkRef {}, asked := ← IO.mkRef #[], running := ← IO.mkRef 0, still := ← Std.Mutex.new () }
  s.say <| Json.mkObj [("plugin", Json.mkObj [("speaks", 3), ("name", .str "lean"),
    ("version", .str s!"6, questions {Trace.version}, records {Contrib.version}"), ("takes", 64), ("numbers", .bool true),
    ("askers", .bool true)])]
  -- the questions in `a`, for the asker in it or for all
  let asksOf (a : Json) : IO (Option Name × Array Ask) := do
    let numbered ← s.asked.get
    let questions ← ofExcept "a request" (a.getObjValAs? (Array Json) "questions")
    let asks ← questions.mapM fun
      | .num n => match numbered[n.mantissa.toNat]? with
        | some q => pure q
        | none => throw <| IO.userError s!"the engine gave no question the number {n}"
      | q => ofExcept "a request" (Ask.ofJson q)
    return ((a.getObjValAs? String "asker").toOption.map (·.toName), asks)
  let answer (all : Array (Option Name × Array Ask)) : IO Unit := s.still.atomically (m := IO) do
    let count (forOne : Bool) : Nat := all.foldl (init := 0) fun n (asker?, asks) =>
      if asker?.isSome == forOne then n + asks.size else n
    s.counts.modify fun n =>
      {n with requests := n.requests + 1, forAll := n.forAll + count false, forOne := n.forOne + count true}
    let line ← sideBySide <| all.filter (!·.2.isEmpty) |>.map fun (asker?, asks) => s.answers asker? asks
    s.timed (fun n t => {n with writing := n.writing + t}) (s.sayLine ("{\"answers\":[" ++ line ++ "]}"))
  let stdin ← IO.getStdin
  repeat
    let line ← stdin.getLine
    if line.isEmpty then break
    try
      let request ← s.timed (fun n t => {n with reading := n.reading + t}) do
        ofExcept "a request" (← IO.lazyPure fun _ => Json.parse line)
      if let .ok (.arr names) := request.getObjVal? "names" then
        let names ← names.mapM fun q => ofExcept "a request" (Ask.ofJson q)
        s.asked.modify (· ++ names)
      else if let .ok a := request.getObjVal? "answer" then
        answer #[← asksOf a]
      else if let .ok (.arr all) := request.getObjVal? "answer_many" then
        answer (← all.mapM asksOf)
      else
        let r ← ofExcept "a request" (request.getObjVal? "run")
        let id ← ofExcept "a request" (r.getObjValAs? Nat "id")
        let units ← ofExcept "a request" (r.getObjValAs? (Array Json) "units")
        let units ← units.mapM fun u => ofExcept "a request" (u.getObjValAs? String "unit")
        s.running.modify (· + 1)
        discard <| IO.asTask (prio := .dedicated) (s.run id (units.map (·.toName)))
    catch e => s.say <| Json.mkObj [("failed", .str (toString e))]
  -- the engine is gone, and the next one works in the same directory: a compile that still runs may put nothing there
  if (← s.running.get) != 0 then IO.Process.exit 1
  if let some file ← IO.getEnv "LEANPLUG_COUNTS" then
    let n ← s.counts.get
    let known ← s.numbers.atomically (m := BaseIO) get
    let line := Json.mkObj [("requests", toJson n.requests), ("for_all", toJson n.forAll), ("for_one", toJson n.forOne),
      ("reading_ms", toJson (n.reading / 1000000)), ("units_ms", toJson (n.units / 1000000)),
      ("before_ms", toJson (n.before / 1000000)), ("seeing_ms", toJson (n.seeing / 1000000)), ("answering_all_ms", toJson (n.answeringAll / 1000000)),
      ("answering_one_ms", toJson (n.answeringOne / 1000000)), ("writing_ms", toJson (n.writing / 1000000)),
      ("compiling_ms", toJson (n.compiling / 1000000)), ("telling_ms", toJson (n.telling / 1000000)),
      ("asks_of_runs", toJson n.asks), ("questions", toJson known.names.size), ("facts", toJson known.facts.size)]
    let h ← IO.FS.Handle.mk file .append
    h.putStrLn line.compress
  s.backend.finish
  return 0

end LeanPlug
