module

public import Incremental.Rule

/-!
Work can use a small part of something large, such as some names of the modules that it imports. It sees a list of
questions with their answers, and its run says under which keys it looked there, not what it found. Where the list is
another one today, a plug-in says under which keys two answers give something else. The earlier result is used again
only when its run looked under none of these.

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

/-- What stands under the keys. The work finds under a key what all answers of its list give there, put together in the
order of the list. -/
structure Lookup (Question Content Key Given Reply : Type) where
  /-- What an answer gives under a key, `none` for most keys. Only the question and the content decide it. -/
  gives : Question → Content → Key → Option Given
  /-- What the work finds where no answer gives anything. -/
  start : Reply
  /-- What it finds with one more thing. -/
  step : Reply → Given → Reply

/-- What an answer gives under a key. That is nothing where nothing is there or the list does not have the question. -/
def Lookup.side (lookup : Lookup Question Content Key Given Reply) (question : Question) (answer : Option Content)
    (key : Key) : Option Given :=
  answer.bind (lookup.gives question · key)

/-- What the work finds under a key. -/
def Lookup.find [DecidableEq Question] (lookup : Lookup Question Content Key Given Reply)
    (list : List (Entry Question Content)) (key : Key) : Reply :=
  ((once list).filterMap fun (question, answer) => lookup.side question answer key).foldl lookup.step lookup.start

/-- One thing that the work can ask. -/
inductive Look (Other Key : Type) where
  /-- Something beside the list. It is noted with its answer, and `Incremental.Rule` is about that. -/
  | other (question : Other)
  /-- What stands under this key. -/
  | key (key : Key)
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
  | .key key => .reply (lookup.find list key)
  | .list => .list (questions list)
  | .all => .all (once list)

/-! ## The rule -/

/-- What a run says that it used of the list. A key is written as its hash, and two keys can have one hash. -/
structure Used (Hash : Type) where
  keys : List Hash
  /-- Whether it used the list itself: which questions there are, or their order. -/
  list : Bool

/-- A question with two answers. A side is `none` where nothing is there and also where the list does not have the
question: the plug-in is told the same. -/
structure Pair (Question Content : Type) where
  question : Question
  before : Option Content
  now : Option Content
  deriving DecidableEq, Repr

/-- What has to be asked of two lists, where the questions in `stays` keep their order. A question that only one list
has gives one pair. One that both have and that is not in `stays` counts as one that left and joined. That is two pairs,
or only the second one where its answer is the same. -/
def around [DecidableEq Question] [DecidableEq Content] (stays : List Question)
    (before now : List (Entry Question Content)) : List (Pair Question Content) :=
  ((once before).filterMap fun (question, answer) =>
    match now.lookup question with
    | none => some ⟨question, answer, none⟩
    | some today =>
      if answer = today then none else some ⟨question, answer, if question ∈ stays then today else none⟩) ++
  (once now).filterMap fun (question, today) => if question ∈ stays then none else some ⟨question, none, today⟩

/-- Two lists are lined up like this: `pairs` is what is asked of the plug-in, and `list` says whether the questions or
their order are others. The engine takes a longest `stays` that there is, but any will do. It may ask more than it has
to. -/
structure LinedUp [DecidableEq Question] [DecidableEq Content] (before now : List (Entry Question Content))
    (stays : List Question) (pairs : List (Pair Question Content)) (list : Bool) : Prop where
  in_before : stays.Sublist (questions before)
  in_now : stays.Sublist (questions now)
  asked : ∀ pair ∈ around stays before now, pair ∈ pairs
  list_iff : list = true ↔ questions before ≠ stays ∨ questions now ≠ stays

/-- Why the work runs. -/
inductive Fault (Question Content Hash : Type) where
  /-- These answers differ, and the run did not say what it used. -/
  | unsaid (pair : Pair Question Content)
  /-- The run used the list itself, and it is another one. -/
  | list
  /-- The plug-in does not know where these two differ. -/
  | unknown (pair : Pair Question Content)
  /-- These two differ under this key, and the run used it. -/
  | used (pair : Pair Question Content) (key : Hash)
  deriving DecidableEq, Repr

/-- **The rule.** What is wrong with a result, if anything. `differs` is what the plug-in says of two answers: the keys
under which they give something else, or `none` where it does not know. -/
def fault [DecidableEq Hash] (differs : Pair Question Content → Option (List Hash)) (used : Option (Used Hash))
    (pairs : List (Pair Question Content)) (list : Bool) : Option (Fault Question Content Hash) :=
  match pairs, used with
  | [], _ => none
  | pair :: _, none => some (.unsaid pair)
  | pairs, some used =>
    if used.list && list then some .list
    else match pairs.find? fun pair => (differs pair).isNone with
      | some pair => some (.unknown pair)
      | none => pairs.findSome? fun pair => (((differs pair).getD []).find? (· ∈ used.keys)).map (.used pair)

/-- The lists at which a result is used: the one that its run saw, and each that was compared with one of them and
showed no fault. -/
inductive Holds [DecidableEq Question] [DecidableEq Content] [DecidableEq Hash]
    (differs : Pair Question Content → Option (List Hash)) (used : Option (Used Hash))
    (saw : List (Entry Question Content)) : List (Entry Question Content) → Prop where
  | saw : Holds differs used saw saw
  | kept {before now stays pairs list} : Holds differs used saw before → LinedUp before now stays pairs list →
      fault differs used pairs list = none → Holds differs used saw now

/-! ## What the rule relies on

The rule checks none of this. -/

/-- One thing that a run asked and got is accounted for: something beside the list is in the notes, and the run got the
rest from the list `saw` and said that it used it. Only a run that says nothing may use the answers themselves. -/
def Noted [DecidableEq Question] (lookup : Lookup Question Content Key Given Reply) (hash : Key → Hash)
    (notes : List (Other × Answer)) (used : Option (Used Hash)) (saw : List (Entry Question Content)) :
    Look Other Key × Got Answer Question Content Reply → Prop
  | (.other question, got) => ∃ answer, got = .other answer ∧ (question, answer) ∈ notes
  | (.key key, got) => got = .reply (lookup.find saw key) ∧ ∀ said, used = some said → hash key ∈ said.keys
  | (.list, got) => got = .list (questions saw) ∧ ∀ said, used = some said → said.list = true
  | (.all, got) => got = .all (once saw) ∧ used = none

/-- **The duty of a run.** The work gave this result, and all that it asked is accounted for. -/
def CameFrom [DecidableEq Question] (lookup : Lookup Question Content Key Given Reply) (hash : Key → Hash)
    (notes : List (Other × Answer)) (used : Option (Used Hash)) (saw : List (Entry Question Content)) (result : Result)
    (task : Task (Look Other Key) (Got Answer Question Content Reply) Result) : Prop :=
  ∃ asked, task.Ran asked result ∧ ∀ one ∈ asked, Noted lookup hash notes used saw one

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
    (differs : Pair Question Content → Option (List Hash)) (notes : List (Other × Answer)) (used : Option (Used Hash))
    (saw now : List (Entry Question Content)) (result : Result)
    (task : Task (Look Other Key) (Got Answer Question Content Reply) Result) (rest : Other → Answer),
    CameFrom lookup hash notes used saw result task → Right lookup hash differs →
    (∀ note ∈ notes, rest note.1 = note.2) → Holds differs used saw now → task.run (lookup.world rest now) = result

/-- That a reason is so. -/
def Fault.IsSo (differs : Pair Question Content → Option (List Hash)) (used : Option (Used Hash))
    (pairs : List (Pair Question Content)) (list : Bool) : Fault Question Content Hash → Prop
  | .unsaid pair => pair ∈ pairs ∧ used = none
  | .list => list = true ∧ ∃ said, used = some said ∧ said.list = true
  | .unknown pair => pair ∈ pairs ∧ differs pair = none
  | .used pair key => pair ∈ pairs ∧ (∃ named, differs pair = some named ∧ key ∈ named) ∧
      ∃ said, used = some said ∧ key ∈ said.keys

/-- The work runs exactly when one of the reasons is so, and the reason that the rule gives is so. -/
def RunExact : Prop :=
  ∀ {Question Content Hash : Type} [DecidableEq Question] [DecidableEq Content] [DecidableEq Hash]
    (differs : Pair Question Content → Option (List Hash)) (used : Option (Used Hash))
    (before now : List (Entry Question Content)) (stays : List Question) (pairs : List (Pair Question Content))
    (list : Bool), LinedUp before now stays pairs list →
    match fault differs used pairs list with
    | some why => why.IsSo differs used pairs list
    | none => ∀ why : Fault Question Content Hash, ¬why.IsSo differs used pairs list

/-- No list of questions that keep their order is longer than this one. -/
def Longest (stays before now : List Question) : Prop :=
  stays.Sublist before ∧ stays.Sublist now ∧
    ∀ other : List Question, other.Sublist before → other.Sublist now → other.length ≤ stays.length

/-- With a longest `stays`, a pair that has to be asked is of a question whose answer is another one, or that stands on
another side of one in `stays` today. -/
def PairExact : Prop :=
  ∀ {Question Content : Type} [DecidableEq Question] [DecidableEq Content] (before now : List (Entry Question Content))
    (stays : List Question), Longest stays (questions before) (questions now) → ∀ pair ∈ around stays before now,
    before.lookup pair.question ≠ now.lookup pair.question ∨ ∃ other ∈ stays,
      [other, pair.question].Sublist (questions before) ∧ [pair.question, other].Sublist (questions now) ∨
      [pair.question, other].Sublist (questions before) ∧ [other, pair.question].Sublist (questions now)

/-- With a longest `stays`, the list counts as another one exactly when the questions or their order are others. -/
def ListExact : Prop :=
  ∀ {Question Content : Type} [DecidableEq Question] [DecidableEq Content] (before now : List (Entry Question Content))
    (stays : List Question) (pairs : List (Pair Question Content)) (list : Bool),
    Longest stays (questions before) (questions now) → LinedUp before now stays pairs list →
    (list = true ↔ questions before ≠ questions now)

/-- What differs between two lists that have the same questions at the same places. -/
def sideBySide [DecidableEq Content] (before now : List (Entry Question Content)) : List (Pair Question Content) :=
  (before.zip now).filterMap fun (one, today) => if one.2 = today.2 then none else some ⟨one.1, one.2, today.2⟩

/-- The engine compares two lists with the same questions at the same places side by side, and that lines them up. It
asks more than it has to only where a list has two answers to one question. -/
def SideBySide : Prop :=
  ∀ {Question Content : Type} [DecidableEq Question] [DecidableEq Content] (before now : List (Entry Question Content)),
    before.map (·.1) = now.map (·.1) →
    LinedUp before now (questions before) (sideBySide before now) false ∧
      (OneAnswer before → OneAnswer now → ∀ pair ∈ sideBySide before now, pair ∈ around (questions before) before now)

/-- What a plug-in says of keys, written as hashes. -/
def hashed (hash : Key → Hash) (differs : Pair Question Content → Option (List Key)) :
    Pair Question Content → Option (List Hash) :=
  fun pair => (differs pair).map (·.map hash)

/-- What a run says of keys, written as hashes. -/
def Used.hashed (hash : Key → Hash) (used : Used Key) : Used Hash :=
  ⟨used.keys.map hash, used.list⟩

/-- Hashes cost runs and nothing else: what is used again by the hashes of the keys is used again by the keys. -/
def HashOnlyRunsMore : Prop :=
  ∀ {Question Content Key Hash : Type} [DecidableEq Key] [DecidableEq Hash] (hash : Key → Hash)
    (differs : Pair Question Content → Option (List Key)) (used : Option (Used Key))
    (pairs : List (Pair Question Content)) (list : Bool),
    fault (hashed hash differs) (used.map (·.hashed hash)) pairs list = none → fault differs used pairs list = none

/-- Two keys with one hash can cost a run. -/
def HashCanRunMore : Prop :=
  ∃ (hash : Bool → Unit) (differs : Pair Unit Unit → Option (List Bool)) (used : Used Bool) (pair : Pair Unit Unit),
    fault differs (some used) [pair] false = none ∧
      fault (hashed hash differs) (some (used.hashed hash)) [pair] false ≠ none

/-- Without the duty of the plug-in the rule is wrong. This one names each key under which there is something else
today, and says nothing of a key under which there is nothing any more. All else is as `Sound` asks, and a run today
gives another result. -/
def GoneNeeded : Prop :=
  ∃ (lookup : Lookup Unit Unit Unit Unit Bool) (differs : Pair Unit Unit → Option (List Unit)) (used : Used Unit)
    (saw now : List (Entry Unit Unit)) (result : Bool) (task : Task (Look Empty Unit) (Got Empty Unit Unit Bool) Bool),
    CameFrom lookup id [] (some used) saw result task ∧
    (∀ pair, ∃ named, differs pair = some named ∧ ∀ key, key ∉ named →
      lookup.side pair.question pair.now key = lookup.side pair.question pair.before key ∨
        lookup.side pair.question pair.now key = none) ∧
    Holds differs (some used) saw now ∧ task.run (lookup.world nofun now) ≠ result

end Incremental.Seen
