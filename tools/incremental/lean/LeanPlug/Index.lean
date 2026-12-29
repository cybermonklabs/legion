import Lake.Build.Usage.Decide
import Lean.Elab.Term

/-!
# Records in Lake's index, put there side by side

Lake keeps one index over all records: what each of them gives under each question (`Lake.Usage.Memo.index`). It puts one
view of one record there at a time, under a lock (`Memo.indexItems`), which for a project of thousands of modules is most
of what a build waits for before its first answer. `Memo.addViews` leaves the same index, from many threads:
`programs/indexcheck.lean` compares the two.

A persistent map chooses the entry of its root by the last five bits of a key's hash. So it has 32 parts that share
nothing, and each part can grow in a thread of its own.
-/

open Lean Lean.ModuleUsage Lake.Usage

namespace LeanPlug

/-- A declaration that a module of Lake keeps to itself. -/
elab "private% " m:ident n:ident : term =>
  Elab.Term.mkConst (mkPrivateNameCore m.getId n.getId)

/-- How many parts a persistent map has that share nothing. -/
def parts : Nat := PersistentHashMap.branching.toNat

def partOf [Hashable α] (a : α) : Nat := (hash a).toNat % parts

/-- So few records are put into the index by one thread, as after each compile. -/
def few : Nat := 64

/-- `f` of each of these, at most `parts`, side by side.

Each gets a thread of its own, and none from Lean's pool. Who calls this may hold a lock, and all threads of the pool may
be waiting for that lock, so nobody would be left to do the work. -/
def mapSideBySide (as : Array α) (f : α → BaseIO β) : BaseIO (Array β) := do
  if as.size ≤ 1 then return ← as.mapM f
  (← as.mapM fun a => BaseIO.asTask (prio := .dedicated) (f a)).mapM IO.wait

/-- These in at most `parts` runs, and few of them in one. -/
def runsOf (as : Array α) : Array (Array α) :=
  let size := max few ((as.size + parts - 1) / parts)
  (Array.range ((as.size + size - 1) / size)).map fun i => as.extract (i * size) ((i + 1) * size)

/-- `m` after `add i` changed its part `i`, for all parts: side by side, or one after the other where `little` says that
there is little to do. `add i` may touch no key of another part. -/
def eachPart [BEq α] [Hashable α] (little : Bool) (m : PersistentHashMap α β)
    (add : Nat → PersistentHashMap α β → PersistentHashMap α β) : BaseIO (PersistentHashMap α β) := do
  if little then return (Array.range parts).foldl (fun m i => add i m) m
  let .entries entries := m.root | return (Array.range parts).foldl (fun m i => add i m) m
  let none := PersistentHashMap.mkEmptyEntriesArray
  let new ← mapSideBySide (Array.range parts) fun i => return add i {root := .entries (none.set! i entries[i]!)}
  return {root := .entries <| (Array.range parts).map fun i => match new[i]!.root with
    | .entries entries => entries[i]!
    | node@(.collision ..) => .ref node}

/-- What a run of records gives, by the part of the index in which it goes. -/
structure Run where
  items : Array (Std.HashMap Question (Array Contributor)) := Array.replicate parts {}
  names : Array (Std.HashMap Name Nat) := Array.replicate parts {}
  slots : Array String := #[]

/-- Puts each view of these records into the index, each under the name that `key` gives the view, with its names as
declarers, as `Lake.Usage.Memo.indexItems` does for one view of one module. -/
def _root_.Lake.Usage.Memo.addViews (memo : Memo) (records : Array (Name × LoadedContrib)) (key : View → String) : BaseIO Unit :=
  memo.indexLock.atomically (m := BaseIO) do
    let indexed ← memo.indexed.get
    let little := records.size ≤ few
    let runs ← mapSideBySide (runsOf records) fun records => do
      let mut run : Run := {}
      for (m, loaded) in records do
        let hex := loaded.sha256.hex
        for (v, _) in loaded.contrib.moduleDigest do
          let key := key v
          let slot := s!"{hex}:{key}"
          if indexed.contains slot || run.slots.contains slot then continue
          let kinds := loaded.contrib.consts.foldl (init := ({} : Std.HashMap Name UInt8)) fun s r =>
            if r.view == v then s.insert r.name r.kinds else s
          let mut {items, names, slots} := run
          for (q, d) in loaded.contrib.items v false do
            let kinds := if q.kind == .const || q.kind == .resolve then (q.names[0]? >>= kinds.get?).getD 0 else 0
            let c : Contributor := {module := m, contrib := hex, view := key, digest := d, kinds}
            items := items.modify (partOf q) (·.alter q fun old => some ((old.getD #[]).push c))
            if q.kind == .const && q.field == .exact then
              if let some n := q.names[0]? then
                names := names.modify (partOf n) (·.alter n fun old => some (old.getD 0 + 1))
          run := {items, names, slots := slots.push slot}
      return run
    let index ← eachPart little (← memo.index.get) fun i m =>
      let new := runs.foldl (init := ({} : Std.HashMap Question (Array Contributor))) fun new run =>
        run.items[i]!.fold (init := new) fun new q cs => new.alter q fun old => some (old.getD #[] ++ cs)
      new.fold (init := m) fun m q cs => m.insert q ((m.find? q).getD #[] ++ cs)
    memo.index.set index
    let count (i : Nat) : Std.HashMap Name Nat := runs.foldl (init := {}) fun new run =>
      run.names[i]!.fold (init := new) fun new n k => new.alter n fun old => some (old.getD 0 + k)
    let declarers ← eachPart little (← memo.declarers.get) fun i m =>
      (count i).fold (init := m) fun m n k => m.insert n ((m.find? n).getD 0 + k)
    memo.declarers.set declarers
    let declaredTwice (i : Nat) : Array Name := (count i).fold (init := #[]) fun twice n _ =>
      if (declarers.find? n).getD 0 ≥ 2 then twice.push n else twice
    let twice ← if little then pure ((Array.range parts).map declaredTwice) else
      mapSideBySide (Array.range parts) fun i => return declaredTwice i
    memo.duplicated.modify fun s => twice.foldl (init := s) fun s names => names.foldl (·.insert ·) s
    memo.indexed.modify fun s => runs.foldl (init := s) fun s run => run.slots.foldl (·.insert ·) s

end LeanPlug
