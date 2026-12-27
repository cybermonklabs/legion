module

public import IncrementalFile.Read

/-! What the program runs. It reads the file once. Of a question it keeps only the place in the file, and looks there
again for a reason. A set is looked at once for all units, and again only for a unit that finds something of its own. -/

@[expose] public section
namespace Incremental.File

/-- What is kept of the questions. A question is known by its place in the list. -/
structure Table where
  /-- Where each question starts in the file. -/
  starts : Array Nat := #[]
  /-- For each fact, its question. -/
  owner : Array Nat := #[]
  /-- For each fact, where its answer starts in the file. -/
  answers : Array Nat := #[]
  /-- For each question, 1 + the fact that every unit finds, or 0. -/
  common : Array Nat := #[]
  deriving Inhabited

/-- Whether the answer that starts here is known. -/
@[inline] def knownAt (b : ByteArray) (i : Nat) : Bool := if h : i < b.size then b[i] ≠ 0 else false

/-- The answers of one question: the places at which they start, the last place first, and the last answer. -/
def Read.answers : Read (List Nat × Option (Option Answer)) :=
  .list (fun (places, last) => .bind .here fun place => .bind .answer fun answer =>
    .bind (.guard (last.all fun last => answerLess last answer)) fun _ => .pure (place :: places, some answer)) ([], none)

/-- A question after `last`: its key, the places of its answers, the last place first, and 0 or 1 + the place in the list
of the answer that every unit finds. -/
@[inline] def Read.question (last : Option Key) : Read (Key × List Nat × Nat) :=
  .bind .key fun key => .bind (.guard (last.all fun last => last.less key)) fun _ =>
  .bind .answers fun (places, _) => .bind .nat fun today =>
  .bind (fun b i => if today = 0 ∨ (places.reverse[today - 1]?).any (knownAt b) then some ((), i) else none) fun _ =>
    .pure (key, places, today)

/-- `n` questions from place `i` on. Each array has one holder at any time, so that it grows in place. -/
def tableFrom (b : ByteArray) : (n i : Nat) → (last : Option Key) → (starts owner answers common : Array Nat) →
    Option (Table × Nat)
  | 0, i, _, starts, owner, answers, common => some ({ starts, owner, answers, common }, i)
  | n + 1, i, last, starts, owner, answers, common =>
    match Read.question last b i with
    | none => none
    | some ((key, places, today), j) =>
      let q := starts.size
      let first := owner.size
      tableFrom b n j (some key) (starts.push i) (places.foldl (fun owner _ => owner.push q) owner)
        (places.reverse.foldl (fun answers place => answers.push place) answers)
        (common.push (if today = 0 then 0 else first + today))

def Read.table : Read Table := .bind .nat fun n b i => tableFrom b n i none #[] #[] #[] #[]

/-! ## One unit

`view` has for each question 1 + the fact that the unit finds, or 0. -/

/-- The unit finds these facts, from place `i` on. Nothing where it already finds another answer to one of the questions,
or where a fact is not known. -/
def mark (b : ByteArray) (t : Table) (facts : Array Nat) (i : Nat) (view : Array Nat) : Option (Array Nat) :=
  if h : i < facts.size then
    let f := facts[i]
    if hf : f < t.owner.size then
      let q := t.owner[f]
      if hq : q < view.size then
        let g := view[q]
        if g = f + 1 then mark b t facts (i + 1) view
        else if g = 0 then
          if knownAt b (t.answers[f]?.getD b.size) then mark b t facts (i + 1) (view.set q (f + 1)) else none
        else none
      else none
    else none
  else some view
termination_by facts.size - i

/-- The unit no longer finds these facts by itself. -/
def unmark (t : Table) (facts : Array Nat) (i : Nat) (view : Array Nat) : Array Nat :=
  if h : i < facts.size then
    let q := t.owner[facts[i]]?.getD 0
    unmark t facts (i + 1) (view.setIfInBounds q (t.common[q]?.getD 0))
  else view
termination_by facts.size - i

def markSets (b : ByteArray) (t : Table) (sets : Array (Array Nat)) (named : Array Nat) (i : Nat) (view : Array Nat) :
    Option (Array Nat) :=
  if h : i < named.size then
    match mark b t (sets[named[i]]?.getD #[]) 0 view with
    | none => none
    | some view => markSets b t sets named (i + 1) view
  else some view
termination_by named.size - i

def unmarkSets (t : Table) (sets : Array (Array Nat)) (named : Array Nat) (i : Nat) (view : Array Nat) : Array Nat :=
  if h : i < named.size then unmarkSets t sets named (i + 1) (unmark t (sets[named[i]]?.getD #[]) 0 view) else view
termination_by named.size - i

/-- The first of these facts, from place `i` on, that is not what `view` has for its question. -/
def firstOther (t : Table) (view facts : Array Nat) (i : Nat) : Option Nat :=
  if h : i < facts.size then
    let f := facts[i]
    if hf : f < t.owner.size then
      let q := t.owner[f]
      if hq : q < view.size then
        if view[q] = f + 1 then firstOther t view facts (i + 1) else some f
      else some f
    else some f
  else none
termination_by facts.size - i

/-- The same for the sets from place `i` on. `every` says of a set whether every unit finds all of it. -/
def firstOtherSet (t : Table) (sets : Array (Array Nat)) (every : ByteArray) (view named : Array Nat) (i : Nat) :
    Option Nat :=
  if h : i < named.size then
    let set := named[i]
    if every[set]?.getD 0 = 1 then firstOtherSet t sets every view named (i + 1)
    else match firstOther t view (sets[set]?.getD #[]) 0 with
      | some f => some f
      | none => firstOtherSet t sets every view named (i + 1)
  else none
termination_by named.size - i

/-- What is wrong with a record; a changed note by its number. -/
@[inline] def failureOf (t : Table) (sets : Array (Array Nat)) (every : ByteArray) (view : Array Nat) (r : Record) :
    Option (Failure Nat Unit) :=
  if r.complete then
    match firstOtherSet t sets every view r.notes.sets 0 with
    | some f => some (.changed f)
    | none => (firstOther t view r.notes.facts 0).map .changed
  else some (.excluded ())

def verdictFrom (t : Table) (sets : Array (Array Nat)) (every : ByteArray) (view : Array Nat) (i : Nat)
    (why : Option (Failure Nat Unit)) : List Record → Verdict Nat Unit
  | [] => .run why
  | r :: records =>
    match failureOf t sets every view r with
    | none => .reuse i
    | some failure => verdictFrom t sets every view (i + 1) (why <|> some failure) records

/-! ## The whole file -/

/-- Looks up in the file what a fact is. -/
def Table.fact (t : Table) (b : ByteArray) (f : Nat) : Fact where
  key := (Read.key b (t.starts[t.owner[f]?.getD 0]?.getD 0)).elim default (·.1)
  answer := (Read.answer b (t.answers[f]?.getD 0)).elim none (·.1)

/-- What is said of a unit, with its reason looked up. -/
def Table.say (t : Table) (b : ByteArray) (view : Array Nat) (name : ByteArray) : Verdict Nat Unit → Said
  | .reuse i => { name, verdict := .reuse i, today := none }
  | .run none => { name, verdict := .run none, today := none }
  | .run (some (.excluded ())) => { name, verdict := .run (some (.excluded ())), today := none }
  | .run (some (.changed f)) => {
    name
    verdict := .run (some (.changed (t.fact b f)))
    today := match view[t.owner[f]?.getD 0]?.getD 0 with
      | 0 => none
      | g + 1 => (t.fact b g).answer }

/-- What is said of a unit, and `view` as it was. -/
def step (b : ByteArray) (t : Table) (sets : Array (Array Nat)) (every : ByteArray) (view : Array Nat) (u : WorkUnit) :
    Option (Said × Array Nat) :=
  match markSets b t sets u.own.sets 0 view with
  | none => none
  | some view => match mark b t u.own.facts 0 view with
    | none => none
    | some view =>
      let said := t.say b view u.name (verdictFrom t sets every view 0 none u.records)
      some (said, unmark t u.own.facts 0 (unmarkSets t sets u.own.sets 0 view))

/-- `n` units from place `i` on. The array of `view` has one holder at any time, so that `mark` changes it in place. -/
def unitsFrom (b : ByteArray) (t : Table) (sets : Array (Array Nat)) (every : ByteArray) :
    (n i : Nat) → (view : Array Nat) → Array Said → Option (Array Said × Nat)
  | 0, i, _, out => some (out, i)
  | n + 1, i, view, out =>
    match Read.unit sets.size t.owner.size b i with
    | none => none
    | some (u, j) => match step b t sets every view u with
      | none => none
      | some (said, view) => unitsFrom b t sets every n j view (out.push said)

def Read.units (t : Table) (sets : Array (Array Nat)) (every : ByteArray) : Read (Array Said) :=
  .bind .nat fun n b i => unitsFrom b t sets every n i t.common #[]

def setsFrom (b : ByteArray) (limit : Nat) : (n i : Nat) → Array (Array Nat) → Option (Array (Array Nat) × Nat)
  | 0, i, out => some (out, i)
  | n + 1, i, out =>
    match Read.numbers limit b i with
    | none => none
    | some (set, j) => setsFrom b limit n j (out.push set)

def Read.sets (limit : Nat) : Read (Array (Array Nat)) :=
  .bind .nat fun n b i => setsFrom b limit n i #[]

/-- For each set, 1 where every unit finds all of it. -/
def everyOf (t : Table) (sets : Array (Array Nat)) : ByteArray :=
  sets.foldl (fun every set => every.push (if (firstOther t t.common set 0).isNone then 1 else 0)) .empty

def Read.body : Read (Array Said) :=
  .bind (.exactly magic) fun _ => .bind .table fun t => .bind (.sets t.owner.size) fun sets =>
    .units t sets (everyOf t sets)

/-- `none` where the program refuses the file. -/
def check (file : ByteArray) : Option (Array Said) :=
  let stop := file.size - 8
  if (file.extract stop file.size).data.toList = writeChecksum (file.foldl checksumStep 0xcbf29ce484222325 0 stop) then
    match Read.body file 0 with
    | none => none
    | some (said, i) => if i = stop then some said else none
  else none

end Incremental.File
