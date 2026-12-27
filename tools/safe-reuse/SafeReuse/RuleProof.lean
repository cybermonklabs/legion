module

public import SafeReuse.Rule

/-! The proofs of what `SafeReuse.Rule` states. -/

public section
namespace SafeReuse

variable {Entry Note Question Answer Reason Result : Type}

/-- Where each answer of a run is still given, a run gives the same result and asks the same. -/
theorem Task.rerun (before world : Question → Answer) :
    ∀ task : Task Question Answer Result, (∀ asked ∈ (task.run before).2, world asked.1 = asked.2) →
      task.run world = task.run before
  | .done _, _ => rfl
  | .ask question next, h => by
    have first : world question = before question := h (question, before question) (List.mem_cons_self ..)
    simp only [Task.run, first]
    rw [(next (before question)).rerun before world fun asked hasked => h asked (List.mem_cons_of_mem _ hasked)]

section
variable [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason) (today : Question → Option Answer)

theorem Tool.holds_iff (note : Note) :
    tool.holds today note = true ↔ ∃ answer, tool.answer note = some answer ∧ today (tool.question note) = some answer := by
  unfold Tool.holds
  split <;> simp_all

theorem Tool.firstChanged_none (entry : Entry) (i : Nat) :
    tool.firstChanged today entry i = none ↔ ∀ j h, i ≤ j → tool.holds today (tool.note entry j h) = true := by
  fun_induction Tool.firstChanged tool today entry i with
  | case1 i h holds ih =>
    rw [ih]
    refine ⟨fun all j hj hij => ?_, fun all j hj hij => all j hj (by omega)⟩
    rcases Nat.lt_or_eq_of_le hij with hlt | rfl
    · exact all j hj hlt
    · exact holds
  | case2 i h holds => simpa using ⟨i, Nat.le_refl i, h, by simpa using holds⟩
  | case3 i h => simp only [true_iff]; intro j hj; omega

theorem Tool.firstChanged_some (entry : Entry) (note : Note) (i : Nat) :
    tool.firstChanged today entry i = some note ↔ ∃ k h, i ≤ k ∧ tool.note entry k h = note ∧
      tool.holds today note = false ∧ ∀ j hj, i ≤ j → j < k → tool.holds today (tool.note entry j hj) = true := by
  fun_induction Tool.firstChanged tool today entry i with
  | case1 i h holds ih =>
    rw [ih]
    constructor
    · rintro ⟨k, hk, hik, rfl, hn, all⟩
      refine ⟨k, hk, by omega, rfl, hn, fun j hj hij hjk => ?_⟩
      rcases Nat.lt_or_eq_of_le hij with hlt | rfl
      · exact all j hj hlt hjk
      · exact holds
    · rintro ⟨k, hk, hik, rfl, hn, all⟩
      refine ⟨k, hk, ?_, rfl, hn, fun j hj hij hjk => all j hj (by omega) hjk⟩
      rcases Nat.lt_or_eq_of_le hik with hlt | rfl
      · exact hlt
      · simp [holds] at hn
  | case2 i h holds =>
    simp only [Option.some.injEq]
    constructor
    · rintro rfl
      exact ⟨i, h, Nat.le_refl i, rfl, by simpa using holds, fun j _ _ _ => by omega⟩
    · rintro ⟨k, hk, hik, rfl, hn, all⟩
      rcases Nat.lt_or_eq_of_le hik with hlt | rfl
      · exact absurd (all i h (Nat.le_refl i) hlt) holds
      · rfl
  | case3 i h => simp only [reduceCtorEq, false_iff]; rintro ⟨k, hk, hik, _⟩; omega

theorem Tool.failure_none (entry : Entry) : tool.failure today entry = none ↔ tool.Usable today entry := by
  unfold Tool.failure Tool.Usable
  cases h : tool.excluded entry <;> simp [Tool.firstChanged_none]

theorem Tool.decideFrom_reuse (entries : List Entry) (n i : Nat) (why : Option (Failure Note Reason)) :
    tool.decideFrom today n why entries = .reuse i ↔ ∃ k, i = n + k ∧
      (∃ entry, entries[k]? = some entry ∧ tool.Usable today entry) ∧
        ∀ j < k, ∀ entry, entries[j]? = some entry → ¬tool.Usable today entry := by
  induction entries generalizing n why with
  | nil => simp [Tool.decideFrom]
  | cons entry entries ih =>
    unfold Tool.decideFrom
    split
    · next usable =>
      rw [Tool.failure_none] at usable
      simp only [Verdict.reuse.injEq]
      constructor
      · rintro rfl
        exact ⟨0, rfl, ⟨entry, rfl, usable⟩, fun j hj => by omega⟩
      · rintro ⟨k, rfl, _, none⟩
        cases k with
        | zero => rfl
        | succ k => exact absurd usable (none 0 (by omega) entry rfl)
    · next failure broken =>
      have broken : ¬tool.Usable today entry := by rw [← Tool.failure_none, broken]; simp
      rw [ih]
      constructor
      · rintro ⟨k, rfl, found, none⟩
        refine ⟨k + 1, by omega, found, fun j hj => ?_⟩
        cases j with
        | zero => rintro _ ⟨⟩; exact broken
        | succ j => exact none j (by omega)
      · rintro ⟨k, rfl, ⟨e, he, hu⟩, none⟩
        cases k with
        | zero => simp only [List.getElem?_cons_zero, Option.some.injEq] at he; exact absurd (he ▸ hu) broken
        | succ k => exact ⟨k, by omega, ⟨e, he, hu⟩, fun j hj => none (j + 1) (by omega)⟩

theorem Tool.decideFrom_run (entries : List Entry) (n : Nat) (why given : Option (Failure Note Reason)) :
    tool.decideFrom today n given entries = .run why ↔ (∀ entry ∈ entries, ¬tool.Usable today entry) ∧
      why = (given <|> entries.head?.bind (tool.failure today)) := by
  induction entries generalizing n given with
  | nil => cases given <;> simp [Tool.decideFrom, eq_comm]
  | cons entry entries ih =>
    unfold Tool.decideFrom
    split
    · next usable =>
      rw [Tool.failure_none] at usable
      simp [usable]
    · next failure broken =>
      have broken' : ¬tool.Usable today entry := by rw [← Tool.failure_none, broken]; simp
      rw [ih]
      cases given <;> simp [broken, broken']

end

theorem reuse_exact : ReuseExact := by
  intro _ _ _ _ _ _ tool today entries i
  unfold Tool.decide
  rw [Tool.decideFrom_reuse]
  constructor
  · rintro ⟨k, rfl, h⟩; simpa using h
  · exact fun h => ⟨i, by omega, h⟩

theorem run_exact : RunExact := by
  intro _ _ _ _ _ _ tool today entries why
  unfold Tool.decide
  rw [Tool.decideFrom_run]
  simp

theorem changed_exact : ChangedExact := by
  intro _ _ _ _ _ _ tool today entry note
  unfold Tool.failure
  cases tool.excluded entry <;> simp [Tool.firstChanged_some]

theorem safe : Safe := by
  intro _ _ _ _ _ _ _ tool result task entries today world found came i reuse
  obtain ⟨⟨entry, at_i, usable⟩, _⟩ := (reuse_exact tool today entries i).mp reuse
  obtain ⟨before, gave, noted⟩ := came entry (List.mem_of_getElem? at_i) usable.1
  refine ⟨entry, at_i, ?_⟩
  rw [task.rerun before world fun asked hasked => ?_, gave]
  obtain ⟨k, hk, question, answer⟩ := noted asked hasked
  obtain ⟨a, ha, ht⟩ := (tool.holds_iff today _).mp (usable.2 k hk)
  rw [question] at ht
  rw [answer] at ha
  cases ha
  exact found _ _ ht

theorem recorder_needed : RecorderNeeded :=
  ⟨{ excluded := fun _ => none, count := fun _ => 0, note := fun _ _ _ => (), question := id, answer := fun _ => none },
    fun world => world (), fun _ => false, fun _ => true, fun _ => none, by simp [FoundIn],
    by simp [Tool.decide, Tool.decideFrom, Tool.failure, Tool.firstChanged], by decide⟩

end SafeReuse
