module

/-!
While a piece of work runs, its tool notes each thing the work looks at and what it finds. An earlier result is
used again only when everything it looked at is found the same today.

This file is what a person reads: the rule, what the rule relies on, and what is proved of it. `Incremental.RuleProof`
holds the proofs. The questions, the answers and the results are the caller's own types, and nothing here knows what
they mean.
-/

@[expose] public section
namespace Incremental

/-- How a tool's own data is read. An `Entry` is an earlier result with its notes, and a `Note` is one thing its run
looked at, with what it found. -/
structure Tool (Entry Note Question Answer Reason : Type) where
  /-- Why the entry may not be used, whatever is found today: its notes are incomplete, or it was withdrawn. -/
  excluded : Entry → Option Reason
  /-- How many notes the entry has. -/
  count : Entry → Nat
  /-- The entry's notes, in the order in which they are compared. -/
  note : (entry : Entry) → (i : Nat) → i < count entry → Note
  /-- What was looked at. -/
  question : Note → Question
  /-- What was found; `none` if the recorder could not tell. That nothing is there is an answer, so `Answer` needs a
  value for it. -/
  answer : Note → Option Answer

/-- Why an entry cannot be used: its own reason, or the first note that finds something else today. -/
inductive Failure (Note Reason : Type) where
  | excluded (reason : Reason)
  | changed (note : Note)
  deriving DecidableEq, Repr, Inhabited

/-- Use the result of the entry at this place, or run, because of what is wrong with the first entry (`none` if there
is no entry). -/
inductive Verdict (Note Reason : Type) where
  | reuse (entry : Nat)
  | run (why : Option (Failure Note Reason))
  deriving DecidableEq, Repr, Inhabited

/-! In each definition below, `today` is what one reader finds today, and `none` where it is not known. Two readers of
one entry may find different things. -/

variable {Entry Note Question Answer Reason Result : Type}

/-- A note holds when the same is found today. What is not known, then or today, never matches. -/
def Tool.holds [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason) (today : Question → Option Answer)
    (note : Note) : Bool :=
  match tool.answer note with
  | none => false
  | some answer => today (tool.question note) == some answer

/-- The first note from place `i` on that does not hold. -/
def Tool.firstChanged [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason)
    (today : Question → Option Answer) (entry : Entry) (i : Nat) : Option Note :=
  if h : i < tool.count entry then
    if tool.holds today (tool.note entry i h) then tool.firstChanged today entry (i + 1)
    else some (tool.note entry i h)
  else none
termination_by tool.count entry - i

/-- What is wrong with an entry, if anything. -/
def Tool.failure [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason)
    (today : Question → Option Answer) (entry : Entry) : Option (Failure Note Reason) :=
  match tool.excluded entry with
  | some reason => some (.excluded reason)
  | none => (tool.firstChanged today entry 0).map .changed

/-- `decide` from place `i` on, where `why` is what is wrong with the first entry of all. -/
def Tool.decideFrom [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason)
    (today : Question → Option Answer) (i : Nat) (why : Option (Failure Note Reason)) :
    List Entry → Verdict Note Reason
  | [] => .run why
  | entry :: entries =>
    match tool.failure today entry with
    | none => .reuse i
    | some failure => tool.decideFrom today (i + 1) (why <|> some failure) entries

/-- **The rule.** Use the first entry with which nothing is wrong. The caller lists the newest first. -/
def Tool.decide [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason)
    (today : Question → Option Answer) (entries : List Entry) : Verdict Note Reason :=
  tool.decideFrom today 0 none entries

/-! ## A caller that lists what it finds

A list can say two things of one question, and then it has no meaning. The rule refuses it, so that no caller gets a
reuse from a list that no world fits. -/

/-- The list has one answer to each question. -/
def OneAnswer (found : List (Question × Option Answer)) : Prop :=
  ∀ p ∈ found, ∀ q ∈ found, p.1 = q.1 → p.2 = q.2

instance [DecidableEq Question] [DecidableEq Answer] (found : List (Question × Option Answer)) :
    Decidable (OneAnswer found) :=
  inferInstanceAs (Decidable (∀ p ∈ found, ∀ q ∈ found, p.1 = q.1 → p.2 = q.2))

/-- What the list says of a question. What it does not list is not known. -/
def listed [DecidableEq Question] (found : List (Question × Option Answer)) (question : Question) : Option Answer :=
  (found.find? (·.1 = question)).bind (·.2)

/-- **The rule for a list.** `none` refuses the list, and the caller then runs the work. -/
def Tool.check [DecidableEq Question] [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason)
    (found : List (Question × Option Answer)) (entries : List Entry) : Option (Verdict Note Reason) :=
  if OneAnswer found then some (tool.decide (listed found) entries) else none

/-! ## What the rule relies on -/

/-- Work that looks at the world only by asking questions: it is done, or it asks one and goes on with the answer. The
same answers always lead it to the same result. -/
inductive Task (Question Answer Result : Type) where
  | done (result : Result)
  | ask (question : Question) (next : Answer → Task Question Answer Result)

/-- The result of the work in a world that stays as it is. -/
def Task.run (world : Question → Answer) : Task Question Answer Result → Result
  | .done result => result
  | .ask question next => (next (world question)).run world

/-- A run of the work asked these questions, got these answers and gave this result. The world may have changed while
it ran. -/
inductive Task.Ran : Task Question Answer Result → List (Question × Answer) → Result → Prop where
  | done (result : Result) : Ran (.done result) [] result
  | ask (question : Question) (next : Answer → Task Question Answer Result) (answer : Answer)
      (asked : List (Question × Answer)) (result : Result) :
      Ran (next answer) asked result → Ran (.ask question next) ((question, answer) :: asked) result

/-- **The caller's duty today.** Whatever it says it finds is what the world holds. It may always say that it does not
know. -/
def FoundIn (world : Question → Answer) (today : Question → Option Answer) : Prop :=
  ∀ question answer, today question = some answer → world question = answer

/-- **The recorder's duty.** The entry's result came from a run of this task, and each question that the run asked is in
the notes with the answer it got. More notes do no harm. -/
def Tool.CameFrom (tool : Tool Entry Note Question Answer Reason) (result : Entry → Result) (entry : Entry)
    (task : Task Question Answer Result) : Prop :=
  ∃ asked, task.Ran asked (result entry) ∧ ∀ one ∈ asked, ∃ i h,
    tool.question (tool.note entry i h) = one.1 ∧ tool.answer (tool.note entry i h) = some one.2

/-! ## What is proved -/

/-- **A result that is used again is the one a run today would give.** -/
def Sound : Prop :=
  ∀ {Entry Note Question Answer Reason Result : Type} [DecidableEq Answer]
    (tool : Tool Entry Note Question Answer Reason) (result : Entry → Result) (task : Task Question Answer Result)
    (entries : List Entry) (today : Question → Option Answer) (world : Question → Answer),
    FoundIn world today → (∀ entry ∈ entries, tool.excluded entry = none → tool.CameFrom result entry task) →
    ∀ i, tool.decide today entries = .reuse i → ∃ entry, entries[i]? = some entry ∧ task.run world = result entry

/-- **The same for a list.** The caller's duty is now about the list, and nothing is assumed of two answers to one
question. -/
def ListSound : Prop :=
  ∀ {Entry Note Question Answer Reason Result : Type} [DecidableEq Question] [DecidableEq Answer]
    (tool : Tool Entry Note Question Answer Reason) (result : Entry → Result) (task : Task Question Answer Result)
    (entries : List Entry) (found : List (Question × Option Answer)) (world : Question → Answer),
    (∀ question answer, (question, some answer) ∈ found → world question = answer) →
    (∀ entry ∈ entries, tool.excluded entry = none → tool.CameFrom result entry task) →
    ∀ i, tool.check found entries = some (.reuse i) → ∃ entry, entries[i]? = some entry ∧ task.run world = result entry

/-- A list is refused exactly when it has two different answers to one question. -/
def RefusedExact : Prop :=
  ∀ {Entry Note Question Answer Reason : Type} [DecidableEq Question] [DecidableEq Answer]
    (tool : Tool Entry Note Question Answer Reason) (found : List (Question × Option Answer)) (entries : List Entry),
    tool.check found entries = none ↔ ∃ question a b, (question, a) ∈ found ∧ (question, b) ∈ found ∧ a ≠ b

/-- For each list that is not refused there is a world in which the caller does its duty. So `ListSound` says something
of every list that the rule takes. -/
def DutyCanBeDone : Prop :=
  ∀ {Entry Note Question Answer Reason : Type} [DecidableEq Question] [DecidableEq Answer] [Nonempty Answer]
    (tool : Tool Entry Note Question Answer Reason) (found : List (Question × Option Answer)) (entries : List Entry),
    tool.check found entries ≠ none →
      ∃ world : Question → Answer, ∀ question answer, (question, some answer) ∈ found → world question = answer

/-- An entry that nothing excludes and whose notes all hold. -/
def Tool.Usable [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason) (today : Question → Option Answer)
    (entry : Entry) : Prop :=
  tool.excluded entry = none ∧ ∀ i h, tool.holds today (tool.note entry i h) = true

/-- The rule uses an entry exactly when it is usable and none before it is. So it runs nothing that it need not. -/
def ReuseExact : Prop :=
  ∀ {Entry Note Question Answer Reason : Type} [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason)
    (today : Question → Option Answer) (entries : List Entry) (i : Nat),
    tool.decide today entries = .reuse i ↔
      (∃ entry, entries[i]? = some entry ∧ tool.Usable today entry) ∧
        ∀ j < i, ∀ entry, entries[j]? = some entry → ¬tool.Usable today entry

/-- The rule runs the work exactly when no entry is usable, and says what is wrong with the first. -/
def RunExact : Prop :=
  ∀ {Entry Note Question Answer Reason : Type} [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason)
    (today : Question → Option Answer) (entries : List Entry) (why : Option (Failure Note Reason)),
    tool.decide today entries = .run why ↔
      (∀ entry ∈ entries, ¬tool.Usable today entry) ∧ why = entries.head?.bind (tool.failure today)

/-- A note given as the reason does not hold, and each note before it does. -/
def ChangedExact : Prop :=
  ∀ {Entry Note Question Answer Reason : Type} [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason)
    (today : Question → Option Answer) (entry : Entry) (note : Note),
    tool.failure today entry = some (.changed note) ↔
      tool.excluded entry = none ∧ ∃ i h, tool.note entry i h = note ∧ tool.holds today note = false ∧
        ∀ j hj, j < i → tool.holds today (tool.note entry j hj) = true

/-- Without the recorder's duty the rule is wrong. Here is work that looks at something its entry has no note of: the
rule uses the entry, and a run today gives another result. No proof covers this, so a tool has to test its recorder. -/
def RecorderNeeded : Prop :=
  ∃ (tool : Tool Unit Unit Unit Bool Unit) (work : (Unit → Bool) → Bool) (before world : Unit → Bool)
    (today : Unit → Option Bool), FoundIn world today ∧ tool.decide today [()] = .reuse 0 ∧ work world ≠ work before

end Incremental
