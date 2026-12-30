module

public import Incremental.Rule

/-! The proofs of what `Incremental.Rule` states. -/

public section
namespace Incremental

variable {Entry Note Question Answer Reason Result : Type}

/-- Where each answer that a run got is what the world holds, a run in that world gives the same result. -/
theorem Task.Ran.rerun {task : Task Question Answer Result} {asked : List (Question × Answer)} {result : Result}
    (ran : task.Ran asked result) (world : Question → Answer) (same : ∀ one ∈ asked, world one.1 = one.2) :
    task.run world = result := by
  induction ran with
  | done => rfl
  | ask question next answer asked result _ ih =>
    have first : world question = answer := same (question, answer) (List.mem_cons_self ..)
    rw [Task.run, first]
    exact ih fun one h => same one (List.mem_cons_of_mem _ h)

theorem listed_some [DecidableEq Question] {found : List (Question × Option Answer)} {question : Question}
    {answer : Answer} (h : listed found question = some answer) : (question, some answer) ∈ found := by
  obtain ⟨p, hp, ha⟩ := Option.bind_eq_some_iff.mp h
  have hq := List.find?_some hp
  have hm := List.mem_of_find?_eq_some hp
  simp only [decide_eq_true_eq] at hq
  obtain ⟨q, a⟩ := p
  cases hq; cases ha
  exact hm

theorem listed_mem [DecidableEq Question] {found : List (Question × Option Answer)} (one : OneAnswer found)
    {question : Question} {answer : Option Answer} (h : (question, answer) ∈ found) : listed found question = answer := by
  unfold listed
  cases hf : found.find? (·.1 = question) with
  | none => simpa using List.find?_eq_none.mp hf _ h
  | some p =>
    have hq := List.find?_some hf
    simp only [decide_eq_true_eq] at hq
    exact one p (List.mem_of_find?_eq_some hf) _ h hq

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

theorem sound : Sound := by
  intro _ _ _ _ _ _ _ tool result entries today i reuse
  obtain ⟨⟨entry, at_i, usable⟩, _⟩ := (reuse_exact tool today entries i).mp reuse
  refine ⟨entry, at_i, fun task world came found => ?_⟩
  obtain ⟨asked, ran, noted⟩ := came
  refine ran.rerun world fun one hone => ?_
  obtain ⟨k, hk, question, answer⟩ := noted one hone
  obtain ⟨a, ha, ht⟩ := (tool.holds_iff today _).mp (usable.2 k hk)
  have so := found k hk a ht
  rw [answer] at ha
  cases ha
  rw [← question, so]

theorem list_sound : ListSound := by
  intro _ _ _ _ _ _ _ _ tool result entries found i reuse
  unfold Tool.check at reuse
  split at reuse
  · obtain ⟨entry, at_i, rest⟩ := sound tool result entries (listed found) i (Option.some.inj reuse)
    exact ⟨entry, at_i, fun task world came so => rest task world came fun k h a ha => so k h a (listed_some ha)⟩
  · cases reuse

theorem refused_exact : RefusedExact := by
  intro _ _ _ _ _ _ _ tool found entries
  unfold Tool.check
  split
  · next one =>
    simp only [reduceCtorEq, false_iff]
    rintro ⟨question, a, b, ha, hb, ne⟩
    exact ne (one _ ha _ hb rfl)
  · next many =>
    simp only [true_iff]
    refine Classical.byContradiction fun none => many fun p hp q hq same => Classical.byContradiction fun ne => none ?_
    obtain ⟨question, a⟩ := p
    obtain ⟨_, b⟩ := q
    cases same
    exact ⟨question, a, b, hp, hq, ne⟩

theorem list_can_be_true : ListCanBeTrue := by
  intro _ _ _ _ _ _ _ some_answer tool found entries taken
  obtain ⟨other⟩ := some_answer
  refine ⟨fun question => (listed found question).getD other, fun question answer h => ?_⟩
  unfold Tool.check at taken
  split at taken
  · next one => simp [listed_mem one h]
  · exact absurd rfl taken

theorem notes_needed : NotesNeeded :=
  ⟨{ excluded := fun _ => none, count := fun _ => 0, note := fun _ _ _ => (), question := id, answer := fun _ => none },
    fun _ => false, .ask () .done, fun _ => false, fun _ => true, fun _ => none, rfl, rfl, by simp [Tool.FoundIn],
    by simp [Tool.decide, Tool.decideFrom, Tool.failure, Tool.firstChanged], by decide⟩

end Incremental
