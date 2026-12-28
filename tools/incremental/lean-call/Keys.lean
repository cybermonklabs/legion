/-! Trial: the same with what Lake's records hold by default: for each module the keys that its compile read, and for an
import that changed the keys whose items differ. `keyAt` and `hasKey` are Lake's own, word for word, from
`src/Lean/Util/ModuleUsage/Keys.lean` of the fork at `61f6933f45fb`. -/

@[extern "shim_reads"] opaque reads (keys : @& ByteArray) (changed : @& ByteArray) : Bool

def keyAt (keys : ByteArray) (i : Nat) : UInt64 :=
  let b (k : Nat) : UInt64 := (keys.get! (8 * i + k)).toUInt64 <<< (8 * k).toUInt64
  b 0 ||| b 1 ||| b 2 ||| b 3 ||| b 4 ||| b 5 ||| b 6 ||| b 7

def hasKey (keys : ByteArray) (h : UInt64) : Bool := Id.run do
  let mut lo := 0
  let mut hi := keys.size / 8
  for _ in [0:65] do
    if lo ≥ hi then return false
    let mid := (lo + hi) / 2
    let k := keyAt keys mid
    if k == h then return true
    if k < h then lo := mid + 1 else hi := mid
  return false

def put (b : ByteArray) (x : UInt64) : ByteArray := Id.run do
  let mut b := b
  for i in [0:8] do b := b.push (x >>> (8 * i.toUInt64)).toUInt8
  return b

def line (kind of name : String) (keys : ByteArray) : String :=
  "{\"" ++ kind ++ "\":{\"" ++ of ++ "\":\"" ++ name ++ "\",\"keys\":[" ++
    ",".intercalate ((List.range (keys.size / 8)).map fun i => toString (keyAt keys i)) ++ "]}}\n"

def timed (what : String) (count : Nat) (work : IO Nat) : IO Unit := do
  let began ← IO.monoNanosNow
  let held ← work
  let took := (← IO.monoNanosNow) - began
  IO.println s!"{what}\t{took}\t{held}\t{count}"
  (← IO.getStdout).flush

abbrev Modules := Array (String × ByteArray)

@[noinline] def byLake (all : Modules) (changed : ByteArray) : IO Nat := do
  let mut n := 0
  for (_, keys) in all do
    let mut read := false
    for i in [0:changed.size / 8] do
      if hasKey keys (keyAt changed i) then
        read := true
        break
    if !read then n := n + 1
  return n

@[noinline] def byCall (all : Modules) (changed : ByteArray) : IO Nat := do
  let mut n := 0
  for (_, keys) in all do if !reads keys changed then n := n + 1
  return n

/-- `modules` modules that import one changed module, with `read` keys each; `changed` keys differ in it. -/
def main (args : List String) : IO Unit := do
  let [program, modules, read, changed] := args | throw (IO.userError "program modules read changed")
  let some modules := modules.toNat? | throw (IO.userError "modules")
  let some read := read.toNat? | throw (IO.userError "read")
  let some changed := changed.toNat? | throw (IO.userError "changed")
  -- The keys of the compiles are multiples of 16, and those that differ are not, but for the last.
  let step : Nat := 2 ^ 63 / (read * 16) * 16
  let some gap := (if changed == 0 then none else some (2 ^ 63 / changed)) | throw (IO.userError "changed")
  let mut differ := ByteArray.empty
  for i in [0:changed] do
    differ := put differ (if i + 1 == changed then (2 ^ 63 + 8).toUInt64 else (gap * i / 16 * 16 + 1).toUInt64)
  -- 100 different key records: ten of them hold the last key that differs, so each tenth module compiles.
  let mut records := #[]
  for m in [0:100] do
    let mut keys := ByteArray.empty
    for i in [0:read] do
      keys := put keys (if i + 1 == read && m % 10 == 0 then (2 ^ 63 + 8).toUInt64 else (step * i + 16 * (m % 7)).toUInt64)
    records := records.push keys
  let mut all : Modules := #[]
  for m in [0:modules] do all := all.push (s!"Some.Long.Name.Of.A.Module{m}", records[m % 100]!)
  timed "Lake's own rule, in Lean" modules (byLake all differ)
  timed "library, one call for each module" modules (byCall all differ)
  let child ← IO.Process.spawn { cmd := program, stdin := .piped, stdout := .piped }
  child.stdin.putStr (line "changed" "import" "Changed" differ)
  -- The program holds the key records before it is timed. One of 100 names stands for each module.
  for (name, keys) in all[:100] do child.stdin.putStr (line "keys" "module" name keys)
  child.stdin.flush
  let ask (m : Nat) : IO Bool := do
    child.stdin.putStr ("{\"reads\":{\"module\":\"" ++ all[m % 100]!.1 ++ "\",\"import\":\"Changed\"}}\n")
    child.stdin.flush
    return ((← child.stdout.getLine).splitOn "true").length == 2
  discard <| ask 0
  timed "program beside it, one line each way for each module" modules do
    let mut n := 0
    for m in [0:modules] do if ← ask m then n := n + 1
    return n
  child.kill
  discard child.wait
