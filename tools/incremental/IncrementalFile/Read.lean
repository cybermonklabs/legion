module

public import IncrementalFile.Format

/-! Readers of the parts of a file. Each reads one part at a place in the bytes and gives the place after it, or gives
nothing where the bytes are no such part. -/

@[expose] public section
namespace Incremental.File

abbrev Read (α : Type) := ByteArray → Nat → Option (α × Nat)

namespace Read
variable {α β σ : Type}

@[inline] def pure (x : α) : Read α := fun _ i => some (x, i)

@[inline] def bind (r : Read α) (next : α → Read β) : Read β := fun b i =>
  match r b i with
  | none => none
  | some (x, j) => next x b j

@[inline] def fail : Read α := fun _ _ => none

/-- Reads nothing, and gives the place. -/
@[inline] def here : Read Nat := fun _ i => some (i, i)

@[inline] def guard (c : Bool) : Read Unit := if c then pure () else fail

@[inline] def byte : Read UInt8 := fun b i => if h : i < b.size then some (b[i], i + 1) else none

/-- A number of which `acc` is read, and whose next byte counts `mul`. -/
def natFrom (b : ByteArray) (i acc mul : Nat) : Option (Nat × Nat) :=
  if h : i < b.size then
    let c := b[i]
    if c < 128 then if c = 0 ∧ mul ≠ 1 then none else some (acc + c.toNat * mul, i + 1)
    else natFrom b (i + 1) (acc + (c.toNat - 128) * mul) (mul * 128)
  else none
termination_by b.size - i

@[inline] def nat : Read Nat := fun b i => natFrom b i 0 1

def bytes : Read ByteArray := fun b i =>
  match nat b i with
  | none => none
  | some (n, j) => if n ≤ b.size - j then some (b.extract j (j + n), j + n) else none

/-- Reads `n` times, each time from what the time before left. -/
@[specialize] def times (r : σ → Read σ) : Nat → σ → Read σ
  | 0, s => pure s
  | n + 1, s => fun b i =>
    match r s b i with
    | none => none
    | some (s, j) => times r n s b j

/-- A list, whose length comes first. -/
@[inline] def list (r : σ → Read σ) (s : σ) : Read σ := bind nat fun n => times r n s

/-- `n` increasing numbers below `limit`, of which the first is at least `least`. A number of one byte takes a short
way. -/
def numbersFrom (b : ByteArray) (limit : Nat) : (n i least : Nat) → Array Nat → Option (Array Nat × Nat)
  | 0, i, _, out => some (out, i)
  | n + 1, i, least, out =>
    if h : i < b.size then
      let c := b[i]
      if c < 128 then
        let next := least + c.toNat
        if next < limit then numbersFrom b limit n (i + 1) (next + 1) (out.push next) else none
      else match natFrom b i 0 1 with
        | none => none
        | some (gap, j) =>
          let next := least + gap
          if next < limit then numbersFrom b limit n j (next + 1) (out.push next) else none
    else none

def numbers (limit : Nat) : Read (Array Nat) := fun b i =>
  match nat b i with
  | none => none
  | some (n, j) => numbersFrom b limit n j 0 (Array.emptyWithCapacity (min n (b.size - j)))

@[inline] def facts (sets limit : Nat) : Read Facts :=
  bind (numbers sets) fun sets => bind (numbers limit) fun facts => pure { sets, facts }

def key : Read Key := bind bytes fun kind => bind bytes fun body => pure { kind, body }

def answer : Read (Option Answer) := bind byte fun tag =>
  if tag = 0 then pure none
  else if tag = 1 then pure (some .absent)
  else if tag = 2 then bind bytes fun b => pure (some (.is b))
  else fail

@[inline] def complete : Read Bool := bind byte fun c =>
  if c = 1 then pure true else if c = 0 then pure false else fail

@[inline] def record (sets limit : Nat) : Read Record :=
  bind complete fun complete => bind bytes fun result => bind (facts sets limit) fun notes =>
    pure { complete, result, notes }

def unit (sets limit : Nat) : Read WorkUnit :=
  bind bytes fun name => bind (facts sets limit) fun own =>
    bind (list (fun records => bind (record sets limit) fun r => pure (r :: records)) []) fun records =>
      pure { name, own, records := records.reverse }

def exactly : List UInt8 → Read Unit
  | [] => pure ()
  | c :: cs => bind byte fun d => if d = c then exactly cs else fail

end Read

/-! ## Order -/

/-- Whether `a` comes before `b`, where they are equal before place `i`. -/
def lessFrom (a b : ByteArray) (i : Nat) : Bool :=
  if hb : i < b.size then
    if ha : i < a.size then
      if a[i] < b[i] then true else if b[i] < a[i] then false else lessFrom a b (i + 1)
    else true
  else false
termination_by b.size - i

@[inline] def Key.less (a b : Key) : Bool :=
  if a.kind = b.kind then lessFrom a.body b.body 0 else lessFrom a.kind b.kind 0

def answerLess : Option Answer → Option Answer → Bool
  | none, some _ => true
  | some .absent, some (.is _) => true
  | some (.is a), some (.is b) => lessFrom a b 0
  | _, _ => false

end Incremental.File
