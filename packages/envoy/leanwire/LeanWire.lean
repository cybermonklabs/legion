/-!
# The JSON the Go tests and the Lean copies speak

A JSON reader and writer over Lean's core library alone. `Lean.Data.Json` would do the same work,
but it lives in the `Lean` package, and a module that imports it makes the library's initializer
call `lean_initialize`, which links Lean's compiler (`libLean.a`, about 300 MB, and
`libleancpp.a`) into the Go test binary that links a copy. A module that imports `Init` alone
needs only `libInit.a` and `libleanrt.a`.

Only what Go's `encoding/json` writes for the copies' wire types is read: objects, arrays,
strings, integers, `true`, `false` and `null`. A number with a fraction or an exponent is refused,
since no wire field holds one. The writer escapes `"`, `\` and the control characters below
U+0020, which is all `encoding/json` needs to read a string back as it was.

This file is no part of what a copy proves: it is the boundary the comparison crosses, and the
comparison is its only check. Each project that links a copy builds it as a library of its own
(`srcDir` in the project's `lakefile.lean`), so no two projects share a build directory.
-/
namespace LeanWire

/-- A JSON value. An object keeps its keys in the order they were read. -/
inductive J where
  | null
  | bool (b : Bool)
  | num (n : Int)
  | str (s : String)
  | arr (xs : List J)
  | obj (kvs : List (String × J))
  deriving Inhabited

/-! ## Reading -/

def isWs (c : UInt8) : Bool := c == 32 || c == 9 || c == 10 || c == 13

def skipWs (b : ByteArray) (i : Nat) : Nat :=
  let rec go (i : Nat) (fuel : Nat) : Nat :=
    match fuel with
    | 0 => i
    | fuel + 1 => if h : i < b.size then (if isWs b[i] then go (i + 1) fuel else i) else i
  go i (b.size - i)

def hexVal (c : UInt8) : Option Nat :=
  if c ≥ 48 && c ≤ 57 then some (c.toNat - 48)
  else if c ≥ 97 && c ≤ 102 then some (c.toNat - 87)
  else if c ≥ 65 && c ≤ 70 then some (c.toNat - 55)
  else none

def hex4 (b : ByteArray) (i : Nat) : Option Nat := do
  if i + 4 > b.size then none
  let a ← hexVal b[i]!
  let c ← hexVal b[i+1]!
  let d ← hexVal b[i+2]!
  let e ← hexVal b[i+3]!
  return a * 4096 + c * 256 + d * 16 + e

def pushChar (acc : ByteArray) (cp : Nat) : ByteArray :=
  (String.utf8EncodeChar (Char.ofNat cp)).foldl (fun a x => a.push x) acc

/-- The string whose opening quote is just before `i`, and the index past its closing quote. A
`\u` escape of a lone surrogate reads as U+FFFD, as `encoding/json` reads it. -/
partial def readStr (b : ByteArray) (i : Nat) (acc : ByteArray) : Except String (String × Nat) :=
  if h : i < b.size then
    let c := b[i]
    if c == 34 then
      match String.fromUTF8? acc with
      | some s => .ok (s, i + 1)
      | none => .error "a string is not UTF-8"
    else if c == 92 then
      if h2 : i + 1 < b.size then
        let e := b[i+1]
        if e == 117 then
          match hex4 b (i + 2) with
          | none => .error "a \\u escape has no four hex digits"
          | some u =>
            if u ≥ 0xD800 && u < 0xDC00 && i + 12 ≤ b.size && b[i+6]! == 92 && b[i+7]! == 117 then
              match hex4 b (i + 8) with
              | some l =>
                if l ≥ 0xDC00 && l < 0xE000 then
                  readStr b (i + 12) (pushChar acc (0x10000 + (u - 0xD800) * 1024 + (l - 0xDC00)))
                else readStr b (i + 6) (pushChar acc 0xFFFD)
              | none => readStr b (i + 6) (pushChar acc 0xFFFD)
            else if u ≥ 0xD800 && u < 0xE000 then readStr b (i + 6) (pushChar acc 0xFFFD)
            else readStr b (i + 6) (pushChar acc u)
        else
          let out : Option UInt8 :=
            if e == 34 then some 34 else if e == 92 then some 92 else if e == 47 then some 47
            else if e == 98 then some 8 else if e == 102 then some 12 else if e == 110 then some 10
            else if e == 114 then some 13 else if e == 116 then some 9 else none
          match out with
          | some o => readStr b (i + 2) (acc.push o)
          | none => .error "a string holds an unknown escape"
      else .error "a string ends inside an escape"
    else readStr b (i + 1) (acc.push c)
  else .error "a string has no closing quote"

def readNum (b : ByteArray) (i : Nat) : Except String (J × Nat) :=
  let neg := i < b.size && b[i]! == 45
  let start := if neg then i + 1 else i
  let rec go (j : Nat) (acc : Nat) (fuel : Nat) : Nat × Nat :=
    match fuel with
    | 0 => (j, acc)
    | fuel + 1 =>
      if h : j < b.size then
        let c := b[j]
        if c ≥ 48 && c ≤ 57 then go (j + 1) (acc * 10 + (c.toNat - 48)) fuel else (j, acc)
      else (j, acc)
  let (j, v) := go start 0 (b.size - start)
  if j == start then .error "a value is no JSON value"
  else if j < b.size && (b[j]! == 46 || b[j]! == 101 || b[j]! == 69) then
    .error "a number has a fraction or an exponent, which no wire field holds"
  else .ok (.num (if neg then -(v : Int) else (v : Int)), j)

def lit (b : ByteArray) (i : Nat) (word : String) (v : J) : Except String (J × Nat) :=
  let w := word.toUTF8
  if i + w.size ≤ b.size && (List.range w.size).all (fun k => b[i+k]! == w[k]!) then .ok (v, i + w.size)
  else .error s!"expected {word}"

mutual
partial def readValue (b : ByteArray) (i : Nat) : Except String (J × Nat) := do
  let i := skipWs b i
  if h : i < b.size then
    let c := b[i]
    if c == 123 then readObj b (skipWs b (i + 1)) #[]
    else if c == 91 then readArr b (skipWs b (i + 1)) #[]
    else if c == 34 then
      let (s, j) ← readStr b (i + 1) ByteArray.empty
      return (.str s, j)
    else if c == 116 then lit b i "true" (.bool true)
    else if c == 102 then lit b i "false" (.bool false)
    else if c == 110 then lit b i "null" .null
    else readNum b i
  else .error "the input ends where a value was expected"

partial def readArr (b : ByteArray) (i : Nat) (acc : Array J) : Except String (J × Nat) := do
  if i < b.size && b[i]! == 93 then return (.arr acc.toList, i + 1)
  let (v, j) ← readValue b i
  let j := skipWs b j
  if j < b.size && b[j]! == 44 then readArr b (skipWs b (j + 1)) (acc.push v)
  else if j < b.size && b[j]! == 93 then return (.arr (acc.push v).toList, j + 1)
  else .error "an array is not closed"

partial def readObj (b : ByteArray) (i : Nat) (acc : Array (String × J)) : Except String (J × Nat) := do
  if i < b.size && b[i]! == 125 then return (.obj acc.toList, i + 1)
  if !(i < b.size && b[i]! == 34) then .error "an object key is no string"
  let (k, j) ← readStr b (i + 1) ByteArray.empty
  let j := skipWs b j
  if !(j < b.size && b[j]! == 58) then .error "an object key has no colon after it"
  let (v, j) ← readValue b (j + 1)
  let j := skipWs b j
  if j < b.size && b[j]! == 44 then readObj b (skipWs b (j + 1)) (acc.push (k, v))
  else if j < b.size && b[j]! == 125 then return (.obj (acc.push (k, v)).toList, j + 1)
  else .error "an object is not closed"
end

/-- The one JSON value `s` holds, with nothing but white space after it. -/
def parse (s : String) : Except String J := do
  let b := s.toUTF8
  let (v, i) ← readValue b 0
  if skipWs b i != b.size then .error "the input holds more than one value" else return v

/-! ## Decoding a value into the copies' types

Each takes the value and the name of the field it came from, which a refusal names. -/

/-- The value of key `k`, and `null` for an object that holds no such key, which is how
`encoding/json` writes a field `omitempty` leaves out. -/
def J.get (j : J) (k : String) : J :=
  match j with
  | .obj kvs => (kvs.lookup k).getD .null
  | _ => .null

def J.str? (j : J) (at_ : String) : Except String String :=
  match j with
  | .str s => .ok s
  | _ => .error s!"{at_}: expected a string"

/-- A string field `encoding/json` writes `omitempty`: absent, or `null`, is the empty string. -/
def J.strOr (j : J) (at_ : String) : Except String String :=
  match j with
  | .null => .ok ""
  | .str s => .ok s
  | _ => .error s!"{at_}: expected a string"

def J.bool? (j : J) (at_ : String) : Except String Bool :=
  match j with
  | .bool b => .ok b
  | _ => .error s!"{at_}: expected true or false"

def J.int? (j : J) (at_ : String) : Except String Int :=
  match j with
  | .num n => .ok n
  | _ => .error s!"{at_}: expected an integer"

def J.nat? (j : J) (at_ : String) : Except String Nat :=
  match j with
  | .num (.ofNat n) => .ok n
  | _ => .error s!"{at_}: expected a natural number"

/-- A Go slice: `null` is a nil slice, `none`, and an array is the slice, so a nil slice and an
empty one stay apart. -/
def J.slice? {α : Type} (j : J) (at_ : String) (f : J → String → Except String α) :
    Except String (Option (List α)) :=
  match j with
  | .null => .ok none
  | .arr xs => some <$> (xs.zip (List.range xs.length)).mapM fun (x, i) => f x s!"{at_}[{i}]"
  | _ => .error s!"{at_}: expected an array or null"

/-- A Go slice whose nil and empty forms no function tells apart: `null` reads as the empty
list. -/
def J.list? {α : Type} (j : J) (at_ : String) (f : J → String → Except String α) :
    Except String (List α) :=
  (·.getD []) <$> j.slice? at_ f

/-- A Go map: an object, or `null` for a nil map, which reads as no entry. Its keys are unique,
since `encoding/json` writes each key of a map once. -/
def J.map? {α : Type} (j : J) (at_ : String) (f : J → String → Except String α) :
    Except String (List (String × α)) :=
  match j with
  | .null => .ok []
  | .obj kvs => kvs.mapM fun (k, v) => (k, ·) <$> f v s!"{at_}[{k}]"
  | _ => .error s!"{at_}: expected an object or null"

/-! ## Writing -/

def hexDigit (n : Nat) : Char := "0123456789abcdef".toList[n % 16]!

def escapeInto (out : String) (s : String) : String :=
  let out := s.foldl (fun out c =>
    if c == '"' then out ++ "\\\""
    else if c == '\\' then out ++ "\\\\"
    else if c.toNat < 32 then (out ++ "\\u00").push (hexDigit (c.toNat / 16)) |>.push (hexDigit c.toNat)
    else out.push c) (out.push '"')
  out.push '"'

partial def J.render (out : String) : J → String
  | .null => out ++ "null"
  | .bool true => out ++ "true"
  | .bool false => out ++ "false"
  | .num n => out ++ toString n
  | .str s => escapeInto out s
  | .arr xs =>
    let (out, _) := xs.foldl (fun (acc : String × Bool) x =>
      let out := if acc.2 then acc.1.push ',' else acc.1
      (J.render out x, true)) (out.push '[', false)
    out.push ']'
  | .obj kvs =>
    let (out, _) := kvs.foldl (fun (acc : String × Bool) kv =>
      let out := if acc.2 then acc.1.push ',' else acc.1
      (J.render ((escapeInto out kv.1).push ':') kv.2, true)) (out.push '{', false)
    out.push '}'

def J.compress (j : J) : String := J.render "" j

/-! ## Encoding the copies' types -/

def J.ofStrings (xs : List String) : J := .arr (xs.map .str)

/-- A Go slice as `encoding/json` writes it: `null` for a nil slice. -/
def J.ofSlice {α : Type} (f : α → J) : Option (List α) → J
  | none => .null
  | some xs => .arr (xs.map f)

def J.ofOption {α : Type} (f : α → J) : Option α → J
  | none => .null
  | some x => f x

/-- An object whose fields `encoding/json` writes `omitempty` are left out when empty: each
entry is the key, its value, and whether it is written. -/
def J.object (fields : List (String × J × Bool)) : J :=
  .obj (fields.filterMap fun (k, v, written) => if written then some (k, v) else none)

/-! ## The call protocol

A line is `{"calls":[call, ...]}`, each call an object naming its function in `fn`; the answer
is `{"answers":[answer, ...]}`, one for each call in order, or `{"error":"..."}` when the line
does not parse. A copy's `dispatch` answers one call. Both the program a project builds and the
library the Go test links answer a line through `serve`, so the two read the same protocol. -/

def serve (dispatch : J → Except String J) (line : String) : String :=
  let answer : Except String J := do
    let j ← parse line
    match j.get "calls" with
    | .arr calls => return .obj [("answers", .arr (← calls.mapM dispatch))]
    | _ => throw "a line is an object whose \"calls\" is an array"
  match answer with
  | .ok j => j.compress
  | .error e => (J.obj [("error", .str e)]).compress

end LeanWire
