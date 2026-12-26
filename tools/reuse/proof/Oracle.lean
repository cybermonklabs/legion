import Core
/-!
A runnable form of the proved rule. It reads generated cases on stdin and answers each with
`Incr.decide`, the very definition the theorems of `Core` speak about, so a difference test
compares the shipped decision code against the proof rather than against a second reading of it.

It instantiates `Incr.decide` at `Q = A = R = String`. `String` has `LawfulBEq`, the instance that
`Incr.decide_sound` needs, so the answers this program gives are the ones the theorem is about.

Input is one case per line, its fields separated by a tab:
  `<case id>` tab `<world>` tab `<records>`
`<world>` is `q=a,q=a,...` and may be empty; a question the world does not name answers `absent`,
written as the literal token `absent`. `<records>` is records separated by `;` and may be empty; a
record is `<complete>:<result>:<reads>`, where `<complete>` is `1` or `0`, `<result>` is one token,
and `<reads>` has the shape of `<world>`. Question names, answers and results are tokens that hold
none of the separators: tab, `,`, `=`, `;`, `:`.

Output is one line per case: `<case id>` tab `reuse` tab `<result>`, or `<case id>` tab `run` tab.
A line that does not parse ends the program non-zero; no case it did not parse is ever answered.
-/

namespace Oracle

def parsePair (kv : String) : Option (String × String) :=
  match kv.splitOn "=" with
  | [k, v] => some (k, v)
  | _ => none

def parsePairs (s : String) : Option (List (String × String)) :=
  if s.isEmpty then some []
  else (s.splitOn ",").mapM parsePair

def worldOf (pairs : List (String × String)) : String → String :=
  fun q => (pairs.lookup q).getD "absent"

def parseRecord (s : String) : Option (Incr.Record String String String) :=
  match s.splitOn ":" with
  | [c, result, reads] => do
    let complete ← match c with
      | "1" => some true
      | "0" => some false
      | _ => none
    let rds ← parsePairs reads
    some { result := result, reads := rds, complete := complete }
  | _ => none

def parseRecords (s : String) : Option (List (Incr.Record String String String)) :=
  if s.isEmpty then some []
  else (s.splitOn ";").mapM parseRecord

def answer (line : String) : Option String :=
  match line.splitOn "\t" with
  | [id, world, records] => do
    let pairs ← parsePairs world
    let recs ← parseRecords records
    match Incr.decide (worldOf pairs) recs with
    | some r => some s!"{id}\treuse\t{r}"
    | none => some s!"{id}\trun\t"
  | _ => none

def run (input : String) : Except String String := do
  let lines := (input.splitOn "\n").filter (fun l => !l.isEmpty)
  let mut outs : Array String := #[]
  for line in lines do
    match answer line with
    | some o => outs := outs.push o
    | none => throw s!"cannot parse case: {line}"
  return String.intercalate "\n" outs.toList

end Oracle

def main : IO Unit := do
  let stdin ← IO.getStdin
  let input ← stdin.readToEnd
  match Oracle.run input with
  | .ok out => if !out.isEmpty then IO.println out
  | .error e => throw (IO.userError e)
