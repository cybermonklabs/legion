module

public import IncrementalFile.Check
public import IncrementalFile.PartsProof

/-! What the table keeps of the questions is right. -/

public section
namespace Incremental.File

@[expose] def factsOf (questions : List Question) : List Fact := questions.flatMap fun q => q.answers.map (Fact.mk q.key)

theorem factsOf_append (qs : List Question) (q : Question) :
    factsOf (qs ++ [q]) = factsOf qs ++ q.answers.map (Fact.mk q.key) := by simp [factsOf]

/-! ## One question -/

/-- These are the places at which the answers start. -/
@[expose] def Places (b : ByteArray) (answers : List (Option Answer)) (places : List Nat) : Prop :=
  places.length = answers.length ∧ ∀ (k : Nat) (a : Option Answer), answers[k]? = some a →
    ∃ p, places[k]? = some p ∧ writeAnswer a <+: rest b p

theorem Places.append {b : ByteArray} {answers : List (Option Answer)} {places : List Nat} (h : Places b answers places)
    {a : Option Answer} {p : Nat} (hp : writeAnswer a <+: rest b p) : Places b (answers ++ [a]) (places ++ [p]) := by
  refine ⟨by simp [h.1], fun k x hx => ?_⟩
  rcases Nat.lt_trichotomy k answers.length with hk | hk | hk
  · rw [List.getElem?_append_left hk] at hx
    obtain ⟨p', h1, h2⟩ := h.2 k x hx
    exact ⟨p', by rw [List.getElem?_append_left (by rw [h.1]; exact hk)]; exact h1, h2⟩
  · subst hk
    simp only [List.getElem?_concat_length, Option.some.injEq] at hx
    subst hx
    exact ⟨p, by rw [← h.1]; simp, hp⟩
  · rw [List.getElem?_eq_none (by simp; omega)] at hx; cases hx

/-- `last` is the last of `xs`, and `x` may come after it. -/
theorem all_before {α : Type} {B : α → α → Prop} (trans : ∀ {x y z}, B x y → B y z → B x z) {xs : List α}
    (sorted : xs.Pairwise B) (x : α) : (∀ p ∈ xs, B p x) ↔ ∀ last, xs.getLast? = some last → B last x := by
  constructor
  · exact fun h last hl => h last (List.mem_of_getLast? hl)
  · intro h p hp
    rcases List.eq_nil_or_concat xs with rfl | ⟨ys, y, rfl⟩
    · cases hp
    · rw [List.concat_eq_append] at *
      have hy := h y (by simp)
      rcases List.mem_append.mp hp with hp | hp
      · exact trans ((List.pairwise_append.mp sorted).2.2 p hp y (by simp)) hy
      · rw [List.mem_singleton.mp hp]; exact hy

namespace Reads
variable {b : ByteArray}

theorem answers : Reads b Read.answers (writeList writeAnswer) (·.Pairwise answerBefore)
    fun _ as s => Places b as s.1.reverse := by
  have l := list (b := b) (w := writeAnswer) (P := fun before a => (∀ p ∈ before, answerBefore p a) ∧ True)
    (I := fun as (s : List Nat × Option (Option Answer)) =>
      Places b as s.1.reverse ∧ s.2 = as.getLast? ∧ as.Pairwise answerBefore)
    (r := fun (places, last) => .bind .here fun place => .bind .answer fun answer =>
      .bind (.guard (last.all fun last => answerLess last answer)) fun _ => .pure (place :: places, some answer))
    (fun before s hs => {
      sound := fun {i y j} h => by
        obtain ⟨places, last⟩ := s
        obtain ⟨h1, h2, h3⟩ := hs
        simp only at h1 h2 h
        unfold Read.bind Read.here at h
        dsimp only at h
        split at h
        · cases h
        · next a m ha =>
          obtain ⟨_, hw, rfl, _, rfl⟩ := answer.sound ha
          unfold Read.guard at h
          split at h
          · cases h
          · next u n hu =>
            split at hu
            · next ok =>
              simp only [Read.pure, Option.some.injEq, Prod.mk.injEq] at hu h
              obtain ⟨-, rfl⟩ := hu
              obtain ⟨rfl, rfl⟩ := h
              have before' : ∀ p ∈ before, answerBefore p a := (all_before (B := answerBefore) answerBefore.trans h3 a).mpr fun l hl => by
                rw [h2, hl] at ok
                exact (answerLess_iff ..).mp (by simpa using ok)
              refine ⟨a, hw, rfl, ⟨before', trivial⟩, ?_, by simp, ?_⟩
              · simpa using h1.append hw
              · exact List.pairwise_append.mpr ⟨h3, by simp, by simpa using before'⟩
            · cases hu
      complete := fun {i a} hw hP => by
        obtain ⟨places, last⟩ := s
        obtain ⟨h1, h2, h3⟩ := hs
        simp only at h1 h2
        obtain ⟨_, ha, e⟩ := answer.complete hw trivial
        rw [e] at ha
        refine ⟨(i :: places, some a), ?_, ?_, by simp, ?_⟩
        · unfold Read.bind Read.here
          dsimp only
          rw [ha]
          have ok : (last.all fun last => answerLess last a) = true := by
            rw [h2]
            cases hl : before.getLast? with
            | none => rfl
            | some l => simpa using (answerLess_iff ..).mpr (hP.1 l (List.mem_of_getLast? hl))
          simp [Read.guard, ok, Read.pure]
        · simpa using h1.append hw
        · exact List.pairwise_append.mpr ⟨h3, by simp, by simpa using hP.1⟩ })
    ([], none) ⟨⟨rfl, by simp⟩, rfl, by simp⟩
  refine l.iso (fun _ as _ _ hC h => ⟨as, rfl, ((chain_iff ..).mp hC).2.1, h.1⟩) fun as h =>
    ⟨as, rfl, (chain_iff ..).mpr ⟨by simp, h, by simp⟩, fun _ _ _ h => h.1⟩

end Reads

theorem knownAt_iff {b : ByteArray} {a : Option Answer} {p : Nat} (h : writeAnswer a <+: rest b p) :
    knownAt b p = true ↔ a ≠ none := by
  have hp : p < b.size := by
    have := h.length_le
    rw [length_rest] at this
    have : 0 < (writeAnswer a).length := by rcases a with _ | _ | a <;> simp [writeAnswer]
    omega
  unfold knownAt
  rw [dite_eq_left hp]
  rw [rest_lt hp] at h
  rcases a with _ | _ | a <;> rw [writeAnswer, List.cons_prefix_cons] at h <;> simp [← h.1]

/-- What the file may hold after the key `last`. -/
@[expose] def Question.Fits (last : Option Key) (q : Question) : Prop :=
  (∀ l, last = some l → l.Before q.key) ∧ q.answers.Pairwise answerBefore ∧
    ∀ place, q.today = some place → ∃ a, q.answers[place]? = some (some a)

@[expose] def Question.todayNumber (q : Question) : Nat := q.today.elim 0 (· + 1)

theorem Reads.question (b : ByteArray) (last : Option Key) : Reads b (Read.question last) writeQuestion
    (Question.Fits last) fun _ q y => y.1 = q.key ∧ Places b q.answers y.2.1.reverse ∧ y.2.2 = q.todayNumber where
  sound {i y j} h := by
    unfold Read.question at h
    simp only [Read.bind] at h
    split at h
    · cases h
    · next key m hk =>
      obtain ⟨_, hw, rfl, _, rfl⟩ := Reads.key.sound hk
      unfold Read.guard at h
      split at h
      · cases h
      · next u n hu =>
        split at hu
        · next ok =>
          simp only [Read.pure, Option.some.injEq, Prod.mk.injEq] at hu h
          obtain ⟨-, rfl⟩ := hu
          split at h
          · cases h
          · next places l ha =>
            obtain ⟨as, hwa, rfl, sorted, hp⟩ := Reads.answers.sound ha
            split at h
            · cases h
            · next today l ht =>
              obtain ⟨_, hwt, rfl, _, rfl⟩ := Reads.nat.sound ht
              split at h
              · cases h
              · next u l hl =>
                split at hl
                · next known =>
                  simp only [Option.some.injEq, Prod.mk.injEq] at hl h
                  obtain ⟨-, rfl⟩ := hl
                  obtain ⟨rfl, rfl⟩ := h
                  let q : Question := ⟨key, as, if today = 0 then none else some (today - 1)⟩
                  have number : q.todayNumber = today := by
                    unfold Question.todayNumber
                    by_cases h0 : today = 0
                    · simp [q, h0]
                    · simp [q, h0]; omega
                  have e : writeQuestion q = writeKey key ++ (writeList writeAnswer as ++ writeNat today) := by
                    unfold writeQuestion writeKey
                    rw [show (q.today.elim 0 (· + 1)) = today from number]
                    simp [q]
                  refine ⟨q, ?_, ?_, ⟨?_, sorted, ?_⟩, rfl, hp, number.symm⟩
                  · rw [e]
                    exact append_prefix.mpr ⟨hw, append_prefix.mpr ⟨hwa, hwt⟩⟩
                  · rw [e]; simp [Nat.add_assoc]
                  · rintro l rfl
                    exact (Key.less_iff ..).mp (by simpa using ok)
                  · intro place hplace
                    have h0 : today ≠ 0 := by rintro rfl; simp [q] at hplace
                    have : place = today - 1 := by simpa [q, h0, eq_comm] using hplace
                    subst this
                    have known := known.resolve_left h0
                    obtain ⟨p, hp1, hp2⟩ := (Option.any_eq_true ..).mp known
                    have : today - 1 < as.length := by
                      rw [← hp.1]
                      exact (List.getElem?_eq_some_iff.mp hp1).1
                    obtain ⟨p', hp1', hp2'⟩ := hp.2 _ _ (List.getElem?_eq_getElem this)
                    rw [hp1] at hp1'
                    cases hp1'
                    have ne := (knownAt_iff hp2').mp hp2
                    obtain ⟨a, ha⟩ := Option.ne_none_iff_exists'.mp ne
                    exact ⟨a, by rw [List.getElem?_eq_getElem this, ha]⟩
                · cases hl
        · cases hu
  complete {i q} hw hP := by
    obtain ⟨before, sorted, known⟩ := hP
    have e : writeQuestion q = writeKey q.key ++ (writeList writeAnswer q.answers ++ writeNat q.todayNumber) := by
      simp [writeQuestion, writeKey, Question.todayNumber]
    rw [e] at hw
    obtain ⟨h1, hw⟩ := append_prefix.mp hw
    obtain ⟨h2, h3⟩ := append_prefix.mp hw
    obtain ⟨_, hk, ek⟩ := Reads.key.complete h1 trivial
    rw [ek] at hk
    obtain ⟨⟨places, l⟩, ha, hp⟩ := Reads.answers.complete h2 sorted
    obtain ⟨_, ht, et⟩ := Reads.nat.complete h3 trivial
    rw [et] at ht
    refine ⟨(q.key, places, q.todayNumber), ?_, rfl, hp, rfl⟩
    have ok : (last.all fun last => last.less q.key) = true := by
      cases last with
      | none => rfl
      | some l => simpa using (Key.less_iff ..).mpr (before l rfl)
    have known : q.todayNumber = 0 ∨ (places.reverse[q.todayNumber - 1]?).any (knownAt b) = true := by
      cases today : q.today with
      | none => left; simp [Question.todayNumber, today]
      | some place =>
        right
        obtain ⟨a, ha⟩ := known place today
        obtain ⟨p, hp1, hp2⟩ := hp.2 _ _ ha
        have : q.todayNumber - 1 = place := by simp [Question.todayNumber, today]
        rw [this, hp1]
        simpa using (knownAt_iff hp2).mpr (by simp)
    unfold Read.question
    simp only [Read.bind, hk, Read.guard, ok, ite_true, Read.pure, ha, ht, known]
    rw [e]
    simp [Nat.add_assoc]

/-! ## All questions -/

structure TableOf (b : ByteArray) (qs : List Question) (t : Table) : Prop where
  n_starts : t.starts.size = qs.length
  n_owner : t.owner.size = (factsOf qs).length
  n_answers : t.answers.size = (factsOf qs).length
  n_common : t.common.size = qs.length
  start : ∀ (i : Nat) (q : Question), qs[i]? = some q → ∃ p, t.starts[i]? = some p ∧ writeKey q.key <+: rest b p
  fact : ∀ (f : Nat) (x : Fact), (factsOf qs)[f]? = some x → ∃ i q p, t.owner[f]? = some i ∧
    qs[i]? = some q ∧ q.key = x.key ∧ t.answers[f]? = some p ∧ writeAnswer x.answer <+: rest b p
  noCommon : ∀ (i : Nat) (q : Question), qs[i]? = some q → q.today = none → t.common[i]? = some 0
  common : ∀ (i : Nat) (q : Question) place, qs[i]? = some q → q.today = some place → ∃ g a, q.answers[place]? = some (some a) ∧
    t.common[i]? = some (g + 1) ∧ t.owner[g]? = some i ∧ (factsOf qs)[g]? = some ⟨q.key, some a⟩

/-- The table with one question more. -/
@[expose] def Table.add (t : Table) (start : Nat) (places : List Nat) (today : Nat) : Table where
  starts := t.starts.push start
  owner := places.foldl (fun owner _ => owner.push t.starts.size) t.owner
  answers := places.reverse.foldl (fun answers place => answers.push place) t.answers
  common := t.common.push (if today = 0 then 0 else t.owner.size + today)

theorem push_places (places : List Nat) (xs : Array Nat) :
    places.foldl (fun xs place => xs.push place) xs = xs ++ places.toArray := by
  induction places generalizing xs with
  | nil => simp
  | cons p ps ih => rw [List.foldl_cons, ih]; simp

theorem push_same (places : List Nat) (q : Nat) (xs : Array Nat) :
    places.foldl (fun xs _ => xs.push q) xs = xs ++ Array.replicate places.length q := by
  induction places generalizing xs with
  | nil => simp
  | cons p ps ih =>
    rw [List.foldl_cons, ih]
    apply Array.toList_inj.mp
    simp [List.replicate_succ]

theorem TableOf.add {b : ByteArray} {qs : List Question} {t : Table} (h : TableOf b qs t) {q : Question} {start : Nat}
    {places : List Nat} (hs : writeKey q.key <+: rest b start) (hp : Places b q.answers places.reverse)
    (known : ∀ place, q.today = some place → ∃ a, q.answers[place]? = some (some a)) :
    TableOf b (qs ++ [q]) (t.add start places q.todayNumber) := by
  have n : places.length = q.answers.length := by simpa using hp.1
  have owner : (t.add start places q.todayNumber).owner = t.owner ++ Array.replicate places.length qs.length := by
    unfold Table.add; rw [push_same, h.n_starts]
  have answers : (t.add start places q.todayNumber).answers = t.answers ++ places.reverse.toArray := by
    unfold Table.add; rw [push_places]
  have old_or_new {i : Nat} {x : Question} (hx : (qs ++ [q])[i]? = some x) :
      i < qs.length ∧ qs[i]? = some x ∨ i = qs.length ∧ x = q := by
    rcases Nat.lt_trichotomy i qs.length with hi | hi | hi
    · exact .inl ⟨hi, by rwa [List.getElem?_append_left hi] at hx⟩
    · subst hi; exact .inr ⟨rfl, by simpa [eq_comm] using hx⟩
    · rw [List.getElem?_eq_none (by simp; omega)] at hx; cases hx
  have keeps {i : Nat} {x : Question} (hx : qs[i]? = some x) : (qs ++ [q])[i]? = some x := by
    rw [List.getElem?_append_left (List.getElem?_eq_some_iff.mp hx).1]; exact hx
  have keepsOwner {f i : Nat} (hf : t.owner[f]? = some i) :
      (t.add start places q.todayNumber).owner[f]? = some i := by
    rw [owner, Array.getElem?_append_left (Array.getElem?_eq_some_iff.mp hf).1]; exact hf
  constructor
  · simp [Table.add, h.n_starts]
  · rw [owner, factsOf_append]; simp [h.n_owner, n]
  · rw [answers, factsOf_append]; simp [h.n_answers, n]
  · simp [Table.add, h.n_common]
  · intro i x hx
    rcases old_or_new hx with ⟨hi, hx⟩ | ⟨rfl, rfl⟩
    · obtain ⟨p, h1, h2⟩ := h.start i x hx
      exact ⟨p, by unfold Table.add; rw [Array.getElem?_push_lt (by rw [h.n_starts]; exact hi)]; simpa [Array.getElem?_eq_getElem (h.n_starts ▸ hi)] using h1, h2⟩
    · exact ⟨start, by simp [Table.add, ← h.n_starts], hs⟩
  · intro f x hx
    rw [factsOf_append] at hx
    by_cases hf : f < (factsOf qs).length
    · rw [List.getElem?_append_left hf] at hx
      obtain ⟨i, y, p, h1, h2, h3, h4, h5⟩ := h.fact f x hx
      exact ⟨i, y, p, keepsOwner h1, keeps h2, h3,
        by rw [answers, Array.getElem?_append_left (by rw [h.n_answers]; exact hf)]; exact h4, h5⟩
    · rw [List.getElem?_append_right (by omega), List.getElem?_map, Option.map_eq_some_iff] at hx
      obtain ⟨a, ha, rfl⟩ := hx
      obtain ⟨p, hp1, hp2⟩ := hp.2 _ _ ha
      have hk : f - (factsOf qs).length < places.length := by rw [n]; exact (List.getElem?_eq_some_iff.mp ha).1
      refine ⟨qs.length, q, p, ?_, by simp, rfl, ?_, hp2⟩
      · rw [owner, Array.getElem?_append_right (by rw [h.n_owner]; omega), h.n_owner]
        simp [hk]
      · rw [answers, Array.getElem?_append_right (by rw [h.n_answers]; omega), h.n_answers]
        simpa using hp1
  · intro i x hx none
    rcases old_or_new hx with ⟨hi, hx⟩ | ⟨rfl, rfl⟩
    · have := h.noCommon i x hx none
      unfold Table.add
      rw [Array.getElem?_push, ite_eq_right (by rw [h.n_common]; omega)]
      exact this
    · simp [Table.add, ← h.n_common, Question.todayNumber, none]
  · intro i x place hx some
    rcases old_or_new hx with ⟨hi, hx⟩ | ⟨rfl, rfl⟩
    · obtain ⟨g, a, h1, h2, h3, h4⟩ := h.common i x place hx some
      refine ⟨g, a, h1, ?_, keepsOwner h3, ?_⟩
      · unfold Table.add
        rw [Array.getElem?_push, ite_eq_right (by rw [h.n_common]; omega)]
        exact h2
      · rw [factsOf_append, List.getElem?_append_left (List.getElem?_eq_some_iff.mp h4).1]; exact h4
    · obtain ⟨a, ha⟩ := known place some
      have hk : place < places.length := by rw [n]; exact (List.getElem?_eq_some_iff.mp ha).1
      refine ⟨t.owner.size + place, a, ha, ?_, ?_, ?_⟩
      · simp [Table.add, ← h.n_common, Question.todayNumber, some, Nat.add_assoc]
      · rw [owner, Array.getElem?_append_right (by omega)]; simp [hk]
      · rw [factsOf_append, h.n_owner, List.getElem?_append_right (by omega)]
        simp [ha]

/-- One turn of `tableFrom`. -/
@[expose] def tableStep (s : Option Key × Table) : Read (Option Key × Table) := fun b i =>
  match Read.question s.1 b i with
  | none => none
  | some ((key, places, today), j) => some ((some key, s.2.add i places today), j)

theorem tableFrom_eq (b : ByteArray) : ∀ (n i : Nat) (last : Option Key) (t : Table),
    tableFrom b n i last t.starts t.owner t.answers t.common =
      (Read.times tableStep n (last, t) b i).map fun (s, j) => (s.2, j)
  | 0, _, _, _ => rfl
  | n + 1, i, last, t => by
    rw [tableFrom, Read.times]
    rcases h : Read.question last b i with _ | ⟨⟨key, places, today⟩, j⟩
    · have step : tableStep (last, t) b i = none := by simp [tableStep, h]
      dsimp only; rw [step]; rfl
    · have step : tableStep (last, t) b i = some ((some key, t.add i places today), j) := by simp [tableStep, h]
      dsimp only; rw [step]; exact tableFrom_eq b n j (some key) (t.add i places today)

theorem Reads.table (b : ByteArray) : Reads b Read.table (writeList writeQuestion)
    (fun qs => qs.Pairwise (fun p q => p.key.Before q.key) ∧ (∀ q ∈ qs, q.answers.Pairwise answerBefore) ∧
      ∀ q ∈ qs, ∀ place, q.today = some place → ∃ a, q.answers[place]? = some (some a)) fun _ qs t => TableOf b qs t := by
  have l := Reads.list (b := b) (r := tableStep) (w := writeQuestion)
    (P := fun before q => (∀ p ∈ before, p.key.Before q.key) ∧ q.answers.Pairwise answerBefore ∧
      ∀ place, q.today = some place → ∃ a, q.answers[place]? = some (some a))
    (I := fun qs s => s.1 = qs.getLast?.map (·.key) ∧ qs.Pairwise (fun p q => p.key.Before q.key) ∧ TableOf b qs s.2)
    (fun before s hs => by
      obtain ⟨last, t⟩ := s
      obtain ⟨h1, h2, h3⟩ := hs
      dsimp only at h1 h3
      have fits (q : Question) : (∀ l, last = some l → l.Before q.key) ↔ ∀ p ∈ before, p.key.Before q.key := by
        rw [all_before (B := fun p q : Question => p.key.Before q.key) Key.Before.trans h2 q, h1]
        constructor
        · exact fun h l hl => h l.key (by simp [hl])
        · intro h l hl
          obtain ⟨p, hp, rfl⟩ := Option.map_eq_some_iff.mp hl
          exact h p hp
      constructor
      · intro i y j h
        unfold tableStep at h
        dsimp only at h
        split at h
        · cases h
        · next key places today m hq =>
          obtain ⟨q, hw, rfl, ⟨f1, f2, f3⟩, rfl, hp, rfl⟩ := (Reads.question b last).sound hq
          simp only [Option.some.injEq, Prod.mk.injEq] at h
          obtain ⟨rfl, rfl⟩ := h
          have before' := (fits q).mp f1
          refine ⟨q, hw, rfl, ⟨before', f2, f3⟩, by simp, ?_, ?_⟩
          · exact List.pairwise_append.mpr ⟨h2, by simp, by simpa using before'⟩
          · refine h3.add ?_ hp f3
            have : writeKey q.key ++ (writeList writeAnswer q.answers ++ writeNat q.todayNumber) <+: rest b i := by
              simpa [writeQuestion, writeKey, Question.todayNumber] using hw
            exact (append_prefix.mp this).1
      · intro i q hw hP
        obtain ⟨⟨key, places, today⟩, hq, h4, h5, h6⟩ := (Reads.question b last).complete hw
          ⟨(fits q).mpr hP.1, hP.2.1, hP.2.2⟩
        dsimp only at h4 h5 h6
        subst h4 h6
        refine ⟨(some q.key, t.add i places q.todayNumber), by simp [tableStep, hq], by simp, ?_, ?_⟩
        · exact List.pairwise_append.mpr ⟨h2, by simp, by simpa using hP.1⟩
        · refine h3.add ?_ h5 hP.2.2
          have : writeKey q.key ++ (writeList writeAnswer q.answers ++ writeNat q.todayNumber) <+: rest b i := by
            simpa [writeQuestion, writeKey, Question.todayNumber] using hw
          exact (append_prefix.mp this).1)
    (none, {}) ⟨rfl, by simp, by constructor <;> simp [factsOf]⟩
  have conv : ∀ i, Read.table b i = (Read.list tableStep (none, {}) b i).map fun (s, j) => (s.2, j) := by
    intro i
    unfold Read.table Read.list Read.bind
    split
    · rfl
    · next n j _ => exact tableFrom_eq b n j none {}
  constructor
  · intro i y j h
    rw [conv, Option.map_eq_some_iff] at h
    obtain ⟨⟨s, j'⟩, hs, e⟩ := h
    cases e
    obtain ⟨qs, hw, rfl, hC, hI⟩ := l.sound hs
    have c := (Reads.chain_iff ..).mp hC
    exact ⟨qs, hw, rfl, ⟨c.2.1, fun q hq => (c.2.2 q hq).1, fun q hq => (c.2.2 q hq).2⟩, hI.2.2⟩
  · intro i qs hw hP
    obtain ⟨s, hs, hI⟩ := l.complete hw ((Reads.chain_iff ..).mpr ⟨by simp, hP.1, fun q hq => ⟨hP.2.1 q hq, hP.2.2 q hq⟩⟩)
    exact ⟨s.2, by rw [conv, hs]; rfl, hI.2.2⟩

end Incremental.File
