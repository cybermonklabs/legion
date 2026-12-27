module

public import Incremental.Rule

/-!
The file that a tool in any language gives to the program `incremental`: what it holds, how its bytes are written, what
the rule says of it, and what is proved of the program. A person reads this file after `Incremental.Rule`. The other files
hold the program and the proofs.

    file      = "deps" 1 list(question) list(numbers) list(unit) checksum
    question  = bytes(kind) bytes(body) list(answer) nat(today)
    today     = 0 (no answer that every unit finds) | 1 + the place of that answer in the list, from 0
    unit      = bytes(name) facts(own) list(record)
    record    = (0 | 1) bytes(result) facts(notes)          0: the notes are incomplete
    facts     = numbers(sets) numbers(facts)
    answer    = 0 (not known) | 1 (nothing there) | 2 bytes
    numbers   = list(nat)              increasing; each is written as its distance from the least that it could be
    list(x)   = nat(length) x*
    bytes     = nat(length) byte*
    nat       = unsigned LEB128, with no byte that it does not need
    checksum  = FNV-1a, 64 bits, of every byte before it; the least byte first

A fact is a question with one of its answers. Facts are numbered from 0 through the file, question by question. A set is a
list of facts that many units share, so that the program looks at them once; it holds no set. In a file that the program
takes, every number is less than the length of the file, so a reader may refuse a number of more than 64 bits.
-/

@[expose] public section
namespace Incremental.File

/-! ## What a file holds -/

/-- What was found: nothing is there, or these bytes. An `Option Answer` is `none` where it is not known. -/
inductive Answer where
  | absent
  | is (bytes : ByteArray)
  deriving DecidableEq, Inhabited

/-- What a question is known by. The program gives neither part a meaning. -/
structure Key where
  kind : ByteArray
  body : ByteArray
  deriving DecidableEq, Inhabited

/-- A question, each answer that a record has or a unit finds, and the place of the answer that every unit finds today,
if there is one. -/
structure Question where
  key : Key
  answers : List (Option Answer)
  today : Option Nat
  deriving Inhabited

/-- Facts by their numbers: all those of these sets, and these. -/
structure Facts where
  sets : Array Nat
  facts : Array Nat
  deriving Inhabited

/-- What one run of a unit left. -/
structure Record where
  complete : Bool
  result : ByteArray
  notes : Facts
  deriving Inhabited

/-- A piece of work: what it finds today beside what every unit finds, and its records, the newest first. -/
structure WorkUnit where
  name : ByteArray
  own : Facts
  records : List Record
  deriving Inhabited

structure Batch where
  questions : List Question
  sets : List (Array Nat)
  units : List WorkUnit
  deriving Inhabited

structure Fact where
  key : Key
  answer : Option Answer
  deriving DecidableEq, Inhabited

/-- Every fact, in the order of the numbers. -/
def Batch.facts (batch : Batch) : List Fact := batch.questions.flatMap fun q => q.answers.map (Fact.mk q.key)

/-- The facts that `named` stands for, written out. -/
def Batch.written (batch : Batch) (named : Facts) : List Fact :=
  let numbers := named.sets.toList.flatMap (fun set => (batch.sets[set]?.getD #[]).toList) ++ named.facts.toList
  numbers.filterMap (batch.facts[·]?)

/-! ## What the rule says of it -/

/-- What a unit finds today, as a list for the rule. -/
def Batch.found (batch : Batch) (unit : WorkUnit) : List (Key × Option Answer) :=
  batch.questions.filterMap (fun q => q.today.map fun place => (q.key, q.answers[place]?.join)) ++
    (batch.written unit.own).map fun fact => (fact.key, fact.answer)

/-- A record as the rule reads it: an entry whose notes are facts. -/
def Batch.tool (batch : Batch) : Tool Record Fact Key Answer Unit where
  excluded record := if record.complete then none else some ()
  count record := (batch.written record.notes).length
  note record i h := (batch.written record.notes)[i]
  question fact := fact.key
  answer fact := fact.answer

/-- What is said of a unit: its verdict, and where a note changed, what the unit finds today in its place. -/
structure Said where
  name : ByteArray
  verdict : Verdict Fact Unit
  today : Option Answer
  deriving Inhabited

/-- What the rule says of a unit; `none` where the unit finds two answers to one question. -/
def Batch.says (batch : Batch) (unit : WorkUnit) : Option Said :=
  (batch.tool.check (batch.found unit) unit.records).map fun verdict => {
    name := unit.name
    verdict
    today := match verdict with
      | .run (some (.changed fact)) => listed (batch.found unit) fact.key
      | _ => none }

/-! ## Which files the program takes

It refuses any other file whole, and the caller then runs every unit. -/

def bytesBefore (a b : ByteArray) : Prop := a.data.toList < b.data.toList

/-- By kind, then by body, each by its bytes. -/
def Key.Before (a b : Key) : Prop := bytesBefore a.kind b.kind ∨ a.kind = b.kind ∧ bytesBefore a.body b.body

/-- Not known, then nothing there, then by the bytes. -/
def answerBefore : Option Answer → Option Answer → Prop
  | none, some _ => True
  | some .absent, some (.is _) => True
  | some (.is a), some (.is b) => bytesBefore a b
  | _, _ => False

/-- Increasing, and each less than `limit`. -/
def Numbers (limit : Nat) (numbers : Array Nat) : Prop :=
  numbers.toList.Pairwise (· < ·) ∧ ∀ n ∈ numbers, n < limit

def Batch.Named (batch : Batch) (named : Facts) : Prop :=
  Numbers batch.sets.length named.sets ∧ Numbers batch.facts.length named.facts

structure Batch.Valid (batch : Batch) : Prop where
  /-- The questions are in order, so none is listed twice. -/
  questions : batch.questions.Pairwise fun p q => p.key.Before q.key
  /-- The answers of a question are in order, so no fact has two numbers. -/
  answers : ∀ q ∈ batch.questions, q.answers.Pairwise answerBefore
  /-- What every unit finds is known. -/
  today : ∀ q ∈ batch.questions, ∀ place, q.today = some place → ∃ answer, q.answers[place]? = some (some answer)
  sets : ∀ set ∈ batch.sets, Numbers batch.facts.length set
  own : ∀ unit ∈ batch.units, batch.Named unit.own
  notes : ∀ unit ∈ batch.units, ∀ record ∈ unit.records, batch.Named record.notes
  /-- What a unit finds is known. -/
  known : ∀ unit ∈ batch.units, ∀ fact ∈ batch.written unit.own, fact.answer ≠ none
  /-- No unit finds two answers to one question. -/
  oneAnswer : ∀ unit ∈ batch.units, OneAnswer (batch.found unit)

/-! ## How it is written -/

def writeNat (n : Nat) : List UInt8 :=
  if n < 128 then [n.toUInt8] else (128 + n % 128).toUInt8 :: writeNat (n / 128)

def writeBytes (b : ByteArray) : List UInt8 := writeNat b.size ++ b.data.toList

def writeList {α : Type} (write : α → List UInt8) (xs : List α) : List UInt8 := writeNat xs.length ++ xs.flatMap write

def writeAnswer : Option Answer → List UInt8
  | none => [0]
  | some .absent => [1]
  | some (.is b) => 2 :: writeBytes b

def writeQuestion (q : Question) : List UInt8 :=
  writeBytes q.key.kind ++ (writeBytes q.key.body ++ (writeList writeAnswer q.answers ++ writeNat (q.today.elim 0 (· + 1))))

/-- Increasing numbers, of which the first is at least `least`. -/
def writeFrom (least : Nat) : List Nat → List UInt8
  | [] => []
  | n :: ns => writeNat (n - least) ++ writeFrom (n + 1) ns

def writeNumbers (ns : Array Nat) : List UInt8 := writeNat ns.size ++ writeFrom 0 ns.toList

def writeFacts (named : Facts) : List UInt8 := writeNumbers named.sets ++ writeNumbers named.facts

def writeRecord (r : Record) : List UInt8 :=
  (if r.complete then 1 else 0) :: (writeBytes r.result ++ writeFacts r.notes)

def writeUnit (u : WorkUnit) : List UInt8 := writeBytes u.name ++ (writeFacts u.own ++ writeList writeRecord u.records)

/-- `deps` in ASCII, then the version of the format. -/
def magic : List UInt8 := [0x64, 0x65, 0x70, 0x73, 1]

def checksumStep (sum : UInt64) (byte : UInt8) : UInt64 := (sum ^^^ byte.toUInt64) * 0x100000001b3

def checksum (bytes : List UInt8) : UInt64 := bytes.foldl checksumStep 0xcbf29ce484222325

def writeChecksum (sum : UInt64) : List UInt8 :=
  [sum, sum >>> 8, sum >>> 16, sum >>> 24, sum >>> 32, sum >>> 40, sum >>> 48, sum >>> 56].map UInt64.toUInt8

def Batch.writeBody (batch : Batch) : List UInt8 :=
  magic ++ (writeList writeQuestion batch.questions ++ (writeList writeNumbers batch.sets ++ writeList writeUnit batch.units))

def Batch.write (batch : Batch) : List UInt8 := batch.writeBody ++ writeChecksum (checksum batch.writeBody)

/-! ## What is proved of the program

`check` stands for the function that the program runs on the bytes of the file. It gives nothing where it refuses the
file, and else what it says of each unit, in the order of the file. -/

/-- **The program takes exactly the valid files, and says of each unit what the rule says of its facts written out.** -/
def Exact (check : ByteArray → Option (Array Said)) : Prop :=
  ∀ file checked, check file = some checked ↔
    ∃ batch : Batch, batch.Valid ∧ file.data.toList = batch.write ∧ checked.toList.map some = batch.units.map batch.says

/-- **A file in which one byte is another is refused**, so no changed bit decides anything. -/
def OneByte (check : ByteArray → Option (Array Said)) : Prop :=
  ∀ file checked, check file = some checked → ∀ i (h : i < file.size) byte, byte ≠ file[i] →
    check (file.set i byte) = none

/-- **A result that the program says to use again is the one a run today would give.** The duties are those of
`Incremental.Rule`, and are asked of the record that is used: it came from a run of the unit's work, and what the file
says is found today for its notes is so. -/
def FileSound (check : ByteArray → Option (Array Said)) : Prop :=
  ∀ file checked, check file = some checked →
    ∃ batch : Batch, file.data.toList = batch.write ∧ checked.size = batch.units.length ∧
      ∀ (k : Nat) said i, checked[k]? = some said → said.verdict = .reuse i →
        ∃ unit record, batch.units[k]? = some unit ∧ unit.name = said.name ∧ unit.records[i]? = some record ∧
          ∀ (work : Task Key Answer ByteArray) (world : Key → Answer), batch.tool.CameFrom Record.result record work →
            (∀ fact ∈ batch.written record.notes, ∀ answer, (fact.key, some answer) ∈ batch.found unit →
              world fact.key = answer) →
            work.run world = record.result

end Incremental.File
