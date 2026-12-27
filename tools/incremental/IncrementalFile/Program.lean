module

public import IncrementalFile.Check

/-!
What the program does with its arguments. No proof covers this file: it reads the bytes, hands them to `check`, and
writes the lines.

`incremental check FILE` writes one line for each unit, in the order of the file:

    NAME reuse RECORD
    NAME run no-record
    NAME run incomplete
    NAME run changed KIND BODY THEN TODAY

RECORD counts the records of the unit from 0. THEN and TODAY are `unknown`, `absent` or a text. The exit status is 0 where
each unit has its line, 3 where the file is refused (every unit runs), and 2 for arguments that it does not know, a file
that it cannot read or output that it cannot write.
-/

public section
namespace Incremental.File

def hexDigit (n : UInt8) : Char := Char.ofUInt8 (if n < 10 then 48 + n else 87 + n)

def hex (b : ByteArray) : String :=
  b.data.foldl (init := "x:") fun (s : String) (c : UInt8) => (s.push (hexDigit (c >>> 4))).push (hexDigit (c &&& 15))

def isPlain (c : UInt8) : Bool := 32 < c && c < 127

/-- The bytes as they are where all are printable ASCII and none is a space, else `x:` and their hex. No two values give
one text. -/
def text (b : ByteArray) : String :=
  let plain := b.data.foldl (init := "") fun (s : String) (c : UInt8) => s.push (Char.ofUInt8 c)
  if b.size > 0 && b.data.all isPlain && !plain.startsWith "x:" then plain else hex b

/-- An answer that would read as one of the two words is written in hex. -/
def answerText : Option Answer → String
  | none => "unknown"
  | some .absent => "absent"
  | some (.is b) => if text b = "unknown" || text b = "absent" then hex b else text b

def line (said : Said) : String :=
  text said.name ++ match said.verdict with
    | .reuse i => s!" reuse {i}"
    | .run none => " run no-record"
    | .run (some (.excluded ())) => " run incomplete"
    | .run (some (.changed fact)) =>
      s!" run changed {text fact.key.kind} {text fact.key.body} {answerText fact.answer} {answerText said.today}"

def usage : String := "usage: incremental check FILE"

def run : List String → IO UInt32
  | ["check", path] => do
    match check (← IO.FS.readBinFile path) with
    | none =>
      IO.eprintln "incremental: the file is refused, so every unit runs"
      return 3
    | some checked =>
      let out ← IO.getStdout
      for said in checked do out.putStrLn (line said)
      out.flush
      return 0
  | _ => do
    IO.eprintln usage
    return 2

def main (arguments : List String) : IO UInt32 := do
  try run arguments
  catch error =>
    IO.eprintln s!"incremental: {error}"
    return 2

end Incremental.File
