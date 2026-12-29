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

/-- The question whose holders are the declarers of `n`, as Lake asks it for `importConflicts`. -/
def declarerQuestion (n : Name) : Question := {kind := .const, names := #[n], selector := .loaded, field := .exact}

/-- A project module's record as it is now. -/
structure Held where
  loaded : LoadedContrib
  contrib : Contrib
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
  waiting : IO.Ref (Array (Name × Option Held × Option Held))
  /-- Held while a record changes, so that what `twice` says of a name is found from one state. -/
  lock : Std.Mutex Unit

def Records.new (memo : Memo) (toolchain : IO.Ref (Std.HashSet String)) : BaseIO Records :=
  return {
    memo, toolchain, indexed := ← IO.mkRef {}, held := ← IO.mkRef {}, state := ← IO.mkRef 0, known := ← IO.mkRef none
    twice := ← IO.mkRef {}, starts := ← IO.mkRef {}, waiting := ← IO.mkRef #[], lock := ← Std.Mutex.new () }

/-- The slot under which the index holds view `v` of a project record for `free`: the one that Lake takes for a module
whose importer is no `module` file, so that such a project is put into the index once. The flag in it changes no item but
those of `ns`, and it is in the standpoint. -/
def slot (v : View) : String := itemsKey v false

/-- The contributors to `key` (`Question.itemKey`) in the project's records, each view of a record once. -/
def Records.project (r : Records) (key : Question) : BaseIO (Array Contributor) := do
  let some cs := (← r.memo.index.get).find? key | return #[]
  let held ← r.held.get
  return cs.filter fun c => c.view.endsWith ":false" && !c.view.startsWith "inits" && (held[c.module]?).any (·.hex == c.contrib)

def isKernel (c : Contributor) : Bool := c.kinds &&& 1 != 0

def Held.whole (h : Held) : Whole :=
  {module := h.contrib.module, hex := h.hex, contrib := h.contrib, views := h.contrib.moduleDigest.map (·.1)}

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

/-- Puts the records that wait into the index. All that asks it calls this first. -/
def Records.index (r : Records) : BaseIO Unit := do
  if (← r.waiting.get).isEmpty then return
  r.lock.atomically (m := BaseIO) do
    let waiting ← r.waiting.get
    if waiting.isEmpty then return
    r.memo.addViews (waiting.filterMap fun (_, _, new?) => new?.map Held.whole) slot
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
def Records.keysOf (r : Records) (c : Closure) (records : Array Contrib) : BaseIO (Array ModuleKeys) := do
  let named (cm : ClosureModule) : ModuleKeys := .of cm c.inServer
  let find (known : Std.HashMap Name (Array Indexed)) (cm : ClosureModule) : Option ModuleKeys := do
    let as := seenAs cm c.inServer
    (← (← known[cm.name]?).find? fun one => one.as == as && one.contrib == cm.loaded.sha256.hex).keys
  let known ← r.indexed.get
  let (new, contribs) := ((c.modules.zip records).filter fun (cm, _) => (find known cm).isNone).unzip
  unless new.isEmpty do
    let keys := new.map named
    for isExported in [false, true] do
      let mine := (new.zip contribs).filter (·.1.isExported == isExported) |>.map fun (cm, contrib) =>
        ({module := cm.name, hex := cm.loaded.sha256.hex, contrib
          views := #[cm.loadedView, cm.irView] ++ (cm.viewFor .publicConst).toArray} : Whole)
      r.memo.addViews mine (itemsKey · isExported) isExported
    -- what is left is what they run at start-up
    (private% Lake.Build.Usage.Answer Lake.Usage.Memo.indexClosure) r.memo {c with modules := new} contribs keys
    r.indexed.modify fun all => (new.zip keys).foldl (init := all) fun all (cm, keys) =>
      all.alter cm.name fun old => some <| (old.getD #[]).push {contrib := cm.loaded.sha256.hex, as := seenAs cm c.inServer, keys}
  let known ← r.indexed.get
  return c.modules.map fun cm => (find known cm).getD (named cm)

/-- Lake's answerer for `c`, whose `Closure.outside?` this is. -/
def Records.answerer (r : Records) (c : Closure) (githash : String) (outside? : Option Digest) : IO Answerer := do
  r.index
  let whole ← r.memo.contribs.get
  let records ← c.modules.mapM fun cm => match whole.find? cm.loaded.sha256.hex with
    | some contrib => pure contrib
    | none => throw <| IO.userError s!"the record of {cm.name} was not read"
  let keys ← r.keysOf c records
  return {
    closure := c, records, githash, memo := r.memo, answers := ← IO.mkRef {}, outside?, named := ← IO.mkRef (some keys)
    entries := Thunk.mk fun _ => c.entries }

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
def Records.addToolchain (r : Records) (c : Closure) : IO Unit := do
  discard <| r.answerer c "" none
  r.lock.atomically (m := BaseIO) do
    for cm in c.modules do
      if cm.origin == .toolchain then r.toolchain.modify (·.insert cm.loaded.sha256.hex)
    r.lookAtNames <| (← r.held.get).toArray.map fun (_, h) => h.contrib

/-- Module `m` has the record `loaded?` from now on, or none. -/
def Records.put (r : Records) (m : Name) (new? : Option Held) : BaseIO Unit := r.lock.atomically (m := BaseIO) do
  let old? := (← r.held.get)[m]?
  if old?.map (·.hex) == new?.map (·.hex) then return
  match new? with
  | none => r.held.modify (·.erase m); r.starts.modify (·.erase m)
  | some new =>
    r.held.modify (·.insert m new)
    r.starts.modify fun s => if new.contrib.inits.isEmpty then s.erase m else s.insert m
  r.waiting.modify (·.push (m, old?, new?))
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

/-- What the import of `r`'s declaration compares, as one digest. -/
def mergeDigest (r : ConstRow) : Digest := (Merge.encode Enc.name {} r.merge?).finish

/-- The declarers of `n` for the kernel in the project, each with what an import compares of it. -/
def Records.merges (r : Records) (n : Name) : BaseIO (Array (Name × String × Digest × UInt8) × Array Name) := do
  let held ← r.held.get
  let mut rows := #[]
  let mut heads := #[]
  for c in (← r.project (declarerQuestion n).itemKey).filter isKernel do
    let some h := held[c.module]? | continue
    for row in h.contrib.consts do
      if row.name == n && slot row.view == c.view then
        rows := rows.push (c.module, c.view, mergeDigest row, c.kinds)
        if let some (p, _) := row.merge?.bind (·.head?) then heads := heads.push p
  return (rows, heads)

/-- What the whole project gives under `q`: `Digest.absent` where nothing does. The kinds that Lake answers from the
closure alone have one answer always, since the standpoint holds all of theirs. -/
def Records.free (r : Records) (githash : String) (q : Question) : BaseIO Digest := do
  r.index
  let held ← r.held.get
  match q.kind, reads q with
  | .toolchainInfo, _ => return Lean.ModuleUsage.Answer.toolchainInfo githash
  | .inits, _ =>
    let mut rows := #[]
    for m in ← r.starts.get do
      let some h := held[m]? | continue
      let mut i := 0
      for (v, n, f, dn, df, isMeta) in h.contrib.inits do
        -- each by itself: one digest over several would hide a change of one behind another that has no digest
        let d := if dn == unvouchedDigest || df == unvouchedDigest then unvouchedDigest else (({} : Enc).digest dn |>.digest df).finish
        rows := rows.push (m, s!"{slot v} {i} {n} {f}", d, if isMeta then 1 else 0)
        i := i + 1
        -- which module lists the name first decides whether it runs
        rows := rows ++ rowsOf (← r.project ({kind := .resolve, names := #[n]} : Question).itemKey)
    return if rows.isEmpty then .absent else ofRows "inits" rows
  | .importConflicts, _ =>
    let twice ← r.twice.get
    -- the toolchain alone can declare one of these twice
    let all ← r.memo.duplicated.get
    if all.isEmpty then return .absent
    let mut rows : Array (Name × String × Digest × UInt8) := #[]
    for n in twice do
      let (own, heads) ← r.merges n
      rows := rows.push (n, "", ofRows "declares" own, 0)
      for p in heads do rows := rows.push (n, s!"of {p}", ofRows "declares" (← r.merges p).1, 0)
    -- Lean compares two modules only if no import loaded both, and it looks at that for a name with all that are below it
    for (m, h) in held do
      for row in h.contrib.consts do
        unless row.kinds &&& 1 != 0 do continue
        let mut above := row.name.getPrefix
        while !above.isAnonymous do
          if all.contains above then rows := rows.push (above, s!"below, in {m} {slot row.view}", .absent, 0)
          above := above.getPrefix
    let mut seen : Std.HashSet (Name × String) := {}
    let mut each : Array (Name × String × Digest × UInt8) := #[]
    for row in rows do
      unless seen.contains (row.1, row.2.1) do
        seen := seen.insert (row.1, row.2.1)
        each := each.push row
    return if each.isEmpty then .absent else ofRows "importConflicts" each
  | _, .items keys =>
    let mut rows := #[]
    let mut any := false
    -- which declarer counts, and whether two kinds of declarer make the name ambiguous, is read beside the item
    for key in (Reads.items keys).keys do
      let own ← r.project key.itemKey
      any := any || !own.isEmpty
      rows := rows.push (Name.mkSimple s!"{rows.size}", "", ofRows "items" (rowsOf own), 0)
    return if any then ofRows "items" rows else .absent
  | _, _ => return ofRows "in the standpoint" #[]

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

Two modules may declare one name only if they state the same, and Lean looks at that where both are loaded. It does not look
at two that one of the imports loaded both, since that one was looked at (`checkImportConflicts` in `Lean/Environment.lean`,
which this follows). So whether a compile fails can change when an import drops one of its own. -/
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
    if modules[i]?.any (!·.loaded.head.isModule) then plain := plain ||| bit
  -- each module comes after those that it imports
  for back in [0:modules.size] do
    let x := modules.size - 1 - back
    let some cm := modules[x]? | continue
    let (mine, mineAll) := (data[x]?.getD 0, all[x]?.getD 0)
    if mine == 0 then continue
    for i in cm.loaded.head.imports do
      let gives := if i.isExported then mine else mine &&& mineAll
      if gives == 0 then continue
      let some d := position[i.module]? | continue
      data := data.modify d (· ||| gives)
      let givesAll := (gives &&& plain) ||| (if i.importAll then mineAll else 0)
      unless givesAll == 0 do all := all.modify d (· ||| givesAll)
  return modules.mapIdx fun i cm =>
    let mine := data[i]?.getD 0
    if cm.importAll then mine &&& all[i]?.getD 0 else mine

/-- What decides about a compile and Lake's answers leave out (`givesMore`): names from code. A compile may not declare one of
these names again, and finds the module of each by hand. Of a module of which only the code is loaded, it also has the imports.
Lake's record of the code lists neither, so Lake answers that there is nothing. Here is each name that such a module declares,
compiled or not, but those that Lake answers for, with its digest. A module of which only the code is loaded has its header
under its own name. That is more than Lean knows. A compile that asks for none of these names does not depend on it. -/
structure Beyond where
  /-- Under each name the modules that give it, each with the view that its row is of. -/
  rows : Std.HashMap Name (Array (Name × String × Digest × UInt8)) := {}

def beyond (a : Answerer) : Beyond := Id.run do
  let mut rows := {}
  for (cm, r) in a.closure.modules.zip a.records do
    unless givesMore cm do continue
    let listed : Std.HashSet Name := if !cm.hasData then {} else
      r.consts.foldl (init := {}) fun s row => if row.view == .exported then s.insert row.name else s
    let add (rows : Std.HashMap Name (Array (Name × String × Digest × UInt8))) (n : Name) (view : String) (d : Digest) (kinds : UInt8) :=
      rows.alter n fun old => some ((old.getD #[]).push (cm.name, view, d, kinds))
    for row in r.consts do
      unless listed.contains row.name do rows := add rows row.name (slot row.view) row.exact row.kinds
    unless cm.hasData do
      for (v, d) in r.header do rows := add rows cm.name s!"header {slot v}" d 0
  return {rows}

/-- The names of `q` that come from code, each with the modules. -/
def Beyond.names (b : Beyond) (q : Question) : Array (Name × Array (Name × String × Digest × UInt8)) :=
  if b.rows.isEmpty || q.kind.ofClosure then #[]
  else if q.kind == .allConsts || q.kind == .allResolved then b.rows.toArray
  else q.names.filterMap fun n => (b.rows[n]?).map (n, ·)

/-- `d`, Lake's answer to `q`, with what `b` holds under `q` besides. It is `d` where that is nothing. -/
def Beyond.beside (b : Beyond) (q : Question) (d : Digest) : Digest :=
  let more := b.names q
  if d == unvouchedDigest || more.isEmpty then d
  -- one that holds a reference has no digest, and neither has the answer
  else if more.any fun (_, rows) => rows.any fun (_, _, d, _) => d == unvouchedDigest then unvouchedDigest
  else ofRows "beside" ((more.map fun (n, rows) => (n, "gives", ofRows "gives" rows, 0)).push (.anonymous, "answer", d, 0))

/-- What a module sees, as one digest: its closure in order, each module with all that decides how it is read and with which
imports loaded it, the record of each that `givesMore`, since `Records.free` says nothing of `Beyond`, and `outside?`. -/
def standpoint (s : Sight) : Digest :=
  let loaded := loadedByImports s
  (((({} : Enc).str "leanplug").str "sees").bool s.closure.inServer |>.opt s.outside? Enc.digest
    |>.varray (s.closure.modules.zip loaded) fun e (cm, loaded) =>
      e.digest (Lean.ModuleUsage.Answer.closureEntry cm.entry) |>.bool cm.loaded.head.isModule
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

/-- `computed` for the engine, with what `b` holds besides, and what people read of it: the modules that give it. Lake's own
text also says what kind of declaration that is, for which it reads all declarations of that module. A question whose name has two
kinds of declarer has no answer (`Answerer.ambiguousDeclarer?`), and neither has one whose item holds a reference. -/
def answerFor (a : Answerer) (b : Beyond) (q : Question) : BaseIO (Option Digest × String) := do
  let ans ← computed a q
  if let some why := ans.ambiguous? then return (none, why)
  let digest := b.beside q ans.digest
  if digest == unvouchedDigest then return (none, "an item under it holds a reference")
  let more := (b.names q).flatMap fun (n, rows) => rows.map fun (m, _) => s!", and {n} from the code of {m}"
  return (some digest, ans.provider?.elim ans.text toString ++ (more.toList.eraseDups.take 3).foldl (· ++ ·) "")

end LeanPlug
