import Lean.Util.ModuleUsage.Question

/-!
# A Lean question as text

The engine compares a question's two texts and gives them back; it never reads them. The first is the kind
(`QKind.label`). The second is the key, each part after a space: the names, `#` and a word in hex, `.` and the field, `@`
and the selector. Two questions never have the same texts (`ofText?` reads back what `text` wrote).
-/

open Lean Lean.ModuleUsage

namespace LeanPlug

/-- `s` without the characters that separate or mark parts. -/
def escape (s : String) : String :=
  s.foldl (init := "") fun out c => match c with
    | '\\' => out ++ "\\\\" | '.' => out ++ "\\d" | ' ' => out ++ "\\s" | '\n' => out ++ "\\n"
    | '#' => out ++ "\\h" | '@' => out ++ "\\a" | c => out.push c

def unescape? (s : String) : Option String :=
  let rec go : List Char → String → Option String
    | [], out => some out
    | '\\' :: c :: rest, out => match c with
      | '\\' => go rest (out.push '\\') | 'd' => go rest (out.push '.') | 's' => go rest (out.push ' ')
      | 'n' => go rest (out.push '\n') | 'h' => go rest (out.push '#') | 'a' => go rest (out.push '@') | _ => none
    | '\\' :: [], _ => none
    | c :: rest, out => go rest (out.push c)
  go s.toList ""

/-- A name: its components after a dot each but the first, a number as `\i` and its digits, no component as `\0`. -/
def nameText (n : Name) : String :=
  if n.isAnonymous then "\\0" else
    ".".intercalate <| n.components.map fun
      | .str _ s => if s.isEmpty then "\\e" else escape s
      | .num _ i => s!"\\i{i}"
      | .anonymous => ""

def nameOfText? (s : String) : Option Name :=
  if s == "\\0" then some .anonymous else
    (s.splitOn ".").foldlM (init := Name.anonymous) fun n c =>
      if c == "\\e" then some (.str n "")
      else if c.startsWith "\\i" then (Name.num n ·) <$> (c.drop 2).toString.toNat?
      else if c.isEmpty then none
      else (Name.str n ·) <$> unescape? c

def hexOfWord (w : UInt64) : String := String.ofList (Nat.toDigits 16 w.toNat)

def wordOfHex? (s : String) : Option UInt64 := do
  guard (!s.isEmpty && s.length ≤ 16)
  let n ← s.toList.foldlM (init := 0) fun n c =>
    if c.isDigit then some (16 * n + (c.toNat - '0'.toNat))
    else if 'a' ≤ c && c ≤ 'f' then some (16 * n + (c.toNat - 'a'.toNat + 10)) else none
  return n.toUInt64

/-- The key of `q`: the second of its texts. -/
def keyText (q : Question) : String :=
  " ".intercalate <| (q.names.map nameText ++ q.words.map (s!"#{hexOfWord ·}")).toList ++
    (if q.field == .none then [] else [s!".{q.field.label}"]) ++
    (if q.selector == .closure then [] else [s!"@{q.selector.label}"])

def kinds : Std.HashMap String QKind := QKind.all.foldl (init := {}) fun m k => m.insert k.label k

def selectors : List Selector := [.closure, .publicConst, .privateConst, .provider, .loaded, .ir]

/-- All that have a tag, so that a new one is read back too. -/
def fields : List Field := (List.range 256).filterMap fun t => Field.ofTag? t.toUInt8

/-- The question whose texts are `kind` and `key`, if there is one. -/
def ofText? (kind key : String) : Option Question := do
  let mut q : Question := {kind := ← kinds[kind]?}
  for part in if key.isEmpty then [] else key.splitOn " " do
    if part.startsWith "#" then q := {q with words := q.words.push (← wordOfHex? (part.drop 1).toString)}
    else if part.startsWith "@" then
      q := {q with selector := ← selectors.find? (·.label == (part.drop 1).toString)}
    else if part.startsWith "." then q := {q with field := ← fields.find? (·.label == (part.drop 1).toString)}
    else q := {q with names := q.names.push (← nameOfText? part)}
  guard q.malformed?.isNone
  return q

end LeanPlug
