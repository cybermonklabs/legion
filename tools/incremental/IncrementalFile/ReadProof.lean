module

public import IncrementalFile.Read

/-! Each reader reads exactly what is written of a part, and refuses everything else. -/

public section
namespace Incremental.File

variable {α β γ δ σ : Type}

/-- The bytes from place `i` on. -/
@[expose] def rest (b : ByteArray) (i : Nat) : List UInt8 := b.data.toList.drop i

/-- At each place of `b`, `r` reads the writing of each `x` with `P x`, and nothing else. What it gives for `x` when it
starts at place `i` is some `y` with `R i x y`. -/
structure Reads (b : ByteArray) (r : Read β) (w : α → List UInt8) (P : α → Prop) (R : Nat → α → β → Prop) : Prop where
  sound : ∀ {i y j}, r b i = some (y, j) → ∃ x, w x <+: rest b i ∧ j = i + (w x).length ∧ P x ∧ R i x y
  complete : ∀ {i x}, w x <+: rest b i → P x → ∃ y, r b i = some (y, i + (w x).length) ∧ R i x y

/-- `r` reads the writings of the `x` with `P x`, and gives `x`. -/
abbrev ReadsBack (b : ByteArray) (r : Read α) (w : α → List UInt8) (P : α → Prop := fun _ => True) : Prop :=
  Reads b r w P fun _ x y => y = x

theorem rest_lt {b : ByteArray} {i : Nat} (h : i < b.size) : rest b i = b[i] :: rest b (i + 1) := by
  unfold rest
  rw [List.drop_eq_getElem_cons (by simpa using h)]
  simp [ByteArray.getElem_eq_getElem_data]

theorem rest_ge {b : ByteArray} {i : Nat} (h : ¬i < b.size) : rest b i = [] :=
  List.drop_eq_nil_of_le (by simp; omega)

theorem length_rest (b : ByteArray) (i : Nat) : (rest b i).length = b.size - i := by simp [rest]

theorem append_prefix {b : ByteArray} {i : Nat} {v w : List UInt8} :
    v ++ w <+: rest b i ↔ v <+: rest b i ∧ w <+: rest b (i + v.length) := by
  have shift : rest b (i + v.length) = (rest b i).drop v.length := by simp [rest]
  rw [shift]
  constructor
  · rintro ⟨t, h⟩
    rw [← h]
    exact ⟨⟨w ++ t, by simp⟩, ⟨t, by simp⟩⟩
  · rintro ⟨⟨t, h⟩, h'⟩
    rw [← h] at h' ⊢
    simp only [List.drop_left] at h'
    exact (List.prefix_append_right_inj v).mpr h'

namespace Reads
variable {b : ByteArray}

theorem pure (x : α) : ReadsBack b (Read.pure x) (fun _ : α => []) (· = x) where
  sound h := by
    simp only [Read.pure, Option.some.injEq, Prod.mk.injEq] at h
    exact ⟨x, List.nil_prefix, by simp [h.2], rfl, h.1.symm⟩
  complete _ h := ⟨x, by simp [Read.pure], h.symm⟩

/-- The writing of the whole is the writing of the parts, one after the other. -/
theorem bind {r : Read β} {k : β → Read δ} {w : α → List UInt8} {P : α → Prop} {R : Nat → α → β → Prop}
    {w' : α → γ → List UInt8} {P' : α → γ → Prop} {R' : Nat → α → Nat → γ → δ → Prop} (hr : Reads b r w P R)
    (hk : ∀ i x y, w x <+: rest b i → P x → R i x y → Reads b (k y) (w' x) (P' x) (R' i x)) :
    Reads b (.bind r k) (fun p : α × γ => w p.1 ++ w' p.1 p.2) (fun p => P p.1 ∧ P' p.1 p.2)
      (fun i p z => R' i p.1 (i + (w p.1).length) p.2 z) where
  sound {i z l} h := by
    unfold Read.bind at h
    split at h
    · cases h
    · next y j hy =>
      obtain ⟨x, hw, rfl, hP, hR⟩ := hr.sound hy
      obtain ⟨x', hw', rfl, hP', hR'⟩ := (hk i x y hw hP hR).sound h
      exact ⟨(x, x'), append_prefix.mpr ⟨hw, hw'⟩, by simp [Nat.add_assoc], ⟨hP, hP'⟩, hR'⟩
  complete {i p} hw hP := by
    obtain ⟨h1, h2⟩ := append_prefix.mp hw
    obtain ⟨y, hy, hR⟩ := hr.complete h1 hP.1
    obtain ⟨z, hz, hR'⟩ := (hk i p.1 y h1 hP.1 hR).complete h2 hP.2
    exact ⟨z, by simp [Read.bind, hy, hz, Nat.add_assoc], hR'⟩

/-- The same reader, seen as one of other parts. -/
theorem iso {r : Read β} {w : α → List UInt8} {P : α → Prop} {R : Nat → α → β → Prop} {w' : γ → List UInt8}
    {P' : γ → Prop} {R' : Nat → γ → β → Prop} (h : Reads b r w P R)
    (to : ∀ i x y, w x <+: rest b i → P x → R i x y → ∃ x', w' x' = w x ∧ P' x' ∧ R' i x' y)
    (back : ∀ x', P' x' → ∃ x, w x = w' x' ∧ P x ∧ ∀ i y, w x <+: rest b i → R i x y → R' i x' y) :
    Reads b r w' P' R' where
  sound hy := by
    obtain ⟨x, hw, hj, hP, hR⟩ := h.sound hy
    obtain ⟨x', e, hP', hR'⟩ := to _ x _ hw hP hR
    exact ⟨x', e ▸ hw, e ▸ hj, hP', hR'⟩
  complete {i x'} hw hP' := by
    obtain ⟨x, e, hP, hR⟩ := back x' hP'
    obtain ⟨y, hy, hR'⟩ := h.complete (e ▸ hw) hP
    exact ⟨y, e ▸ hy, hR i y (e ▸ hw) hR'⟩

theorem congr {r r' : Read β} {w : α → List UInt8} {P : α → Prop} {R : Nat → α → β → Prop} (h : Reads b r w P R)
    (e : r = r') : Reads b r' w P R := e ▸ h

theorem byte : ReadsBack b Read.byte fun c => [c] where
  sound {i c j} h := by
    unfold Read.byte at h
    split at h
    · next hi =>
      simp only [Option.some.injEq, Prod.mk.injEq] at h
      exact ⟨b[i], by rw [rest_lt hi]; simp, by simp [h.2], trivial, h.1.symm⟩
    · cases h
  complete {i c} hw _ := by
    unfold Read.byte
    have hi : i < b.size := by
      have := hw.length_le
      rw [length_rest] at this
      simp only [List.length_singleton] at this
      omega
    rw [rest_lt hi, List.cons_prefix_cons] at hw
    exact ⟨c, by simp [hi, hw.1], rfl⟩

theorem here : Reads b Read.here (fun _ : Unit => []) (fun _ => True) (fun i _ y => y = i) where
  sound h := by
    simp only [Read.here, Option.some.injEq, Prod.mk.injEq] at h
    exact ⟨(), List.nil_prefix, by simp [h.2], trivial, h.1.symm⟩
  complete _ _ := ⟨_, by simp [Read.here], rfl⟩

theorem guard (c : Bool) : Reads b (Read.guard c) (fun _ : Unit => []) (fun _ => c = true) (fun _ _ _ => True) where
  sound h := by
    unfold Read.guard at h
    split at h
    · next hc =>
      simp only [Read.pure, Option.some.injEq, Prod.mk.injEq] at h
      exact ⟨(), List.nil_prefix, by simp [h.2], hc, trivial⟩
    · cases h
  complete _ hc := ⟨(), by simp [Read.guard, hc, Read.pure], trivial⟩

end Reads

/-! ## Numbers -/

/-- What `natFrom` reads from place `i` on, where `acc` and `mul` stand for the bytes before. -/
theorem natFrom_sound {b : ByteArray} (i acc mul : Nat) (hm : 0 < mul) {y j : Nat}
    (h : Read.natFrom b i acc mul = some (y, j)) :
    ∃ n, writeNat n <+: rest b i ∧ j = i + (writeNat n).length ∧ y = acc + n * mul ∧ (mul ≠ 1 → n ≠ 0) := by
  unfold Read.natFrom at h
  split at h
  · next hi =>
    have hc : b[i].toNat < 256 := b[i].toNat_lt
    dsimp only at h
    split at h
    · next low =>
      have low' : b[i].toNat < 128 := by simpa [UInt8.lt_iff_toNat_lt] using low
      split at h
      · cases h
      · next h0 =>
        simp only [Option.some.injEq, Prod.mk.injEq] at h
        refine ⟨b[i].toNat, ?_, ?_, h.1.symm, ?_⟩
        · rw [writeNat, ite_eq_left low', rest_lt hi]; simp
        · rw [writeNat, ite_eq_left low']; simp [h.2]
        · intro hm1 h0'
          exact h0 ⟨by rw [← UInt8.toNat_inj]; simpa using h0', hm1⟩
    · next high =>
      have high' : 128 ≤ b[i].toNat := by simpa [UInt8.lt_iff_toNat_lt] using high
      obtain ⟨n, hw, hj, hy, h0⟩ := natFrom_sound (i + 1) _ (mul * 128) (by omega) h
      have h0 := h0 (by omega)
      have e : writeNat (b[i].toNat - 128 + 128 * n) = b[i] :: writeNat n := by
        rw [writeNat, ite_eq_right (by omega)]
        have e1 : (b[i].toNat - 128 + 128 * n) / 128 = n := by omega
        have e2 : (b[i].toNat - 128 + 128 * n) % 128 = b[i].toNat - 128 := by omega
        rw [e1, e2, List.cons.injEq]
        exact ⟨by rw [← UInt8.toNat_inj]; simp; omega, rfl⟩
      refine ⟨b[i].toNat - 128 + 128 * n, ?_, ?_, ?_, by omega⟩
      · rw [e, rest_lt hi, List.cons_prefix_cons]; exact ⟨rfl, hw⟩
      · rw [e, hj]; simp; omega
      · rw [hy, Nat.add_mul, Nat.add_assoc, Nat.mul_comm 128 n, Nat.mul_assoc, Nat.mul_comm 128 mul]
  · cases h
termination_by b.size - i

theorem natFrom_complete {b : ByteArray} (n i acc mul : Nat) (hm : 0 < mul) (hw : writeNat n <+: rest b i)
    (h0 : mul ≠ 1 → n ≠ 0) : Read.natFrom b i acc mul = some (acc + n * mul, i + (writeNat n).length) := by
  have hi : i < b.size := by
    have := hw.length_le
    rw [length_rest] at this
    have : 0 < (writeNat n).length := by unfold writeNat; split <;> simp
    omega
  unfold Read.natFrom
  rw [dite_eq_left hi]
  rw [rest_lt hi] at hw
  unfold writeNat at hw ⊢
  split at hw
  · next low =>
    rw [List.cons_prefix_cons] at hw
    have e : b[i].toNat = n := by rw [← hw.1]; simp; omega
    have small : b[i] < 128 := by rw [UInt8.lt_iff_toNat_lt, e]; exact low
    have : ¬(b[i] = 0 ∧ mul ≠ 1) := fun ⟨hz, h1⟩ => h0 h1 (by rw [← e, hz]; rfl)
    dsimp only
    rw [ite_eq_left small, ite_eq_right this, ite_eq_left low, e, List.length_singleton]
  · next high =>
    rw [List.cons_prefix_cons] at hw
    have e : b[i].toNat = 128 + n % 128 := by rw [← hw.1]; simp; omega
    have : ¬b[i] < 128 := by rw [UInt8.lt_iff_toNat_lt, e]; simp
    dsimp only
    rw [ite_eq_right this, natFrom_complete (n / 128) (i + 1) _ (mul * 128) (by omega) hw.2 (fun _ => by omega)]
    rw [ite_eq_right high]
    simp only [Option.some.injEq, Prod.mk.injEq, List.length_cons]
    refine ⟨?_, by omega⟩
    rw [e, Nat.add_assoc, Nat.add_sub_cancel_left, Nat.mul_comm mul 128, ← Nat.mul_assoc, ← Nat.add_mul,
      Nat.mod_add_div']
termination_by n

namespace Reads
variable {b : ByteArray}

theorem nat : ReadsBack b Read.nat writeNat where
  sound h := by
    obtain ⟨n, hw, hj, hy, _⟩ := natFrom_sound _ 0 1 (by omega) h
    exact ⟨n, hw, hj, trivial, by simpa using hy⟩
  complete {i n} hw _ := ⟨n, by
    unfold Read.nat
    rw [natFrom_complete n i 0 1 (by omega) hw (by simp)]; simp, rfl⟩

theorem bytes : ReadsBack b Read.bytes writeBytes where
  sound {i y l} h := by
    unfold Read.bytes at h
    split at h
    · cases h
    · next n j hn =>
      obtain ⟨_, hw, rfl, _, rfl⟩ := nat.sound hn
      split at h
      · next hle =>
        simp only [Option.some.injEq, Prod.mk.injEq] at h
        obtain ⟨rfl, rfl⟩ := h
        have content : (b.extract (i + (writeNat n).length) (i + (writeNat n).length + n)).data.toList =
            (rest b (i + (writeNat n).length)).take n := by
          rw [ByteArray.data_extract]
          simp [rest]
        have size : (b.extract (i + (writeNat n).length) (i + (writeNat n).length + n)).size = n := by
          rw [ByteArray.size_extract]; omega
        refine ⟨_, ?_, ?_, trivial, rfl⟩
        · unfold writeBytes
          rw [size, content]
          exact append_prefix.mpr ⟨hw, List.take_prefix ..⟩
        · unfold writeBytes
          rw [size, content, List.length_append, List.length_take, length_rest]
          omega
      · cases h
  complete {i x} hw _ := by
    obtain ⟨h1, h2⟩ := append_prefix.mp hw
    refine ⟨x, ?_, rfl⟩
    unfold Read.bytes
    obtain ⟨_, hn, rfl⟩ := nat.complete h1 trivial
    rw [hn]
    dsimp only
    have len := h2.length_le
    rw [length_rest] at len
    have hx : x.data.toList.length = x.size := by simp
    rw [ite_eq_left (by omega)]
    simp only [Option.some.injEq, Prod.mk.injEq]
    constructor
    · apply ByteArray.ext
      rw [ByteArray.data_extract]
      apply Array.toList_inj.mp
      have := List.prefix_iff_eq_take.mp h2
      rw [hx] at this
      rw [this]
      simp [rest]
    · unfold writeBytes
      rw [List.length_append, hx]
      omega

/-! ## Lists -/

/-- Each part may follow the parts before it. -/
def Chain (P : List α → α → Prop) : List α → List α → Prop
  | _, [] => True
  | before, x :: xs => P before x ∧ Chain P (before ++ [x]) xs

theorem times {r : σ → Read σ} {w : α → List UInt8} {P : List α → α → Prop} {I : List α → σ → Prop}
    (h : ∀ before s, I before s → Reads b (r s) w (P before) fun _ x s' => I (before ++ [x]) s') :
    ∀ n before s, I before s → Reads b (Read.times r n s) (fun xs : List α => xs.flatMap w)
      (fun xs => xs.length = n ∧ Chain P before xs) fun _ xs s' => I (before ++ xs) s'
  | 0, before, s, hs => {
      sound := fun hy => by
        simp only [Read.times, Read.pure, Option.some.injEq, Prod.mk.injEq] at hy
        exact ⟨[], List.nil_prefix, by simp [hy.2], ⟨rfl, trivial⟩, by simpa [← hy.1] using hs⟩
      complete := fun {i xs} _ hP => by
        obtain rfl := List.length_eq_zero_iff.mp hP.1
        exact ⟨s, by simp [Read.times, Read.pure], by simpa using hs⟩ }
  | n + 1, before, s, hs => {
      sound := fun {i y j} hy => by
        unfold Read.times at hy
        split at hy
        · cases hy
        · next s' m hs' =>
          obtain ⟨x, hw, rfl, hP, hI⟩ := (h before s hs).sound hs'
          obtain ⟨xs, hws, rfl, ⟨rfl, hC⟩, hI'⟩ := (times h n _ s' hI).sound hy
          exact ⟨x :: xs, append_prefix.mpr ⟨hw, hws⟩, by simp [Nat.add_assoc], ⟨rfl, hP, hC⟩, by simpa using hI'⟩
      complete := fun {i xs} hw hP => by
        cases xs with
        | nil => simp at hP
        | cons x xs =>
          rw [List.flatMap_cons] at hw
          obtain ⟨h1, h2⟩ := append_prefix.mp hw
          obtain ⟨s', hs', hI⟩ := (h before s hs).complete h1 hP.2.1
          obtain ⟨y, hy, hI'⟩ := (times h n _ s' hI).complete h2 ⟨by simpa using hP.1, hP.2.2⟩
          exact ⟨y, by simp [Read.times, hs', hy, Nat.add_assoc], by simpa using hI'⟩ }

theorem list {r : σ → Read σ} {w : α → List UInt8} {P : List α → α → Prop} {I : List α → σ → Prop}
    (h : ∀ before s, I before s → Reads b (r s) w (P before) fun _ x s' => I (before ++ [x]) s') (s : σ) (hs : I [] s) :
    Reads b (Read.list r s) (writeList w) (Chain P []) fun _ xs s' => I xs s' := by
  refine (bind (w' := fun _ xs => xs.flatMap w) (P' := fun n xs => xs.length = n ∧ Chain P [] xs)
    (R' := fun _ _ _ xs s' => I ([] ++ xs) s') nat fun _ n _ _ _ e => e ▸ times h n [] s hs).iso ?_ ?_
  · rintro i ⟨n, xs⟩ y _ ⟨_, len, hC⟩ hI
    dsimp only at len hC hI ⊢
    subst len
    exact ⟨xs, rfl, hC, by simpa using hI⟩
  · intro xs hC
    exact ⟨(xs.length, xs), rfl, ⟨trivial, rfl, hC⟩, fun _ _ _ hI => by simpa using hI⟩

theorem chain_iff {B : α → α → Prop} {C : α → Prop} : ∀ (xs before : List α),
    Chain (fun before x => (∀ p ∈ before, B p x) ∧ C x) before xs ↔
      (∀ p ∈ before, ∀ x ∈ xs, B p x) ∧ xs.Pairwise B ∧ ∀ x ∈ xs, C x
  | [], before => by simp [Chain]
  | x :: xs, before => by
    unfold Chain
    rw [chain_iff xs (before ++ [x])]
    simp only [List.mem_append, List.pairwise_cons, List.mem_cons, List.not_mem_nil, or_false, forall_eq_or_imp]
    constructor
    · rintro ⟨⟨h1, h2⟩, h3, h4, h5⟩
      exact ⟨fun p hp => ⟨h1 p hp, fun y hy => h3 p (.inl hp) y hy⟩, ⟨fun y hy => h3 x (.inr rfl) y hy, h4⟩, h2, h5⟩
    · rintro ⟨h1, ⟨h2, h3⟩, h4, h5⟩
      refine ⟨⟨fun p hp => (h1 p hp).1, h4⟩, ?_, h3, h5⟩
      rintro p (hp | rfl) y hy
      · exact (h1 p hp).2 y hy
      · exact h2 y hy

theorem chain_forall {C : α → Prop} (xs before : List α) : Chain (fun _ x => C x) before xs ↔ ∀ x ∈ xs, C x := by
  induction xs generalizing before with
  | nil => simp [Chain]
  | cons x xs ih => simp [Chain, ih]

end Reads

end Incremental.File
