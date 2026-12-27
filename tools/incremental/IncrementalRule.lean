import IncrementalCheck.Cases

/-!
Gives the verdict of the proved rule for each line of standard input, which is a case as in `cases.json`: an object with
`found` and `entries`. So a program in any language can be compared with `Tool.check` on cases of its own.
-/

open Lean Incremental IncrementalCheck.Cases

namespace IncrementalRule

def writeAnswer : Option Answer → Json
  | none => .null
  | some .absent => .bool false
  | some (.text found) => .str found

def writeOutcome : Outcome → Json
  | none => .str "refused"
  | some (.reuse place) => Json.mkObj [("reuse", place)]
  | some (.run none) => Json.mkObj [("run", .null)]
  | some (.run (some (.excluded reason))) => Json.mkObj [("run", Json.mkObj [("excluded", reason)])]
  | some (.run (some (.changed note))) =>
    Json.mkObj [("run", Json.mkObj [("changed", .arr #[.str note.1, writeAnswer note.2])])]

def verdict (line : String) : Except String Json := do
  let json ← Json.parse line
  onlyKeys json ["found", "entries"]
  let found ← (← json.getObjValAs? (Array Json) "found").mapM readNote
  let entries ← (← json.getObjValAs? (Array Json) "entries").mapM readEntry
  return writeOutcome (tool.check found.toList entries.toList)

end IncrementalRule

def main : IO UInt32 := do
  let input ← IO.getStdin
  let output ← IO.getStdout
  repeat
    let line ← input.getLine
    if line.isEmpty then break
    match IncrementalRule.verdict line with
    | .ok json => output.putStrLn json.compress
    | .error message =>
      IO.eprintln message
      return 1
  return 0
