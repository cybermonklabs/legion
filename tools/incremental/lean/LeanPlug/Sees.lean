import LeanPlug.Index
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

/-- The question whose holders are the declarers of `n`, as Lake asks it for `closureLoads`. -/
def declarerQuestion (n : Name) : Question := {kind := .const, names := #[n], selector := .loaded, field := .exact}

/-- A project module's record as it is now. -/
structure Held where
  loaded : LoadedContrib
  hex : String

/-- A module as some closure has it: its record, and what that closure says of it as one number (`seenAs`). -/
structure Indexed where
  contrib : String
  as : UInt32
  /-- Its names in Lake's index. -/
  keys : ModuleKeys

/-- The records of the project as they are now, with Lake's index over them. The index also holds the items of records
that were replaced, so what is read from it counts only where `held` names the same record. -/
structure Records where
  memo : Memo
  /-- What closures had of each module so far. All of it is in the index. -/
  indexed : IO.Ref (Std.HashMap Name (Array Indexed))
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
    memo, toolchain, indexed := ← IO.mkRef {}, held := ← IO.mkRef {}, state := ← IO.mkRef 0, known := ← IO.mkRef none
    twice := ← IO.mkRef {}, starts := ← IO.mkRef {}, waiting := ← IO.mkRef #[], lock := ← Std.Mutex.new () }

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

/-- Whether a project module declares `n` for the kernel and another module does too, by the index `index` over the
project's records `held` and the toolchain's. -/
def declaredTwice (index : PersistentHashMap Question (Array Contributor)) (held : Std.HashMap Name Held)
    (toolchain : Std.HashSet String) (n : Name) : Bool := Id.run do
  let some cs := index.find? (declarerQuestion n).itemKey | return false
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

/-- Looks again at whether each name that these declare for the kernel is declared twice. -/
def Records.lookAtNames (r : Records) (cs : Array Contrib) : BaseIO Unit := do
  let (index, held, toolchain) := (← r.memo.index.get, ← r.held.get, ← r.toolchain.get)
  let look (c : Contrib) : Array (Name × Bool) := c.consts.filterMap fun row =>
    if row.kinds &&& 1 != 0 then some (row.name, declaredTwice index held toolchain row.name) else none
  let looked ← mapSideBySide (runsOf cs) fun cs => return cs.flatMap look
  r.twice.modify fun s => looked.foldl (init := s) fun s names =>
    names.foldl (init := s) fun s (n, two) => if two then s.insert n else s.erase n

/-- For `closureLoads` Lake looks at every name in `memo.duplicated`. It puts a name there also when it indexed one module
twice, which is so for each module that is imported in two ways. Only names that two modules declare can matter, and only
those are in the index that Lake keeps for the toolchain (`declarersOf`). So this takes the others out again. `cs` are the
records that were put into the index since the last time. -/
def Records.forgetSingle (r : Records) (cs : Array Contrib) : BaseIO Unit :=
  -- Lake adds to both under this lock
  r.memo.indexLock.atomically (m := BaseIO) do
    let index ← r.memo.index.get
    let two (n : Name) : Bool :=
      let cs := (index.find? (declarerQuestion n).itemKey).getD #[]
      cs[0]?.any fun first => cs.any (·.module != first.module)
    let names ← r.memo.duplicated.get
    -- there are tens of thousands in a large project, and this runs after each compile
    let new : Array Name := if few < cs.size then names.fold (·.push ·) #[] else
      cs.flatMap fun c => c.consts.filterMap fun row => if names.contains row.name then some row.name else none
    let others := new.filter (!two ·)
    unless others.isEmpty do r.memo.duplicated.modify fun names => others.foldl (·.erase ·) names

/-- Puts the records that wait into the index. All that asks it calls this first. -/
def Records.index (r : Records) : BaseIO Unit := do
  if (← r.waiting.get).isEmpty then return
  r.lock.atomically (m := BaseIO) do
    let waiting ← r.waiting.get
    if waiting.isEmpty then return
    let new := waiting.filterMap fun (m, _, new?) => new?.map (m, ·)
    r.memo.addViews new slot
    r.forgetSingle (new.map (·.2.contrib))
    r.lookAtNames <| waiting.flatMap fun (_, old?, new?) => old?.toArray ++ new?.toArray |>.map (·.contrib)
    -- only now, since another thread that finds nothing waiting goes on without the lock
    r.waiting.set #[]

/-- All that a closure says of `cm`, from which its names in the index follow (`ModuleKeys.of`). -/
def seenAs (cm : ClosureModule) (inServer : Bool) : UInt32 :=
  let phases : UInt32 := match cm.irPhases with | .runtime => 0 | .comptime => 1 | .all => 2
  [cm.importAll, cm.isExported, cm.isMeta, cm.hasData, cm.hasIR, inServer].foldl (init := phases) fun n b =>
    2 * n + if b then 1 else 0

/-- The names of each module of `c` in Lake's index, which then holds all that they give to `c`. Lake makes these names
anew for each closure and looks for each of them in the index, though nearly all are of modules that other closures have
in the same way. Where threads do that side by side, they wait for each other. -/
def Records.keysOf (r : Records) (c : Closure) : BaseIO (Array ModuleKeys) := do
  let named (cm : ClosureModule) : ModuleKeys := (private% Lake.Build.Usage.Answer Lake.Usage.ModuleKeys.of) cm c.inServer
  let find (known : Std.HashMap Name (Array Indexed)) (cm : ClosureModule) : Option ModuleKeys := do
    let as := seenAs cm c.inServer
    (← (← known[cm.name]?).find? fun one => one.as == as && one.contrib == cm.loaded.sha256.hex).keys
  let known ← r.indexed.get
  let new := c.modules.filter fun cm => (find known cm).isNone
  unless new.isEmpty do
    let keys := new.map named
    (private% Lake.Build.Usage.Answer Lake.Usage.Memo.indexClosure) r.memo {c with modules := new} keys
    r.forgetSingle (new.map (·.loaded.contrib))
    r.indexed.modify fun all => (new.zip keys).foldl (init := all) fun all (cm, keys) =>
      all.alter cm.name fun old => some <| (old.getD #[]).push {contrib := cm.loaded.sha256.hex, as := seenAs cm c.inServer, keys}
  let known ← r.indexed.get
  return c.modules.map fun cm => (find known cm).getD (named cm)

/-- Lake's answerer for `c`, whose `Closure.outside?` this is. -/
def Records.answerer (r : Records) (c : Closure) (githash : String) (outside? : Option Digest) : BaseIO Answerer := do
  r.index
  return {closure := c, githash, memo := r.memo, answers := ← IO.mkRef {}, outside?, keys := ← r.keysOf c}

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
  discard <| r.answerer c "" none
  r.lock.atomically (m := BaseIO) do
    for cm in c.modules do
      if cm.origin == .toolchain then r.toolchain.modify (·.insert cm.loaded.sha256.hex)
    r.lookAtNames <| (← r.held.get).toArray.map fun (_, h) => h.loaded.contrib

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
        -- each by itself: one digest over several would hide a change of one behind another that has no digest
        let own := h.loaded.contrib.inits.filter (·.1 == v) |>.map (·.2)
        for i in [0:own.size] do
          rows := rows.push (m, s!"{slot v} {i}", Lean.ModuleUsage.Answer.initsItem (own.extract i (i + 1)), 0)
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
