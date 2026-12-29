import LeanPlug.Captured

/-!
# Records of real builds, decided by the contract's rule

`replay TOOLCHAIN CACHE CONTRIBS BEFORE AFTER DECIDED [plant=NAME]... < TRACES`

`BEFORE` and `AFTER` are the manifests of one captured commit and of the next: a line for each file, its path, size and
SHA-256. `CONTRIBS` holds the contribution records by their SHA-256. `DECIDED` names the modules to decide, one a line.
Standard input is a tar of question traces, `<SHA-256>.qtrace`; those of other modules are skipped.

For each module it takes the trace from before, and says by the contract's rule whether it holds after the change: a
question whose standpoint and asker-free answer are both what they were is not asked again; each other one is answered
by Lake's `Answerer`. Every question is answered by `Answerer` besides, so that the rule is checked against it.

A `plant` leaves something out on purpose, to show that the checks can fail: `order` (the standpoint forgets the order
of the imports), `flags` (it forgets how each is imported), `free=KIND` (the asker-free answer of a kind never changes).
Without one, it says at its end for each of these what the rule would have kept wrongly with it, which is what a run with
it finds. A fault that is not named there cannot show on this pair.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System
open LeanPlug

/-- The bytes of a tar's next entry, or `none` at its end; `want` says by its name whether they are needed. -/
partial def nextEntry (h : IO.FS.Stream) (want : String → Bool) : IO (Option (String × ByteArray)) := do
  let rec take (n : Nat) (acc : ByteArray) : IO ByteArray := do
    if n == 0 then return acc
    let b ← h.read (min n 1048576).toUSize
    if b.isEmpty then throw <| IO.userError "the tar is cut short"
    take (n - b.size) (acc ++ b)
  let rec skip (n : Nat) : IO Unit := do
    if n == 0 then return
    let b ← h.read (min n 1048576).toUSize
    if b.isEmpty then throw <| IO.userError "the tar is cut short"
    skip (n - b.size)
  repeat
    let first ← h.read 512
    if first.isEmpty then return none
    let head ← take (512 - first.size) first
    if head.toList.all (· == 0) then continue
    let text (at' n : Nat) : String :=
      String.ofList <| (head.extract at' (at' + n)).toList.takeWhile (· != 0) |>.map fun b => Char.ofNat b.toNat
    let size := (text 124 12).trimAscii.toString.foldl (fun n c => 8 * n + (c.toNat - '0'.toNat)) 0
    let pad := (512 - size % 512) % 512
    let name := (((text 0 100).splitOn "/").getLast?.getD "")
    if head[156]! == '0'.toUInt8 && want name then
      let bytes ← take size (ByteArray.emptyWithCapacity size)
      skip pad
      return some (name, bytes)
    skip (size + pad)
  return none

structure Plants where
  order : Bool := false
  flags : Bool := false
  free : List String := []

def Plants.standpoint (ps : Plants) (s : Sight) : Digest :=
  let c := s.closure
  let ms := if ps.order then c.modules.qsort (Name.quickLt ·.name ·.name) else c.modules
  let ms := if ps.flags then ms.map fun m => {m with importAll := true, isExported := true, isMeta := true, irPhases := .all, hasData := true, hasIR := true} else ms
  -- without the imports it says nothing of which of them loaded a module, from which the two could be told apart
  LeanPlug.standpoint {s with closure := {c with modules := ms}, imports := if ps.order || ps.flags then #[] else s.imports}

/-- What one trace from before showed. -/
structure Outcome where
  module : Name
  asked : Nat := 0
  /-- Questions whose standpoint or asker-free answer changed, which the module has to ask itself. -/
  again : Nat := 0
  sameSees : Bool := false
  /-- Questions that the rule does not ask again, though `Answerer` answers them otherwise than before. -/
  wrong : Array String := #[]
  /-- Questions that changed, by `Answerer`, with the first of them. -/
  changed : Std.HashMap String Nat := {}
  first? : Option String := none
  /-- For each fault that would hide an answer that changed: how many of them. -/
  hidden : Std.HashMap String Nat := {}
  /-- `order` or `flags`, where what the module sees changed in that alone. -/
  alone : List String := []
  /-- What it took to find what the module sees now, to find the answers for all that nobody had found yet, and to
  answer each question for the module. -/
  seeNs : Nat := 0
  forAllNs : Nat := 0
  answerNs : Nat := 0

def nanos : BaseIO Nat := IO.monoNanosNow

def main (args : List String) : IO UInt32 := do
  let toolchain :: cache :: contribs :: before :: after :: decided :: plants := args
    | IO.eprintln "usage: replay TOOLCHAIN CACHE CONTRIBS BEFORE AFTER DECIDED [plant=NAME]... < TRACES"; return 2
  let ps := plants.foldl (init := ({} : Plants)) fun ps p =>
    if p == "plant=order" then {ps with order := true} else if p == "plant=flags" then {ps with flags := true}
    else if p.startsWith "plant=free=" then {ps with free := (p.drop 11).toString :: ps.free} else ps
  let (tool, githash, finish) ← openTool toolchain cache
  let t0 ← nanos
  let trees := (← readManifest before, ← readManifest after)
  let old ← World.load tool contribs trees.1
  let new ← World.load tool contribs trees.2
  finish
  let t1 ← nanos
  IO.eprintln s!"loaded {old.headers.size} and {new.headers.size} modules in {(t1 - t0) / 1000000} ms"
  let names := (← IO.FS.readFile decided).splitOn "\n" |>.filter (!·.isEmpty)
  let modules := names.map (·.toName) |>.filter fun m => trees.1.contains m && trees.2.contains m
  let mut wanted : Std.HashMap String (Array Name) := {}
  for m in modules do
    let sha := (trees.1.getD m {}).trace
    wanted := wanted.insert sha ((wanted.getD sha #[]).push m)
  IO.eprintln s!"{names.length} modules were decided, {modules.length} of them have a record from before"
  -- whether a question's asker-free answer changed, found once. Both tables are only read or changed under their locks:
  -- a reference that is held outside makes the next change copy the whole table
  let moved ← Std.Mutex.new ({} : Std.HashMap Question Bool)
  let said ← Std.Mutex.new ({} : Std.HashMap Question (Option Digest × Bool × Nat))
  -- what the answer for all costs, by kind: how many were found, and in how many nanoseconds
  let cost ← Std.Mutex.new ({} : Std.HashMap String (Nat × Nat))
  let freeMoved (qs : Array Question) : IO (Array Bool) := do
    let known ← moved.atomically (m := BaseIO) do
      let table ← get
      return qs.map (table[·]?)
    let mut out := Array.emptyWithCapacity qs.size
    let mut new' := #[]
    let mut costs : Std.HashMap String (Nat × Nat) := {}
    for q in qs, b? in known do
      if let some b := b? then
        out := out.push b
        continue
      let start ← nanos
      let b ← if ps.free.contains q.kind.label then pure false
        else pure ((← old.records.free githash q) != (← new.records.free githash q))
      let (n, ns) := costs.getD q.kind.label (0, 0)
      costs := costs.insert q.kind.label (n + 1, ns + ((← nanos) - start))
      out := out.push b
      new' := new'.push (q, b)
    let (found, mine) := (new', costs)
    moved.atomically (m := BaseIO) <| modify fun table => found.foldl (fun table (q, b) => table.insert q b) table
    cost.atomically (m := BaseIO) <| modify fun c => mine.fold (init := c) fun c kind (n, ns) =>
      let (n', ns') := c.getD kind (0, 0)
      c.insert kind (n + n', ns + ns')
    return out
  -- with `REPLAY_SHARED` each answer takes a reference to the index that all threads share, as Lake's decision does
  let own := (← IO.getEnv "REPLAY_SHARED").isNone
  let decide (m : Name) (t : Trace) : IO Outcome := do
    let began ← nanos
    let now ← new.answerer m t.githash
    let was ← old.answerer m t.githash
    let (sightNow, sightWas) : Sight × Sight :=
      ({imports := new.imports m, closure := now.closure, outside? := now.outside?}, {imports := old.imports m, closure := was.closure, outside? := was.outside?})
    let (moreNow, moreWas) := (← beyond new.records sightNow, ← beyond old.records sightWas)
    let now ← if own then ownAnswerer now else pure now
    let seen ← nanos
    let mut answers := Array.emptyWithCapacity t.questions.size
    for (q, _) in t.questions do answers := answers.push (← answerFor now moreNow q).1
    let answered ← nanos
    -- the standpoint from before is the one that the record would hold
    let same := ps.standpoint sightWas == ps.standpoint sightNow
    let alone := if same then [] else [("order", {order := true}), ("flags", {flags := true})].filterMap fun (name, ps) =>
      if (ps : Plants).standpoint sightWas == ps.standpoint sightNow then some name else none
    let mut hidden : Std.HashMap String Nat := {}
    let start ← nanos
    let others ← freeMoved (t.questions.map (·.1))
    let forAll := (← nanos) - start
    let mut again := 0
    let mut hold := true
    let mut wrong := #[]
    let mut changed : Std.HashMap String Nat := {}
    let mut first? := none
    for (q, d) in t.questions, now? in answers, other in others do
      let d ← moreWas.beside was q d
      let ask := !same || other
      if ask then again := again + 1
      if now? == some d then continue
      changed := changed.insert q.kind.label (changed.getD q.kind.label 0 + 1)
      if first?.isNone then first? := some s!"{q.render}: now {(← now.answer q).text}"
      for fault in if same && other then [s!"free={q.kind.label}"] else if other then [] else alone do
        hidden := hidden.insert fault (hidden.getD fault 0 + 1)
      if ask then hold := false
      else
        -- an answer that the trace itself had otherwise than its own imports' records gave is no fault of the rule
        let (was?, _) ← answerFor was moreWas q
        if was? == some d then wrong := wrong.push q.render
    if hold != changed.isEmpty && wrong.isEmpty then
      wrong := wrong.push "the two ways to decide differ, and no question says why"
    -- whether the answers differ between modules
    let (questions, given) := (t.questions, answers)
    said.atomically (m := BaseIO) <| modify fun said => Id.run do
      let mut said := said
      for (q, _) in questions, a in given do
        said := said.alter q fun
          | none => some (a, false, 1)
          | some (b, differs, n) => some (b, differs || a != b, n + 1)
      return said
    return {
      module := m, asked := t.questions.size, again, sameSees := same, wrong, changed, first?, hidden, alone
      seeNs := seen - began, answerNs := answered - seen, forAllNs := forAll }
  let stdin ← IO.getStdin
  let results ← Std.Mutex.new (#[] : Array Outcome)
  let input ← Std.Mutex.new (false : Bool)
  let worker : IO Unit := do
    repeat
      let entry? ← input.atomically (m := IO) do
        if ← get then return none
        let e? ← nextEntry stdin fun n => n.endsWith ".qtrace" && wanted.contains (n.dropSuffix ".qtrace").toString
        if e?.isNone then set true
        return e?
      let some (name, bytes) := entry? | break
      let sha := (name.dropSuffix ".qtrace").toString
      unless (sha256Bytes bytes).hex == sha do throw <| IO.userError s!"{name} is damaged"
      let t ← ofExcept name (Trace.decode? bytes)
      for m in wanted.getD sha #[] do
        let o ← decide m t
        results.atomically (m := BaseIO) (modify (·.push o))
  let threads := ((← IO.getEnv "REPLAY_THREADS").bind (·.toNat?)).getD 4
  let tasks ← (List.range threads).mapM fun _ => IO.asTask (prio := .dedicated) worker
  for t in tasks do IO.ofExcept (← IO.wait t)
  let results ← results.atomically (m := BaseIO) get
  for o in results.qsort (Name.quickLt ·.module ·.module) do
    let kinds := ",".intercalate <| (o.changed.toArray.qsort (·.1 < ·.1)).toList.map fun (k, n) => s!"{k}={n}"
    IO.println <| "\t".intercalate [o.module.toString, if o.changed.isEmpty then "keep" else "compile", toString o.asked,
      toString o.again, toString o.sameSees, toString o.wrong.size, toString (o.seeNs / 1000),
      toString (o.forAllNs / 1000), toString (o.answerNs / 1000), kinds,
      (o.first?.getD "").replace "\t" " ", " | ".intercalate (o.wrong.toList.take 3)]
  let distinct := (← moved.atomically (m := BaseIO) get).size
  let said ← said.atomically (m := BaseIO) get
  let mut differ := (0, 0, 0)
  let mut lost := 0
  for (q, _, differs, n) in said do
    differ := if differs then (differ.1 + 1, differ.2.1 + n, differ.2.2 + n) else (differ.1, differ.2.1, differ.2.2 + n)
    if ofText? q.kind.label (keyText q) != some q then lost := lost + 1
  IO.eprintln s!"{results.size} modules decided in {((← nanos) - t1) / 1000000} ms; {said.size} different questions, {distinct} of them had their asker-free answer looked at; {lost} do not come back from their text"
  IO.eprintln s!"{differ.1} questions have more than one answer among these modules; {differ.2.1} of the {differ.2.2} asks are of such a question"
  let mut hidden : Std.HashMap String (Nat × Nat) := {}
  for o in results do
    for (fault, n) in o.hidden do
      let (asks, modules) := hidden.getD fault (0, 0)
      hidden := hidden.insert fault (asks + n, modules + 1)
  for (fault, asks, modules) in hidden.toArray.qsort (·.1 < ·.1) do
    IO.eprintln s!"  with the fault {fault} the rule would keep {asks} asks of {modules} modules wrongly"
  for fault in ["order", "flags"] do
    IO.eprintln s!"  {(results.filter (·.alone.contains fault)).size} modules see something else in their {fault} alone"
  let cost ← cost.atomically (m := BaseIO) get
  for (kind, n, ns) in cost.toArray.qsort (·.2.2 > ·.2.2) do
    IO.eprintln s!"  answer for all, {kind}: {n} questions, {ns / 1000000} ms, {ns / (max n 1) / 1000} µs each"
  let (see, forAll, answer) := results.foldl (init := (0, 0, 0)) fun (s, f, a) o =>
    (s + o.seeNs, f + o.forAllNs, a + o.answerNs)
  IO.eprintln s!"time in all threads: {see / 1000000} ms for what the modules see, {forAll / 1000000} ms for the answers for all, {answer / 1000000} ms for the answers of each module"
  return if results.size == modules.length && lost == 0 then 0 else 1
