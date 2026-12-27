import LeanPlug

/-! `race TOOLCHAIN ROUNDS`: many threads ask the index while others fill it. Each answer is held against the one that Lake
gives from an index of its own, made by one thread. Two faults are planted besides, to show that this can fail. -/

open Lean Lean.ModuleUsage Lake Lake.Usage System LeanPlug

abbrev Row := Name × LoadedContrib

def digestOf (s : String) : Digest := (({} : Enc).str s).finish

def next (n : Nat) : Nat := (n * 1103515245 + 12345) % 2147483648

def loadedOf (c : Contrib) (path : FilePath) : LoadedContrib :=
  let c := c.withViews (c.moduleDigest.map (·.1))
  {contrib := c, sha256 := sha256Bytes c.encode, path}

/-- The same module with another digest for each constant. -/
def other (row : Row) : Row :=
  let c := row.2.contrib
  (row.1, loadedOf {c with consts := c.consts.map fun r => {r with exact := digestOf s!"other {r.name}"}} row.2.path)

/-- Another module that declares the same. -/
def twin (row : Row) : Row :=
  let m := `Twin ++ row.1
  (m, loadedOf {row.2.contrib with module := m} row.2.path)

def closureOf (rows : Array Row) (seed : Nat) : Closure := Id.run do
  let mut n := seed
  let mut modules := #[]
  let mut position : Std.HashMap Name Nat := {}
  for (m, loaded) in rows do
    n := next n
    let r := n / 1024
    if r % 5 == 0 then continue
    position := position.insert m modules.size
    let cm : ClosureModule := {
      name := m, importAll := (r / 7) % 2 == 0, isExported := (r / 3) % 3 != 0, isMeta := (r / 11) % 2 == 0, irPhases := .all
      hasData := true, hasIR := loaded.contrib.isModule, arts := .ofArrays #[], origin := .workspace, loaded }
    modules := modules.push cm
  return {root := `x, modules, position, inServer := false}

def answersOf (a : Answerer) (qs : Array Question) : BaseIO (Array Digest) :=
  qs.mapM fun q => return (← computed a q).digest

def wrong (a b : Array Digest) : Nat := (a.zip b).foldl (init := if a.size == b.size then 0 else 1) fun n (x, y) => if x == y then n else n + 1

/-- `Records.answerer` with the fault that a module counts as indexed before it is. -/
def earlyAnswerer (r : Records) (c : Closure) : BaseIO Answerer := do
  r.index
  let named (cm : ClosureModule) : ModuleKeys := (private% Lake.Build.Usage.Answer Lake.Usage.ModuleKeys.of) cm c.inServer
  let known ← r.indexed.get
  let isKnown (cm : ClosureModule) : Bool := (known[cm.name]?).any fun all =>
    all.any fun one => one.as == seenAs cm c.inServer && one.contrib == cm.loaded.sha256.hex
  let new := c.modules.filter fun cm => !isKnown cm
  let keys := new.map named
  r.indexed.modify fun all => (new.zip keys).foldl (init := all) fun all (cm, keys) =>
    all.alter cm.name fun old => some <| (old.getD #[]).push {contrib := cm.loaded.sha256.hex, as := seenAs cm c.inServer, keys}
  (private% Lake.Build.Usage.Answer Lake.Usage.Memo.indexClosure) r.memo {c with modules := new} keys
  return {closure := c, githash := "", memo := r.memo, answers := ← IO.mkRef {}, outside? := none, keys := c.modules.map named}

/-- `Records.index` with the fault that nothing waits any more before all of it is there. -/
def earlyIndex (r : Records) : BaseIO Unit := do
  if (← r.waiting.get).isEmpty then return
  r.lock.atomically (m := BaseIO) do
    let waiting ← r.waiting.get
    r.waiting.set #[]
    let new := waiting.filterMap fun (m, _, new?) => new?.map (m, ·)
    r.memo.addViews new slot
    r.forgetSingle (new.map (·.2.contrib))
    r.lookAtNames <| waiting.flatMap fun (_, old?, new?) => old?.toArray ++ new?.toArray |>.map (·.contrib)

/-- How many contributors an index holds twice. -/
def twice (r : Records) : BaseIO Nat := do
  return (← r.memo.index.get).foldl (init := 0) fun n _ cs =>
    let seen := cs.foldl (init := ({} : Std.HashSet String)) fun s c => s.insert s!"{c.module} {c.contrib} {c.view}"
    n + (cs.size - seen.size)

def side (n : Nat) (act : Nat → IO α) : IO (Array α) := do
  let tasks ← (Array.range n).mapM fun i => IO.asTask (prio := .dedicated) (act i)
  tasks.mapM fun t => do IO.ofExcept (← IO.wait t)

def newRecords : BaseIO Records := do Records.new (← Memo.new) (← IO.mkRef {})

def main (args : List String) : IO UInt32 := do
  let [toolchain, rounds] := args | IO.eprintln "usage: race TOOLCHAIN ROUNDS"; return 2
  let lib := FilePath.mk toolchain / "lib" / "lean"
  let mut rows : Array Row := #[]
  let files := (← (lib / "Init").walkDir).filter (·.extension == some "qcontrib") |>.qsort (·.toString < ·.toString)
  for file in files do
    if rows.size ≥ 90 then break
    let bytes ← IO.FS.readBinFile file
    if bytes.size > 40000 then continue
    let c ← ofExcept file.toString (Contrib.decode? bytes)
    rows := rows.push (c.module, {contrib := c, sha256 := sha256Bytes bytes, path := file})
  rows := rows ++ rows.map twin
  let others := rows.map other
  let names := rows.flatMap fun (_, l) => (l.contrib.consts.filter (·.kinds &&& 1 != 0)).extract 0 4 |>.map (·.name)
  let qs : Array Question := names.flatMap (fun n =>
    #[{kind := .const, names := #[n], selector := .loaded, field := .exact}, {kind := .resolve, names := #[n], selector := .loaded}]) |>.push {kind := .closureLoads}
  let closures := (Array.range 12).map fun i => closureOf (if i % 2 == 0 then rows else others) (i * 7919 + 17)
  let mut want := #[]
  for c in closures do
    let a ← Answerer.ofClosure c "" (← Memo.new) fun _ => none
    want := want.push (← answersOf a qs)
  let rowsOf (loads : Array Digest) : Nat := loads.foldl (init := 0) fun n d => if d == .absent then n else n + 1
  IO.println s!"{rows.size} records, {qs.size} questions, {closures.size} closures of {closures.map (·.modules.size)} modules, answers that are there: {want.map rowsOf}"
  -- what the project gives for all, from one thread
  let one ← newRecords
  for (m, l) in rows do one.put m (some l)
  one.index
  let free ← qs.mapM (one.free "" ·)
  let mut found := #[]
  for (fault, answerer, index) in [("none", fun r c => Records.answerer r c "" none, Records.index),
      ("a module counts as indexed too early", earlyAnswerer, Records.index),
      ("nothing waits too early", fun r c => Records.answerer r c "" none, earlyIndex)] do
    let mut bad := 0
    let mut badFree := 0
    let mut double := 0
    for _ in [0:rounds.toNat!] do
      let r ← newRecords
      -- twelve threads ask, and one more puts records there, takes them away and brings other ones
      let results ← side (closures.size + 1) fun i => do
        if h : i < closures.size then
          let a ← answerer r closures[i]
          let own ← ownAnswerer a
          return wrong (want[i]!) (← answersOf own qs)
        else
          for (m, l) in others do r.put m (some l)
          index r
          for (m, _) in others do r.put m none
          for (m, l) in rows do r.put m (some l)
          return 0
      bad := bad + results.foldl (· + ·) 0
      -- all is there now and much waits: twelve threads ask at once for all
      let answers ← side 12 fun _ => do
        index r
        let own ← r.own
        qs.mapM (own.free "" ·)
      badFree := badFree + answers.foldl (init := 0) fun n a => n + wrong free a
      double := double + (← twice r)
    IO.println s!"fault: {fault}: in {rounds} rounds {bad} answers for one and {badFree} for all are wrong, {double} contributors are there twice"
    found := found.push (bad + badFree, double)
  -- one record that waits twice, with another one of its module between and many others
  let r ← newRecords
  let some first := rows[0]? | return 2
  r.put first.1 (some first.2)
  r.put first.1 (some (other first).2)
  for (m, l) in rows.extract 1 rows.size do r.put m (some l)
  r.put first.1 (some first.2)
  r.index
  let again ← qs.mapM (r.free "" ·)
  IO.println s!"a record that waits twice: {← twice r} contributors are there twice, {wrong free again} answers for all differ"
  return if found[0]!.1 == 0 && found[1]!.1 != 0 && found[2]!.1 != 0 then 0 else 1
