module

public import Incremental.Rule

/-!
Work can use a small part of something large, such as some names of the modules that it imports. It sees a list of
questions with their answers, and its run says under which keys it looked there, not what it found. Where the list is
another one today, a plug-in says under which keys two answers give something else. The earlier result is used again
only when its run looked under none of these, and no two answers that give something where it looked changed places.

This file is what a person reads: the rule, what the rule relies on, and what is proved of it. `Incremental.SeenProof`
holds the proofs. The engine has the rule in `engine/src/used.rs`, and lines two lists up in `engine/src/views.rs`.
-/

@[expose] public section
namespace Incremental.Seen

variable {Other Answer Question Content Key Hash Given Reply Result : Type}

/-! ## What work sees -/

/-- A question with its answer, which is `none` where nothing is there. Where an answer is not known there is no list,
and the work runs. -/
abbrev Entry (Question Content : Type) := Question × Option Content

/-- What counts of a list: each question once, where it came first. A list that stands in another one is written out. -/
def once [DecidableEq Question] : List (Entry Question Content) → List (Entry Question Content)
  | [] => []
  | entry :: entries => entry :: (once entries).filter (·.1 ≠ entry.1)

/-- The questions of a list, in order, each once. -/
def questions [DecidableEq Question] (list : List (Entry Question Content)) : List Question :=
  (once list).map (·.1)

/-- What stands under the keys. The work finds under keys what all answers of its list give there, put together in the
order of the list. -/
structure Lookup (Question Content Key Given Reply : Type) where
  /-- What an answer gives under a key, `none` for most keys. Only the question and the content decide it. -/
  gives : Question → Content → Key → Option Given
  /-- What the work finds where no answer gives anything. -/
  start : Reply
  /-- What it finds with one more thing under a key. -/
  step : Reply → Key × Given → Reply

/-- What an answer gives under a key. That is nothing where nothing is there or the list does not have the question. -/
def Lookup.side (lookup : Lookup Question Content Key Given Reply) (question : Question) (answer : Option Content)
    (key : Key) : Option Given :=
  answer.bind (lookup.gives question · key)

/-- What an answer gives under these keys. -/
def Lookup.under (lookup : Lookup Question Content Key Given Reply) (keys : List Key) (question : Question)
    (answer : Option Content) : List (Key × Given) :=
  keys.filterMap fun key => (lookup.side question answer key).map (key, ·)

/-- What the work finds under these keys. -/
def Lookup.find [DecidableEq Question] (lookup : Lookup Question Content Key Given Reply)
    (list : List (Entry Question Content)) (keys : List Key) : Reply :=
  ((once list).flatMap fun (question, answer) => lookup.under keys question answer).foldl lookup.step lookup.start

/-- One thing that the work can ask. -/
inductive Look (Other Key : Type) where
  /-- Something beside the list. It is noted with its answer, and `Incremental.Rule` is about that. -/
  | other (question : Other)
  /-- What stands under these keys, put together: mostly a single one. -/
  | keys (keys : List Key)
  /-- Which questions the list has, and in which order. -/
  | list
  /-- The list with its answers. -/
  | all

/-- What it can get. -/
inductive Got (Answer Question Content Reply : Type) where
  | other (answer : Answer)
  | reply (reply : Reply)
  | list (questions : List Question)
  | all (list : List (Entry Question Content))

/-- What the work gets where the list is this one and all else is as `rest` says. -/
def Lookup.world [DecidableEq Question] (lookup : Lookup Question Content Key Given Reply) (rest : Other → Answer)
    (list : List (Entry Question Content)) : Look Other Key → Got Answer Question Content Reply
  | .other question => .other (rest question)
  | .keys keys => .reply (lookup.find list keys)
  | .list => .list (questions list)
  | .all => .all (once list)

/-! ## What differs between two lists -/

/-- A question with two answers. A side is `none` where nothing is there and also where the list does not have the
question: the plug-in is told the same. -/
structure Pair (Question Content : Type) where
  question : Question
  before : Option Content
  now : Option Content
  deriving DecidableEq, Repr

/-- The pair by which the plug-in says under which keys an answer gives anything. -/
def whole (entry : Entry Question Content) : Pair Question Content := ⟨entry.1, none, entry.2⟩

/-- What is said of two lists. -/
structure Changes (Question Content : Type) where
  /-- Questions with two answers that are not the same. -/
  pairs : List (Pair Question Content)
  /-- Questions that do not keep their order, each with those that it passed. -/
  moved : List (Entry Question Content × List (Entry Question Content))
  /-- Whether the questions or their order are others. -/
  list : Bool

/-- Each question whose answer is another one, that is gone, or that is new. -/
def changed [DecidableEq Question] [DecidableEq Content] (before now : List (Entry Question Content)) :
    List (Pair Question Content) :=
  ((once before).filterMap fun (question, answer) =>
    match now.lookup question with
    | none => some ⟨question, answer, none⟩
    | some today => if answer = today then none else some ⟨question, answer, today⟩) ++
  (once now).filterMap fun (question, today) =>
    if question ∈ questions before then none else some ⟨question, none, today⟩

/-- Two questions that both lists have changed places: each stands on another side of the other one now. -/
def Crossed (before now : List Question) (one other : Question) : Prop :=
  [one, other].Sublist before ∧ [other, one].Sublist now ∨ [other, one].Sublist before ∧ [one, other].Sublist now

instance [DecidableEq Question] (before now : List Question) (one other : Question) :
    Decidable (Crossed before now one other) :=
  inferInstanceAs (Decidable (_ ∨ _))

/-- What has to be said at least of two lists. Of two questions that changed places one has moved and passed the other.
Each stands there with either of its two answers. To say more is no fault. -/
structure LinedUp [DecidableEq Question] [DecidableEq Content] (before now : List (Entry Question Content))
    (changes : Changes Question Content) : Prop where
  pairs : ∀ pair ∈ changed before now, pair ∈ changes.pairs
  moved : ∀ one other, Crossed (questions before) (questions now) one other →
    ∃ entry passed, (entry, passed) ∈ changes.moved ∧ ∃ past ∈ passed,
      (entry.1 = one ∧ past.1 = other ∨ entry.1 = other ∧ past.1 = one) ∧
      (before.lookup entry.1 = some entry.2 ∨ now.lookup entry.1 = some entry.2) ∧
      (before.lookup past.1 = some past.2 ∨ now.lookup past.1 = some past.2)
  list : questions before ≠ questions now → changes.list = true

/-! ## The rule -/

/-- What a run says that it used of the list. A key is written as its hash, and two keys can have one hash. -/
structure Used (Hash : Type) where
  keys : List Hash
  /-- Whether it used the list itself: which questions there are, or their order. -/
  list : Bool

/-- Why the work runs. -/
inductive Fault (Question Content Hash : Type) where
  /-- This is another one, and the run did not say what it used. -/
  | unsaid (pair : Pair Question Content)
  /-- The run used the list itself, and it is another one. -/
  | list
  /-- The plug-in does not know where these two differ. -/
  | unknown (pair : Pair Question Content)
  /-- These two differ under this key, and the run used it. -/
  | used (pair : Pair Question Content) (key : Hash)
  /-- The first one passed the second one, which gives something under this key. The run used it, and also a key like it
  under which the first one gives something. -/
  | moved (entry past : Entry Question Content) (key : Hash)
  deriving DecidableEq, Repr

/-- The keys that the plug-in names for a pair and that the run used. -/
def hits [DecidableEq Hash] (differs : Pair Question Content → Option (List Hash)) (used : Used Hash)
    (pair : Pair Question Content) : List Hash :=
  ((differs pair).getD []).filter (· ∈ used.keys)

/-- What is wrong with a question that passed another one, if anything. -/
def crossing [DecidableEq Hash] (differs : Pair Question Content → Option (List Hash)) (alike : Hash → Hash → Bool)
    (used : Used Hash) (entry past : Entry Question Content) : Option (Fault Question Content Hash) :=
  if hits differs used (whole entry) = [] then none
  else if (differs (whole past)).isNone then some (.unknown (whole past))
  else ((hits differs used (whole past)).find? fun key => (hits differs used (whole entry)).any (alike · key)).map
    (.moved entry past)

/-- **The rule.** What is wrong with a result, if anything. `differs` is what the plug-in says of two answers: the keys
under which they give something else, or `none` where it does not know. `alike` says which two keys count as one where
two questions changed places. For the engine a key is a kind and a name, and those with one name are alike. -/
def fault [DecidableEq Hash] (differs : Pair Question Content → Option (List Hash)) (alike : Hash → Hash → Bool)
    (used : Option (Used Hash)) (changes : Changes Question Content) : Option (Fault Question Content Hash) :=
  let asked := changes.pairs ++ changes.moved.map (whole ·.1)
  match used with
  | none => asked.head?.map .unsaid
  | some used =>
    if used.list && changes.list then some .list
    else match asked.find? fun pair => (differs pair).isNone with
      | some pair => some (.unknown pair)
      | none =>
        (changes.pairs.findSome? fun pair => (hits differs used pair).head?.map (.used pair)).or
          (changes.moved.findSome? fun (entry, passed) => passed.findSome? (crossing differs alike used entry))

/-- The lists at which a result is used: the one that its run saw, and each that was compared with one of them and
showed no fault. -/
inductive Holds [DecidableEq Question] [DecidableEq Content] [DecidableEq Hash]
    (differs : Pair Question Content → Option (List Hash)) (alike : Hash → Hash → Bool) (used : Option (Used Hash))
    (saw : List (Entry Question Content)) : List (Entry Question Content) → Prop where
  | saw : Holds differs alike used saw saw
  | kept {before now changes} : Holds differs alike used saw before → LinedUp before now changes →
      fault differs alike used changes = none → Holds differs alike used saw now

/-! ## What the rule relies on

The rule checks none of this. -/

/-- One thing that a run asked and got is accounted for: something beside the list is in the notes, and the run got the
rest from the list `saw` and said that it used it. Keys that it put together are alike, and so is a key to itself. Only
a run that says nothing may use the answers themselves. -/
def Noted [DecidableEq Question] (lookup : Lookup Question Content Key Given Reply) (hash : Key → Hash)
    (alike : Hash → Hash → Bool) (notes : List (Other × Answer)) (used : Option (Used Hash))
    (saw : List (Entry Question Content)) : Look Other Key × Got Answer Question Content Reply → Prop
  | (.other question, got) => ∃ answer, got = .other answer ∧ (question, answer) ∈ notes
  | (.keys keys, got) => got = .reply (lookup.find saw keys) ∧ ∀ said, used = some said →
      ∀ key ∈ keys, hash key ∈ said.keys ∧ ∀ other ∈ keys, alike (hash key) (hash other) = true
  | (.list, got) => got = .list (questions saw) ∧ ∀ said, used = some said → said.list = true
  | (.all, got) => got = .all (once saw) ∧ used = none

/-- **The duty of a run.** The work gave this result, and all that it asked is accounted for. -/
def CameFrom [DecidableEq Question] (lookup : Lookup Question Content Key Given Reply) (hash : Key → Hash)
    (alike : Hash → Hash → Bool) (notes : List (Other × Answer)) (used : Option (Used Hash))
    (saw : List (Entry Question Content)) (result : Result)
    (task : Task (Look Other Key) (Got Answer Question Content Reply) Result) : Prop :=
  ∃ asked, task.Ran asked result ∧ ∀ one ∈ asked, Noted lookup hash alike notes used saw one

/-- **The duty of the plug-in.** Under each key that it does not name, the two sides give the same. -/
def Right (lookup : Lookup Question Content Key Given Reply) (hash : Key → Hash)
    (differs : Pair Question Content → Option (List Hash)) : Prop :=
  ∀ pair named, differs pair = some named → ∀ key, hash key ∉ named →
    lookup.side pair.question pair.before key = lookup.side pair.question pair.now key

/-! ## What is proved -/

/-- **A result that is used again is the one a run today would give**, where the list is `now` and all else that the run
asked has the answer that is noted. How keys are hashed does not matter. -/
def Sound : Prop :=
  ∀ {Other Answer Question Content Key Hash Given Reply Result : Type} [DecidableEq Question] [DecidableEq Content]
    [DecidableEq Hash] (lookup : Lookup Question Content Key Given Reply) (hash : Key → Hash)
    (differs : Pair Question Content → Option (List Hash)) (alike : Hash → Hash → Bool) (notes : List (Other × Answer))
    (used : Option (Used Hash)) (saw now : List (Entry Question Content)) (result : Result)
    (task : Task (Look Other Key) (Got Answer Question Content Reply) Result) (rest : Other → Answer),
    CameFrom lookup hash alike notes used saw result task → Right lookup hash differs →
    (∀ note ∈ notes, rest note.1 = note.2) → Holds differs alike used saw now →
    task.run (lookup.world rest now) = result

/-- That a reason is so. -/
def Fault.IsSo [DecidableEq Hash] (differs : Pair Question Content → Option (List Hash)) (alike : Hash → Hash → Bool)
    (used : Option (Used Hash)) (changes : Changes Question Content) : Fault Question Content Hash → Prop
  | .unsaid pair => used = none ∧ (pair ∈ changes.pairs ∨ ∃ one ∈ changes.moved, pair = whole one.1)
  | .list => changes.list = true ∧ ∃ said, used = some said ∧ said.list = true
  | .unknown pair => differs pair = none ∧ ∃ said, used = some said ∧
      (pair ∈ changes.pairs ∨ ∃ one ∈ changes.moved, pair = whole one.1 ∨
        hits differs said (whole one.1) ≠ [] ∧ ∃ past ∈ one.2, pair = whole past)
  | .used pair key => pair ∈ changes.pairs ∧ ∃ said, used = some said ∧ key ∈ hits differs said pair
  | .moved entry past key => ∃ passed, (entry, passed) ∈ changes.moved ∧ past ∈ passed ∧ ∃ said, used = some said ∧
      key ∈ hits differs said (whole past) ∧ ∃ own ∈ hits differs said (whole entry), alike own key = true

/-- The work runs exactly when one of the reasons is so, and the reason that the rule gives is so. -/
def RunExact : Prop :=
  ∀ {Question Content Hash : Type} [DecidableEq Hash] (differs : Pair Question Content → Option (List Hash))
    (alike : Hash → Hash → Bool) (used : Option (Used Hash)) (changes : Changes Question Content),
    match fault differs alike used changes with
    | some why => why.IsSo differs alike used changes
    | none => ∀ why : Fault Question Content Hash, ¬why.IsSo differs alike used changes

/-! ### How the engine lines two lists up -/

/-- What the engine says of two lists, where the questions in `stays` keep their order. Each other question that both
have moved, and it passed each one with which it changed places. -/
def lineUp [DecidableEq Question] [DecidableEq Content] (stays : List Question)
    (before now : List (Entry Question Content)) : Changes Question Content where
  pairs := changed before now
  moved := ((once now).filter fun entry => entry.1 ∈ questions before ∧ entry.1 ∉ stays).map fun entry =>
    (entry, (once now).filter fun past => Crossed (questions before) (questions now) entry.1 past.1)
  list := decide (questions before ≠ stays ∨ questions now ≠ stays)

/-- That says enough, whichever questions `stays` has in an order that both lists have. -/
def LineUpEnough : Prop :=
  ∀ {Question Content : Type} [DecidableEq Question] [DecidableEq Content] (before now : List (Entry Question Content))
    (stays : List Question), stays.Sublist (questions before) → stays.Sublist (questions now) →
    LinedUp before now (lineUp stays before now)

/-- No list of questions that keep their order is longer than this one. The engine takes such a one. -/
def Longest (stays before now : List Question) : Prop :=
  stays.Sublist before ∧ stays.Sublist now ∧
    ∀ other : List Question, other.Sublist before → other.Sublist now → other.length ≤ stays.length

/-- With a longest `stays` it says no more than is so. Each pair is of a question whose answer is another one, each
question that moved passed one in `stays`, and the list counts as another one only where the questions or their order
are others. -/
def LineUpExact : Prop :=
  ∀ {Question Content : Type} [DecidableEq Question] [DecidableEq Content] (before now : List (Entry Question Content))
    (stays : List Question), Longest stays (questions before) (questions now) →
    (∀ pair ∈ (lineUp stays before now).pairs, before.lookup pair.question ≠ now.lookup pair.question) ∧
    (∀ one ∈ (lineUp stays before now).moved, ∃ past ∈ one.2, past.1 ∈ stays) ∧
    ((lineUp stays before now).list = true → questions before ≠ questions now)

/-- What differs between two lists that have the same questions at the same places. -/
def sideBySide [DecidableEq Content] (before now : List (Entry Question Content)) : Changes Question Content where
  pairs := (before.zip now).filterMap fun (one, today) =>
    if one.2 = today.2 then none else some ⟨one.1, one.2, today.2⟩
  moved := []
  list := false

/-- The engine compares two lists with the same questions at the same places side by side, and that says enough. It says
more than it has to only where a list has two answers to one question. -/
def SideBySide : Prop :=
  ∀ {Question Content : Type} [DecidableEq Question] [DecidableEq Content] (before now : List (Entry Question Content)),
    before.map (·.1) = now.map (·.1) → LinedUp before now (sideBySide before now) ∧
      (OneAnswer before → OneAnswer now → ∀ pair ∈ (sideBySide before now).pairs, pair ∈ changed before now)

/-! ### What hashes cost, and a plug-in that forgets -/

/-- What a plug-in says of keys, written as hashes. -/
def hashed (hash : Key → Hash) (differs : Pair Question Content → Option (List Key)) :
    Pair Question Content → Option (List Hash) :=
  fun pair => (differs pair).map (·.map hash)

/-- What a run says of keys, written as hashes. -/
def Used.hashed (hash : Key → Hash) (used : Used Key) : Used Hash :=
  ⟨used.keys.map hash, used.list⟩

/-- Hashes cost runs and nothing else, and so does it to call more keys alike: what is used again by the hashes of the
keys is used again by the keys. -/
def HashOnlyRunsMore : Prop :=
  ∀ {Question Content Key Hash : Type} [DecidableEq Key] [DecidableEq Hash] (hash : Key → Hash)
    (differs : Pair Question Content → Option (List Key)) (alike : Key → Key → Bool) (alike_hashes : Hash → Hash → Bool)
    (used : Option (Used Key)) (changes : Changes Question Content),
    (∀ one other, alike one other = true → alike_hashes (hash one) (hash other) = true) →
    fault (hashed hash differs) alike_hashes (used.map (·.hashed hash)) changes = none →
    fault differs alike used changes = none

/-- Two keys with one hash can cost a run. -/
def HashCanRunMore : Prop :=
  ∃ (hash : Bool → Unit) (differs : Pair Unit Unit → Option (List Bool)) (used : Used Bool)
    (changes : Changes Unit Unit),
    fault differs (· == ·) (some used) changes = none ∧
      fault (hashed hash differs) (· == ·) (some (used.hashed hash)) changes ≠ none

/-- Without the duty of the plug-in the rule is wrong. This one names each key under which there is something else
today, and says nothing of a key under which there is nothing any more. All else is as `Sound` asks, and a run today
gives another result. -/
def GoneNeeded : Prop :=
  ∃ (lookup : Lookup Unit Unit Unit Unit Bool) (differs : Pair Unit Unit → Option (List Unit)) (used : Used Unit)
    (saw now : List (Entry Unit Unit)) (result : Bool) (task : Task (Look Empty Unit) (Got Empty Unit Unit Bool) Bool),
    CameFrom lookup id (· == ·) [] (some used) saw result task ∧
    (∀ pair, ∃ named, differs pair = some named ∧ ∀ key, key ∉ named →
      lookup.side pair.question pair.now key = lookup.side pair.question pair.before key ∨
        lookup.side pair.question pair.now key = none) ∧
    Holds differs (· == ·) (some used) saw now ∧ task.run (lookup.world nofun now) ≠ result

end Incremental.Seen
