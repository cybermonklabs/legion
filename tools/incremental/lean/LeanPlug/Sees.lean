import LeanPlug.Index
import LeanPlug.Text

/-!
# What a module sees, and what the project gives

Lake answers a question of a module from two things only: the closure of its imports, in order and with the flags of
each import, and the items that the closure's records hold under the question (`Lake.Usage.Answerer`). So a question has
two parts that are cheaper than its answer.

- `standpoint`: the closure, and what Lake's answers leave out (`Beyond`). It is one question for each module.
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

/-- A view of a record that declares, for the kernel, a name below another one. -/
structure Under where
  module : Name
  contrib : String
  view : View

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
  /-- The names that two modules declare for the kernel, the toolchain's included, where one of these is the project's, or a project
  module declares a name below. -/
  twice : IO.Ref (Std.HashSet Name)
  /-- For each name, who declares one below it: for `A.b.c` these are `A.b` and `A`. Records that were replaced are here too. -/
  under : IO.Ref (PersistentHashMap Name (Array Under))
  /-- The SHA-256 of the records in `under`. -/
  underOf : IO.Ref (Std.HashSet String)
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
    twice := ← IO.mkRef {}, under := ← IO.mkRef {}, underOf := ← IO.mkRef {}, starts := ← IO.mkRef {}, waiting := ← IO.mkRef #[], lock := ← Std.Mutex.new () }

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

/-- The names of which `c` declares something below them for the kernel, in view `v`. -/
def above (c : Contrib) (v : View) : Std.HashSet Name :=
  c.consts.foldl (init := {}) fun s row => if row.view == v && row.kinds &&& 1 != 0 then go row.name.getPrefix s else s
where
  go : Name → Std.HashSet Name → Std.HashSet Name
    | .anonymous, s => s
    | n@(.str p _), s | n@(.num p _), s => if s.contains n then s else go p (s.insert n)

/-- Puts these records into `under`, each with its module and the SHA-256 of its bytes. -/
def Records.addUnder (r : Records) (cs : Array (Name × String × Contrib)) : BaseIO Unit := do
  let known ← r.underOf.get
  let new := cs.filter fun (_, hex, _) => !known.contains hex
  if new.isEmpty then return
  let ofRun (cs : Array (Name × String × Contrib)) : Array (Array (Name × Under)) := Id.run do
    let mut out := Array.replicate parts #[]
    for (module, contrib, c) in cs do
      for (view, _) in c.moduleDigest do
        for n in above c view do out := out.modify (partOf n) (·.push (n, {module, contrib, view}))
    return out
  let runs ← mapSideBySide (runsOf new) fun cs => pure (ofRun cs)
  r.under.set <| ← eachPart (new.size ≤ few) (← r.under.get) fun i m =>
    runs.foldl (init := m) fun m run => run[i]!.foldl (init := m) fun m (n, u) => m.insert n (((m.find? n).getD #[]).push u)
  r.underOf.modify fun s => new.foldl (init := s) fun s (_, hex, _) => s.insert hex

/-- Who declares a name below `n` in the project's records. -/
def underIn (under : PersistentHashMap Name (Array Under)) (held : Std.HashMap Name Held) (n : Name) : Array Under :=
  ((under.find? n).getD #[]).filter fun u => (held[u.module]?).any (·.hex == u.contrib)

/-- Whether two modules declare `n` for the kernel, of which one is the project's or a project module declares a name below, by
the index `index` over the project's records `held` and the toolchain's. -/
def declaredTwice (index : PersistentHashMap Question (Array Contributor)) (under : PersistentHashMap Name (Array Under))
    (held : Std.HashMap Name Held) (toolchain : Std.HashSet String) (n : Name) : Bool := Id.run do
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
  return two && (ours || !(underIn under held n).isEmpty)

/-- Looks again at `twice`, for each name that these declare for the kernel, and for each name above. -/
def Records.lookAtNames (r : Records) (cs : Array Contrib) : BaseIO Unit := do
  let (index, under, held, toolchain) := (← r.memo.index.get, ← r.under.get, ← r.held.get, ← r.toolchain.get)
  let look (c : Contrib) : Array (Name × Bool) :=
    let names : Std.HashSet Name := c.moduleDigest.foldl (init := {}) fun s (v, _) => (above c v).fold (init := s) (·.insert ·)
    let names := c.consts.foldl (init := names) fun s row => if row.kinds &&& 1 != 0 then s.insert row.name else s
    names.toArray.map fun n => (n, declaredTwice index under held toolchain n)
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
    r.addUnder (new.map fun (m, c) => (m, c.sha256.hex, c.contrib))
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
    held := ← IO.mkRef (← r.held.get), twice := ← IO.mkRef (← r.twice.get), under := ← IO.mkRef (← r.under.get), starts := ← IO.mkRef (← r.starts.get)
    waiting := ← IO.mkRef #[] }

/-- Puts the toolchain modules of `c` into the index, and looks again at the names that the project declares. -/
def Records.addToolchain (r : Records) (c : Closure) : BaseIO Unit := do
  discard <| r.answerer c "" none
  r.lock.atomically (m := BaseIO) do
    for cm in c.modules do
      if cm.origin == .toolchain then r.toolchain.modify (·.insert cm.loaded.sha256.hex)
    r.addUnder (c.modules.map fun cm => (cm.name, cm.loaded.sha256.hex, cm.loaded.contrib))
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
      let below := (underIn (← r.under.get) (← r.held.get) n).map fun u => (u.module, slot u.view, Digest.absent, (0 : UInt8))
      rows := rows.push (n, "", ofRows "declares" own, 0) |>.push (n, "below", ofRows "declares" below, 0)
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

/-- Whether the compile knows names of this project module that Lake's answers don't have. Lean loads the compiled code of a
module that a `module` file imports with `meta import`, and of all that this one imports, also for itself alone. That code
lists every name that the module compiled. Of what a module imports for itself alone, nothing else is loaded. -/
def givesMore (cm : ClosureModule) : Bool :=
  cm.origin != .toolchain && (!cm.hasData || cm.hasIR && cm.loadedView == .exported)

/-- What a module sees: its imports, its closure, and the toolchain modules that the compiler's digest does not bind
(`Closure.outside?`). -/
structure Sight where
  imports : Array Import
  closure : Closure
  outside? : Option Digest := none

/-- For each module of the closure, which of the first 64 imports loaded its declarations when they compiled, each import as
one bit.

Two modules may declare one name only if they state the same, and Lean looks at that where both are loaded
(`checkImportConflicts` in `Lean/Environment.lean`, which this follows). It does not look at a name if one import loaded every
module that has it or a name below it, since then that import was looked at (`collectDupsAux` in `Lean/ConstTrie.lean`). So
whether a compile fails can change when an import drops one of its own, or when a module gets a name below. -/
def loadedByImports (s : Sight) : Array UInt64 := Id.run do
  let modules := s.closure.modules
  let position := s.closure.position
  let mut data : Array UInt64 := .replicate modules.size 0
  -- those that loaded it with its private part, and those that load everything so, since they are no `module` files
  let mut all : Array UInt64 := .replicate modules.size 0
  let mut plain : UInt64 := 0
  for k in [0:min 64 s.imports.size] do
    let some i := s.imports[k]?.bind (position[·.module]?) | continue
    let bit := (1 : UInt64) <<< k.toUInt64
    data := data.modify i (· ||| bit)
    all := all.modify i (· ||| bit)
    if modules[i]?.any (!·.loaded.contrib.isModule) then plain := plain ||| bit
  -- each module comes after those that it imports
  for back in [0:modules.size] do
    let x := modules.size - 1 - back
    let some cm := modules[x]? | continue
    let (mine, mineAll) := (data[x]?.getD 0, all[x]?.getD 0)
    if mine == 0 then continue
    for i in cm.loaded.contrib.imports do
      let gives := if i.isExported then mine else mine &&& mineAll
      if gives == 0 then continue
      let some d := position[i.module]? | continue
      data := data.modify d (· ||| gives)
      let givesAll := (gives &&& plain) ||| (if i.importAll then mineAll else 0)
      unless givesAll == 0 do all := all.modify d (· ||| givesAll)
  return modules.mapIdx fun i cm =>
    let mine := data[i]?.getD 0
    if cm.importAll then mine &&& all[i]?.getD 0 else mine

/-- What decides about a compile and Lake's answers leave out.

**Names from code** (`givesMore`). A compile that declares one of these names again fails or comes out in another way, and it finds
the module of each by hand.
Of a module of which only the code is loaded, it also has the imports. Lake's record of the code lists neither, so Lake
answers that there is nothing. Here is each name that such a module declares, compiled or not, but those that Lake answers
for, with its digest. A module of which only the code is loaded has its header under its own name. That is more than Lean
knows. A compile that asks for none of these names does not depend on it.

**Whether Lean compares the declarers of a name** (`Beyond.compares`). Lake answers `closureLoads` with the names that several
modules declare, and who declares them. Whether they may stand together also rests on this. -/
structure Beyond where
  /-- Under each name the modules that give it, each with the view that its row is of. -/
  rows : Std.HashMap Name (Array (Name × String × Digest × UInt8)) := {}
  loaded : Array UInt64
  /-- `Records.under`. -/
  under : PersistentHashMap Name (Array Under)

def beyond (r : Records) (s : Sight) : BaseIO Beyond := do
  let mut rows := {}
  for cm in s.closure.modules do
    unless givesMore cm do continue
    let r := cm.loaded.contrib
    let listed : Std.HashSet Name := if !cm.hasData then {} else
      r.consts.foldl (init := {}) fun s row => if row.view == .exported then s.insert row.name else s
    let add (rows : Std.HashMap Name (Array (Name × String × Digest × UInt8))) (n : Name) (view : String) (d : Digest) (kinds : UInt8) :=
      rows.alter n fun old => some ((old.getD #[]).push (cm.name, view, d, kinds))
    for row in r.consts do
      unless listed.contains row.name do rows := add rows row.name (slot row.view) row.exact row.kinds
    unless cm.hasData do
      for (v, d) in r.header do rows := add rows cm.name s!"header {slot v}" d 0
  return {rows, loaded := loadedByImports s, under := ← r.under.get}

/-- Whether Lean compares what these modules of `c` declare under `n`. -/
def Beyond.compares (b : Beyond) (c : Closure) (n : Name) (declarers : Array Name) : Bool :=
  let below := ((b.under.find? n).getD #[]).filter fun u =>
    (c.find? u.module).any fun cm => cm.loadedView == u.view && cm.loaded.sha256.hex == u.contrib
  let common := (declarers ++ below.map (·.module)).foldl (init := ~~~(0 : UInt64)) fun common m =>
    common &&& ((c.position[m]?.bind (b.loaded[·]?)).getD 0)
  common == 0

/-- The names of `q` that come from code, each with the modules. -/
def Beyond.names (b : Beyond) (q : Question) : Array (Name × Array (Name × String × Digest × UInt8)) :=
  if b.rows.isEmpty || q.kind.ofClosure then #[]
  else if q.kind == .allConsts || q.kind == .allResolved then b.rows.toArray
  else q.names.filterMap fun n => (b.rows[n]?).map (n, ·)

/-- What `b` holds under `q`, for the module of `a`: under each name some modules, each with something about it. -/
def Beyond.of (b : Beyond) (a : Answerer) (q : Question) : BaseIO (Array (Name × Array (Name × String × Digest × UInt8))) := do
  unless q.kind == .closureLoads do return b.names q
  let mut twice := #[]
  for n in (← a.memo.duplicated.get).fold (·.push ·) #[] do
    let kernel := (← (private% Lake.Build.Usage.Answer Lake.Usage.Answerer.holdersKinds) a (declarerQuestion n)).filter fun (_, k, _) =>
      k &&& 1 != 0
    if kernel.size < 2 then continue
    if b.compares a.closure n (kernel.map (·.1)) then twice := twice.push (n, #[])
  return twice.qsort fun x y => Name.quickLt x.1 y.1

/-- `d`, Lake's answer to `q`, with what `b` holds under `q` besides. It is `d` where that is nothing. -/
def Beyond.beside (b : Beyond) (a : Answerer) (q : Question) (d : Digest) : BaseIO Digest := do
  if d == unvouchedDigest then return d
  let more ← b.of a q
  if more.isEmpty then return d
  -- one that holds a reference has no digest, and neither has the answer
  if more.any fun (_, rows) => rows.any fun (_, _, d, _) => d == unvouchedDigest then return unvouchedDigest
  return ofRows "beside" ((more.map fun (n, rows) => (n, "gives", ofRows "gives" rows, 0)).push (.anonymous, "answer", d, 0))

/-- What a module sees, as one digest: its closure in order, each module with all that decides how it is read and with which
imports loaded it, the record of each that `givesMore`, since `Records.free` says nothing of `Beyond`, and `outside?`. -/
def standpoint (s : Sight) : Digest :=
  let loaded := loadedByImports s
  (((({} : Enc).str "leanplug").str "sees").bool s.closure.inServer |>.opt s.outside? Enc.digest
    |>.varray (s.closure.modules.zip loaded) fun e (cm, loaded) =>
      e.digest (Lean.ModuleUsage.Answer.closureEntry cm.entry) |>.bool cm.loaded.contrib.isModule
        |>.bool (cm.origin == .toolchain) |>.u64 loaded
        |>.opt (if givesMore cm then some cm.loaded.sha256.hex else none) Enc.str).finish

/-- Lake's answer for the module of `a`.

`Answerer.answer` would also keep it, in a table that is copied whole at each insertion once another thread can reach it,
as all that a server holds can be. The engine asks a question of one module once. And of a question about one module of
the closure, Lake would make a list of all of them, to look for the one. -/
def computed (a : Answerer) (q : Question) : BaseIO Lake.Usage.Answer := do
  if q.kind == .module then
    let entry := (a.closure.find? q.names[0]!).toArray.map (·.entry)
    return .ofDigest <| Lean.ModuleUsage.Answer.mixOutside ((Question.closureAnswer q entry).getD .absent) a.outside?
  (private% Lake.Build.Usage.Answer Lake.Usage.Answerer.compute) a q

/-- `computed` for the engine, with what `b` holds besides, and what people read of it: the modules that give it, and for
`closureLoads` the names whose declarers Lean compares. Lake's own text also says what kind of declaration that is, for which it
reads all declarations of that module. A question whose name has two kinds of declarer has no answer
(`Answerer.ambiguousDeclarer?`), and neither has one whose item holds a reference. -/
def answerFor (a : Answerer) (b : Beyond) (q : Question) : BaseIO (Option Digest × String) := do
  let ans ← computed a q
  if let some why := ans.ambiguous? then return (none, why)
  let digest ← b.beside a q ans.digest
  if digest == unvouchedDigest then return (none, "an item under it holds a reference")
  let compared ← if q.kind == .closureLoads then b.of a q else pure #[]
  let more := compared.map (fun (n, _) => s!", and Lean compares who declares {n}") ++
    (b.names q).flatMap fun (n, rows) => rows.map fun (m, _) => s!", and {n} from the code of {m}"
  return (some digest, ans.provider?.elim ans.text toString ++ (more.toList.eraseDups.take 3).foldl (· ++ ·) "")

end LeanPlug
