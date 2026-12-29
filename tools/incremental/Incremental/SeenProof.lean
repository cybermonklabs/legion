module

public import Incremental.Seen
public import Incremental.RuleProof

/-! The proofs of what `Incremental.Seen` states. -/

public section
namespace Incremental.Seen

variable {Other Answer Question Content Key Hash Given Reply Result : Type}

/-! ### Lists -/

theorem ordered {one other : Question} {list : List Question} (nodup : list.Nodup) (first : [one, other].Sublist list) :
    ¬[other, one].Sublist list := by
  induction list with
  | nil => simp at first
  | cons head tail ih =>
    obtain ⟨out, nodup⟩ := List.nodup_cons.mp nodup
    intro second
    rcases List.sublist_cons_iff.mp first with first | ⟨_, eq, first⟩ <;>
      rcases List.sublist_cons_iff.mp second with second | ⟨_, eq', second⟩
    · exact ih nodup first second
    · have in_tail := first.subset (a := other) (by simp)
      cases eq'; exact out in_tail
    · have in_tail := second.subset (a := one) (by simp)
      cases eq; exact out in_tail
    · cases eq; cases eq'; exact out (List.singleton_sublist.mp first)

theorem in_an_order {one other : Question} {list : List Question} (ne : one ≠ other) (h : one ∈ list)
    (h' : other ∈ list) : [one, other].Sublist list ∨ [other, one].Sublist list := by
  induction list with
  | nil => cases h
  | cons head tail ih =>
    rcases List.mem_cons.mp h with rfl | in_tail <;> rcases List.mem_cons.mp h' with rfl | in_tail'
    · exact absurd rfl ne
    · exact .inl ((List.singleton_sublist.mpr in_tail').cons_cons _)
    · exact .inr ((List.singleton_sublist.mpr in_tail).cons_cons _)
    · exact (ih in_tail in_tail').imp (·.cons _) (·.cons _)

theorem Crossed.of_sublist {before now before' now' : List Question} {one other : Question}
    (crossed : Crossed before now one other) (sub : before.Sublist before') (sub' : now.Sublist now') :
    Crossed before' now' one other :=
  crossed.imp (fun h => ⟨h.1.trans sub, h.2.trans sub'⟩) (fun h => ⟨h.1.trans sub, h.2.trans sub'⟩)

theorem Crossed.mem {before now : List Question} {one other : Question} (crossed : Crossed before now one other) :
    (one ∈ before ∧ one ∈ now) ∧ other ∈ before ∧ other ∈ now := by
  rcases crossed with ⟨h, h'⟩ | ⟨h, h'⟩ <;>
    exact ⟨⟨h.subset (by simp), h'.subset (by simp)⟩, h.subset (by simp), h'.subset (by simp)⟩

/-- Two lists of the same questions, of which no two changed places, are the same. -/
theorem eq_of_uncrossed {before now : List Question} (nodup : before.Nodup) (nodup' : now.Nodup)
    (same : ∀ question, question ∈ before ↔ question ∈ now)
    (uncrossed : ∀ one ∈ before, ∀ other ∈ before, ¬Crossed before now one other) : before = now := by
  induction before generalizing now with
  | nil => exact (List.eq_nil_iff_forall_not_mem.mpr fun question h => by simpa using (same question).mpr h).symm
  | cons one before ih => cases now with
    | nil => simpa using (same one).mp (List.mem_cons_self ..)
    | cons other now =>
      obtain ⟨out, rest⟩ := List.nodup_cons.mp nodup
      obtain ⟨out', rest'⟩ := List.nodup_cons.mp nodup'
      by_cases eq : one = other
      · subst eq
        refine congrArg (one :: ·) (ih rest rest' (fun question => ?_) fun a h b h' crossed => ?_)
        · have := same question
          by_cases eq : question = one
          · subst eq; simp [out, out']
          · simpa [eq] using this
        · exact uncrossed a (List.mem_cons_of_mem _ h) b (List.mem_cons_of_mem _ h')
            (crossed.of_sublist (List.sublist_cons_self ..) (List.sublist_cons_self ..))
      · have h : one ∈ now := by simpa [eq] using (same one).mp (List.mem_cons_self ..)
        have h' : other ∈ before := by simpa [Ne.symm eq] using (same other).mpr (List.mem_cons_self ..)
        exact absurd (.inl ⟨(List.singleton_sublist.mpr h').cons_cons _, (List.singleton_sublist.mpr h).cons_cons _⟩)
          (uncrossed one (List.mem_cons_self ..) other (List.mem_cons_of_mem _ h'))

theorem flatMap_same {One Two : Type} {f g : One → List Two} (list : List One) (same : ∀ one ∈ list, f one = g one) :
    list.flatMap f = list.flatMap g := by
  induction list with
  | nil => rfl
  | cons one list ih =>
    rw [List.flatMap_cons, List.flatMap_cons, same one (List.mem_cons_self ..),
      ih fun one h => same one (List.mem_cons_of_mem _ h)]

theorem filterMap_same {One Two : Type} {f g : One → Option Two} (list : List One)
    (same : ∀ one ∈ list, f one = g one) : list.filterMap f = list.filterMap g := by
  induction list with
  | nil => rfl
  | cons one list ih =>
    rw [List.filterMap_cons, List.filterMap_cons, same one (List.mem_cons_self ..),
      ih fun one h => same one (List.mem_cons_of_mem _ h)]

/-- What questions give in two orders is the same where no two that give something changed places. -/
theorem flatMap_uncrossed {before now : List Question} (gives : Question → List Given) (nodup : before.Nodup)
    (nodup' : now.Nodup) (same : ∀ question, gives question ≠ [] → (question ∈ before ↔ question ∈ now))
    (uncrossed : ∀ one other, gives one ≠ [] → gives other ≠ [] → ¬Crossed before now one other) :
    before.flatMap gives = now.flatMap gives := by
  have those : ∀ list : List Question, list.flatMap gives =
      (list.filter fun question => !(gives question).isEmpty).flatMap gives := by
    intro list
    induction list with
    | nil => rfl
    | cons one list ih => cases h : gives one <;> simp [h, ih]
  rw [those before, those now, eq_of_uncrossed (nodup.sublist List.filter_sublist) (nodup'.sublist List.filter_sublist)]
  · intro question
    simp only [List.mem_filter, and_congr_left_iff, Bool.not_eq_true', List.isEmpty_eq_false_iff]
    exact same question
  · intro one h other h' crossed
    simp only [List.mem_filter, Bool.not_eq_true', List.isEmpty_eq_false_iff] at h h'
    exact uncrossed one other h.2 h'.2 (crossed.of_sublist List.filter_sublist List.filter_sublist)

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

/-- What a list gives, by its questions. -/
theorem once_by_question {One : Type} (gives : Question → Option Content → List One)
    (list : List (Entry Question Content)) : ((once list).flatMap fun entry => gives entry.1 entry.2) =
      (questions list).flatMap fun question => ((list.lookup question).map (gives question)).getD [] := by
  rw [questions, List.flatMap_map]
  exact flatMap_same _ fun entry h => by simp [(mem_once list entry.1 entry.2).mp h]

theorem once_same {before now : List (Entry Question Content)} (same : questions before = questions now)
    (same_answers : ∀ question, before.lookup question = now.lookup question) : once before = once now := by
  have through := fun list : List (Entry Question Content) =>
    once_by_question (fun question answer => [(question, answer)]) list
  have id : ∀ list : List (Entry Question Content), (list.flatMap fun entry => [(entry.1, entry.2)]) = list := by
    intro list; simp
  rw [← id (once before), ← id (once now), through, through, same]
  exact flatMap_same _ fun question _ => by rw [same_answers]

end

/-! ### What differs between two lists -/

section
variable [DecidableEq Question] [DecidableEq Content] {before now : List (Entry Question Content)}

/-- A pair is in `changed` exactly where its question has two answers, or one, that are not the same. -/
theorem mem_changed (pair : Pair Question Content) : pair ∈ changed before now ↔
    before.lookup pair.question ≠ now.lookup pair.question ∧
      pair.before = (before.lookup pair.question).join ∧ pair.now = (now.lookup pair.question).join := by
  obtain ⟨question, one, two⟩ := pair
  simp only [changed, List.mem_append, List.mem_filterMap, Prod.exists, mem_once]
  constructor
  · rintro (⟨q, answer, found, h⟩ | ⟨q, today, there, h⟩)
    · split at h
      · next gone => cases h; simp [found, gone]
      · next today there =>
        split at h
        · cases h
        · next ne => cases h; simp [found, there, ne]
    · split at h
      · cases h
      · next out =>
        cases h
        cases found : before.lookup question with
        | none => simp [there]
        | some answer => exact absurd ((mem_questions ..).mpr ⟨_, found⟩) out
  · rintro ⟨ne, is, is'⟩
    cases found : before.lookup question with
    | some answer =>
      refine .inl ⟨question, answer, found, ?_⟩
      cases there : now.lookup question with
      | none => simp_all
      | some today =>
        have : answer ≠ today := fun eq => ne (by rw [found, there, eq])
        simp_all
    | none =>
      cases there : now.lookup question with
      | none => simp [found, there] at ne
      | some today =>
        have out : question ∉ questions before := by simp [mem_questions, found]
        exact .inr ⟨question, today, there, by simp_all⟩

end

/-! ### The rule -/

section
variable [DecidableEq Hash] (differs : Pair Question Content → Option (List Hash)) (alike : Hash → Hash → Bool)

theorem mem_hits (used : Used Hash) (pair : Pair Question Content) (key : Hash) :
    key ∈ hits differs used pair ↔ ∃ named, differs pair = some named ∧ key ∈ named ∧ key ∈ used.keys := by
  unfold hits
  cases differs pair <;> simp

theorem crossing_some (used : Used Hash) (entry past : Entry Question Content) (why : Fault Question Content Hash)
    (is : crossing differs alike used entry past = some why) : hits differs used (whole entry) ≠ [] ∧
      (differs (whole past) = none ∧ why = .unknown (whole past) ∨
        ∃ key, why = .moved entry past key ∧ key ∈ hits differs used (whole past) ∧
          ∃ own ∈ hits differs used (whole entry), alike own key = true) := by
  unfold crossing at is
  split at is
  · cases is
  · next gives =>
    refine ⟨gives, ?_⟩
    split at is
    · next unknown => exact .inl ⟨by simpa using unknown, (Option.some.inj is).symm⟩
    · obtain ⟨key, first, rfl⟩ := Option.map_eq_some_iff.mp is
      exact .inr ⟨key, rfl, List.mem_of_find?_eq_some first, by simpa using List.find?_some first⟩

theorem crossing_none (used : Used Hash) (entry past : Entry Question Content) :
    crossing differs alike used entry past = none ↔ hits differs used (whole entry) = [] ∨
      differs (whole past) ≠ none ∧ ∀ key ∈ hits differs used (whole past), ∀ own ∈ hits differs used (whole entry),
        alike own key = false := by
  unfold crossing
  split
  · next nothing => simp [nothing]
  · next gives =>
    split
    · next unknown => simp only [Option.isNone_iff_eq_none] at unknown; simp [gives, unknown]
    · next known =>
      simp only [Option.isNone_iff_eq_none] at known
      simp [gives, known]

/-- What is so where nothing is wrong. -/
theorem fault_none (used : Option (Used Hash)) (changes : Changes Question Content) :
    fault differs alike used changes = none ↔ used = none ∧ changes.pairs = [] ∧ changes.moved = [] ∨
      ∃ said, used = some said ∧ (said.list = true → changes.list = false) ∧
        (∀ pair ∈ changes.pairs, differs pair ≠ none ∧ hits differs said pair = []) ∧
        ∀ one ∈ changes.moved, differs (whole one.1) ≠ none ∧
          ∀ past ∈ one.2, crossing differs alike said one.1 past = none := by
  cases used with
  | none => simp [fault]
  | some said =>
    simp only [fault, reduceCtorEq, false_and, false_or, Option.some.injEq, exists_eq_left']
    split
    · next both =>
      simp only [Bool.and_eq_true] at both
      simp [both]
    · next not_both =>
      have list_same : said.list = true → changes.list = false := by
        intro uses
        simpa [uses] using not_both
      split
      · next pair unknown =>
        have asked := List.mem_of_find?_eq_some unknown
        have not_known := List.find?_some unknown
        simp only [Option.isNone_iff_eq_none] at not_known
        simp only [reduceCtorEq, false_iff, not_and]
        intro _ pairs moved
        rcases List.mem_append.mp asked with asked | asked
        · exact (pairs pair asked).1 not_known
        · obtain ⟨one, h, rfl⟩ := List.mem_map.mp asked
          exact (moved one h).1 not_known
      · next all_known =>
        simp only [List.find?_eq_none, Option.isNone_iff_eq_none, List.mem_append, List.mem_map] at all_known
        simp only [Option.or_eq_none_iff, List.findSome?_eq_none_iff, Option.map_eq_none_iff, List.head?_eq_none_iff]
        constructor
        · rintro ⟨pairs, moved⟩
          exact ⟨list_same, fun pair h => ⟨all_known pair (.inl h), pairs pair h⟩,
            fun one h => ⟨all_known _ (.inr ⟨one, h, rfl⟩), moved one h⟩⟩
        · exact fun ⟨_, pairs, moved⟩ => ⟨fun pair h => (pairs pair h).2, fun one h => (moved one h).2⟩

end

/-- What two lists have in common for a run that said this of what it used. -/
def Same [DecidableEq Question] (lookup : Lookup Question Content Key Given Reply) (hash : Key → Hash)
    (alike : Hash → Hash → Bool) (used : Option (Used Hash)) (before now : List (Entry Question Content)) : Prop :=
  (∀ keys, (∀ said, used = some said → ∀ key ∈ keys, hash key ∈ said.keys ∧
      ∀ other ∈ keys, alike (hash key) (hash other) = true) → lookup.find now keys = lookup.find before keys) ∧
    ((∀ said, used = some said → said.list = true) → questions now = questions before) ∧
    (used = none → once now = once before)

section
variable [DecidableEq Question] [DecidableEq Content]

/-- Where the plug-in names nothing under a key for each pair, each question gives the same there as before. -/
theorem side_same (lookup : Lookup Question Content Key Given Reply) (key : Key)
    {before now : List (Entry Question Content)}
    (same : ∀ pair ∈ changed before now,
      lookup.side pair.question pair.before key = lookup.side pair.question pair.now key) (question : Question) :
    (before.lookup question).bind (lookup.side question · key) =
      (now.lookup question).bind (lookup.side question · key) := by
  by_cases eq : before.lookup question = now.lookup question
  · rw [eq]
  · have := same ⟨question, (before.lookup question).join, (now.lookup question).join⟩
      ((mem_changed _).mpr ⟨eq, rfl, rfl⟩)
    cases found : before.lookup question <;> cases there : now.lookup question <;>
      simp_all [Lookup.side]

variable [DecidableEq Hash] {lookup : Lookup Question Content Key Given Reply} {hash : Key → Hash}
  {differs : Pair Question Content → Option (List Hash)} {alike : Hash → Hash → Bool} {used : Option (Used Hash)}

theorem same_of_no_fault (right : Right lookup hash differs)
    {before now : List (Entry Question Content)} {changes : Changes Question Content}
    (lined : LinedUp before now changes) (no_fault : fault differs alike used changes = none) :
    Same lookup hash alike used before now := by
  rcases (fault_none ..).mp no_fault with ⟨rfl, no_pairs, no_moved⟩ | ⟨said, rfl, list_same, pairs, moved⟩
  · have same_answers : ∀ question, before.lookup question = now.lookup question := by
      intro question
      refine Classical.byContradiction fun ne => ?_
      have := lined.pairs ⟨question, (before.lookup question).join, (now.lookup question).join⟩
        ((mem_changed _).mpr ⟨ne, rfl, rfl⟩)
      simp [no_pairs] at this
    have uncrossed : ∀ one other, ¬Crossed (questions before) (questions now) one other := by
      intro one other crossed
      obtain ⟨entry, passed, h, _⟩ := lined.moved one other crossed
      simp [no_moved] at h
    have same_questions := eq_of_uncrossed (once_nodup before) (once_nodup now)
      (fun question => by simp [mem_questions, same_answers]) fun one _ other _ => uncrossed one other
    have eq := once_same same_questions same_answers
    exact ⟨fun key _ => by simp [Lookup.find, eq], fun _ => same_questions.symm, fun _ => eq.symm⟩
  · refine ⟨fun keys uses => ?_, fun uses => ?_, nofun⟩
    · have uses := uses said rfl
      -- Under each of the keys, each question gives the same as before.
      have same : ∀ question, ((before.lookup question).map (lookup.under keys question)).getD [] =
          ((now.lookup question).map (lookup.under keys question)).getD [] := by
        intro question
        have at_key : ∀ key ∈ keys, _ := fun key h => side_same lookup key (before := before) (now := now)
          (fun pair asked => by
            obtain ⟨known, no_hits⟩ := pairs pair (lined.pairs pair asked)
            obtain ⟨named, known⟩ := Option.ne_none_iff_exists'.mp known
            refine right pair named known key fun names => ?_
            have := (mem_hits differs said pair (hash key)).mpr ⟨named, known, names, (uses key h).1⟩
            simp [no_hits] at this) question
        have by_key : ∀ answer : Option (Option Content), (answer.map (lookup.under keys question)).getD [] =
            keys.filterMap fun key => (answer.bind (lookup.side question · key)).map (key, ·) := by
          intro answer; cases answer <;> simp [Lookup.under]
        rw [by_key, by_key]
        exact filterMap_same _ fun key h => by rw [at_key key h]
      -- An answer that gives something under the keys is named for one of them.
      have hit : ∀ entry : Entry Question Content, differs (whole entry) ≠ none →
          (before.lookup entry.1 = some entry.2 ∨ now.lookup entry.1 = some entry.2) →
          ((now.lookup entry.1).map (lookup.under keys entry.1)).getD [] ≠ [] →
          ∃ key ∈ keys, hash key ∈ hits differs said (whole entry) := by
        intro entry known is gives
        have gives : lookup.under keys entry.1 entry.2 ≠ [] := by
          rcases is with is | is
          · rw [← same, is] at gives; exact gives
          · rw [is] at gives; exact gives
        obtain ⟨⟨key, given⟩, h⟩ := List.exists_mem_of_ne_nil _ gives
        obtain ⟨_, in_keys, h⟩ := List.mem_filterMap.mp h
        obtain ⟨_, gives, eq⟩ := Option.map_eq_some_iff.mp h
        cases eq
        obtain ⟨named, known⟩ := Option.ne_none_iff_exists'.mp known
        refine ⟨key, in_keys, (mem_hits ..).mpr
          ⟨named, known, Classical.byContradiction fun out => ?_, (uses _ in_keys).1⟩⟩
        have nothing : none = lookup.side entry.1 entry.2 key := right _ named known key out
        rw [gives] at nothing
        cases nothing
      unfold Lookup.find
      refine congrArg (List.foldl lookup.step lookup.start) ?_
      refine (once_by_question (lookup.under keys) now).trans
        (Eq.trans ?_ (once_by_question (lookup.under keys) before).symm)
      rw [flatMap_same (questions before) fun question _ => same question]
      refine (flatMap_uncrossed _ (once_nodup before) (once_nodup now) (fun question gives => ?_) ?_).symm
      · constructor <;> intro _
        · cases there : now.lookup question with
          | none => simp [there] at gives
          | some today => exact (mem_questions ..).mpr ⟨_, there⟩
        · cases found : before.lookup question with
          | none => rw [← same, found] at gives; simp at gives
          | some answer => exact (mem_questions ..).mpr ⟨_, found⟩
      · intro one other gives gives' crossed
        obtain ⟨entry, passed, h, past, h', which, is, is'⟩ := lined.moved one other crossed
        obtain ⟨known, no_crossing⟩ := moved _ h
        have both : ((now.lookup entry.1).map (lookup.under keys entry.1)).getD [] ≠ [] ∧
            ((now.lookup past.1).map (lookup.under keys past.1)).getD [] ≠ [] := by
          rcases which with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
          · exact ⟨gives, gives'⟩
          · exact ⟨gives', gives⟩
        obtain ⟨key, in_keys, own⟩ := hit entry known is both.1
        rcases (crossing_none ..).mp (no_crossing past h') with nothing | ⟨known', unlike⟩
        · simp only at nothing; simp [nothing] at own
        · obtain ⟨key', in_keys', uses'⟩ := hit past known' is' both.2
          have := unlike _ uses' _ own
          simp [(uses key in_keys).2 key' in_keys'] at this
    · have same := list_same (uses said rfl)
      refine Classical.byContradiction fun ne => ?_
      simp [lined.list (Ne.symm ne)] at same

theorem same_of_holds (right : Right lookup hash differs) {saw now : List (Entry Question Content)}
    (holds : Holds differs alike used saw now) : Same lookup hash alike used saw now := by
  induction holds with
  | saw => exact ⟨fun _ _ => rfl, fun _ => rfl, fun _ => rfl⟩
  | kept _ lined no_fault ih =>
    have next := same_of_no_fault right lined no_fault
    exact ⟨fun keys uses => (next.1 keys uses).trans (ih.1 keys uses), fun uses => (next.2.1 uses).trans (ih.2.1 uses),
      fun nobody => (next.2.2 nobody).trans (ih.2.2 nobody)⟩

end

theorem sound : Sound := by
  intro _ _ _ _ _ _ _ _ _ _ _ _ lookup hash differs alike notes used saw now result task rest came right found holds
  obtain ⟨asked, ran, noted⟩ := came
  obtain ⟨same_keys, same_list, same_all⟩ := same_of_holds right holds
  refine ran.rerun _ fun (look, got) h => ?_
  have one := noted _ h
  cases look with
  | other question =>
    obtain ⟨answer, rfl, in_notes⟩ := one
    exact congrArg Got.other (found (question, answer) in_notes)
  | keys keys => exact (congrArg Got.reply (same_keys keys one.2)).trans one.1.symm
  | list => exact (congrArg Got.list (same_list one.2)).trans one.1.symm
  | all => exact (congrArg Got.all (same_all one.2)).trans one.1.symm

theorem run_exact : RunExact := by
  intro _ _ _ _ differs alike used changes
  split
  · next why is =>
    cases used with
    | none =>
      obtain ⟨pair, first, rfl⟩ := Option.map_eq_some_iff.mp is
      refine ⟨rfl, (List.mem_append.mp (List.mem_of_mem_head? first)).imp id fun h => ?_⟩
      obtain ⟨one, asked, rfl⟩ := List.mem_map.mp h
      exact ⟨one, asked, rfl⟩
    | some said =>
      simp only [fault] at is
      split at is
      · next both =>
        simp only [Bool.and_eq_true] at both
        cases is; exact ⟨both.2, said, rfl, both.1⟩
      · split at is
        · next pair unknown =>
          cases is
          refine ⟨by simpa using List.find?_some unknown, said, rfl, ?_⟩
          refine (List.mem_append.mp (List.mem_of_find?_eq_some unknown)).imp id fun h => ?_
          obtain ⟨one, asked, rfl⟩ := List.mem_map.mp h
          exact ⟨one, asked, .inl rfl⟩
        · rcases Option.or_eq_some_iff.mp is with is | ⟨_, is⟩
          · obtain ⟨pair, asked, is⟩ := List.exists_of_findSome?_eq_some is
            obtain ⟨key, first, rfl⟩ := Option.map_eq_some_iff.mp is
            exact ⟨asked, said, rfl, List.mem_of_mem_head? first⟩
          · obtain ⟨⟨entry, passed⟩, asked, is⟩ := List.exists_of_findSome?_eq_some is
            obtain ⟨past, h, is⟩ := List.exists_of_findSome?_eq_some is
            obtain ⟨gives, ⟨unknown, rfl⟩ | ⟨key, rfl, uses, own⟩⟩ := crossing_some differs alike said entry past why is
            · exact ⟨unknown, said, rfl, .inr ⟨_, asked, .inr ⟨gives, past, h, rfl⟩⟩⟩
            · exact ⟨passed, asked, h, said, rfl, uses, own⟩
  · next no_fault =>
    intro why is_so
    rcases (fault_none ..).mp no_fault with ⟨rfl, no_pairs, no_moved⟩ | ⟨said, rfl, list_same, pairs, moved⟩
    · cases why with
      | unsaid pair => simp [Fault.IsSo, no_pairs, no_moved] at is_so
      | _ => simp [Fault.IsSo] at is_so
    · cases why with
      | unsaid pair => cases is_so.1
      | list =>
        obtain ⟨other, _, eq, uses⟩ := is_so
        cases eq
        simp [list_same uses] at other
      | unknown pair =>
        obtain ⟨unknown, _, eq, asked | ⟨one, asked, rfl | ⟨gives, past, h, rfl⟩⟩⟩ := is_so <;> cases eq
        · exact (pairs pair asked).1 unknown
        · exact (moved one asked).1 unknown
        · rcases (crossing_none ..).mp ((moved one asked).2 past h) with nothing | ⟨known, _⟩
          · exact gives nothing
          · exact known unknown
      | used pair key =>
        obtain ⟨asked, _, eq, uses⟩ := is_so
        cases eq
        simp [(pairs pair asked).2] at uses
      | moved entry past key =>
        obtain ⟨passed, asked, h, _, eq, uses, own, own_uses, are_alike⟩ := is_so
        cases eq
        rcases (crossing_none ..).mp ((moved _ asked).2 past h) with nothing | ⟨_, unlike⟩
        · simp only at nothing; simp [nothing] at own_uses
        · simp [unlike key uses own own_uses] at are_alike

/-! ### How the engine lines two lists up -/

theorem line_up_enough : LineUpEnough := by
  intro _ _ _ _ before now stays in_before in_now
  refine ⟨fun _ h => h, fun one other crossed => ?_, fun ne => ?_⟩
  · obtain ⟨⟨one_before, one_now⟩, other_before, other_now⟩ := crossed.mem
    obtain ⟨today, there⟩ := (mem_questions now one).mp one_now
    obtain ⟨today', there'⟩ := (mem_questions now other).mp other_now
    have back : Crossed (questions before) (questions now) other one := crossed.symm
    have ne : one ≠ other := by
      rintro rfl
      rcases crossed with ⟨h, _⟩ | ⟨h, _⟩ <;> exact ordered (once_nodup before) h h
    have out : one ∉ stays ∨ other ∉ stays := by
      refine Classical.byContradiction fun both => ?_
      simp only [not_or, Classical.not_not] at both
      rcases in_an_order ne both.1 both.2 with order | order <;> rcases crossed with ⟨h, h'⟩ | ⟨h, h'⟩
      · exact ordered (once_nodup now) (order.trans in_now) h'
      · exact ordered (once_nodup before) (order.trans in_before) h
      · exact ordered (once_nodup before) (order.trans in_before) h
      · exact ordered (once_nodup now) (order.trans in_now) h'
    rcases out with out | out
    · refine ⟨(one, today), _, List.mem_map.mpr ⟨(one, today), List.mem_filter.mpr ⟨(mem_once ..).mpr there, ?_⟩, rfl⟩,
        (other, today'), List.mem_filter.mpr ⟨(mem_once ..).mpr there', ?_⟩, .inl ⟨rfl, rfl⟩, .inr there, .inr there'⟩
      · simp [one_before, out]
      · simpa using crossed
    · refine ⟨(other, today'), _,
        List.mem_map.mpr ⟨(other, today'), List.mem_filter.mpr ⟨(mem_once ..).mpr there', ?_⟩, rfl⟩,
        (one, today), List.mem_filter.mpr ⟨(mem_once ..).mpr there, ?_⟩, .inr ⟨rfl, rfl⟩, .inr there', .inr there⟩
      · simp [other_before, out]
      · simpa using back
  · refine decide_eq_true (Decidable.or_iff_not_imp_left.mpr fun eq eq' => ne ?_)
    exact (Decidable.not_not.mp eq).trans eq'.symm

/-- A question that both lists have and that is not in a longest run stands on another side of one that is. -/
theorem Longest.swapped {stays before now : List Question} (longest : Longest stays before now) {question : Question}
    (in_before : question ∈ before) (in_now : question ∈ now) (out : question ∉ stays) :
    ∃ other ∈ stays, Crossed before now question other := by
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
      exact ⟨other, by simp, .inl ⟨after_it (last_before.subset (by simp)), before_it (first_now.subset (by simp))⟩⟩
  · cases between with
    | nil =>
      simp only [List.append_nil, List.nil_append] at first_before last_now longest
      have more := longest (first' ++ question :: last) (first_before.append (last_before.cons_cons _))
        (first_now.append (last_now.cons_cons _))
      simp at more
      omega
    | cons other rest =>
      exact ⟨other, by simp, .inr ⟨before_it (first_before.subset (by simp)), after_it (last_now.subset (by simp))⟩⟩

theorem line_up_exact : LineUpExact := by
  intro _ _ _ _ before now stays longest
  refine ⟨fun pair h => ((mem_changed pair).mp h).1, fun one h => ?_, fun other same => ?_⟩
  · obtain ⟨entry, asked, rfl⟩ := List.mem_map.mp h
    simp only [List.mem_filter, decide_eq_true_eq] at asked
    obtain ⟨past, stays, crossed⟩ := longest.swapped asked.2.1 (List.mem_map_of_mem asked.1) asked.2.2
    obtain ⟨today, there⟩ := (mem_questions now past).mp crossed.mem.2.2
    exact ⟨(past, today), List.mem_filter.mpr ⟨(mem_once ..).mpr there, by simpa using crossed⟩, stays⟩
  · have all := longest.1.eq_of_length_le (longest.2.2 _ (List.Sublist.refl _) (same ▸ List.Sublist.refl _))
    rcases of_decide_eq_true other with other | other
    · exact other all.symm
    · exact other (same ▸ all.symm)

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
  refine ⟨⟨fun pair h => ?_, fun one other crossed => ?_, fun ne => absurd same_questions ne⟩, ?_⟩
  · obtain ⟨question, one, two⟩ := pair
    obtain ⟨ne, is, is'⟩ := (mem_changed _).mp h
    simp only at ne is is'
    have := in_both question
    simp only [mem_questions] at this
    cases found : before.lookup question <;> cases there : now.lookup question
    · simp [found, there] at ne
    · simp [found, there] at this
    · simp [found, there] at this
    · next answer today =>
      refine List.mem_filterMap.mpr ⟨_, mem_zip before now same question answer today found there, ?_⟩
      have : answer ≠ today := fun eq => ne (by rw [found, there, eq])
      simp_all
  · rw [same_questions] at crossed
    rcases crossed with ⟨h, h'⟩ | ⟨h, h'⟩ <;> exact absurd h' (ordered (once_nodup now) h)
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
      exact (mem_changed _).mpr (by simp [found, there, ne])

/-! ### Hashes, and a plug-in that forgets -/

theorem hits_hashed [DecidableEq Key] [DecidableEq Hash] (hash : Key → Hash)
    (differs : Pair Question Content → Option (List Key)) (used : Used Key) (pair : Pair Question Content) (key : Key)
    (h : key ∈ hits differs used pair) : hash key ∈ hits (hashed hash differs) (used.hashed hash) pair := by
  obtain ⟨named, known, names, uses⟩ := (mem_hits ..).mp h
  exact (mem_hits ..).mpr ⟨_, by simp [hashed, known], List.mem_map_of_mem names, List.mem_map_of_mem uses⟩

theorem hash_only_runs_more : HashOnlyRunsMore := by
  intro _ _ _ _ _ _ hash differs alike alike_hashes used changes more no_fault
  have known : ∀ pair, hashed hash differs pair ≠ none → differs pair ≠ none := by
    intro pair known unknown
    simp [hashed, unknown] at known
  have nothing : ∀ used pair, hits (hashed hash differs) (Used.hashed hash used) pair = [] →
      hits differs used pair = [] := by
    intro used pair nothing
    refine List.eq_nil_iff_forall_not_mem.mpr fun key h => ?_
    simpa [nothing] using hits_hashed hash differs used pair key h
  rw [fault_none] at no_fault ⊢
  refine no_fault.imp (fun ⟨is, rest⟩ => ⟨Option.map_eq_none_iff.mp is, rest⟩) ?_
  rintro ⟨_, is, list_same, pairs, moved⟩
  obtain ⟨by_key, rfl, rfl⟩ := Option.map_eq_some_iff.mp is
  refine ⟨by_key, rfl, list_same, fun pair h => ⟨known pair (pairs pair h).1, nothing by_key pair (pairs pair h).2⟩,
    fun one h => ⟨known _ (moved one h).1, fun past h' => ?_⟩⟩
  refine (crossing_none ..).mpr (((crossing_none ..).mp ((moved one h).2 past h')).imp (nothing by_key _) ?_)
  refine fun ⟨is_known, unlike⟩ => ⟨known _ is_known, fun key uses own own_uses => ?_⟩
  refine Bool.eq_false_iff.mpr fun are_alike => ?_
  have := unlike _ (hits_hashed hash _ _ _ _ uses) _ (hits_hashed hash _ _ _ _ own_uses)
  simp [more _ _ are_alike] at this

theorem hash_can_run_more : HashCanRunMore :=
  ⟨fun _ => (), fun _ => some [true], ⟨[false], false⟩, ⟨[⟨(), none, some ()⟩], [], false⟩, by simp [fault, hits],
    by simp [fault, hits, hashed, Used.hashed]⟩

theorem gone_needed : GoneNeeded := by
  let differs : Pair Unit Unit → Option (List Unit) := fun pair =>
    some (if pair.before = none ∧ pair.now ≠ none then [()] else [])
  refine ⟨⟨fun _ _ _ => some (), false, fun _ _ => true⟩, differs, ⟨[()], false⟩, [((), some ())], [], true,
    .ask (.keys [()]) fun got => .done (got matches .reply true), ?_, ?_, ?_, ?_⟩
  · exact ⟨[(.keys [()], .reply true)], .ask _ _ _ _ _ (.done true),
      by simp [Noted, Lookup.find, Lookup.under, once, Lookup.side]⟩
  · rintro ⟨_, _ | _, _ | _⟩ <;> simp [differs, Lookup.side]
  · refine .kept (changes := lineUp [] _ _) .saw (line_up_enough _ _ [] (List.nil_sublist _) (List.nil_sublist _)) ?_
    simp [fault, hits, lineUp, changed, once, differs]
  · simp [Task.run, Lookup.world, Lookup.find, once]

end Incremental.Seen
