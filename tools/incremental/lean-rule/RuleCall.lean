import Incremental.Rule
import Std.Data.HashMap

/-! Trial: the proved rule (`Incremental.Rule`), compiled and called from another language. `Tool.check` and `Tool.decide`
are used as they are, so `ListSound` and `Sound` cover them; only the way in and out is new. -/

open Incremental

namespace RuleCall

inductive Answer where
  | absent
  | text (found : String)
  deriving DecidableEq

abbrev Note := String × Option Answer

structure Entry where
  excluded : Option String
  notes : Array Note

def tool : Tool Entry Note String Answer String where
  excluded := (·.excluded)
  count entry := entry.notes.size
  note entry i h := entry.notes[i]
  question := (·.1)
  answer := (·.2)

def say : Option (Verdict Note String) → String
  | none => "refused"
  | some (.reuse place) => "reuse " ++ toString place
  | some (.run none) => "run"
  | some (.run (some (.excluded reason))) => "excluded " ++ reason
  | some (.run (some (.changed (question, none)))) => "changed " ++ question ++ "\n?"
  | some (.run (some (.changed (question, some .absent)))) => "changed " ++ question ++ "\n-"
  | some (.run (some (.changed (question, some (.text found))))) => "changed " ++ question ++ "\n=" ++ found

@[export rule_check_lean] def check (found : List Note) (entries : List Entry) : String :=
  say (tool.check found entries)

/-- The same without the search for two answers to one question, which compares each pair of the list: `Sound` covers
`Tool.decide` for whatever `today` says. -/
@[export rule_decide_lean] def decide (found : List Note) (entries : List Entry) : String :=
  let today := Std.HashMap.ofList found
  say (some (tool.decide (fun question => (today[question]?).join) entries))

/-! Lake's shape: a record holds the keys that the compile read, 8 bytes each. A changed key is one that is not found the
same, every other one is. -/

@[inline] def keyAt (keys : ByteArray) (i : Nat) : UInt64 :=
  let b (k : Nat) : UInt64 := (keys.get! (8 * i + k)).toUInt64 <<< (8 * k).toUInt64
  b 0 ||| b 1 ||| b 2 ||| b 3 ||| b 4 ||| b 5 ||| b 6 ||| b 7

def keysTool : Tool ByteArray UInt64 UInt64 Unit Unit where
  excluded _ := none
  count keys := keys.size / 8
  note keys i _ := keyAt keys i
  question := id
  answer _ := some ()

@[export rule_keys_lean] def keysHold (keys changed : ByteArray) : Bool :=
  let changed := (List.range (changed.size / 8)).map (keyAt changed)
  match keysTool.decide (fun key => if changed.contains key then none else some ()) [keys] with
  | .reuse _ => true
  | .run _ => false

end RuleCall
