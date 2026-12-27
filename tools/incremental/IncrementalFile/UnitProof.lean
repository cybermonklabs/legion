module

public import Incremental.RuleProof
public import IncrementalFile.TableProof

/-! What the program says of one unit is what the rule says of the unit's facts written out. -/

public section
namespace Incremental.File

/-- The table is right, and the questions and their answers are in order. -/
structure Right (b : ByteArray) (batch : Batch) (t : Table) : Prop where
  table : TableOf b batch.questions t
  keys : batch.questions.Pairwise fun p q => p.key.Before q.key
  answers : ∀ q ∈ batch.questions, q.answers.Pairwise answerBefore

/-- The numbers that `named` stands for. -/
@[expose] def numbersOf (sets : List (Array Nat)) (named : Facts) : List Nat :=
  named.sets.toList.flatMap (fun set => (sets[set]?.getD #[]).toList) ++ named.facts.toList

theorem written_eq (batch : Batch) (named : Facts) :
    batch.written named = (numbersOf batch.sets named).filterMap (batch.facts[·]?) := rfl

variable {b : ByteArray} {batch : Batch} {t : Table}

namespace Right

theorem question_eq (h : Right b batch t) {i j : Nat} {p q : Question} (hp : batch.questions[i]? = some p)
    (hq : batch.questions[j]? = some q) (e : p.key = q.key) : i = j := by
  obtain ⟨hi, rfl⟩ := List.getElem?_eq_some_iff.mp hp
  obtain ⟨hj, rfl⟩ := List.getElem?_eq_some_iff.mp hq
  have sorted := List.pairwise_iff_getElem.mp h.keys
  rcases Nat.lt_trichotomy i j with hlt | heq | hlt
  · exact absurd e (sorted i j hi hj hlt).ne
  · exact heq
  · exact absurd e.symm (sorted j i hj hi hlt).ne

/-- No fact has two numbers. -/
theorem fact_eq (h : Right b batch t) {f g : Nat} {x : Fact} (hf : batch.facts[f]? = some x)
    (hg : batch.facts[g]? = some x) : f = g := by
  have nodup : batch.facts.Nodup := by
    unfold Batch.facts List.Nodup
    rw [List.pairwise_flatMap]
    refine ⟨fun q hq => ?_, h.keys.imp fun {p q} before => ?_⟩
    · rw [List.pairwise_map]
      exact (h.answers q hq).imp fun before e => before.ne (Fact.mk.inj e).2
    · intro x hx y hy e
      obtain ⟨_, _, rfl⟩ := List.mem_map.mp hx
      obtain ⟨_, _, rfl⟩ := List.mem_map.mp hy
      exact before.ne (Fact.mk.inj e).1
  obtain ⟨hf', e⟩ := List.getElem?_eq_some_iff.mp hf
  obtain ⟨hg', e'⟩ := List.getElem?_eq_some_iff.mp hg
  exact (List.Nodup.getElem_inj_iff nodup).mp (e.trans e'.symm)

theorem owner_eq (h : Right b batch t) {f g : Nat} {x y : Fact} (hf : batch.facts[f]? = some x)
    (hg : batch.facts[g]? = some y) : t.owner[f]? = t.owner[g]? ↔ x.key = y.key := by
  obtain ⟨i, p, _, h1, h2, h3, _⟩ := h.table.fact f x hf
  obtain ⟨j, q, _, h4, h5, h6, _⟩ := h.table.fact g y hg
  rw [h1, h4, Option.some.injEq, ← h3, ← h6]
  exact ⟨by rintro rfl; rw [h2] at h5; cases h5; rfl, h.question_eq h2 h5⟩

theorem owner (h : Right b batch t) {f : Nat} {x : Fact} (hf : batch.facts[f]? = some x) :
    ∃ i, t.owner[f]? = some i ∧ i < t.common.size := by
  obtain ⟨i, p, _, h1, h2, _⟩ := h.table.fact f x hf
  exact ⟨i, h1, by rw [h.table.n_common]; exact (List.getElem?_eq_some_iff.mp h2).1⟩

theorem lookup (h : Right b batch t) {f : Nat} {x : Fact} (hf : batch.facts[f]? = some x) : t.fact b f = x := by
  obtain ⟨i, q, p, h1, h2, h3, h4, h5⟩ := h.table.fact f x hf
  obtain ⟨s, h6, h7⟩ := h.table.start i q h2
  obtain ⟨_, hk, ek⟩ := Reads.key.complete h7 trivial
  obtain ⟨_, ha, ea⟩ := Reads.answer.complete h5 trivial
  rw [ek] at hk
  rw [ea] at ha
  simp [Table.fact, h1, h6, h4, hk, ha, h3]

theorem known (h : Right b batch t) {f : Nat} {x : Fact} (hf : batch.facts[f]? = some x) :
    knownAt b (t.answers[f]?.getD b.size) = true ↔ x.answer ≠ none := by
  obtain ⟨_, _, p, _, _, _, h4, h5⟩ := h.table.fact f x hf
  rw [h4]
  exact knownAt_iff h5

end Right

/-! ## What a unit finds -/

/-- Every unit finds this fact. -/
@[expose] def Common (t : Table) (g : Nat) : Prop := ∃ i, t.common[i]? = some (g + 1)

theorem Right.common (h : Right b batch t) {i g : Nat} (hg : t.common[i]? = some (g + 1)) :
    t.owner[g]? = some i ∧ ∃ q place a, q ∈ batch.questions ∧ q.today = some place ∧
      q.answers[place]? = some (some a) ∧ batch.facts[g]? = some ⟨q.key, some a⟩ := by
  have hi : i < batch.questions.length := by rw [← h.table.n_common]; exact (Array.getElem?_eq_some_iff.mp hg).1
  have hq := List.getElem?_eq_getElem hi
  cases today : batch.questions[i].today with
  | none => rw [h.table.noCommon i _ hq today] at hg; simp at hg
  | some place =>
    obtain ⟨g', a, h1, h2, h3, h4⟩ := h.table.common i _ place hq today
    rw [h2] at hg
    obtain rfl : g' = g := by simpa using hg
    exact ⟨h3, _, place, a, List.getElem_mem hi, today, h1, h4⟩

/-- `view` is what a unit finds that finds the facts of `own` beside those that every unit finds. -/
structure ViewOf (b : ByteArray) (t : Table) (own : List Nat) (view : Array Nat) : Prop where
  size : view.size = t.common.size
  has : ∀ g, Common t g ∨ g ∈ own → ∃ i, t.owner[g]? = some i ∧ view[i]? = some (g + 1)
  only : ∀ (i g : Nat), view[i]? = some (g + 1) → t.owner[g]? = some i ∧ (Common t g ∨ g ∈ own)
  same : ∀ i : Nat, (∀ g ∈ own, t.owner[g]? ≠ some i) → view[i]? = t.common[i]?
  known : ∀ g ∈ own, knownAt b (t.answers[g]?.getD b.size) = true

theorem Right.viewOf_common (h : Right b batch t) : ViewOf b t [] t.common where
  size := rfl
  has g hg := by
    obtain ⟨i, hi⟩ := hg.resolve_right List.not_mem_nil
    exact ⟨i, (h.common hi).1, hi⟩
  only i g hg := ⟨(h.common hg).1, .inl ⟨i, hg⟩⟩
  same _ _ := rfl
  known _ hg := absurd hg List.not_mem_nil

/-- Why `mark` gives nothing: a fact that is not known, or another answer to the same question. -/
@[expose] def Clash (b : ByteArray) (t : Table) (own : List Nat) : Prop :=
  (∃ f ∈ own, ¬knownAt b (t.answers[f]?.getD b.size) = true) ∨
    ∃ f ∈ own, ∃ g, (Common t g ∨ g ∈ own) ∧ g ≠ f ∧ t.owner[g]? = t.owner[f]?

theorem Clash.mono {own own' : List Nat} (h : Clash b t own) (sub : ∀ f ∈ own, f ∈ own') : Clash b t own' := by
  rcases h with ⟨f, hf, h⟩ | ⟨f, hf, g, hg, h⟩
  · exact .inl ⟨f, sub f hf, h⟩
  · exact .inr ⟨f, sub f hf, g, hg.imp_right (sub g), h⟩

theorem mark_spec (h : Right b batch t) (facts : Array Nat) (i : Nat) (view : Array Nat) {own : List Nat}
    (hv : ViewOf b t own view) (hf : ∀ f ∈ facts, f < batch.facts.length) :
    match mark b t facts i view with
    | some view' => ViewOf b t (own ++ facts.toList.drop i) view'
    | none => Clash b t (own ++ facts.toList.drop i) := by
  unfold mark
  by_cases hi : i < facts.size
  · have split : facts.toList.drop i = facts[i] :: facts.toList.drop (i + 1) := by
      rw [List.drop_eq_getElem_cons (by simpa using hi)]; simp
    have hlt := hf facts[i] (Array.getElem_mem hi)
    obtain ⟨q, hq, hqs⟩ := h.owner (List.getElem?_eq_getElem hlt)
    obtain ⟨ho, hoq⟩ := Array.getElem?_eq_some_iff.mp hq
    have hqv : q < view.size := by rw [hv.size]; exact hqs
    rw [dite_eq_left hi]
    simp only [ho, dite_true, hoq, hqv]
    have cont : own ++ facts.toList.drop i = (own ++ [facts[i]]) ++ facts.toList.drop (i + 1) := by rw [split]; simp
    by_cases same : view[q] = facts[i] + 1
    · rw [ite_eq_left same, cont]
      have found := (hv.only q facts[i] (by rw [Array.getElem?_eq_getElem hqv, same])).2
      refine mark_spec h facts (i + 1) view ?_ hf
      have mem (g : Nat) : Common t g ∨ g ∈ own ++ [facts[i]] → Common t g ∨ g ∈ own := by
        rintro (hg | hg)
        · exact .inl hg
        · rcases List.mem_append.mp hg with hg | hg
          · exact .inr hg
          · rw [List.mem_singleton.mp hg]; exact found
      constructor
      · exact hv.size
      · exact fun g hg => hv.has g (mem g hg)
      · exact fun j g hg => ⟨(hv.only j g hg).1, (hv.only j g hg).2.imp_right (List.mem_append_left _)⟩
      · exact fun j hj => hv.same j fun g hg => hj g (List.mem_append_left _ hg)
      · intro g hg
        rcases List.mem_append.mp hg with hg | hg
        · exact hv.known g hg
        · rw [List.mem_singleton.mp hg]
          rcases found with ⟨j, hj⟩ | hown
          · obtain ⟨-, x, _, a, _, _, _, hx⟩ := h.common hj
            exact (h.known hx).mpr (by simp)
          · exact hv.known _ hown
    · rw [ite_eq_right same]
      by_cases zero : view[q] = 0
      · rw [ite_eq_left zero]
        by_cases known : knownAt b (t.answers[facts[i]]?.getD b.size) = true
        · rw [ite_eq_left known, cont]
          refine mark_spec h facts (i + 1) _ ?_ hf
          have other (g j : Nat) (hj : t.owner[g]? = some j) (hg : view[j]? = some (g + 1)) : j ≠ q := by
            rintro rfl
            rw [Array.getElem?_eq_getElem hqv, zero] at hg
            simp at hg
          constructor
          · simpa using hv.size
          · intro g hg
            by_cases e : g = facts[i]
            · subst e; exact ⟨q, hq, by simp [hqv]⟩
            · have : Common t g ∨ g ∈ own := hg.imp_right fun hg => by simpa [e] using hg
              obtain ⟨j, h1, h2⟩ := hv.has g this
              exact ⟨j, h1, by rw [Array.getElem?_set_ne hqv (other g j h1 h2).symm]; exact h2⟩
          · intro j g hg
            rw [Array.getElem?_set] at hg
            split at hg
            · next e =>
              subst e
              obtain rfl : facts[i] = g := by simpa using hg
              exact ⟨hq, .inr (by simp)⟩
            · exact ⟨(hv.only j g hg).1, (hv.only j g hg).2.imp_right (List.mem_append_left _)⟩
          · intro j hj
            have : q ≠ j := by rintro rfl; exact hj facts[i] (by simp) hq
            rw [Array.getElem?_set_ne hqv this]
            exact hv.same j fun g hg => hj g (List.mem_append_left _ hg)
          · intro g hg
            rcases List.mem_append.mp hg with hg | hg
            · exact hv.known g hg
            · rw [List.mem_singleton.mp hg]; exact known
        · rw [ite_eq_right known]
          exact .inl ⟨facts[i], by rw [split]; simp, known⟩
      · rw [ite_eq_right zero]
        obtain ⟨g, hg⟩ : ∃ g, view[q] = g + 1 := ⟨view[q] - 1, by omega⟩
        obtain ⟨owner, found⟩ := hv.only q g (by rw [Array.getElem?_eq_getElem hqv, hg])
        refine .inr ⟨facts[i], by rw [split]; simp, g, found.imp_right (List.mem_append_left _), ?_, owner.trans hq.symm⟩
        rintro rfl
        exact same hg
  · rw [dite_eq_right hi, List.drop_eq_nil_of_le (by simp; omega), List.append_nil]
    exact hv
termination_by facts.size - i

end Incremental.File
