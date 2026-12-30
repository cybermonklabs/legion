/-!
The whole reuse rule. A task reads the world only by asking questions; a record is the questions
it asked and the answers it got; a stored result is reused when some complete record still holds.
An answer is a content hash (or "absent"), taken to be collision free.
-/
namespace Incr

/-- A computation that can read the world only by asking questions. -/
inductive Task (Q A R : Type) where
  | done (result : R)
  | ask (question : Q) (next : A → Task Q A R)

variable {Q A R : Type}

/-- Run in world `w`, returning the result and every question asked with its answer. -/
def Task.run (w : Q → A) : Task Q A R → R × List (Q × A)
  | .done r => (r, [])
  | .ask q k => (((k (w q)).run w).1, (q, w q) :: ((k (w q)).run w).2)

/-- Every question of the record still has the recorded answer. -/
def Holds (w : Q → A) (reads : List (Q × A)) : Prop := ∀ p ∈ reads, w p.1 = p.2

theorem run_holds (u : Task Q A R) (w : Q → A) : Holds w (u.run w).2 := by
  induction u with
  | done r => intro p hp; simp [Task.run] at hp
  | ask q k ih =>
    intro p hp
    simp only [Task.run, List.mem_cons] at hp
    rcases hp with rfl | hp
    · rfl
    · exact ih (w q) p hp

/-- **Soundness.** If a run's record holds in a new world, running there gives the same result
and the same record. -/
theorem reuse_sound (u : Task Q A R) (w w' : Q → A) (h : Holds w' (u.run w).2) :
    u.run w' = u.run w := by
  induction u with
  | done r => rfl
  | ask q k ih =>
    have hq : w' q = w q := h (q, w q) (by simp [Task.run])
    have ht : Holds w' ((k (w q)).run w).2 := fun p hp => h p (by simp [Task.run, hp])
    simp only [Task.run, hq]
    rw [ih (w q) ht]

/-- **A key made without running is sound** when it names a superset `S` of the questions asked. -/
theorem superset_sound (u : Task Q A R) (w w' : Q → A) (S : Q → Prop)
    (covers : ∀ p ∈ (u.run w).2, S p.1) (same : ∀ q, S q → w' q = w q) :
    u.run w' = u.run w :=
  reuse_sound u w w' fun p hp => (same p.1 (covers p hp)).trans (run_holds u w p hp)

/-! ## The store's decision -/

structure Record (Q A R : Type) where
  result : R
  reads : List (Q × A)
  /-- `false` when the recorder met a read it could not name. -/
  complete : Bool

/-- Reuse the result of any complete record whose answers all still hold. -/
def decide [BEq A] (w : Q → A) (records : List (Record Q A R)) : Option R :=
  (records.find? fun r => r.complete && r.reads.all fun p => w p.1 == p.2).map (·.result)

/-- A complete record came from a real run of the task. -/
def Honest (u : Task Q A R) (rec : Record Q A R) : Prop :=
  rec.complete = true → ∃ w, u.run w = (rec.result, rec.reads)

/-- **The store never invents a result.** One holding record is enough: more records can only
add reuse, so demanding that two records both hold is never needed for soundness. -/
theorem decide_sound [BEq A] [LawfulBEq A] (u : Task Q A R) (w : Q → A)
    (records : List (Record Q A R)) (honest : ∀ rec ∈ records, Honest u rec) (r : R)
    (h : decide w records = some r) : (u.run w).1 = r := by
  simp only [decide, Option.map_eq_some_iff] at h
  obtain ⟨rec, hfind, rfl⟩ := h
  have hp := List.find?_some hfind
  simp only [Bool.and_eq_true, List.all_eq_true, beq_iff_eq] at hp
  obtain ⟨w₀, hrun⟩ := honest rec (List.mem_of_find?_eq_some hfind) hp.1
  have : u.run w = u.run w₀ := reuse_sound u w₀ w fun p hq => hp.2 p (by simpa [hrun] using hq)
  rw [this, hrun]

/-! ## Stored analysis is the same rule, one layer down -/

/-- Answers that an analysis step derives from lower-level questions (file hashes). -/
def derived {B C : Type} (analyse : Q → Task B C A) (w : B → C) : Q → A :=
  fun q => ((analyse q).run w).1

/-- **Stored analysis equals fresh analysis** while the analysis step's own record holds. -/
theorem stored_eq_fresh {B C : Type} (analyse : Q → Task B C A) (w w' : B → C) (q : Q)
    (h : Holds w' ((analyse q).run w).2) : derived analyse w' q = derived analyse w q := by
  simp only [derived, reuse_sound (analyse q) w w' h]

/-! ## Schedules, clocks and randomness -/

/-- With a schedule `s`, a reused result is still one that the new world can produce. -/
theorem stays_possible {S : Type} (u : S → Task Q A R) (s : S) (w w' : Q → A)
    (h : Holds w' ((u s).run w).2) : ∃ s', (u s').run w' = (u s).run w :=
  ⟨s, reuse_sound (u s) w w' h⟩

/-- A key that covers every schedule keeps the whole set of outcomes. -/
theorem all_schedules_sound {S : Type} (u : S → Task Q A R) (w w' : Q → A) (cover : Q → Prop)
    (covers : ∀ s, ∀ p ∈ ((u s).run w).2, cover p.1) (same : ∀ q, cover q → w' q = w q) :
    ∀ s, (u s).run w' = (u s).run w :=
  fun s => superset_sound (u s) w w' cover (covers s) same

/-- **The limit of a record of one run**: it does not bound what another schedule does. -/
theorem one_schedule_is_not_all :
    ∃ (u : Bool → Task Nat Nat Nat) (w w' : Nat → Nat),
      Holds w' ((u false).run w).2 ∧ (u true).run w' ≠ (u true).run w := by
  refine ⟨fun s => if s then .ask 0 .done else .done 0, fun _ => 0, fun _ => 1, ?_, ?_⟩
  · intro p hp; simp [Task.run] at hp
  · simp [Task.run]

/-! ## Control: the theorem fails for a recorder that misses a read -/

/-- A "task" that looks at the world without asking: its record is empty, so it always holds,
and reusing it is wrong. No proof covers this; it is what each language's recorder must show. -/
theorem missed_read_breaks_reuse :
    ∃ (peek : (Nat → Nat) → Nat × List (Nat × Nat)) (w w' : Nat → Nat),
      Holds w' (peek w).2 ∧ peek w' ≠ peek w := by
  refine ⟨fun w => (w 0, []), fun _ => 0, fun _ => 1, ?_, ?_⟩
  · intro p hp; simp at hp
  · simp

end Incr

#print axioms Incr.reuse_sound
#print axioms Incr.decide_sound
#print axioms Incr.all_schedules_sound
#print axioms Incr.stored_eq_fresh
#print axioms Incr.superset_sound
