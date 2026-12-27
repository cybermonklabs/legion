import Lake.Build.Usage.Decide
import Lean.Elab.Term
import LeanPlug.Text

/-!
# What a module sees, and what the project gives

Lake answers a question of a module from two things only: the closure of its imports, in order and with the flags of
each import, and the items that the closure's records hold under the question (`Lake.Usage.Answerer`). So a question has
two parts that are cheaper than its answer.

- `standpoint`: the closure. It is one question for each module.
- `Records.free`: every item of the project's records under the question, with the module and the view of each. It
  depends on no module that asks.

Where both are what they were, the answer is what it was. The toolchain's modules are in the closure and not in `free`:
their records are bound by the compiler that each module's record names.

`Records.digest` stands for all that `free` reads. A build changes the records of few modules, so while it is the same
nobody has to ask for an answer of `free` again.
-/

open Lean Lean.ModuleUsage Lake.Usage

namespace LeanPlug

/-- A declaration that a module of Lake keeps to itself. -/
elab "private% " m:ident n:ident : term =>
  Elab.Term.mkConst (mkPrivateNameCore m.getId n.getId)

/-- The question whose holders are the declarers of `n`, as Lake asks it for `closureLoads`. -/
def declarerQuestion (n : Name) : Question := {kind := .const, names := #[n], selector := .loaded, field := .exact}

/-- A project module's record as it is now. -/
structure Held where
  loaded : LoadedContrib
  hex : String

/-- The records of the project as they are now, with Lake's index over them. The index also holds the items of records
that were replaced, so what is read from it counts only where `held` names the same record. -/
structure Records where
  memo : Memo
  held : IO.Ref (Std.HashMap Name Held)
  /-- Another number after each change of `held`. -/
  state : IO.Ref Nat
  /-- `Records.digest` with the `state` and the size of `toolchain` that it was made from. -/
  known : IO.Ref (Option (Nat × Nat × Digest))
  /-- The names that a project module declares for the kernel and another module does too, the toolchain's included. -/
  twice : IO.Ref (Std.HashSet Name)
  /-- The project modules that run code at start-up. -/
  starts : IO.Ref (Std.HashSet Name)
  /-- The SHA-256 of each toolchain record in the index, which all that share `memo` share. -/
  toolchain : IO.Ref (Std.HashSet String)
  /-- The records that came or went since the index was last asked. To put one there is most of the work of reading it, and
  a build in which nothing changed asks nothing. -/
  waiting : IO.Ref (Array (Name × Option LoadedContrib × Option LoadedContrib))
  /-- Held while a record changes, so that what `twice` says of a name is found from one state. -/
  lock : Std.Mutex Unit

def Records.new (memo : Memo) (toolchain : IO.Ref (Std.HashSet String)) : BaseIO Records :=
  return {
    memo, toolchain, held := ← IO.mkRef {}, state := ← IO.mkRef 0, known := ← IO.mkRef none, twice := ← IO.mkRef {}
    starts := ← IO.mkRef {}, waiting := ← IO.mkRef #[], lock := ← Std.Mutex.new () }

/-- The slot under which the index holds view `v` of a project record for `free`: the one that Lake takes for a module
whose importer is no `module` file, so that such a project is put into the index once. The flag in it changes no item but
those of `ns`, and it is in the standpoint. -/
def slot (v : View) : String := (private% Lake.Build.Usage.Answer Lake.Usage.itemsKey) v false

/-- The contributors to `key` (`Question.itemKey`) in the project's records, each view of a record once. -/
def Records.project (r : Records) (key : Question) : BaseIO (Array Contributor) := do
  let some cs := (← r.memo.index.get).find? key | return #[]
  let held ← r.held.get
  return cs.filter fun c => c.view.endsWith ":false" && !c.view.startsWith "inits" && (held[c.module]?).any (·.hex == c.contrib)

def isKernel (c : Contributor) : Bool := c.kinds &&& 1 != 0

def Records.declaredTwice (r : Records) (n : Name) : BaseIO Bool := do
  let some cs := (← r.memo.index.get).find? (declarerQuestion n).itemKey | return false
  let held ← r.held.get
  let toolchain ← r.toolchain.get
  let mut first? : Option Name := none
  let mut ours := false
  let mut two := false
  for c in cs do
    let own := (held[c.module]?).any (·.hex == c.contrib)
    unless isKernel c && (own || toolchain.contains c.contrib) do continue
    ours := ours || own
    match first? with
    | none => first? := some c.module
    | some m => two := two || m != c.module
  return ours && two

/-- Looks again at whether each name that `c` declares for the kernel is declared twice. -/
def Records.lookAtNames (r : Records) (c : Contrib) : BaseIO Unit := do
  for row in c.consts do
    if row.kinds &&& 1 != 0 then
      let two ← r.declaredTwice row.name
      r.twice.modify fun s => if two then s.insert row.name else s.erase row.name

/-- Puts the records that wait into the index. All that asks it calls this first. -/
def Records.index (r : Records) : BaseIO Unit := do
  if (← r.waiting.get).isEmpty then return
  r.lock.atomically (m := BaseIO) do
    let waiting ← r.waiting.get
    for (m, _, new?) in waiting do
      let some loaded := new? | continue
      let cm : ClosureModule := {
        name := m, importAll := false, isExported := false, isMeta := false, irPhases := .all, hasData := true
        hasIR := false, arts := .ofArrays #[], origin := .workspace, loaded }
      -- every view counts as a declarer, though Lake counts one of each module: `answerer` takes out what is too much
      for (v, _) in loaded.contrib.moduleDigest do
        (private% Lake.Build.Usage.Answer Lake.Usage.Memo.indexItems) r.memo cm loaded.sha256.hex (slot v)
          (fun _ => loaded.contrib.items v false) true (some v)
    for (_, old?, new?) in waiting do
      for h? in [old?, new?] do
        if let some h := h? then r.lookAtNames h.contrib
    -- only now, since another thread that finds nothing waiting goes on without the lock
    r.waiting.set #[]

/-- Lake's answerer for `c`. For `closureLoads` Lake looks at every name in `memo.duplicated`. While it runs, it puts a
name there also when it indexed one module twice, which is so for each module that is imported in two ways. Only names
that two modules declare can matter, and only those are in the index that Lake keeps for the toolchain (`declarersOf`).
So the others are taken out again. -/
def Records.answerer (r : Records) (c : Closure) (githash : String) (exact? : String → Option String) :
    BaseIO Answerer := do
  r.index
  let a ← Answerer.ofClosure c githash r.memo exact?
  -- Lake adds to both under this lock
  r.memo.indexLock.atomically (m := BaseIO) do
    let index ← r.memo.index.get
    let two (n : Name) : Bool :=
      let cs := (index.find? (declarerQuestion n).itemKey).getD #[]
      cs[0]?.any fun first => cs.any (·.module != first.module)
    let names ← r.memo.duplicated.get
    let others := names.fold (init := #[]) fun others n => if two n then others else others.push n
    unless others.isEmpty do r.memo.duplicated.modify fun names => others.foldl (·.erase ·) names
  return a

/-- `a` for one thread that asks much at once: with its own references to the index, for which threads would otherwise
wait for each other at every question. The index of now holds all that the closure of `a` can give. -/
def ownAnswerer (a : Answerer) : BaseIO Answerer :=
  return {a with memo := {a.memo with
    index := ← IO.mkRef (← a.memo.index.get), duplicated := ← IO.mkRef (← a.memo.duplicated.get)}}

/-- `r` for one thread that asks much at once, as `ownAnswerer` is. It has the records of now. -/
def Records.own (r : Records) : BaseIO Records := do
  r.index
  return {r with
    memo := {r.memo with index := ← IO.mkRef (← r.memo.index.get)}
    held := ← IO.mkRef (← r.held.get), twice := ← IO.mkRef (← r.twice.get), starts := ← IO.mkRef (← r.starts.get)
    waiting := ← IO.mkRef #[] }

/-- Puts the toolchain modules of `c` into the index, and looks again at the names that the project declares. -/
def Records.addToolchain (r : Records) (c : Closure) : BaseIO Unit := do
  discard <| r.answerer c "" fun _ => none
  r.lock.atomically (m := BaseIO) do
    for cm in c.modules do
      if cm.origin == .toolchain then r.toolchain.modify (·.insert cm.loaded.sha256.hex)
    for (_, h) in ← r.held.get do r.lookAtNames h.loaded.contrib

/-- Module `m` has the record `loaded?` from now on, or none. -/
def Records.put (r : Records) (m : Name) (loaded? : Option LoadedContrib) : BaseIO Unit := r.lock.atomically (m := BaseIO) do
  let old? := (← r.held.get)[m]?
  if old?.map (·.loaded.sha256) == loaded?.map (·.sha256) then return
  match loaded? with
  | none => r.held.modify (·.erase m); r.starts.modify (·.erase m)
  | some loaded =>
    r.held.modify (·.insert m {loaded, hex := loaded.sha256.hex})
    r.starts.modify fun s => if loaded.contrib.inits.isEmpty then s.erase m else s.insert m
  r.waiting.modify (·.push (m, old?.map (·.loaded), loaded?))
  r.state.modify (· + 1)

/-- Rows as one digest, whatever order they come in. -/
def ofRows (tag : String) (rows : Array (Name × String × Digest × UInt8)) : Digest :=
  let lt (a b : Name × String × Digest × UInt8) : Bool :=
    match Name.quickCmp a.1 b.1 with | .lt => true | .gt => false | .eq => a.2.1 < b.2.1
  let rows := if rows.size ≤ 1 then rows else rows.qsort lt
  (((({} : Enc).str "leanplug").str tag).varray rows fun e (m, v, d, k) => e.name m |>.str v |>.digest d |>.u8 k).finish

def rowsOf (cs : Array Contributor) : Array (Name × String × Digest × UInt8) :=
  cs.map fun c => (c.module, c.view, c.digest, c.kinds)

/-- One digest of all that `Records.free` reads: which records the project and the toolchain have, and the githash. -/
def Records.digest (r : Records) (githash : String) : BaseIO Digest := do
  let now := (← r.state.get, (← r.toolchain.get).size)
  if let some (state, size, d) := ← r.known.get then
    if (state, size) == now then return d
  let ours := (← r.held.get).toArray.map fun (m, h) => (m, h.hex, Digest.absent, (0 : UInt8))
  let theirs := (← r.toolchain.get).toArray.map fun hex => (Name.anonymous, hex, Digest.absent, (1 : UInt8))
  let d := ofRows githash (ours ++ theirs)
  r.known.set (some (now.1, now.2, d))
  return d

/-- What the whole project gives under `q`: `Digest.absent` where nothing does. The kinds that Lake answers from the
closure alone have one answer always, since the standpoint holds all of theirs. -/
def Records.free (r : Records) (githash : String) (q : Question) : BaseIO Digest := do
  r.index
  match q.kind with
  | .module | .modules | .moduleIdx | .moduleOrder | .modulesUnder => return ofRows "in the standpoint" #[]
  | .toolchainInfo => return Lean.ModuleUsage.Answer.toolchainInfo githash
  | .inits =>
    let held ← r.held.get
    let mut rows := #[]
    for m in ← r.starts.get do
      let some h := held[m]? | continue
      for (v, _) in h.loaded.contrib.moduleDigest do
        let own := h.loaded.contrib.inits.filter (·.1 == v) |>.map (·.2)
        unless own.isEmpty do rows := rows.push (m, slot v, Lean.ModuleUsage.Answer.initsItem own, 0)
    return if rows.isEmpty then .absent else ofRows "inits" rows
  | .closureLoads =>
    let mut rows := #[]
    for n in ← r.twice.get do
      let own := rowsOf ((← r.project (declarerQuestion n).itemKey).filter isKernel)
      rows := rows.push (n, "", ofRows "declares" own, 0)
    return if rows.isEmpty then .absent else ofRows "closureLoads" rows
  | kind =>
    let own ← r.project q.itemKey
    -- which declarer counts, and whether two kinds of declarer make the name ambiguous, is read beside the item
    let name? := if kind == .const || kind == .resolve then q.names[0]? else
      if kind == .entry && q.field != .providers then q.names[1]? else none
    let beside ← match name? with
      | some n => r.project {kind := .resolve, names := #[n]}
      | none => pure #[]
    if own.isEmpty && beside.isEmpty then return .absent
    if beside.isEmpty then return ofRows "items" (rowsOf own)
    return ofRows "items" #[(`own, "", ofRows "items" (rowsOf own), 0), (`beside, "", ofRows "items" (rowsOf beside), 0)]

/-- What a module sees: its closure in order, each module with all that decides how it is read, and the toolchain
modules that the compiler's digest does not bind (`outside?`). -/
def standpoint (c : Closure) (outside? : Option Digest) : Digest :=
  (((({} : Enc).str "leanplug").str "sees").bool c.inServer |>.opt outside? Enc.digest
    |>.varray c.modules fun e cm =>
      e.digest (Lean.ModuleUsage.Answer.closureEntry cm.entry) |>.bool cm.loaded.contrib.isModule
        |>.bool (cm.origin == .toolchain)).finish

/-- Lake's answer for the module of `a`.

`Answerer.answer` would also keep it, in a table that is copied whole at each insertion once another thread can reach it,
as all that a server holds can be. The engine asks a question of one module once. And of a question about one module of
the closure, Lake would make a list of all of them, to look for the one. -/
def computed (a : Answerer) (q : Question) : BaseIO Lake.Usage.Answer := do
  if q.kind == .module then
    let entry := (a.closure.find? q.names[0]!).toArray.map (·.entry)
    return .ofDigest <| Lean.ModuleUsage.Answer.mixOutside ((Question.closureAnswer q entry).getD .absent) a.outside?
  (private% Lake.Build.Usage.Answer Lake.Usage.Answerer.compute) a q

/-- `computed` for the engine, and what people read of it: the module that gives it, where one does. Lake's own text also
says what kind of declaration that is, for which it reads all declarations of that module. A question whose name has two
kinds of declarer has no answer (`Answerer.ambiguousDeclarer?`), and neither has one whose item holds a reference. -/
def answerFor (a : Answerer) (q : Question) : BaseIO (Option Digest × String) := do
  let ans ← computed a q
  if let some why := ans.ambiguous? then return (none, why)
  if ans.digest == unvouchedDigest then return (none, "an item under it holds a reference")
  return (some ans.digest, ans.provider?.elim ans.text toString)

end LeanPlug
