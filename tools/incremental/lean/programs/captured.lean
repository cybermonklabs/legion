import LeanPlug.Captured

/-!
# Captured builds as a plug-in

`captured TOOLCHAIN CACHE CONTRIBS TRACES MANIFEST UNITS`: the plug-in for one captured commit. Its units are the modules
that the file `UNITS` names, one a line, as far as `TRACES` has the trace of their compile. It answers from the commit's
contribution records, and to run a module is to give the trace that the capture has of its compile. So two runs of the
engine on two neighbouring commits, with one store, decide a real change as the engine decides it, with no compile.

- `CAPTURED_TIMES=FILE`: a run takes as long as the compile took. Each line of the file has a module, the seconds that its
  `lean` took and the seconds of CPU. The run uses that much CPU and then sleeps for the rest.
- `CAPTURED_EDITED=MODULE`: the source of this module is another one than when it was captured.
-/

open Lean Lean.ModuleUsage Lake.Usage System LeanPlug

/-- Uses `cpu` nanoseconds of this thread's time, and returns after `wall`. -/
def compileFor (wall cpu : Nat) : IO Unit := do
  let start ← IO.monoNanosNow
  let mut x : UInt64 := 1
  while (← IO.monoNanosNow) - start < cpu do
    for i in [0:20000] do x := x * 6364136223846793005 + i.toUInt64
  if x == 0 then IO.println ""
  IO.sleep ((wall - cpu) / 1000000).toUInt32

/-- The nanoseconds in a number of seconds such as `1.42`. -/
def nanosOf (s : String) : Nat :=
  let (whole, part) := ((s.splitOn ".")[0]!, ((s.splitOn ".")[1]?).getD "")
  whole.toNat?.getD 0 * 1000000000 + (part.toNat?.getD 0) * 10 ^ (9 - part.length)

def main (args : List String) : IO UInt32 := do
  let [toolchain, cache, contribs, traces, manifest, units] := args
    | IO.eprintln "usage: captured TOOLCHAIN CACHE CONTRIBS TRACES MANIFEST UNITS"; return 2
  let (tool, githash, finish) ← openTool toolchain cache
  let tree ← readManifest manifest
  let w ← World.load tool contribs tree
  finish
  let named := (← IO.FS.readFile units).splitOn "\n" |>.filter (!·.isEmpty) |>.map (·.toName)
  let file (m : Name) : FilePath := FilePath.mk traces / s!"{(tree.getD m {}).trace}.qtrace"
  let units ← named.toArray.filterM fun m => do return w.headers.contains m && (← (file m).pathExists)
  let known : Std.HashSet Name := units.foldl (·.insert ·) {}
  let recent : Recent Closure ← IO.mkRef #[]
  let answerers : Recent Answerer ← IO.mkRef #[]
  let closure (m : Name) : IO Closure := do recent.get m (← w.below m).deep (w.closure m)
  let answerer (m : Name) : IO Answerer := do answerers.get m (← w.below m).deep do
    let c ← closure m
    w.records.answerer c githash (c.outside? tool.exact?)
  let edited := (← IO.getEnv "CAPTURED_EDITED").map (·.toName)
  let mut times : Std.HashMap Name (Nat × Nat) := {}
  if let some times' ← IO.getEnv "CAPTURED_TIMES" then
    for line in (← IO.FS.readFile times').splitOn "\n" do
      if let [m, wall, cpu] := line.splitOn "\t" then times := times.insert m.toName (nanosOf wall, nanosOf cpu)
  let identity (m : Name) : IO String := do
    match ← decodeFileHead (file m) Trace.decodeHead? with
    | .ok h => return hexOfBytes h.identity ++ if edited == some m then " edited" else ""
    | .error e => throw <| IO.userError s!"the trace of {m}: {e}"
  serve {
    records := w.records, githash
    units := return units.map fun m => (m, ((w.headers[m]?).elim #[] (·.imports)).map (·.module) |>.filter known.contains)
    asks := fun m => return #[own "compile" m.toString]
    identity := fun m => some <$> identity m
    below := fun m => return .ok (← w.below m)
    sources := fun _ => return #[]
    sees := fun m => do let c ← closure m; return .ok {imports := w.imports m, closure := c, outside? := c.outside? tool.exact?}
    answerer := fun m => return .ok (← answerer m, w.imports m)
    run := fun m => do
      if let some (wall, cpu) := times[m]? then compileFor wall cpu
      let t ← ofExcept s!"the trace of {m}" (Trace.decode? (← IO.FS.readBinFile (file m)))
      -- as `Project.compile` does, for a module that is not strict, which the capture does not say
      let flags := (private% Lake.Build.Usage.Decide Lake.Usage.refusingFlags) false t
      let below ← w.below m
      let a ← ownAnswerer (← answerer m)
      let more ← beyond w.records {imports := w.imports m, closure := a.closure}
      return {
        identity := ← identity m
        questions := ← t.questions.mapM fun (q, saw) => return (q, ← more.beside a q saw), texts := #[("olean", (tree.getD m {}).olean)]
        below? := if flags.any (lostImports ·.1) then some below.deep else none
        missing := flags.filter (!lostImports ·.1) |>.map fun (f, why) => s!"{f.label}: {why}" } }
