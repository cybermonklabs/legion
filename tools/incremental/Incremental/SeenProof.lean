module

public import Incremental.Seen
public import Incremental.RuleProof

/-! The proofs of what `Incremental.Seen` states. -/

public section
namespace Incremental.Seen

variable {Other Answer Question Content Key Hash Given Reply Result : Type}

/-! ### Lists -/

/-- A list without repeats that has all of a longer one is that one. -/
theorem sublist_all {short long : List Question} (sub : short.Sublist long) (nodup : long.Nodup)
    (all : ∀ one ∈ long, one ∈ short) : long = short := by
  induction sub with
  | slnil => rfl
  | cons one sub _ =>
    exact absurd (sub.subset (all one (List.mem_cons_self ..))) (List.nodup_cons.mp nodup).1
  | cons_cons one sub ih =>
    obtain ⟨not_in, nodup⟩ := List.nodup_cons.mp nodup
    rw [ih nodup fun other h => ?_]
    rcases List.mem_cons.mp (all other (List.mem_cons_of_mem _ h)) with rfl | h'
    · exact absurd h not_in
    · exact h'

theorem filterMap_same {One Two : Type} {f g : One → Option Two} (list : List One)
    (same : ∀ one ∈ list, f one = g one) : list.filterMap f = list.filterMap g := by
  induction list with
  | nil => rfl
  | cons one list ih =>
    rw [List.filterMap_cons, List.filterMap_cons, same one (List.mem_cons_self ..),
      ih fun one h => same one (List.mem_cons_of_mem _ h)]

section
variable [DecidableEq Question]

theorem mem_once (list : List (Entry Question Content)) (question : Question) (answer : Option Content) :
    (question, answer) ∈ once list ↔ list.lookup question = some answer := by
  induction list with
  | nil => simp [once]
  | cons entry entries ih =>
    obtain ⟨first, its⟩ := entry
    by_cases h : question = first
    · subst h; simp [once, eq_comm]
    · simp [once, List.lookup_cons, ih, h, beq_false_of_ne h]

theorem once_nodup (list : List (Entry Question Content)) : (questions list).Nodup := by
  unfold questions
  induction list with
  | nil => simp [once]
  | cons entry entries ih =>
    simp only [once, List.map_cons, List.nodup_cons]
    refine ⟨by simp, ih.sublist (List.filter_sublist.map _)⟩

theorem mem_questions (list : List (Entry Question Content)) (question : Question) :
    question ∈ questions list ↔ ∃ answer, list.lookup question = some answer := by
  simp only [questions, List.mem_map, Prod.exists, mem_once]
  constructor
  · rintro ⟨_, answer, found, rfl⟩; exact ⟨answer, found⟩
  · rintro ⟨answer, found⟩; exact ⟨question, answer, found, rfl⟩

theorem lookup_once (list : List (Entry Question Content)) (question : Question) :
    (once list).lookup question = list.lookup question := by
  have found : ∀ list : List (Entry Question Content), (list.map (·.1)).Nodup → ∀ answer,
      ((question, answer) ∈ list ↔ list.lookup question = some answer) := by
    intro list nodup answer
    induction list with
    | nil => simp
    | cons entry entries ih =>
      obtain ⟨first, its⟩ := entry
      simp only [List.map_cons, List.nodup_cons] at nodup
      by_cases h : question = first
      · subst h
        have out : (question, answer) ∉ entries := fun h => nodup.1 (List.mem_map_of_mem h)
        simp [out, eq_comm]
      · simp [List.lookup_cons, h, beq_false_of_ne h, ih nodup.2]
  exact Option.ext fun answer => by rw [← found _ (once_nodup list), mem_once]

/-- What the entries of a list give, where only those of some questions give anything. -/
theorem filterMap_through (gives : Question → Option Content → Option Given) (list : List (Entry Question Content))
    (stays : List Question) (sub : stays.Sublist (list.map (·.1))) (nodup : (list.map (·.1)).Nodup)
    (nothing : ∀ entry ∈ list, entry.1 ∉ stays → gives entry.1 entry.2 = none) :
    (list.filterMap fun entry => gives entry.1 entry.2) =
      stays.filterMap fun question => (list.lookup question).bind (gives question) := by
  induction list generalizing stays with
  | nil => simp at sub; simp [sub]
  | cons entry entries ih =>
    obtain ⟨first, its⟩ := entry
    simp only [List.map_cons, List.nodup_cons] at nodup sub
    have later : ∀ part : List Question, part.Sublist (entries.map (·.1)) →
        (part.filterMap fun question => (((first, its) :: entries).lookup question).bind (gives question)) =
          part.filterMap fun question => (entries.lookup question).bind (gives question) := by
      intro part of_entries
      refine filterMap_same _ fun question h => ?_
      have ne : question ≠ first := by rintro rfl; exact nodup.1 (of_entries.subset h)
      simp [List.lookup_cons, beq_false_of_ne ne]
    cases sub with
    | cons _ sub =>
      have out : first ∉ stays := fun h => nodup.1 (sub.subset h)
      have none_first : gives first its = none := nothing (first, its) (List.mem_cons_self ..) out
      rw [later stays sub, List.filterMap_cons, none_first]
      exact ih stays sub nodup.2 fun entry h => nothing entry (List.mem_cons_of_mem _ h)
    | cons_cons _ sub =>
      rename_i stays
      have rest := ih stays sub nodup.2 fun entry h out => nothing entry (List.mem_cons_of_mem _ h) fun h' => by
        rcases List.mem_cons.mp h' with eq | h'
        · exact nodup.1 (eq ▸ List.mem_map_of_mem h)
        · exact out h'
      simp only [List.filterMap_cons, List.lookup_cons_self, Option.bind_some, later stays sub, rest]

/-- The same for what counts of a list. -/
theorem once_through (gives : Question → Option Content → Option Given) (list : List (Entry Question Content))
    (stays : List Question) (sub : stays.Sublist (questions list))
    (nothing : ∀ question answer, list.lookup question = some answer → question ∉ stays →
      gives question answer = none) :
    ((once list).filterMap fun entry => gives entry.1 entry.2) =
      stays.filterMap fun question => (list.lookup question).bind (gives question) := by
  rw [filterMap_through gives (once list) stays sub (once_nodup list) fun entry h =>
    nothing entry.1 entry.2 ((mem_once ..).mp h)]
  exact filterMap_same _ fun question _ => by rw [lookup_once]

end

/-! ### What is asked of two lists -/

section
variable [DecidableEq Question] [DecidableEq Content] {before now : List (Entry Question Content)}
  {stays : List Question}

theorem mem_around (pair : Pair Question Content) : pair ∈ around stays before now ↔
    (∃ answer, before.lookup pair.question = some answer ∧ pair.before = answer ∧
      (now.lookup pair.question = none ∧ pair.now = none ∨ ∃ today, now.lookup pair.question = some today ∧
        answer ≠ today ∧ pair.now = if pair.question ∈ stays then today else none)) ∨
    ∃ today, now.lookup pair.question = some today ∧ pair.question ∉ stays ∧ pair.before = none ∧ pair.now = today := by
  obtain ⟨question, one, two⟩ := pair
  simp only [around, List.mem_append, List.mem_filterMap, Prod.exists, mem_once]
  refine or_congr ⟨?_, ?_⟩ ⟨?_, ?_⟩
  · rintro ⟨q, answer, found, h⟩
    split at h
    · next gone => cases h; exact ⟨_, found, rfl, .inl ⟨gone, rfl⟩⟩
    · next today there =>
      split at h
      · cases h
      · next ne => cases h; exact ⟨_, found, rfl, .inr ⟨_, there, ne, rfl⟩⟩
  · rintro ⟨answer, found, rfl, ⟨gone, is⟩ | ⟨today, there, ne, is⟩⟩
    · exact ⟨question, _, found, by simp [gone, is]⟩
    · exact ⟨question, _, found, by simp [there, ne, is]⟩
  · rintro ⟨q, today, there, h⟩
    split at h
    · cases h
    · next out => cases h; exact ⟨_, there, out, rfl, rfl⟩
  · rintro ⟨today, there, out, rfl, rfl⟩
    exact ⟨question, _, there, by simp [out]⟩

/-- Where nothing has to be asked, the two lists are the same. -/
theorem around_nil (in_before : stays.Sublist (questions before)) (in_now : stays.Sublist (questions now))
    (nothing : around stays before now = []) :
    questions before = stays ∧ questions now = stays ∧ once before = once now := by
  have empty : ∀ pair, pair ∉ around stays before now := by simp [nothing]
  have all_now : ∀ question ∈ questions now, question ∈ stays := by
    intro question h
    obtain ⟨today, there⟩ := (mem_questions now question).mp h
    refine Classical.byContradiction fun out => empty ⟨question, none, today⟩ ((mem_around _).mpr (.inr ?_))
    exact ⟨today, there, out, rfl, rfl⟩
  have same : ∀ question answer, before.lookup question = some answer → now.lookup question = some answer := by
    intro question answer found
    cases there : now.lookup question with
    | none =>
      exact (empty ⟨question, answer, none⟩ ((mem_around _).mpr (.inl ⟨answer, found, rfl, .inl ⟨there, rfl⟩⟩))).elim
    | some today =>
      refine congrArg some (Classical.byContradiction fun ne => ?_)
      exact empty ⟨question, answer, if question ∈ stays then today else none⟩
        ((mem_around _).mpr (.inl ⟨answer, found, rfl, .inr ⟨today, there, Ne.symm ne, rfl⟩⟩))
  have all_before : ∀ question ∈ questions before, question ∈ stays := by
    intro question h
    obtain ⟨answer, found⟩ := (mem_questions before question).mp h
    exact all_now question ((mem_questions now question).mpr ⟨answer, same question answer found⟩)
  have eq_before := sublist_all in_before (once_nodup before) all_before
  have eq_now := sublist_all in_now (once_nodup now) all_now
  refine ⟨eq_before, eq_now, ?_⟩
  have through : ∀ list : List (Entry Question Content), once list =
      (questions list).filterMap fun question => (list.lookup question).bind fun answer => some (question, answer) := by
    intro list
    rw [← once_through (fun question answer => some (question, answer)) list (questions list) (List.Sublist.refl _)]
    · simp
    · exact fun question answer found out => absurd ((mem_questions list question).mpr ⟨answer, found⟩) out
  rw [through before, through now, eq_before, eq_now]
  refine filterMap_same _ fun question h => ?_
  obtain ⟨answer, found⟩ := (mem_questions before question).mp (eq_before ▸ h)
  rw [found, same question answer found]

end

/-! ### The rule -/

theorem fault_none [DecidableEq Hash] (differs : Pair Question Content → Option (List Hash)) (used : Option (Used Hash))
    (pairs : List (Pair Question Content)) (list : Bool) : fault differs used pairs list = none ↔ pairs = [] ∨
      ∃ said, used = some said ∧ (said.list = true → list = false) ∧
        ∀ pair ∈ pairs, ∃ named, differs pair = some named ∧ ∀ key ∈ named, key ∉ said.keys := by
  unfold fault
  split
  · simp
  · simp
  · next said some_pair =>
    have not_empty : pairs ≠ [] := by
      intro empty
      exact some_pair empty
    simp only [not_empty, false_or, Option.some.injEq, exists_eq_left']
    split
    · next both =>
      simp only [Bool.and_eq_true] at both
      simp [both]
    · next not_both =>
      have list_same : said.list = true → list = false := by
        intro uses
        simpa [uses] using not_both
      split
      · next pair unknown =>
        have asked := List.mem_of_find?_eq_some unknown
        have not_known := List.find?_some unknown
        simp only [Option.isNone_iff_eq_none] at not_known
        simp only [reduceCtorEq, false_iff, not_and]
        intro _ all
        obtain ⟨named, known, _⟩ := all pair asked
        rw [not_known] at known
        cases known
      · next all_known =>
        simp only [List.find?_eq_none, Option.isNone_iff_eq_none] at all_known
        simp only [List.findSome?_eq_none_iff, Option.map_eq_none_iff, List.find?_eq_none, decide_eq_true_eq]
        constructor
        · refine fun none_used => ⟨list_same, fun pair asked => ?_⟩
          obtain ⟨named, known⟩ := Option.ne_none_iff_exists'.mp (all_known pair asked)
          exact ⟨named, known, by simpa [known] using none_used pair asked⟩
        · rintro ⟨_, all⟩ pair asked
          obtain ⟨named, known, not_used⟩ := all pair asked
          simpa [known] using not_used

/-- What two lists have in common for a run that said this of what it used. -/
def Same [DecidableEq Question] (lookup : Lookup Question Content Key Given Reply) (hash : Key → Hash)
    (used : Option (Used Hash)) (before now : List (Entry Question Content)) : Prop :=
  (∀ key, (∀ said, used = some said → hash key ∈ said.keys) → lookup.find now key = lookup.find before key) ∧
    ((∀ said, used = some said → said.list = true) → questions now = questions before) ∧
    (used = none → once now = once before)

section
variable [DecidableEq Question] [DecidableEq Content]

/-- Where both sides of each pair that has to be asked give the same under a key, the work finds the same there. -/
theorem find_same (lookup : Lookup Question Content Key Given Reply) (key : Key)
    {before now : List (Entry Question Content)} {stays : List Question}
    (in_before : stays.Sublist (questions before)) (in_now : stays.Sublist (questions now))
    (same : ∀ pair ∈ around stays before now,
      lookup.side pair.question pair.before key = lookup.side pair.question pair.now key) :
    lookup.find now key = lookup.find before key := by
  have out_now : ∀ question today, now.lookup question = some today → question ∉ stays →
      lookup.side question today key = none := fun question today there out =>
    (same ⟨question, none, today⟩ ((mem_around _).mpr (.inr ⟨today, there, out, rfl, rfl⟩))).symm
  have out_before : ∀ question answer, before.lookup question = some answer → question ∉ stays →
      lookup.side question answer key = none := by
    intro question answer found out
    cases there : now.lookup question with
    | none => exact same ⟨question, answer, none⟩ ((mem_around _).mpr (.inl ⟨answer, found, rfl, .inl ⟨there, rfl⟩⟩))
    | some today =>
      by_cases eq : answer = today
      · exact eq ▸ out_now question today there out
      · exact same ⟨question, answer, none⟩
          ((mem_around _).mpr (.inl ⟨answer, found, rfl, .inr ⟨today, there, eq, by simp [out]⟩⟩))
  unfold Lookup.find
  refine congrArg (List.foldl lookup.step lookup.start) ?_
  refine (once_through (lookup.side · · key) now stays in_now out_now).trans
    (Eq.trans ?_ (once_through (lookup.side · · key) before stays in_before out_before).symm)
  refine filterMap_same _ fun question h => ?_
  obtain ⟨answer, found⟩ := (mem_questions before question).mp (in_before.subset h)
  obtain ⟨today, there⟩ := (mem_questions now question).mp (in_now.subset h)
  rw [found, there]
  by_cases eq : answer = today
  · rw [eq]
  · exact (same ⟨question, answer, today⟩
      ((mem_around _).mpr (.inl ⟨answer, found, rfl, .inr ⟨today, there, eq, by simp [h]⟩⟩))).symm

variable [DecidableEq Hash] {lookup : Lookup Question Content Key Given Reply} {hash : Key → Hash}
  {differs : Pair Question Content → Option (List Hash)} {used : Option (Used Hash)}

theorem same_of_no_fault (right : Right lookup hash differs) {before now : List (Entry Question Content)}
    {stays : List Question} {pairs : List (Pair Question Content)} {list : Bool}
    (lined : LinedUp before now stays pairs list) (no_fault : fault differs used pairs list = none) :
    Same lookup hash used before now := by
  rcases (fault_none ..).mp no_fault with rfl | ⟨said, rfl, list_same, not_used⟩
  · have nothing : around stays before now = [] :=
      List.eq_nil_iff_forall_not_mem.mpr fun pair h => List.not_mem_nil (lined.asked pair h)
    obtain ⟨eq_before, eq_now, eq⟩ := around_nil lined.in_before lined.in_now nothing
    exact ⟨fun key _ => by simp [Lookup.find, eq], fun _ => eq_now.trans eq_before.symm, fun _ => eq.symm⟩
  · refine ⟨fun key uses => ?_, fun uses => ?_, nofun⟩
    · refine find_same lookup key lined.in_before lined.in_now fun pair h => ?_
      obtain ⟨named, known, out⟩ := not_used pair (lined.asked pair h)
      exact right pair named known key fun h => out _ h (uses said rfl)
    · have same := list_same (uses said rfl)
      have := mt lined.list_iff.mpr (by simp [same])
      simp only [ne_eq, not_or, Decidable.not_not] at this
      exact this.2.trans this.1.symm

theorem same_of_holds (right : Right lookup hash differs) {saw now : List (Entry Question Content)}
    (holds : Holds differs used saw now) : Same lookup hash used saw now := by
  induction holds with
  | saw => exact ⟨fun _ _ => rfl, fun _ => rfl, fun _ => rfl⟩
  | kept _ lined no_fault ih =>
    have next := same_of_no_fault right lined no_fault
    exact ⟨fun key uses => (next.1 key uses).trans (ih.1 key uses), fun uses => (next.2.1 uses).trans (ih.2.1 uses),
      fun nobody => (next.2.2 nobody).trans (ih.2.2 nobody)⟩

end

theorem sound : Sound := by
  intro _ _ _ _ _ _ _ _ _ _ _ _ lookup hash differs notes used saw now result task rest came right found holds
  obtain ⟨asked, ran, noted⟩ := came
  obtain ⟨same_key, same_list, same_all⟩ := same_of_holds right holds
  refine ran.rerun _ fun (look, got) h => ?_
  have one := noted _ h
  cases look with
  | other question =>
    obtain ⟨answer, rfl, in_notes⟩ := one
    exact congrArg Got.other (found (question, answer) in_notes)
  | key key => exact (congrArg Got.reply (same_key key one.2)).trans one.1.symm
  | list => exact (congrArg Got.list (same_list one.2)).trans one.1.symm
  | all => exact (congrArg Got.all (same_all one.2)).trans one.1.symm

theorem run_exact : RunExact := by
  intro _ _ _ _ _ _ differs used before now stays pairs list lined
  split
  · next why is =>
    unfold fault at is
    split at is
    · cases is
    · cases is; exact ⟨List.mem_cons_self .., rfl⟩
    · next said _ =>
      split at is
      · next both =>
        simp only [Bool.and_eq_true] at both
        cases is; exact ⟨both.2, said, rfl, both.1⟩
      · split at is
        · next pair unknown =>
          cases is
          exact ⟨List.mem_of_find?_eq_some unknown, by simpa using List.find?_some unknown⟩
        · next all_known =>
          obtain ⟨pair, asked, is⟩ := List.exists_of_findSome?_eq_some is
          obtain ⟨key, first, rfl⟩ := Option.map_eq_some_iff.mp is
          have known := List.find?_eq_none.mp all_known pair asked
          simp only [Option.isNone_iff_eq_none] at known
          obtain ⟨named, known⟩ := Option.ne_none_iff_exists'.mp known
          simp only [known, Option.getD_some] at first
          refine ⟨asked, ⟨named, known, List.mem_of_find?_eq_some first⟩, said, rfl, ?_⟩
          simpa using List.find?_some first
  · next no_fault =>
    intro why is_so
    rcases (fault_none ..).mp no_fault with rfl | ⟨said, rfl, list_same, not_used⟩
    · cases why with
      | list =>
        have nothing : around stays before now = [] :=
          List.eq_nil_iff_forall_not_mem.mpr fun pair h => List.not_mem_nil (lined.asked pair h)
        obtain ⟨eq_before, eq_now, _⟩ := around_nil lined.in_before lined.in_now nothing
        rcases lined.list_iff.mp is_so.1 with other | other
        · exact other eq_before
        · exact other eq_now
      | _ => exact List.not_mem_nil is_so.1
    · cases why with
      | unsaid pair => cases is_so.2
      | list =>
        obtain ⟨other, _, eq, uses⟩ := is_so
        cases eq
        simp [list_same uses] at other
      | unknown pair =>
        obtain ⟨named, known, _⟩ := not_used pair is_so.1
        rw [is_so.2] at known
        cases known
      | used pair key =>
        obtain ⟨asked, ⟨named, known, names⟩, _, eq, uses⟩ := is_so
        cases eq
        obtain ⟨_, known', out⟩ := not_used pair asked
        rw [known] at known'
        cases known'
        exact out key names uses

/-! ### No more is asked than has to be -/

/-- A question that both lists have and that is not in a longest run stands on another side of one that is. -/
theorem Longest.swapped {stays before now : List Question} (longest : Longest stays before now) {question : Question}
    (in_before : question ∈ before) (in_now : question ∈ now) (out : question ∉ stays) : ∃ other ∈ stays,
      [other, question].Sublist before ∧ [question, other].Sublist now ∨
      [question, other].Sublist before ∧ [other, question].Sublist now := by
  obtain ⟨sub_before, sub_now, longest⟩ := longest
  obtain ⟨before1, before2, rfl⟩ := List.append_of_mem in_before
  obtain ⟨now1, now2, rfl⟩ := List.append_of_mem in_now
  have parts : ∀ one two : List Question, stays.Sublist (one ++ question :: two) →
      ∃ first last, stays = first ++ last ∧ first.Sublist one ∧ last.Sublist two := by
    intro one two sub
    obtain ⟨first, last, eq, sub_one, sub_two⟩ := List.sublist_append_iff.mp sub
    refine ⟨first, last, eq, sub_one, ?_⟩
    rcases List.sublist_cons_iff.mp sub_two with sub | ⟨_, rfl, _⟩
    · exact sub
    · exact absurd (by simp [eq]) out
  have before_it : ∀ {other : Question} {one two : List Question}, other ∈ one →
      [other, question].Sublist (one ++ question :: two) := fun h =>
    (List.singleton_sublist.mpr h).append (List.singleton_sublist.mpr (List.mem_cons_self ..))
  have after_it : ∀ {other : Question} {one two : List Question}, other ∈ two →
      [question, other].Sublist (one ++ question :: two) := fun h =>
    ((List.singleton_sublist.mpr h).cons_cons question).trans (List.sublist_append_right ..)
  obtain ⟨first, last, rfl, first_before, last_before⟩ := parts _ _ sub_before
  obtain ⟨first', last', eq, first_now, last_now⟩ := parts _ _ sub_now
  rcases List.append_eq_append_iff.mp eq with ⟨between, rfl, rfl⟩ | ⟨between, rfl, rfl⟩
  · cases between with
    | nil =>
      simp only [List.append_nil, List.nil_append] at first_now last_before longest
      have more := longest (first ++ question :: last') (first_before.append (last_before.cons_cons _))
        (first_now.append (last_now.cons_cons _))
      simp at more
      omega
    | cons other rest =>
      exact ⟨other, by simp, .inr ⟨after_it (last_before.subset (by simp)), before_it (first_now.subset (by simp))⟩⟩
  · cases between with
    | nil =>
      simp only [List.append_nil, List.nil_append] at first_before last_now longest
      have more := longest (first' ++ question :: last) (first_before.append (last_before.cons_cons _))
        (first_now.append (last_now.cons_cons _))
      simp at more
      omega
    | cons other rest =>
      exact ⟨other, by simp, .inl ⟨before_it (first_before.subset (by simp)), after_it (last_now.subset (by simp))⟩⟩

theorem pair_exact : PairExact := by
  intro _ _ _ _ before now stays longest pair asked
  rcases (mem_around pair).mp asked with ⟨answer, found, _, ⟨gone, _⟩ | ⟨today, there, ne, _⟩⟩ | ⟨today, there, out, _⟩
  · exact .inl (by simp [found, gone])
  · exact .inl (by simp [found, there, ne])
  · cases found : before.lookup pair.question with
    | none => exact .inl (by simp [there])
    | some answer =>
      exact .inr (longest.swapped ((mem_questions ..).mpr ⟨_, found⟩) ((mem_questions ..).mpr ⟨_, there⟩) out)

theorem list_exact : ListExact := by
  intro _ _ _ _ before now stays pairs list longest lined
  rw [lined.list_iff]
  constructor
  · intro other same
    have all := longest.1.eq_of_length_le (longest.2.2 _ (List.Sublist.refl _) (same ▸ List.Sublist.refl _))
    rcases other with other | other
    · exact other all.symm
    · exact other (same ▸ all.symm)
  · intro other
    refine Decidable.or_iff_not_imp_left.mpr fun eq_before eq_now => other ?_
    exact (Decidable.not_not.mp eq_before).trans eq_now.symm

/-! ### Two lists side by side -/

theorem zip_same (before now : List (Entry Question Content)) (same : before.map (·.1) = now.map (·.1)) :
    ∀ two ∈ before.zip now, two.1.1 = two.2.1 := by
  induction before generalizing now with
  | nil => simp
  | cons one before ih => cases now with
    | nil => simp
    | cons one' now =>
      simp only [List.map_cons, List.cons.injEq] at same
      simpa [same.1] using fun a b c d h => ih now same.2 _ h

section
variable [DecidableEq Question]

theorem questions_cons (entry : Entry Question Content) (entries : List (Entry Question Content)) :
    questions (entry :: entries) = entry.1 :: (questions entries).filter (· ≠ entry.1) := by
  simp [questions, once, List.filter_map, Function.comp_def]

theorem questions_same (before now : List (Entry Question Content)) (same : before.map (·.1) = now.map (·.1)) :
    questions before = questions now := by
  induction before generalizing now with
  | nil => cases now with
    | nil => rfl
    | cons => simp at same
  | cons one before ih => cases now with
    | nil => simp at same
    | cons today now =>
      simp only [List.map_cons, List.cons.injEq] at same
      rw [questions_cons, questions_cons, same.1, ih now same.2]

theorem mem_zip (before now : List (Entry Question Content)) (same : before.map (·.1) = now.map (·.1))
    (question : Question) (answer today : Option Content) (found : before.lookup question = some answer)
    (there : now.lookup question = some today) : ((question, answer), (question, today)) ∈ before.zip now := by
  induction before generalizing now with
  | nil => simp at found
  | cons one before ih => cases now with
    | nil => simp at there
    | cons one' now =>
      obtain ⟨first, its⟩ := one
      obtain ⟨first', its'⟩ := one'
      simp only [List.map_cons, List.cons.injEq] at same
      obtain ⟨rfl, same⟩ := same
      by_cases h : question = first
      · subst h
        simp only [List.lookup_cons_self, Option.some.injEq] at found there
        simp [found, there]
      · simp only [List.lookup_cons, beq_false_of_ne h] at found there
        exact List.mem_cons_of_mem _ (ih now same found there)

theorem lookup_of_mem {list : List (Entry Question Content)} (one : OneAnswer list) {question : Question}
    {answer : Option Content} (h : (question, answer) ∈ list) : list.lookup question = some answer := by
  have : ∃ first, list.lookup question = some first ∧ (question, first) ∈ list := by
    clear one
    induction list with
    | nil => cases h
    | cons entry entries ih =>
      obtain ⟨first, its⟩ := entry
      by_cases eq : question = first
      · subst eq; exact ⟨its, by simp, List.mem_cons_self ..⟩
      · have h : (question, answer) ∈ entries := by simpa [eq] using h
        obtain ⟨found, is, h⟩ := ih h
        exact ⟨found, by simp [List.lookup_cons, beq_false_of_ne eq, is], List.mem_cons_of_mem _ h⟩
  obtain ⟨first, is, h'⟩ := this
  exact is.trans (congrArg some (one _ h' _ h rfl))

end

theorem side_by_side : SideBySide := by
  intro _ _ _ _ before now same
  have same_questions := questions_same before now same
  have in_both : ∀ question, question ∈ questions before ↔ question ∈ questions now := by simp [same_questions]
  refine ⟨⟨List.Sublist.refl _, same_questions ▸ List.Sublist.refl _, fun pair h => ?_, by simp [same_questions]⟩, ?_⟩
  · obtain ⟨question, one, two⟩ := pair
    rcases (mem_around _).mp h with ⟨answer, found, rfl, ⟨gone, _⟩ | ⟨today, there, ne, is⟩⟩ | ⟨today, there, out, _⟩
    · obtain ⟨_, there⟩ := (mem_questions ..).mp ((in_both question).mp ((mem_questions ..).mpr ⟨_, found⟩))
      simp [gone] at there
    · have stays : question ∈ questions before := (mem_questions ..).mpr ⟨_, found⟩
      simp only [stays, ite_true] at is
      refine List.mem_filterMap.mpr ⟨_, mem_zip before now same question _ today found there, ?_⟩
      simp [ne, is]
    · exact absurd ((in_both question).mpr ((mem_questions ..).mpr ⟨_, there⟩)) out
  · intro one_before one_now pair h
    obtain ⟨⟨⟨question, answer⟩, ⟨question', today⟩⟩, both, is⟩ := List.mem_filterMap.mp h
    have eq : question = question' := zip_same before now same _ both
    subst eq
    obtain ⟨h_before, h_now⟩ := List.of_mem_zip both
    have found := lookup_of_mem one_before h_before
    have there := lookup_of_mem one_now h_now
    by_cases ne : answer = today
    · simp [ne] at is
    · simp only [ne, ite_false, Option.some.injEq] at is
      subst is
      refine (mem_around _).mpr (.inl ⟨answer, found, rfl, .inr ⟨today, there, ne, ?_⟩⟩)
      simp [(mem_questions before question).mpr ⟨_, found⟩]

/-! ### Hashes, and a plug-in that forgets -/

theorem hash_only_runs_more : HashOnlyRunsMore := by
  intro _ _ _ _ _ _ hash differs used pairs list no_fault
  rw [fault_none] at no_fault ⊢
  refine no_fault.imp id fun ⟨said, is, list_same, not_used⟩ => ?_
  obtain ⟨by_key, rfl, rfl⟩ := Option.map_eq_some_iff.mp is
  refine ⟨by_key, rfl, list_same, fun pair asked => ?_⟩
  obtain ⟨_, says, out⟩ := not_used pair asked
  obtain ⟨named, known, rfl⟩ := Option.map_eq_some_iff.mp says
  exact ⟨named, known, fun key h uses => out (hash key) (List.mem_map_of_mem h) (List.mem_map_of_mem uses)⟩

theorem hash_can_run_more : HashCanRunMore :=
  ⟨fun _ => (), fun _ => some [true], ⟨[false], false⟩, ⟨(), none, some ()⟩, by simp [fault],
    by simp [fault, hashed, Used.hashed]⟩

theorem gone_needed : GoneNeeded := by
  let differs : Pair Unit Unit → Option (List Unit) := fun pair =>
    some (if pair.before = none ∧ pair.now ≠ none then [()] else [])
  refine ⟨⟨fun _ _ _ => some (), false, fun _ _ => true⟩, differs, ⟨[()], false⟩, [((), some ())], [], true,
    .ask (.key ()) fun got => .done (got matches .reply true), ?_, ?_, ?_, ?_⟩
  · exact ⟨[(.key (), .reply true)], .ask _ _ _ _ _ (.done true), by simp [Noted, Lookup.find, once, Lookup.side]⟩
  · rintro ⟨_, _ | _, _ | _⟩ <;> simp [differs, Lookup.side]
  · refine .kept (stays := []) (pairs := [⟨(), some (), none⟩]) (list := true) .saw ⟨?_, ?_, ?_, ?_⟩ ?_
    · simp
    · simp
    · simp [around, once]
    · simp [questions, once]
    · simp [fault, differs]
  · simp [Task.run, Lookup.world, Lookup.find, once]

end Incremental.Seen
