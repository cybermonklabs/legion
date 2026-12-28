import LeanPlug.Compile

/-!
# The plug-in's side of the engine's messages

`tools/incremental/engine/src/message.rs` defines the messages. This plug-in's own questions are Lake's kinds
(`LeanPlug.keyText`), which all depend on the module that asks, and four that do not:

- `compile M`: the inputs of `M`'s compile besides its imports' contents, as Lake's compile identity.
- `sees M`: what `M` sees of the project and the toolchain (`LeanPlug.standpoint`), which is its standpoint. To find it
  takes time for each module below `M`, so it rests on:
- `graph M`: the same as found from the imports of `M` alone (`LeanPlug.Below.graph`). Where `M` has names from the code of
  others (`LeanPlug.givesMore`), it rests on `below M` too.
- `records`: which records the project has (`LeanPlug.Records.digest`).
- `below M`: every byte below `M` (`LeanPlug.Below.deep`). A module also asks this where Lean lost track of what it read of its
  imports (`LeanPlug.lostImports`), or Lake takes no answer from their records (`LeanPlug.Project.doubt?`).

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
  | below (m : Name)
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
    | "own", .arr #[.str "below", .str m] => .below m.toName
    | "own", .arr #[.str "records", _] => .records
    | "own", .arr #[.str kind, .str key] => (ofText? kind key).elim .unknown .lake
    | _, _ => .unknown

/-- A question that this plug-in has said, with its number, and the number of each fact that it is part of. -/
structure Said where
  name : Nat
  facts : Array (Digest × Nat) := #[]

/-- The numbers of this plug-in's questions and facts, each said once since it started. Every compile looks up tens of
thousands, so they are in many tables, and threads seldom need the same one. Lean copies what threads share when it changes: of
a map of this kind a few small nodes, and of a `HashMap` all of it. -/
structure Numbers where
  tables : Array (Std.Mutex (PersistentHashMap Question Said))
  /-- How many questions and facts were said. Held while more are said: a number is in the tables only after its line. -/
  count : Std.Mutex (Nat × Nat)

def Numbers.new : BaseIO Numbers :=
  return {tables := ← (Array.range 256).mapM fun _ => Std.Mutex.new {}, count := ← Std.Mutex.new (0, 0)}

/-- The table that has `q`. A map finds `q` by the last bits of its hash, so these are others. -/
def Numbers.place (n : Numbers) (q : Question) : Nat := (hash q >>> 40).toNat % n.tables.size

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
  /-- How often the plug-in waited for the clock of a file system (`waitForClock`), and nanoseconds in it. -/
  waits : Nat := 0
  waiting : Nat := 0
  checking : Nat := 0

/-- Where the units, their answers and their results come from: a project (`Project.backend`), or records of builds
that were captured (`programs/captured.lean`). -/
structure Backend where
  records : Records
  /-- The githash of the Lean that compiles, which a compile can ask for. -/
  githash : String
  /-- The places of the outputs, by their paths from the root. -/
  places : Array (String × String) := #[]
  /-- Reads the project again, and gives the units, each with those that it imports. -/
  units : IO (Array (Name × Array Name))
  /-- What is known to matter before a module compiles. -/
  asks : Name → IO (Array Json)
  /-- The inputs of a module's compile besides its imports' contents, if they are known. -/
  identity : Name → IO (Option String)
  /-- The files that say what a module imports. -/
  sources : Name → IO (Array String)
  /-- What is below a module, or why it may not be kept. -/
  below : Name → IO (Except String Below)
  /-- Whether a module may be kept only while all of that is the same. -/
  doubted : Name → Below → IO Bool := fun _ _ => pure false
  /-- What a module sees, or why it may not be kept. -/
  sees : Name → IO (Except String Sight)
  /-- What answers for a module, with its imports, or why it may not be kept. -/
  answerer : Name → IO (Except String (Answerer × Array Import))
  run : Name → IO Compiled
  /-- Why what has compiled until now may be the work of another Lean than the one that the answers are for. -/
  otherLean? : IO (Option String) := pure none
  /-- Reads the record of a module again. -/
  look : Name → IO Unit := fun _ => pure ()
  finish : IO Unit := pure ()

/-- A module that ended and whose files are not in their places yet. -/
structure Ending where
  /-- `Compiled.settle` and `Compiled.wait`. -/
  settle : IO Unit
  wait : IO Unit
  /-- The line that says that it ended, and the one that says why it failed after all. -/
  done : String
  failed : String → String

/-- What the server keeps between requests. -/
structure Server where
  backend : Backend
  /-- What stands for all that a module sees, what for all that the project gives under a question, made for each thread that
  asks, and what for all the records of the project. A test puts a wrong one here. -/
  view : Sight → Digest
  forAll : BaseIO (Question → BaseIO Digest)
  digest : BaseIO Digest
  out : IO.FS.Stream
  lock : Std.Mutex Unit
  numbers : Numbers
  counts : IO.Ref Counts
  /-- How many requests to run are not done. -/
  running : IO.Ref Nat
  /-- Held while a request is answered, and while a module ends: the engine takes an answer to be of the state after the
  `ran` lines that came before it, and of no later one. -/
  still : Std.Mutex Unit
  /-- All that are here are put in place together, so that one tick of the clock serves them all. -/
  ended : Std.Mutex (Array Ending)
  /-- The modules that the last two requests of that kind asked `mayKeep` about. -/
  decided : IO.Ref (Array Name × Array Name)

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

/-- An answer that is found from the imports of `m` and what is below them. -/
def Server.fromImports (s : Server) (m : Name) (part : Below → Digest) : IO Json := do
  let .ok b ← s.known (s.backend.below m) | return .null
  let files := (← s.backend.sources m).map fun f => Json.mkObj [("file", .str f)]
  return Json.mkObj [("answer", .str (part b).hex), ("complete", .bool true), ("rests_on", .arr (files.push made))]

/-- The answer to a question that is not one of Lake's kinds. -/
def Server.answer (s : Server) : Ask → IO Json
  | .units => return Json.mkObj [("value", ← s.units)]
  | .unitsOf => return Json.mkObj [("value", .arr #[])]
  | .asks m =>
    return Json.mkObj [("value", Json.mkObj [("asks", .arr (← s.known (s.backend.asks m))),
      ("complete", .str "what Lean asks of a module's imports is known only once it has compiled")])]
  | .mayKeep m => s.known do
    let .ok b ← s.backend.below m | return .null
    -- another text than the one that its record has makes a module run
    return .str (if ← s.backend.doubted m b then "while nothing below it changes" else "yes")
  | .compile m => return ((← s.known (s.backend.identity m)).map Json.str).getD .null
  | .sees m => do
    let .ok sight ← s.seeing (s.backend.sees m) | return .null
    -- `graph` says nothing of what is in a record
    let more := if sight.closure.modules.any givesMore then #[own "below" m.toString] else #[]
    return Json.mkObj [("answer", .str (s.view sight).hex), ("complete", .bool true),
      ("rests_on", .arr (more.push (own "graph" m.toString)))]
  | .graph m => s.fromImports m (·.graph)
  | .below m => s.fromImports m (·.deep)
  | .records => return Json.mkObj [("answer", .str (← s.digest).hex),
      ("complete", .bool true), ("rests_on", .arr #[made])]
  | .lake _ | .unknown => return .null

/-- The end of an answer to one of Lake's kinds, which rests on this. There are so many that they are written as text. -/
def restsOn (what : Json) : String := s!",\"complete\":true,\"rests_on\":[{what.compress}]}"

/-- The texts that these give, found side by side. -/
def allOf (parts : Array (IO String)) : IO (Array String) := do
  if parts.size ≤ 1 then parts.mapM id else
    (← parts.mapM (IO.asTask ·)).mapM fun t => do IO.ofExcept (← IO.wait t)

/-- The same, with a comma between them. -/
def sideBySide (parts : Array (IO String)) : IO String := return ",".intercalate (← allOf parts).toList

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
  | .ok (a, imports) =>
    let rests := restsOn made
    let more ← beyond s.backend.records {imports, closure := a.closure}
    let parts := inParts asks answersAtOnce (ownAnswerer a) fun a line q => do
      let (d?, text) ← answerFor a more q
      return line ++ "{\"answer\":" ++ (d?.elim Json.null digestJson).compress ++ ",\"text\":" ++
        (Json.str text).compress ++ rests
    sideBySide (parts.map (s.timed (fun n t => {n with answeringOne := n.answeringOne + t})))

/-- Before the first answer to a request, reads again the records that the engine may have put back since the last one. It puts a
result back after it asked whether that module may be kept, and before it asks that about others. `deciding` are the modules
that this request asks it about. The records of all modules are read again with the units: at each request that takes too long. -/
def Server.look (s : Server) (deciding : Array Name) : IO Unit := do
  let (before, last) ← s.decided.get
  for m in before ++ last do s.backend.look m
  unless deciding.isEmpty do s.decided.set (last, deciding)

/-- A part of the answers to a request. -/
structure Part where
  /-- Whether it says what all records of the project hold. Others can find a record that somebody else changed, so this one
  comes after them: the engine keeps an answer with what the same request says of `records`. -/
  ofRecords : Bool := false
  text : IO String

/-- The parts of the answers to these questions of `asker?`, or of all. `units` is the answer to the question for the units. -/
def Server.answers (s : Server) (units : Json) (asker? : Option Name) (asks : Array Ask) : IO (Array Part) := do
  let mut parts : Array Part := #[]
  let mut lake := #[]
  let lakePart (asks : Array Question) : Part := {ofRecords := asker?.isNone, text := s.lakeAnswers asker? asks}
  for ask in asks do
    if let .lake q := ask then lake := lake.push q
    else
      unless lake.isEmpty do parts := parts.push (lakePart lake)
      lake := #[]
      match ask with
      | .units => parts := parts.push {text := pure units.compress}
      -- what takes time for each module is found side by side
      | .sees _ | .compile _ => parts := parts.push {text := (return (← s.answer ask).compress)}
      | .records => parts := parts.push {ofRecords := true, text := (return (← s.answer ask).compress)}
      | _ =>
        let answer := (← s.answer ask).compress
        parts := parts.push {text := pure answer}
  unless lake.isEmpty do parts := parts.push (lakePart lake)
  return parts

/-- The texts of these parts in their order, with a comma between them. -/
def inOrder (parts : Array Part) : IO String := do
  let mut texts := Array.replicate parts.size ""
  for ofRecords in [false, true] do
    let mine := (Array.range parts.size).zip parts |>.filter (·.2.ofRecords == ofRecords)
    let found ← allOf (mine.map (·.2.text))
    for (i, _) in mine, text in found do texts := texts.set! i text
  return ",".intercalate texts.toList

/-- The numbers of these facts. What has none yet is said first. -/
def Server.facts (s : Server) (questions : Array (Question × Digest)) : IO (Array Nat) := do
  let n := s.numbers
  let mut places : Array (Array Nat) := Array.replicate n.tables.size #[]
  for h : i in [0:questions.size] do places := places.modify (n.place questions[i].1) (·.push i)
  let mut out : Array (Option Nat) := Array.replicate questions.size none
  let mut new := #[]
  for h : p in [0:n.tables.size] do
    let some mine := places[p]? | continue
    if mine.isEmpty then continue
    let found ← n.tables[p].atomically (m := BaseIO) do
      let table ← get
      return mine.map fun i => questions[i]?.bind fun (q, d) =>
        (table.find? q).bind fun said => said.facts.find? (·.1 == d) |>.map (·.2)
    for i in mine, number? in found do
      if number?.isSome then out := out.set! i number? else new := new.push i
  unless new.isEmpty do
    let numbers ← n.count.atomically (m := IO) do
      let (names, facts) ← get
      -- what another thread said meanwhile, and what is said now
      let mut mine : Std.HashMap Question Said := {}
      let mut saidNames := #[]
      let mut saidFacts := #[]
      let mut numbers := #[]
      for i in new do
        let some (q, d) := questions[i]? | continue
        let said? ← match mine[q]? with
          | some one => pure (some one)
          | none => if h : n.place q < n.tables.size then n.tables[n.place q].atomically (m := BaseIO) (return (← get).find? q) else pure none
        let said := said?.getD {name := names + saidNames.size}
        if said?.isNone then saidNames := saidNames.push (own q.kind.label (keyText q))
        match said.facts.find? (·.1 == d) with
        | some (_, number) => numbers := numbers.push (i, number)
        | none =>
          let number := facts + saidFacts.size
          saidFacts := saidFacts.push (.arr #[toJson said.name, if d == unvouchedDigest then .null else digestJson d])
          mine := mine.insert q {said with facts := said.facts.push (d, number)}
          numbers := numbers.push (i, number)
      unless saidNames.isEmpty do s.say <| Json.mkObj [("names", .arr saidNames)]
      unless saidFacts.isEmpty do s.say <| Json.mkObj [("facts", .arr saidFacts)]
      set (names + saidNames.size, facts + saidFacts.size)
      for (q, said) in mine do
        if h : n.place q < n.tables.size then n.tables[n.place q].atomically (m := BaseIO) (modify (·.insert q said))
      return numbers
    for (i, number) in numbers do out := out.set! i (some number)
  -- never another number in its place: that would be another question's answer
  out.zip questions |>.mapM fun
    | (some number, _) => pure number
    | (none, q, _) => throw <| IO.userError s!"the question {q.render} got no number"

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
  let below := c.below?.toArray.map fun d => .arr #[own "below" m.toString, .str d.hex]
  let used := #[.arr #[own "compile" m.toString, .str c.identity]] ++ below ++ used
  -- another closure changes the list of its modules, and the engine asks in this order until an answer differs
  let (first, others) := c.questions.partition fun (q, _) => q.kind.ofClosure && q.kind != .module
  let facts ← s.facts (first ++ others)
  let numbers := facts.foldl (init := "") fun line n => (if line.isEmpty then line else line.push ',') ++ toString n
  -- the files of its imports that it opened: all of its questions together stand for all of them, since a question that
  -- found nothing speaks of each
  let list (before : Array Json) (numbers : String) : String :=
    let before := ",".intercalate (before.toList.map (·.compress))
    s!"[{before}{if before.isEmpty || numbers.isEmpty then "" else ","}{numbers}]"
  let lists := if c.inParts.isEmpty then s!"\"asked\":{list used numbers}" else
    s!"\"asked\":{list used ""},\"parts\":[\{\"files\":{(toJson c.inParts).compress},\"asked\":[{numbers}]}]"
  let outputs := c.outputs.map (fun (n, f) => (n, Json.mkObj [("path", f)])) ++
    c.texts.map fun (n, t) => (n, Json.mkObj [("text", .str t)])
  let others := Json.compress <| Json.mkObj <| base ++ [("ended", .str "done"),
    ("complete", if c.missing.isEmpty then .bool true else .str ("; ".intercalate c.missing.toList)),
    -- `lean --reads` lists what the process read, started and connected to, `readsOf` puts what no question stands for
    -- in `missing`, and `unsupported?` refuses native code, which could do more than Lean can list
    ("observed_by", .str "plug-in"),
    ("outputs", Json.mkObj outputs.toList)]
  let done := s!"\{\"ran\":\{{lists},{others.drop 1}}"
  let ending : Ending := {settle := c.settle, wait := c.wait, done, failed := fun why => (failed why).compress}
  s.ended.atomically (m := BaseIO) (modify (·.push ending))
  s.still.atomically (m := IO) do
    -- also those of other threads, and nothing if another thread has said the line of this one meanwhile
    let ended ← s.ended.atomically (m := BaseIO) (modifyGet fun all => (all, #[]))
    -- after these compiles, and before anybody may use what they made
    let other? ← if ended.isEmpty then pure none else s.timed (fun n t => {n with checking := n.checking + t}) s.backend.otherLean?
    let lines ← ended.mapM fun e => do
      if let some why := other? then return e.failed why
      try e.settle; pure e.done catch why => pure (e.failed (toString why))
    unless ended.isEmpty do
      s.timed (fun n t => {n with waits := n.waits + 1, waiting := n.waiting + t}) (ended.forM (·.wait))
    for line in lines do s.sayLine line

/-- Compiles these modules, one after the other, and says how each ended. -/
def Server.run (s : Server) (id : Nat) (units : Array Name) : IO Unit := do
  for m in units do
    let c ← s.timed (fun n t => {n with compiling := n.compiling + t}) do
      try s.backend.run m catch e => pure {failed? := some (toString e)}
    s.timed (fun n t => {n with telling := n.telling + t}) (s.ran m c)
  s.running.modify (· - 1)
  s.say <| Json.mkObj [("done", toJson id)]

def Project.backend (p : Project) : Backend := {
  records := p.records, githash := p.lean.githash, finish := p.save, run := p.compile, look := p.readRecord
  otherLean? := return (← rewritten? p.stamps).map fun file =>
    s!"{file} of the toolchain was written since this build began, so another Lean may have compiled this"
  units := do
    let sources ← p.readSources
    for (m, _) in ← p.records.held.get do
      unless sources.contains m do p.records.put m none
    p.graph.forget
    for (m, s) in sources do
      -- the engine puts an older result back, and removes nothing beside it
      s.removeStale
      p.readRecord m
    let names := (sources.toArray.map (·.1)).qsort Name.quickLt
    return names.map fun m => (m, ((sources[m]?).elim #[] (·.imports)).map (·.module) |>.filter sources.contains)
  asks := fun m => do
    return #[Json.mkObj [("file", .str (p.name (← p.current m).module.leanFile))], own "compile" m.toString]
  places := p.places
  identity := fun m => return some (compileIdentity (p.inputs (← p.current m))).hex
  sources := fun m => return #[p.name (← p.current m).module.leanFile]
  below := fun m => return (← p.beneath (← p.current m)).mapError (·.render)
  doubted := fun m below => return (← p.doubt? (← p.current m) below).isSome
  sees := fun m => return (← p.seen (← p.current m)).map (·.sight) |>.mapError (·.render)
  answerer := fun m => return (← p.answerer (← p.current m)).map (fun (spec, a) => (a, spec.imports)) |>.mapError (·.render) }

/-- Answers requests until the input ends. -/
def serve (backend : Backend) (view : Sight → Digest := standpoint)
    (forAll : BaseIO (Question → BaseIO Digest) := return (← backend.records.own).free backend.githash)
    (digest : BaseIO Digest := backend.records.digest backend.githash) : IO UInt32 := do
  let s : Server := {
    backend, view, forAll, digest, out := ← IO.getStdout, lock := ← Std.Mutex.new (), numbers := ← Numbers.new
    counts := ← IO.mkRef {}, running := ← IO.mkRef 0, still := ← Std.Mutex.new ()
    ended := ← Std.Mutex.new #[]
    decided := ← IO.mkRef (#[], #[]) }
  s.say <| Json.mkObj [("plugin", Json.mkObj [("speaks", 3), ("name", .str "lean"),
    ("version", .str s!"15, questions {Trace.version}, records {Contrib.version}"), ("takes", 64), ("numbers", .bool true),
    ("askers", .bool true), ("places", Json.mkObj (backend.places.toList.map fun (name, at_) => (name, .str at_)))])]
  -- the questions that the engine gave numbers. There can be millions, and they grow in place only while no other thread can
  -- reach them, so they are not in `s`
  let asked : IO.Ref (Array Ask) ← IO.mkRef #[]
  -- the questions in `a`, for the asker in it or for all
  let asksOf (a : Json) : IO (Option Name × Array Ask) := do
    let numbered ← asked.get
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
    s.look (all.flatMap fun (_, asks) => asks.filterMap fun | .mayKeep m => some m | _ => none)
    -- this reads the project again, and everything else has to be of the state after it
    let units ← if all.any (·.2.any (· matches .units)) then s.answer .units else pure .null
    let line ← inOrder (← all.flatMapM fun (asker?, asks) => s.answers units asker? asks)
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
        asked.modify (· ++ names)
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
  -- (`exit` would wait for that compile)
  if (← s.running.get) != 0 then IO.Process.forceExit 1
  if let some file ← IO.getEnv "LEANPLUG_COUNTS" then
    let n ← s.counts.get
    let (names, facts) ← s.numbers.count.atomically (m := BaseIO) get
    let line := Json.mkObj [("requests", toJson n.requests), ("for_all", toJson n.forAll), ("for_one", toJson n.forOne),
      ("reading_ms", toJson (n.reading / 1000000)), ("units_ms", toJson (n.units / 1000000)),
      ("before_ms", toJson (n.before / 1000000)), ("seeing_ms", toJson (n.seeing / 1000000)), ("answering_all_ms", toJson (n.answeringAll / 1000000)),
      ("answering_one_ms", toJson (n.answeringOne / 1000000)), ("writing_ms", toJson (n.writing / 1000000)),
      ("compiling_ms", toJson (n.compiling / 1000000)), ("telling_ms", toJson (n.telling / 1000000)),
      ("waits", toJson n.waits), ("waiting_ms", toJson (n.waiting / 1000000)), ("checking_ms", toJson (n.checking / 1000000)),
      ("asks_of_runs", toJson n.asks), ("questions", toJson names), ("facts", toJson facts)]
    let h ← IO.FS.Handle.mk file .append
    h.putStrLn line.compress
  s.backend.finish
  return 0

end LeanPlug
