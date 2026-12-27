module

public import IncrementalFile.ReadProof

/-! The readers of the parts of a file, and the tests of order. -/

public section
namespace Incremental.File

/-! ## Increasing numbers -/

/-- Increasing, the first at least `least`, and each less than `limit`. -/
def Rising (limit : Nat) : Nat → List Nat → Prop
  | _, [] => True
  | least, n :: ns => least ≤ n ∧ n < limit ∧ Rising limit (n + 1) ns

theorem rising_iff {limit : Nat} : ∀ (ns : List Nat) (least : Nat),
    Rising limit least ns ↔ (∀ n ∈ ns, least ≤ n ∧ n < limit) ∧ ns.Pairwise (· < ·)
  | [], _ => by simp [Rising]
  | n :: ns, least => by
    unfold Rising
    rw [rising_iff ns (n + 1)]
    simp only [List.mem_cons, forall_eq_or_imp, List.pairwise_cons]
    constructor
    · rintro ⟨h1, h2, h3, h4⟩
      exact ⟨⟨⟨h1, h2⟩, fun m hm => ⟨by have := (h3 m hm).1; omega, (h3 m hm).2⟩⟩, fun m hm => (h3 m hm).1, h4⟩
    · rintro ⟨⟨⟨h1, h2⟩, h3⟩, h4, h5⟩
      exact ⟨h1, h2, fun m hm => ⟨h4 m hm, (h3 m hm).2⟩, h5⟩

theorem numbers_iff {limit : Nat} {ns : Array Nat} : Numbers limit ns ↔ Rising limit 0 ns.toList := by
  rw [rising_iff]
  unfold Numbers
  constructor
  · exact fun ⟨h1, h2⟩ => ⟨fun n hn => ⟨Nat.zero_le n, h2 n (by simpa using hn)⟩, h1⟩
  · exact fun ⟨h1, h2⟩ => ⟨h2, fun n hn => (h1 n (by simpa using hn)).2⟩

/-- The short way for a number of one byte gives what the long way gives. -/
theorem numbersFrom_succ (b : ByteArray) (limit n i least : Nat) (out : Array Nat) :
    Read.numbersFrom b limit (n + 1) i least out = match Read.nat b i with
      | none => none
      | some (gap, j) =>
        if least + gap < limit then Read.numbersFrom b limit n j (least + gap + 1) (out.push (least + gap)) else none := by
  rw [Read.numbersFrom]
  unfold Read.nat
  split
  · next hi =>
    dsimp only
    split
    · next low => rw [Read.natFrom, dite_eq_left hi]; simp [low]
    · rfl
  · next hi => rw [Read.natFrom, dite_eq_right hi]

theorem numbersFrom_sound {b : ByteArray} {limit : Nat} : ∀ {n i least : Nat} {out y : Array Nat} {j : Nat},
    Read.numbersFrom b limit n i least out = some (y, j) → ∃ ns : List Nat, writeFrom least ns <+: rest b i ∧
      j = i + (writeFrom least ns).length ∧ ns.length = n ∧ Rising limit least ns ∧ y = out ++ ns.toArray
  | 0, i, least, out, y, j, h => by
    simp only [Read.numbersFrom, Option.some.injEq, Prod.mk.injEq] at h
    exact ⟨[], List.nil_prefix, by simp [writeFrom, h.2], rfl, trivial, by simp [h.1]⟩
  | n + 1, i, least, out, y, j, h => by
    rw [numbersFrom_succ] at h
    split at h
    · cases h
    · next gap m hm =>
      obtain ⟨_, hw, rfl, _, rfl⟩ := Reads.nat.sound hm
      split at h
      · next hl =>
        obtain ⟨ns, hws, rfl, rfl, hr, rfl⟩ := numbersFrom_sound h
        refine ⟨(least + gap) :: ns, ?_, ?_, rfl, ⟨by omega, hl, hr⟩, by simp⟩
        · unfold writeFrom
          rw [Nat.add_sub_cancel_left]
          exact append_prefix.mpr ⟨hw, hws⟩
        · rw [writeFrom, Nat.add_sub_cancel_left, List.length_append, Nat.add_assoc]
      · cases h

theorem numbersFrom_complete {b : ByteArray} {limit : Nat} : ∀ {ns : List Nat} {i least : Nat} {out : Array Nat},
    writeFrom least ns <+: rest b i → Rising limit least ns →
      Read.numbersFrom b limit ns.length i least out = some (out ++ ns.toArray, i + (writeFrom least ns).length)
  | [], i, least, out, _, _ => by simp [Read.numbersFrom, writeFrom]
  | m :: ns, i, least, out, hw, ⟨h1, h2, h3⟩ => by
    unfold writeFrom at hw
    obtain ⟨hw1, hw2⟩ := append_prefix.mp hw
    obtain ⟨_, hm, rfl⟩ := Reads.nat.complete hw1 trivial
    rw [List.length_cons, numbersFrom_succ, hm]
    have e : least + (m - least) = m := by omega
    dsimp only
    rw [e, ite_eq_left h2, numbersFrom_complete hw2 h3, writeFrom]
    simp [Nat.add_assoc]

theorem Reads.numbers (b : ByteArray) (limit : Nat) :
    ReadsBack b (Read.numbers limit) writeNumbers (Numbers limit) where
  sound {i y l} h := by
    unfold Read.numbers at h
    split at h
    · cases h
    · next n j hn =>
      obtain ⟨_, hw, rfl, _, rfl⟩ := Reads.nat.sound hn
      obtain ⟨ns, hws, rfl, rfl, hr, rfl⟩ := numbersFrom_sound h
      have e : Array.emptyWithCapacity (min ns.length (b.size - (i + (writeNat ns.length).length))) ++ ns.toArray =
        ns.toArray := by simp
      rw [e]
      refine ⟨ns.toArray, ?_, ?_, numbers_iff.mpr hr, rfl⟩
      · exact append_prefix.mpr ⟨by simpa using hw, by simpa using hws⟩
      · simp [writeNumbers, Nat.add_assoc]
  complete {i ns} hw hN := by
    unfold writeNumbers at hw
    obtain ⟨hw1, hw2⟩ := append_prefix.mp hw
    obtain ⟨_, hn, rfl⟩ := Reads.nat.complete hw1 trivial
    refine ⟨ns, ?_, rfl⟩
    unfold Read.numbers
    rw [hn]
    dsimp only
    rw [← Array.length_toList, numbersFrom_complete (by simpa using hw2) (numbers_iff.mp hN)]
    simp [writeNumbers, Nat.add_assoc]

/-! ## Order -/

theorem lessFrom_iff (a b : ByteArray) (i : Nat) : lessFrom a b i = true ↔ rest a i < rest b i := by
  unfold lessFrom
  split
  · next hb =>
    rw [rest_lt hb]
    split
    · next ha =>
      rw [rest_lt ha, List.cons_lt_cons_iff]
      split
      · next h => simp [h]
      · next h =>
        split
        · next h' =>
          have ne : a[i] ≠ b[i] := fun e => by rw [e] at h'; exact absurd h' (UInt8.lt_irrefl _)
          simp [h, ne]
        · next h' =>
          have e : a[i] = b[i] := UInt8.le_antisymm (UInt8.not_lt.mp h') (UInt8.not_lt.mp h)
          rw [lessFrom_iff a b (i + 1)]
          simp [e, UInt8.lt_irrefl]
    · next ha => rw [rest_ge ha]; simp
  · next hb => rw [rest_ge hb]; simp
termination_by b.size - i

theorem Key.less_iff (a b : Key) : a.less b = true ↔ a.Before b := by
  have irrefl : ∀ c : ByteArray, ¬bytesBefore c c := fun c => List.lt_irrefl _
  unfold Key.less Key.Before
  split
  · next h =>
    rw [lessFrom_iff]
    constructor
    · exact fun h' => .inr ⟨h, h'⟩
    · rintro (h' | ⟨_, h'⟩)
      · rw [h] at h'; exact absurd h' (irrefl _)
      · exact h'
  · next h =>
    rw [lessFrom_iff]
    constructor
    · exact .inl
    · rintro (h' | ⟨h', _⟩)
      · exact h'
      · exact absurd h' h

theorem Key.Before.trans {a b c : Key} (h : a.Before b) (h' : b.Before c) : a.Before c := by
  rcases h with h | ⟨e, h⟩ <;> rcases h' with h' | ⟨e', h'⟩
  · exact .inl (List.lt_trans h h')
  · exact .inl (e' ▸ h)
  · exact .inl (e ▸ h')
  · exact .inr ⟨e.trans e', List.lt_trans h h'⟩

theorem Key.Before.ne {a b : Key} (h : a.Before b) : a ≠ b := by
  rintro rfl
  rcases h with h | ⟨_, h⟩ <;> exact List.lt_irrefl _ h

theorem answerLess_iff (a b : Option Answer) : answerLess a b = true ↔ answerBefore a b := by
  rcases a with _ | _ | a <;> rcases b with _ | _ | b <;> simp [answerLess, answerBefore]
  exact lessFrom_iff a b 0

theorem answerBefore.trans {a b c : Option Answer} (h : answerBefore a b) (h' : answerBefore b c) : answerBefore a c := by
  rcases a with _ | _ | a <;> rcases b with _ | _ | b <;> rcases c with _ | _ | c <;> simp_all [answerBefore]
  exact List.lt_trans h h'

theorem answerBefore.ne {a b : Option Answer} (h : answerBefore a b) : a ≠ b := by
  rintro rfl
  rcases a with _ | _ | a
  · exact h
  · exact h
  · exact List.lt_irrefl _ h

/-! ## The parts -/

namespace Reads
variable {b : ByteArray}

/-- `bind` where the first reader gives what is written. -/
theorem bindBack {α γ δ : Type} {r : Read α} {k : α → Read δ} {w : α → List UInt8} {P : α → Prop}
    {w' : α → γ → List UInt8} {P' : α → γ → Prop} {R' : α → Nat → γ → δ → Prop} (hr : ReadsBack b r w P)
    (hk : ∀ x, P x → Reads b (k x) (w' x) (P' x) (R' x)) :
    Reads b (.bind r k) (fun p : α × γ => w p.1 ++ w' p.1 p.2) (fun p => P p.1 ∧ P' p.1 p.2)
      (fun i p z => R' p.1 (i + (w p.1).length) p.2 z) :=
  bind hr fun _ x _ _ hP e => e ▸ hk x hP

/-- `bind` where the last thing is to make `f x` of what is read. -/
theorem bindMake {α δ : Type} {r : Read α} {w : α → List UInt8} {P : α → Prop} (hr : ReadsBack b r w P) (f : α → δ) :
    Reads b (.bind r fun x => .pure (f x)) w P (fun _ x y => y = f x) where
  sound h := by
    obtain ⟨⟨x, y⟩, hw, hj, ⟨hP, e⟩, h⟩ := (bindBack hr fun x _ => pure (f x)).sound h
    exact ⟨x, by simpa using hw, by simpa using hj, hP, h.trans e⟩
  complete {i x} hw hP := by
    obtain ⟨y, hy, e⟩ := (bindBack hr fun x _ => pure (f x)).complete (x := (x, f x)) (by simpa using hw) ⟨hP, rfl⟩
    exact ⟨y, by simpa using hy, e⟩

/-- A part made of others: how they make it, and how it comes apart. -/
theorem made {α γ : Type} {r : Read γ} {w : α → List UInt8} {P : α → Prop} {f : α → γ} {w' : γ → List UInt8}
    {P' : γ → Prop} (h : Reads b r w P fun _ x y => y = f x) (g : γ → α) (fg : ∀ y, f (g y) = y)
    (hw : ∀ x, w' (f x) = w x) (hP : ∀ x, P' (f x) ↔ P x) : ReadsBack b r w' P' :=
  h.iso (fun _ x _ _ hx e => ⟨f x, hw x, (hP x).mpr hx, e⟩) fun y hy =>
    ⟨g y, by rw [← hw, fg], (hP _).mp (by rwa [fg]), fun _ _ _ e => by rw [e, fg]⟩

theorem facts (b : ByteArray) (sets limit : Nat) : ReadsBack b (Read.facts sets limit) writeFacts
    fun named => Numbers sets named.sets ∧ Numbers limit named.facts := by
  have h := bindBack (numbers b sets) fun s _ => bindMake (numbers b limit) (Facts.mk s)
  exact made (f := fun p : Array Nat × Array Nat => Facts.mk p.1 p.2) h (fun named => (named.sets, named.facts))
    (fun _ => rfl) (fun _ => rfl) (fun _ => Iff.rfl)

/-- How a key is written. -/
@[expose] def _root_.Incremental.File.writeKey (key : Key) : List UInt8 := writeBytes key.kind ++ writeBytes key.body

theorem key : ReadsBack b Read.key writeKey := by
  have h := bindBack (b := b) bytes fun kind _ => bindMake bytes (Key.mk kind)
  exact made (f := fun p : ByteArray × ByteArray => Key.mk p.1 p.2) h (fun key => (key.kind, key.body))
    (fun _ => rfl) (fun _ => rfl) (fun _ => by simp)

/-- What a reader does that goes by its first byte. -/
theorem tag_sound {δ : Type} {k : UInt8 → Read δ} {i j : Nat} {y : δ} (h : Read.bind Read.byte k b i = some (y, j)) :
    ∃ c, [c] <+: rest b i ∧ k c b (i + 1) = some (y, j) := by
  unfold Read.bind at h
  split at h
  · cases h
  · next c m hc =>
    obtain ⟨_, hw, rfl, _, rfl⟩ := byte.sound hc
    exact ⟨c, hw, h⟩

theorem tag_complete {δ : Type} {k : UInt8 → Read δ} {i : Nat} {c : UInt8} (h : [c] <+: rest b i) :
    Read.bind Read.byte k b i = k c b (i + 1) := by
  obtain ⟨_, hc, rfl⟩ := byte.complete h trivial
  unfold Read.bind
  rw [hc]
  rfl

theorem answer : ReadsBack b Read.answer writeAnswer where
  sound {i y j} h := by
    obtain ⟨tag, hw, h⟩ := tag_sound h
    split at h
    · next e =>
      simp only [Read.pure, Option.some.injEq, Prod.mk.injEq] at h
      subst e; exact ⟨none, hw, h.2.symm, trivial, h.1.symm⟩
    split at h
    · next e =>
      simp only [Read.pure, Option.some.injEq, Prod.mk.injEq] at h
      subst e; exact ⟨some .absent, hw, h.2.symm, trivial, h.1.symm⟩
    split at h
    · next e =>
      subst e
      obtain ⟨x, hx, rfl, _, rfl⟩ := (bindMake bytes fun b => some (Answer.is b)).sound h
      exact ⟨some (.is x), append_prefix (v := [2]).mpr ⟨hw, hx⟩, by simp [writeAnswer, Nat.add_assoc, Nat.add_comm 1],
        trivial, rfl⟩
    · cases h
  complete {i x} hw _ := by
    refine ⟨x, ?_, rfl⟩
    unfold Read.answer
    rcases x with _ | _ | x
    · rw [tag_complete (c := 0) hw]; rfl
    · rw [tag_complete (c := 1) hw]; rfl
    · obtain ⟨h1, h2⟩ := append_prefix (v := [2]).mp hw
      obtain ⟨_, h', rfl⟩ := (bindMake bytes fun b => some (Answer.is b)).complete h2 trivial
      rw [tag_complete h1]
      refine Eq.trans h' ?_
      simp [writeAnswer, Nat.add_assoc, Nat.add_comm 1]

theorem complete' : ReadsBack b Read.complete fun c => [if c then 1 else 0] where
  sound {i y j} h := by
    obtain ⟨tag, hw, h⟩ := tag_sound h
    split at h
    · next e =>
      simp only [Read.pure, Option.some.injEq, Prod.mk.injEq] at h
      subst e; exact ⟨true, hw, h.2.symm, trivial, h.1.symm⟩
    split at h
    · next e =>
      simp only [Read.pure, Option.some.injEq, Prod.mk.injEq] at h
      subst e; exact ⟨false, hw, h.2.symm, trivial, h.1.symm⟩
    · cases h
  complete {i c} hw _ := by
    refine ⟨c, ?_, rfl⟩
    unfold Read.complete
    rw [tag_complete hw]
    cases c <;> rfl

theorem record (b : ByteArray) (sets limit : Nat) : ReadsBack b (Read.record sets limit) writeRecord
    fun r => Numbers sets r.notes.sets ∧ Numbers limit r.notes.facts := by
  have h := bindBack (b := b) complete' fun c _ => bindBack bytes fun result _ =>
    bindMake (facts b sets limit) (Record.mk c result)
  exact made (f := fun p : Bool × ByteArray × Facts => Record.mk p.1 p.2.1 p.2.2) h
    (fun r => (r.complete, r.result, r.notes)) (fun _ => rfl) (fun _ => rfl) (fun _ => by simp)

theorem records (b : ByteArray) (sets limit : Nat) :
    Reads b (.list (fun records => .bind (.record sets limit) fun r => .pure (r :: records)) []) (writeList writeRecord)
      (fun rs => ∀ r ∈ rs, Numbers sets r.notes.sets ∧ Numbers limit r.notes.facts) fun _ rs s => s = rs.reverse := by
  have l := list (P := fun _ r => Numbers sets r.notes.sets ∧ Numbers limit r.notes.facts)
    (I := fun rs s => s = rs.reverse)
    (fun before s hs => (bindMake (record b sets limit) (· :: s)).iso
      (fun _ r _ _ hP e => ⟨r, rfl, hP, by simp [e, hs]⟩) fun r hP => ⟨r, rfl, hP, fun _ _ _ e => by simp [e, hs]⟩)
    [] rfl
  exact l.iso (fun _ rs _ _ hC e => ⟨rs, rfl, (chain_forall ..).mp hC, e⟩)
    fun rs h => ⟨rs, rfl, (chain_forall ..).mpr h, fun _ _ _ e => e⟩

theorem unit (b : ByteArray) (sets limit : Nat) : ReadsBack b (Read.unit sets limit) writeUnit fun u =>
    (Numbers sets u.own.sets ∧ Numbers limit u.own.facts) ∧
      ∀ r ∈ u.records, Numbers sets r.notes.sets ∧ Numbers limit r.notes.facts := by
  have back := made (f := List.reverse) (w' := fun rs => writeList writeRecord rs.reverse)
    (P' := fun rs => ∀ r ∈ rs, Numbers sets r.notes.sets ∧ Numbers limit r.notes.facts) (records b sets limit)
    List.reverse (fun _ => List.reverse_reverse _) (fun _ => by rw [List.reverse_reverse]) (fun rs => by simp)
  have h := bindBack (b := b) bytes fun name _ => bindBack (facts b sets limit) fun own _ =>
    bindMake back fun rs => WorkUnit.mk name own rs.reverse
  exact made (f := fun p : ByteArray × Facts × List Record => WorkUnit.mk p.1 p.2.1 p.2.2.reverse) h
    (fun u => (u.name, u.own, u.records.reverse)) (fun _ => by simp) (fun _ => rfl) (fun _ => by simp)

theorem exactly : ∀ cs : List UInt8, Reads b (Read.exactly cs) (fun _ : Unit => cs) (fun _ => True) fun _ _ _ => True
  | [] => (pure ()).iso (fun _ _ _ _ _ _ => ⟨(), rfl, trivial, trivial⟩) fun _ _ => ⟨(), rfl, rfl, fun _ _ _ _ => trivial⟩
  | c :: cs => {
      sound := fun {i y j} h => by
        obtain ⟨d, hw, h⟩ := tag_sound h
        split at h
        · next e =>
          subst e
          obtain ⟨_, hw', rfl, _⟩ := (exactly cs).sound (by assumption)
          exact ⟨(), append_prefix (v := [_]).mpr ⟨hw, hw'⟩, by simp [Nat.add_assoc, Nat.add_comm 1], trivial, trivial⟩
        · cases h
      complete := fun {i x} hw _ => by
        obtain ⟨h1, h2⟩ := append_prefix (v := [c]).mp hw
        obtain ⟨_, h', _⟩ := (exactly cs).complete (x := ()) h2 trivial
        refine ⟨(), ?_, trivial⟩
        unfold Read.exactly
        rw [tag_complete h1, ite_eq_left rfl]
        refine Eq.trans h' ?_
        simp [Nat.add_assoc, Nat.add_comm 1] }

end Reads

end Incremental.File
