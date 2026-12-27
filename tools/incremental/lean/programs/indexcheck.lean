import LeanPlug.Captured

/-!
# Whether the index that is made side by side is the one that Lake makes

`indexcheck TOOLCHAIN CACHE CONTRIBS MANIFEST`: puts the records of a captured commit into Lake's index twice, as Lake
does it, one view after the other (`Memo.indexItems`), and side by side (`Memo.addViews`), each on top of the toolchain's.
It gives the time of both, and fails if a question, its contributors in their order, a count of declarers, a name that is
declared twice or a view that counts as indexed differs.
-/

open Lean Lean.ModuleUsage Lake.Usage System LeanPlug

/-- How many keys of these two maps differ. -/
def differ [BEq α] [Hashable α] [BEq β] (a b : PersistentHashMap α β) : Nat × Nat :=
  let missing := a.foldl (init := 0) fun n k v => if b.find? k == some v then n else n + 1
  (a.foldl (init := 0) fun n _ _ => n + 1, missing + b.foldl (init := 0) fun n k _ => if a.contains k then n else n + 1)

def keysOf [BEq α] [Hashable α] (s : PersistentHashSet α) : PersistentHashMap α Unit := s.fold (init := {}) fun m k => m.insert k ()

instance : BEq Contributor := ⟨fun a b => a.module == b.module && a.contrib == b.contrib && a.view == b.view &&
  a.digest == b.digest && a.kinds == b.kinds⟩

def main (args : List String) : IO UInt32 := do
  let [toolchain, cache, contribs, manifest] := args
    | IO.eprintln "usage: indexcheck TOOLCHAIN CACHE CONTRIBS MANIFEST"; return 2
  let load : IO (Tool × Array (Name × LoadedContrib)) := do
    let (tool, _, finish) ← openTool toolchain cache
    let w ← World.load tool contribs (← readManifest manifest)
    finish
    return (tool, (← w.records.held.get).toArray.map fun (m, h) => (m, h.loaded))
  let (one, records) ← load
  let (many, _) ← load
  let t0 ← IO.monoMsNow
  for (m, loaded) in records do
    let cm : ClosureModule := {
      name := m, importAll := false, isExported := false, isMeta := false, irPhases := .all, hasData := true
      hasIR := false, arts := .ofArrays #[], origin := .workspace, loaded }
    for (v, _) in loaded.contrib.moduleDigest do
      (private% Lake.Build.Usage.Answer Lake.Usage.Memo.indexItems) one.memo cm loaded.sha256.hex (slot v)
        (fun _ => loaded.contrib.items v false) true (some v)
  let t1 ← IO.monoMsNow
  many.memo.addViews records slot
  let t2 ← IO.monoMsNow
  let results := [
    ("questions", differ (← one.memo.index.get) (← many.memo.index.get)),
    ("counts of declarers", differ (← one.memo.declarers.get) (← many.memo.declarers.get)),
    ("names declared twice", differ (keysOf (← one.memo.duplicated.get)) (keysOf (← many.memo.duplicated.get))),
    ("views", differ (keysOf (← one.memo.indexed.get)) (keysOf (← many.memo.indexed.get)))]
  IO.println s!"{records.size} records: {t1 - t0} ms as Lake does it, {t2 - t1} ms side by side"
  for (what, n, other) in results do IO.println s!"{n} {what}, {other} of them differ"
  return if results.all fun (_, n, other) => n != 0 && other == 0 then 0 else 1
