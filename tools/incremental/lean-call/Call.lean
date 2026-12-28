/-! Trial: what it costs Lean to have 10,000 modules decided: by the rule in Lean, by a call to a library in Rust, by a
program beside it, and by a program for each module. -/

@[extern "shim_new"] opaque Records.new : IO USize
@[extern "shim_keep"] opaque Records.keep (r : USize) (name : @& String) (then_ : @& ByteArray) : IO Unit
@[extern "shim_holds"] opaque Records.holds (r : USize) (name : @& String) (now : @& ByteArray) : Bool
@[extern "shim_same"] opaque same (then_ now : UInt64) : Bool

def put (b : ByteArray) (x : UInt64) : ByteArray := Id.run do
  let mut b := b
  for i in [0:8] do b := b.push (x >>> (8 * i.toUInt64)).toUInt8
  return b

/-- The rule in Lean: each of today's answers is the one that the compile found. -/
@[specialize] partial def holdsFrom (then_ now : Array UInt64) (i : Nat) : Bool :=
  if h : i < then_.size ∧ i < now.size then
    if then_[i]'h.1 == now[i]'h.2 then holdsFrom then_ now (i + 1) else false
  else then_.size == now.size

partial def eachFrom (then_ now : Array UInt64) (i : Nat) : Bool :=
  if h : i < then_.size ∧ i < now.size then
    if same (then_[i]'h.1) (now[i]'h.2) then eachFrom then_ now (i + 1) else false
  else then_.size == now.size

def line (kind list name : String) (answers : Array UInt64) : String :=
  "{\"" ++ kind ++ "\":{\"module\":\"" ++ name ++ "\",\"" ++ list ++ "\":[" ++
    ",".intercalate (answers.toList.map toString) ++ "]}}\n"

def timed (what : String) (count : Nat) (work : IO Nat) : IO Unit := do
  let began ← IO.monoNanosNow
  let held ← work
  let took := (← IO.monoNanosNow) - began
  IO.println s!"{what}\t{took}\t{held}\t{count}"
  (← IO.getStdout).flush

abbrev Modules := Array (String × Array UInt64 × Array UInt64 × ByteArray × ByteArray)

/-! Each is an action, so that the work is done when it is timed and not before. -/

@[noinline] def byRule (all : Modules) : IO Nat := do
  let mut n := 0
  for (_, a, b, _, _) in all do if holdsFrom a b 0 then n := n + 1
  return n

@[noinline] def byCall (r : USize) (all : Modules) : IO Nat := do
  let mut n := 0
  for (name, _, _, _, b) in all do if Records.holds r name b then n := n + 1
  return n

@[noinline] def byQuestion (all : Modules) : IO Nat := do
  let mut n := 0
  for (_, a, b, _, _) in all do if eachFrom a b 0 then n := n + 1
  return n

@[noinline] def intoBytes (all : Modules) : IO Nat := do
  let mut n := 0
  for (_, _, b, _, _) in all do n := n + (b.foldl put .empty).size
  return n

def main (args : List String) : IO Unit := do
  let [program, modules, questions, processes] := args | throw (IO.userError "program modules questions processes")
  let some modules := modules.toNat? | throw (IO.userError "modules")
  let some questions := questions.toNat? | throw (IO.userError "questions")
  let some processes := processes.toNat? | throw (IO.userError "processes")
  let mut all : Modules := #[]
  for m in [0:modules] do
    let digest (q : Nat) : UInt64 := (m * 1000003 + q).toUInt64 * 0x9E3779B97F4A7C15
    let mut before := #[]
    let mut now := #[]
    for q in [0:questions] do
      before := before.push (digest q)
      -- In each tenth module the last answer is another one now.
      now := now.push (if m % 10 == 0 && q + 1 == questions then 1 else digest q)
    all := all.push (s!"Some.Long.Name.Of.A.Module{m}", before, now, before.foldl put .empty, now.foldl put .empty)
  let r ← Records.new
  for (name, _, _, b, _) in all do Records.keep r name b
  timed "rule in Lean" modules (byRule all)
  timed "library, one call for each module" modules (byCall r all)
  timed "library, one call for each question" (modules * questions) (byQuestion all)
  timed "answers made into bytes for the library" modules (intoBytes all)
  let child ← IO.Process.spawn { cmd := program, stdin := .piped, stdout := .piped }
  for (name, a, _, _, _) in all do child.stdin.putStr (line "keep" "then" name a)
  child.stdin.flush
  timed "program beside it, one line each way for each module" modules do
    let mut n := 0
    for (name, _, b, _, _) in all do
      child.stdin.putStr (line "holds" "now" name b)
      child.stdin.flush
      if ((← child.stdout.getLine).splitOn "true").length == 2 then n := n + 1
    return n
  child.kill
  discard child.wait
  timed "a program for each module" processes do
    let mut n := 0
    for (name, a, b, _, _) in all[:processes] do
      let child ← IO.Process.spawn { cmd := program, stdin := .piped, stdout := .piped }
      let (stdin, child) ← child.takeStdin
      stdin.putStr (line "keep" "then" name a)
      stdin.putStr (line "holds" "now" name b)
      stdin.flush
      if ((← child.stdout.getLine).splitOn "true").length == 2 then n := n + 1
      child.kill
      discard child.wait
    return n
