import LeanPlug.Compile

/-!
# The plug-in's side of the engine's messages

`tools/incremental/engine/src/message.rs` defines the messages. This plug-in's own questions are Lake's kinds
(`LeanPlug.keyText`), which all depend on the module that asks, and two that do not:

- `compile M`: the inputs of `M`'s compile besides its imports' contents, as Lake's compile identity.
- `sees M`: what `M` sees of the project and the toolchain (`LeanPlug.standpoint`), which is its standpoint.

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

/-- What the server keeps between requests: the closure of each module that asked, good for one source and one state of
the project's records. -/
structure Server where
  project : Project
  state : IO.Ref Nat
  seen : IO.Ref (Std.HashMap Name (Nat × Lake.Sha256 × Except Reason (CompileSpec × Closure × Answerer)))
  out : IO.FS.Stream
  lock : Std.Mutex Unit
  numbers : Std.Mutex Numbers
  /-- The questions that the engine gave numbers. -/
  asked : IO.Ref (Array Json)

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
    Json.mkObj [("unit", .str m.toString), ("asker", .str m.toString), ("standpoint", own "sees" m.toString),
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
    let some q := ofText? kind key | return .null
    let some asker := asker?
      | return Json.mkObj [("by_asker", .bool true),
          ("answer", digestJson (← s.project.records.free s.project.lean.githash q))]
    match ← s.closure asker with
    | .error _ => return .null
    | .ok (_, _, a) =>
      let (d?, text) ← answerFor a q
      return Json.mkObj [("answer", d?.elim .null digestJson), ("text", .str text)]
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
  let p := s.project
  let base := [("unit", Json.str m.toString), ("took_ms", toJson c.ms)]
  if let some why := c.failed? then
    s.say <| Json.mkObj [("ran", Json.mkObj <| base ++ [("ended", .str "failed"), ("word", .str why)])]
    return
  let file (f : String) : Json := Json.mkObj [("file", .str f)]
  let used := c.used.map fun
    | .file f => file f
    | .dir d => Json.mkObj [("dir", .str d)]
  -- what a recorder that watches the process would add, and that the questions stand for these files
  let opened := c.inParts.map file
  let parts := c.inParts.map fun f => Json.mkObj [("file", .str f), ("asked", .arr #[])]
  let parts := if (← IO.getEnv "LEANPLUG_WHOLE_FILES").isSome then #[] else parts
  let outputs := c.outputs.map fun (n, f) => (n, Json.mkObj [("path", .str (p.name f))])
  s.say <| Json.mkObj [("ran", Json.mkObj <| base ++ [("ended", .str "done"),
    ("asked", .arr ((← s.facts c.questions).map toJson ++ used ++ opened)), ("parts", .arr parts),
    ("complete", if c.missing.isEmpty then .bool true else .str ("; ".intercalate c.missing.toList)),
    ("outputs", Json.mkObj outputs.toList)])]

/-- Compiles these modules, one after the other, and says how each ended. -/
def Server.run (s : Server) (id : Nat) (units : Array Name) : IO Unit := do
  for m in units do
    s.ran m (← try s.project.compile m catch e => pure {failed? := some (toString e)})
  s.say <| Json.mkObj [("done", toJson id)]

/-- Answers requests until the input ends. -/
def serve (cache : FilePath) : IO UInt32 := do
  let stdout ← IO.getStdout
  let project ← Project.load cache
  let s : Server := {
    project, state := ← IO.mkRef 0, seen := ← IO.mkRef {}, out := stdout, lock := ← Std.Mutex.new ()
    numbers := ← Std.Mutex.new {}, asked := ← IO.mkRef #[] }
  s.say <| Json.mkObj [("plugin", Json.mkObj [("speaks", 2), ("name", .str "lean"),
    ("version", .str s!"1, questions {Trace.version}, records {Contrib.version}"), ("takes", 64), ("numbers", .bool true)])]
  let stdin ← IO.getStdin
  let mut running : Array (Task (Except IO.Error Unit)) := #[]
  repeat
    let line ← stdin.getLine
    if line.isEmpty then break
    try
      let request ← ofExcept "a request" (Json.parse line)
      if let .ok (.arr names) := request.getObjVal? "names" then
        s.asked.modify (· ++ names)
      else if let .ok a := request.getObjVal? "answer" then
        s.look
        let asker? := (a.getObjValAs? String "asker").toOption.map (·.toName)
        let numbered ← s.asked.get
        let questions ← ofExcept "a request" (a.getObjValAs? (Array Json) "questions")
        let answers ← questions.mapM fun q => do
          let q ← match q with
            | .num n => match numbered[n.mantissa.toNat]? with
              | some q => pure q
              | none => throw <| IO.userError s!"the engine gave no question the number {n}"
            | q => pure q
          s.answer asker? q
        s.say <| Json.mkObj [("answers", .arr answers)]
      else
        let r ← ofExcept "a request" (request.getObjVal? "run")
        let id ← ofExcept "a request" (r.getObjValAs? Nat "id")
        let units ← ofExcept "a request" (r.getObjValAs? (Array Json) "units")
        let units ← units.mapM fun u => ofExcept "a request" (u.getObjValAs? String "unit")
        s.look
        running := running.push (← IO.asTask (prio := .dedicated) (s.run id (units.map (·.toName))))
    catch e => s.say <| Json.mkObj [("failed", .str (toString e))]
  for t in running do IO.ofExcept (← IO.wait t)
  project.save
  return 0

end LeanPlug
