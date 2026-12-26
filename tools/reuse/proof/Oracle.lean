import Core
/-!
A runnable form of the proved rule. It reads generated cases on stdin and answers each with
`Incr.decide`, the very definition the theorems of `Core` speak about, so a difference test
compares the shipped decision code against the proof rather than against a second reading of it.

It instantiates `Incr.decide` at `Q = A = R = String`. `String` has `LawfulBEq`, the instance that
`Incr.decide_sound` needs, so the answers this program gives are the ones the theorem is about.

Input is one case per line, its fields separated by a tab:
  `<case id>` tab `<world>` tab `<records>`
`<world>` is `<question>=<answer>` pairs separated by `,` and may be empty; a question the world
does not name answers the word `absent`. `<question>` is a question's kind and name joined by
`_`. `<answer>` is the word `absent`, or `#` and the answer's hash, so no hash is read as the
absent answer. `<records>` is records separated by `;` and may be empty; a record is
`<complete>:<result>:<reads>`, where `<complete>` is `1` or `0`, `<result>` is a result's kind and
hash joined by `~`, and `<reads>` has the shape of `<world>`.

A kind, a name and a hash are written escaped: each character that separates one field from the
next — `%`, tab, newline, `,`, `=`, `;`, `:`, `~`, `_` — is written as `%` and a letter of its
own, and a byte that is no part of a UTF-8 character as `%b` and its two hexadecimal digits. This
program holds every field to that form and refuses a line that is not in it, so a
renderer and this parser that drift apart fail here instead of agreeing on a case neither of them
was given.

Output is one line per case: `<case id>` tab `reuse` tab `<result>`, or `<case id>` tab `run` tab.
A line that does not parse ends the program non-zero; no case it did not parse is ever answered.
-/

namespace Oracle

def escapes : List (Char × Char) :=
  [('p', '%'), ('t', '\t'), ('n', '\n'), ('c', ','), ('e', '='), ('s', ';'), ('o', ':'), ('r', '~'), ('u', '_')]

def unescaped (c : Char) : Option Char := escapes.lookup c

def separator (c : Char) : Bool := escapes.any (fun e => e.2 == c)

def digit (c : Char) : Option Nat := "0123456789abcdef".toList.idxOf? c

def unescapes : List Char → Option (List Char)
  | [] => some []
  | '%' :: 'b' :: high :: low :: rest => do
    let byte := (← digit high) * 16 + (← digit low)
    if byte < 128 then none
    else do
      let tail ← unescapes rest
      some (Char.ofNat byte :: tail)
  | '%' :: c :: rest => do
    let held ← unescaped c
    let tail ← unescapes rest
    some (held :: tail)
  | c :: rest =>
    if separator c then none
    else do
      let tail ← unescapes rest
      some (c :: tail)

def field (s : String) : Option String := (unescapes s.toList).map (fun _ => s)

def parseQuestion (s : String) : Option String :=
  match s.splitOn "_" with
  | [kind, name] => do
    let _ ← field kind
    let _ ← field name
    some s
  | _ => none

def parseAnswer (s : String) : Option String :=
  if s == "absent" then some s
  else match s.toList with
    | '#' :: rest => (unescapes rest).map (fun _ => s)
    | _ => none

def parsePair (kv : String) : Option (String × String) :=
  match kv.splitOn "=" with
  | [q, a] => do
    let question ← parseQuestion q
    let answer ← parseAnswer a
    some (question, answer)
  | _ => none

def parsePairs (s : String) : Option (List (String × String)) :=
  if s.isEmpty then some []
  else (s.splitOn ",").mapM parsePair

def worldOf (pairs : List (String × String)) : String → String :=
  fun q => (pairs.lookup q).getD "absent"

def parseResult (s : String) : Option String :=
  match s.splitOn "~" with
  | [kind, hash] => do
    let _ ← field kind
    let _ ← field hash
    some s
  | _ => none

def parseRecord (s : String) : Option (Incr.Record String String String) :=
  match s.splitOn ":" with
  | [c, result, reads] => do
    let complete ← match c with
      | "1" => some true
      | "0" => some false
      | _ => none
    let result ← parseResult result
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
