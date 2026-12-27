import LeanPlug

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
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System
open LeanPlug

structure Captured where
  trace : String := ""
  contrib : String := ""
  olean : String := ""

def readManifest (path : FilePath) : IO (Std.HashMap Name Captured) := do
  let mut out : Std.HashMap Name Captured := {}
  for line in (← IO.FS.readFile path).splitOn "\n" do
    let [file, _, sha] := line.splitOn "\t" | continue
    let some i := (file.splitOn "lib/lean/")[1]? | continue
    let set (ext : String) (f : Captured → Captured) (out : Std.HashMap Name Captured) : Std.HashMap Name Captured :=
      match i.dropSuffix? ext with
      | none => out
      | some stem =>
        let name := (stem.toString.splitOn "/").foldl Name.str .anonymous
        out.insert name (f (out.getD name {}))
    out := set ".qtrace" ({· with trace := sha}) (set ".qcontrib" ({· with contrib := sha}) (set ".olean" ({· with olean := sha}) out))
  return out

/-- One state of the project: its records and its headers. -/
structure World where
  tool : Tool
  records : Records
  headers : Std.HashMap Name Header

def loadWorld (tool : Tool) (contribs : FilePath) (tree : Std.HashMap Name Captured) : IO World := do
  let records ← Records.new tool.memo tool.records
  let mut headers : Std.HashMap Name Header := {}
  let mut loaded := #[]
  for (m, e) in tree do
    if e.contrib.isEmpty then continue
    let path := contribs / s!"{e.contrib}.qcontrib"
    let c ← match ← ((private% Lake.Build.Usage.Decide Lake.Usage.Memo.loadContrib) tool.memo path).run with
      | .ok c => pure c
      | .error r => throw <| IO.userError r.render
    unless c.contrib.module == m do throw <| IO.userError s!"{path} is the record of {c.contrib.module}, not of {m}"
    let f (part : String) : FilePath := s!"{m}.{part}"
    let files := if c.contrib.isModule then .module (f "olean") (f "olean.server") (f "olean.private") (f "ir.sig") (f "ir")
      else .legacy (f "olean")
    headers := headers.insert m {imports := c.contrib.imports, files, contrib := path}
    loaded := loaded.push (m, c)
  let outside := headers.fold (init := ({} : Std.HashSet Name)) fun s _ h =>
    h.imports.foldl (init := s) fun s i => if headers.contains i.module then s else s.insert i.module
  tool.addTo records outside.toArray
  for (m, c) in loaded do records.put m c
  return {tool, records, headers}

def World.answerer (w : World) (m : Name) (githash : String) : IO Answerer := do
  let some h := w.headers[m]? | throw <| IO.userError s!"no module {m}"
  let some held := (← w.records.held.get)[m]? | throw <| IO.userError s!"no record of {m}"
  let isModule := held.loaded.contrib.isModule
  let arts ← w.tool.importArts m (UsagePlan.importerLevel isModule) h.imports (w.headers[·]?)
  let setup : ModuleSetup := {name := m, isModule, importArts := arts, importArtsComplete := true}
  let source : ContribSource := fun n => do
    match (← w.records.held.get)[n]? with
    | some held => return held.loaded
    | none => w.tool.record arts n
  let c ← Closure.ofSetup setup source h.imports isModule
  Answerer.ofClosure c githash w.tool.memo w.tool.exact?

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

def Plants.standpoint (ps : Plants) (a : Answerer) : Digest :=
  let c := a.closure
  let ms := if ps.order then c.modules.qsort (Name.quickLt ·.name ·.name) else c.modules
  let ms := if ps.flags then ms.map fun m => {m with importAll := true, isExported := true, isMeta := true, irPhases := .all, hasData := true, hasIR := true} else ms
  LeanPlug.standpoint {c with modules := ms} a.outside?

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
  /-- What it took to find what the module sees, before and after; to decide by the rule; and to answer all again. -/
  seeNs : Nat := 0
  ns : Nat := 0
  allNs : Nat := 0

def nanos : BaseIO Nat := IO.monoNanosNow

def main (args : List String) : IO UInt32 := do
  let toolchain :: cache :: contribs :: before :: after :: decided :: plants := args
    | IO.eprintln "usage: replay TOOLCHAIN CACHE CONTRIBS BEFORE AFTER DECIDED [plant=NAME]... < TRACES"; return 2
  let ps := plants.foldl (init := ({} : Plants)) fun ps p =>
    if p == "plant=order" then {ps with order := true} else if p == "plant=flags" then {ps with flags := true}
    else if p.startsWith "plant=free=" then {ps with free := (p.drop 11).toString :: ps.free} else ps
  let root := FilePath.mk toolchain
  let man ← ofExcept "the toolchain's manifest" <| ← Toolchain.readManifest root
  let store ← Store.ofDir (FilePath.mk cache / "usage" / "v1") "."
  let index ← ToolchainIndex.load store.root root (.ok man) store.memo
  let tool ← Tool.new store.memo root man.exact?
  let t0 ← nanos
  let trees := (← readManifest before, ← readManifest after)
  let old ← loadWorld tool contribs trees.1
  let new ← loadWorld tool contribs trees.2
  discard <| ToolchainIndex.save store.root index store.memo
  let t1 ← nanos
  IO.eprintln s!"loaded {old.headers.size} and {new.headers.size} modules in {(t1 - t0) / 1000000} ms"
  let names := (← IO.FS.readFile decided).splitOn "\n" |>.filter (!·.isEmpty)
  let modules := names.map (·.toName) |>.filter fun m => trees.1.contains m && trees.2.contains m
  let mut wanted : Std.HashMap String (Array Name) := {}
  for m in modules do
    let sha := (trees.1.getD m {}).trace
    wanted := wanted.insert sha ((wanted.getD sha #[]).push m)
  IO.eprintln s!"{names.length} modules were decided, {modules.length} of them have a record from before"
  -- whether a question's asker-free answer changed, found once
  let moved ← Std.Mutex.new ({} : Std.HashMap Question Bool)
  let said ← Std.Mutex.new ({} : Std.HashMap Question (Option Digest × Bool × Nat))
  let githash := man.githash
  let freeMoved (q : Question) : IO Bool := do
    if let some b := (← moved.atomically (m := BaseIO) get)[q]? then return b
    let b ← if ps.free.contains q.kind.label then pure false
      else pure ((← old.records.free githash q) != (← new.records.free githash q))
    moved.atomically (m := BaseIO) (modify (·.insert q b))
    return b
  let decide (m : Name) (t : Trace) : IO Outcome := do
    let mut o : Outcome := {module := m, asked := t.questions.size}
    let began ← nanos
    let was ← old.answerer m t.githash
    let now ← new.answerer m t.githash
    let start ← nanos
    o := {o with seeNs := start - began}
    let same := ps.standpoint was == ps.standpoint now
    o := {o with sameSees := same}
    let mut again := 0
    let mut todo := #[]
    for (q, d) in t.questions do
      if !same || (← freeMoved q) then
        again := again + 1
        todo := todo.push (q, d)
    let mut hold := true
    for (q, d) in todo do
      let (now?, _) ← answerFor now q
      unless now? == some d do hold := false
    let decided ← nanos
    o := {o with again, ns := decided - start}
    -- the same with every question asked again
    let mut wrong := #[]
    let mut changed : Std.HashMap String Nat := {}
    let mut first? := none
    let mut answers := Array.emptyWithCapacity t.questions.size
    for (q, d) in t.questions do
      let (now?, text) ← answerFor now q
      answers := answers.push (q, now?)
      unless now? == some d do
        changed := changed.insert q.kind.label (changed.getD q.kind.label 0 + 1)
        if first?.isNone then first? := some s!"{q.render}: now {text}"
        if same && !(← freeMoved q) then
          -- an answer that the trace itself had otherwise than its own imports' records gave is no fault of the rule
          let (was?, _) ← answerFor was q
          if was? == some d then wrong := wrong.push q.render
    if hold != changed.isEmpty && wrong.isEmpty then
      wrong := wrong.push "the two ways to decide differ, and no question says why"
    let allNs := (← nanos) - decided
    -- whether the answers differ between modules
    said.atomically (m := BaseIO) <| modify fun said => answers.foldl (init := said) fun said (q, a) =>
      match said[q]? with
      | none => said.insert q (a, false, 1)
      | some (b, differs, n) => said.insert q (b, differs || a != b, n + 1)
    return {o with wrong, changed, first?, allNs}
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
      toString o.again, toString o.sameSees, toString o.wrong.size, toString (o.seeNs / 1000), toString (o.ns / 1000), toString (o.allNs / 1000), kinds,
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
  return if results.size == modules.length && lost == 0 then 0 else 1
