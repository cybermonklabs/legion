import LeanPlug.Compile

/-!
# The plug-in's side of the engine's messages

`tools/incremental/engine/src/message.rs` defines the messages. This plug-in's own questions are Lake's kinds
(`LeanPlug.keyText`), each asked for the module that asks, and three that are asked for all:

- `compile M`: the inputs of `M`'s compile besides its imports' contents, as Lake's compile identity.
- `sees M`: what `M` sees of the project and the toolchain (`LeanPlug.standpoint`).
- `free KIND`: what the whole project gives under a question (`LeanPlug.Records.free`).
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System

namespace LeanPlug

def own (kind of : String) : Json := Json.mkObj [("own", .arr #[.str kind, .str of])]

def digestJson (d : Digest) : Json := if d == .absent then .bool false else .str d.hex

/-- What the server keeps between requests: the closure of each module that asked, good for one source and one state of
the project's records. -/
structure Server where
  project : Project
  state : IO.Ref Nat
  seen : IO.Ref (Std.HashMap Name (Nat × Lake.Sha256 × Except Reason (CompileSpec × Closure × Answerer)))
  out : IO.FS.Stream
  lock : Std.Mutex Unit

def Server.say (s : Server) (j : Json) : IO Unit := do
  let line := j.compress ++ "\n"
  s.lock.atomically (m := IO) do s.out.putStr line; s.out.flush

/-- Reads the project again: its sources, and each record whose file changed. -/
def Server.look (s : Server) : IO Unit := do
  let before ← s.project.records.held.get
  let sources ← s.project.readSources
  for (m, _) in before do
    unless sources.contains m do s.project.records.put m none
  for (m, _) in sources do s.project.readRecord m
  let now ← s.project.records.held.get
  let same := before.size == now.size && now.all fun m h => (before[m]?).any (·.hex == h.hex)
  unless same do s.state.modify (· + 1)

def Server.closure (s : Server) (m : Name) : IO (Except Reason (CompileSpec × Closure × Answerer)) := do
  let src ← s.project.source m
  let state ← s.state.get
  if let some (at', sha, c) := (← s.seen.get)[m]? then
    if at' == state && sha == src.sha256 then return c
  let c ← match ← s.project.closure src with
    | .ok (spec, c) => pure (.ok (spec, c, ← s.project.answerer spec c))
    | .error r => pure (.error r)
  s.seen.modify (·.insert m (state, src.sha256, c))
  return c

def Server.units (s : Server) : IO Json := do
  let sources ← s.project.sources.get
  let names := (sources.toArray.map (·.1)).qsort Name.quickLt
  return .arr <| names.map fun m =>
    let imports := (sources[m]?).elim #[] (·.imports)
    let needs := (imports.filterMap fun i => if sources.contains i.module then some i.module.toString else none)
    Json.mkObj [("unit", .str m.toString), ("asker", .str m.toString),
      ("needs", toJson (needs.toList.eraseDups))]

def Server.answer (s : Server) (asker? : Option Name) (q : Json) : IO Json := do
  let (kind, of) ← match q with
    | .obj o => match o.toList with
      | [(k, v)] => pure (k, v)
      | _ => throw <| IO.userError s!"this is no question: {q.compress}"
    | _ => throw <| IO.userError s!"this is no question: {q.compress}"
  match kind, of with
  | "units", .null => return Json.mkObj [("value", ← s.units)]
  | "units", _ => return Json.mkObj [("value", .arr #[])]
  | "asks", .str m =>
    let src ← s.project.source m.toName
    return Json.mkObj [("value", Json.mkObj [
      ("asks", .arr #[Json.mkObj [("file", .str (s.project.name src.module.leanFile))], own "compile" m]),
      ("complete", .str "what Lean asks of a module's imports is known only once it has compiled")])]
  | "may_keep", .str m =>
    match ← s.closure m.toName with
    | .ok _ => return .str "yes"
    | .error _ => return .null
  | "own", .arr #[.str "compile", .str m] =>
    match ← s.closure m.toName with
    | .ok (spec, _) => return .str (compileIdentity spec).hex
    | .error _ => return .null
  | "own", .arr #[.str "sees", .str m] =>
    match ← s.closure m.toName with
    | .ok (_, c, a) => return .str (standpoint c a.outside?).hex
    | .error _ => return .null
  | "own", .arr #[.str kind, .str key] =>
    if kind.startsWith "free " then
      let some q := ofText? (kind.drop 5).toString key | return .null
      return digestJson (← s.project.records.free s.project.lean.githash q)
    let some asker := asker? | return Json.mkObj [("by_asker", .bool true)]
    let some q := ofText? kind key | return .null
    match ← s.closure asker with
    | .error _ => return .null
    | .ok (_, _, a) =>
      let (some d, _) ← answerFor a q | return .null
      return Json.mkObj [("answer", digestJson d), ("complete", .bool true),
        ("rests_on", .arr #[own "sees" asker.toString, own s!"free {kind}" key])]
  | _, _ => return .null

/-- The facts of one `run`, each said once. -/
structure Facts where
  numbers : Std.Mutex (Std.HashMap (Question × Digest) Nat)

def Server.facts (s : Server) (new : Array (Question × Digest)) : IO Unit := do
  unless new.isEmpty do
    s.say <| Json.mkObj [("facts", .arr <| new.map fun (q, d) =>
      .arr #[own q.kind.label (keyText q), if d == unvouchedDigest then .null else digestJson d])]

def Server.ran (s : Server) (facts : Facts) (m : Name) (c : Compiled) : IO Unit := do
  let p := s.project
  let base := [("unit", Json.str m.toString), ("took_ms", toJson c.ms)]
  if let some why := c.failed? then
    s.say <| Json.mkObj [("ran", Json.mkObj <| base ++ [("ended", .str "failed"), ("word", .str why),
      ("outputs", Json.mkObj [("log", Json.mkObj [("text", .str c.log)])])])]
    return
  let mut asked : Array Json := Array.emptyWithCapacity (c.questions.size + c.used.size)
  let (numbers, new) ← facts.numbers.atomically (m := BaseIO) <| modifyGet fun known => Id.run do
    let mut known := known
    let mut numbers := Array.emptyWithCapacity c.questions.size
    let mut new := #[]
    for (q, d) in c.questions do
      match known[(q, d)]? with
      | some i => numbers := numbers.push i
      | none =>
        let i := known.size
        known := known.insert (q, d) i
        numbers := numbers.push i
        new := new.push (q, d)
    return ((numbers, new), known)
  -- the lines of facts are numbered in the order in which they come, so a unit's own go out before any later one's
  s.facts new
  for i in numbers do asked := asked.push (toJson i)
  for u in c.used do
    asked := asked.push <| match u with
      | .file f => Json.mkObj [("file", .str f)]
      | .dir d => Json.mkObj [("dir", .str d)]
  let outputs := c.outputs.map fun (n, f) => (n, Json.mkObj [("path", .str (p.name f))])
  s.say <| Json.mkObj [("ran", Json.mkObj <| base ++ [("ended", .str "done"), ("asked", .arr asked),
    ("complete", if c.missing.isEmpty then .bool true else .str ("; ".intercalate c.missing.toList)),
    ("outputs", Json.mkObj <| ("log", Json.mkObj [("text", .str c.log)]) :: outputs.toList)])]

def Server.run (s : Server) (units : Array Name) (jobs : Nat) : IO Unit := do
  s.look
  let facts : Facts := {numbers := ← Std.Mutex.new {}}
  let next ← IO.mkRef 0
  let order ← Std.Mutex.new ()
  let worker : IO Unit := do
    repeat
      let i ← next.modifyGet fun i => (i, i + 1)
      let some m := units[i]? | break
      let c ← try s.project.compile m catch e => pure {failed? := some (toString e)}
      order.atomically (m := IO) (s.ran facts m c)
  let tasks ← (List.range (max 1 (min jobs units.size))).mapM fun _ => IO.asTask (prio := .dedicated) worker
  for t in tasks do IO.ofExcept (← IO.wait t)
  s.say (.str "done")

/-- Answers requests until the input ends. -/
def serve (cache : FilePath) : IO UInt32 := do
  let stdout ← IO.getStdout
  let project ← Project.load cache
  let s : Server := {
    project, state := ← IO.mkRef 0, seen := ← IO.mkRef {}, out := stdout, lock := ← Std.Mutex.new () }
  s.say <| Json.mkObj [("plugin", Json.mkObj [("speaks", 1), ("name", .str "lean"),
    ("version", .str s!"1, questions {Trace.version}, records {Contrib.version}")])]
  let stdin ← IO.getStdin
  repeat
    let line ← stdin.getLine
    if line.isEmpty then break
    let request ← ofExcept "a request" (Json.parse line)
    try
      if let .ok a := request.getObjVal? "answer" then
        s.look
        let asker? := (a.getObjValAs? String "asker").toOption.map (·.toName)
        let questions ← ofExcept "a request" (a.getObjValAs? (Array Json) "questions")
        s.say <| Json.mkObj [("answers", .arr (← questions.mapM (s.answer asker?)))]
      else
        let r ← ofExcept "a request" (request.getObjVal? "run")
        let units ← ofExcept "a request" (r.getObjValAs? (Array String) "units")
        s.run (units.map (·.toName)) ((r.getObjValAs? Nat "jobs").toOption.getD 1)
    catch e => s.say <| Json.mkObj [("failed", .str (toString e))]
  return 0

end LeanPlug
