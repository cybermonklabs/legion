import Core
/-! The statements that the spec claims, pinned. A weaker theorem or a weaker definition that a
theorem speaks about stops this file from checking. -/
open Incr

variable {Q A R : Type}

-- the definitions the theorems speak about
example (w : Q → A) (r : R) : (Task.done r : Task Q A R).run w = (r, []) := rfl
example (w : Q → A) (q : Q) (k : A → Task Q A R) :
    (Task.ask q k).run w = (((k (w q)).run w).1, (q, w q) :: ((k (w q)).run w).2) := rfl
example (w : Q → A) (reads : List (Q × A)) : Holds w reads ↔ ∀ p ∈ reads, w p.1 = p.2 := Iff.rfl
example (u : Task Q A R) (rec : Record Q A R) :
    Honest u rec ↔ (rec.complete = true → ∃ w, u.run w = (rec.result, rec.reads)) := Iff.rfl
example [BEq A] (w : Q → A) (records : List (Record Q A R)) :
    decide w records =
      (records.find? fun r => r.complete && r.reads.all fun p => w p.1 == p.2).map (·.result) := rfl

-- the theorems
example : ∀ (u : Task Q A R) (w w' : Q → A), Holds w' (u.run w).2 → u.run w' = u.run w :=
  reuse_sound
example [BEq A] [LawfulBEq A] : ∀ (u : Task Q A R) (w : Q → A) (records : List (Record Q A R)),
    (∀ rec ∈ records, Honest u rec) → ∀ r : R, decide w records = some r → (u.run w).1 = r :=
  decide_sound

#print axioms Incr.reuse_sound
#print axioms Incr.decide_sound
