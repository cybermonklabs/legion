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

/-- Why an entry cannot be used: its own reason, or the first note that is not found the same today. -/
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

A list can say two things of one question, and then it has no meaning. `Tool.check` refuses it. -/

/-- Where a question is in the list more than once, it has the same answer each time. "Not known" counts as an answer
here. -/
def OneAnswer (found : List (Question × Option Answer)) : Prop :=
  ∀ p ∈ found, ∀ q ∈ found, p.1 = q.1 → p.2 = q.2

instance [DecidableEq Question] [DecidableEq Answer] (found : List (Question × Option Answer)) :
    Decidable (OneAnswer found) :=
  inferInstanceAs (Decidable (∀ p ∈ found, ∀ q ∈ found, p.1 = q.1 → p.2 = q.2))

/-- The first answer that the list has to a question. What it does not list is not known. -/
def listed [DecidableEq Question] (found : List (Question × Option Answer)) (question : Question) : Option Answer :=
  (found.find? (·.1 = question)).bind (·.2)

/-- **The rule for a list.** `none` refuses the list, and the caller then runs the work. -/
def Tool.check [DecidableEq Question] [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason)
    (found : List (Question × Option Answer)) (entries : List Entry) : Option (Verdict Note Reason) :=
  if OneAnswer found then some (tool.decide (listed found) entries) else none

/-! ## What the rule relies on

The rule checks none of this. The tool has to bring it about by how it works, and to test that it does. -/

/-- **The first duty: the work can be written like this.** It looks at the world only by asking questions, it ends, and
the same answers always lead it to the same result. What else can change the result (a clock, a random number, the
version of the work itself) has to be a question too, or stay as it is. What the work does beside its result is not
covered. -/
inductive Task (Question Answer Result : Type) where
  | done (result : Result)
  | ask (question : Question) (next : Answer → Task Question Answer Result)

/-- The result of the work in a world that stays as it is. -/
def Task.run (world : Question → Answer) : Task Question Answer Result → Result
  | .done result => result
  | .ask question next => (next (world question)).run world

/-- The work can ask these questions, get these answers and give this result. The world may change while it runs. -/
inductive Task.Ran : Task Question Answer Result → List (Question × Answer) → Result → Prop where
  | done (result : Result) : Ran (.done result) [] result
  | ask (question : Question) (next : Answer → Task Question Answer Result) (answer : Answer)
      (asked : List (Question × Answer)) (result : Result) :
      Ran (next answer) asked result → Ran (.ask question next) ((question, answer) :: asked) result

/-- **The second duty, for what is noted.** Some run of the work gives the entry's result, and each question that it asks
is in the notes with the answer it gets. A tool does this if it notes all that the run asked whose result it keeps. A
note too many cannot make the rule wrong, but it can make it run work that need not run. -/
def Tool.CameFrom (tool : Tool Entry Note Question Answer Reason) (result : Entry → Result) (entry : Entry)
    (task : Task Question Answer Result) : Prop :=
  ∃ asked, task.Ran asked (result entry) ∧ ∀ one ∈ asked, ∃ i h,
    tool.question (tool.note entry i h) = one.1 ∧ tool.answer (tool.note entry i h) = some one.2

/-- **The third duty, for what is found today.** What the tool says it finds for the notes of an entry is so in this one
world. Answers that were found one after the other while things changed may fit no world in which a run could be. The tool
may always say that it does not know. -/
def Tool.FoundIn (tool : Tool Entry Note Question Answer Reason) (world : Question → Answer)
    (today : Question → Option Answer) (entry : Entry) : Prop :=
  ∀ i h answer, today (tool.question (tool.note entry i h)) = some answer →
    world (tool.question (tool.note entry i h)) = answer

/-! ## What is proved -/

/-- **A result that is used again is the one a run today would give**, in the world in which today's answers were found.
The duties are asked only of the entry that is used. -/
def Sound : Prop :=
  ∀ {Entry Note Question Answer Reason Result : Type} [DecidableEq Answer]
    (tool : Tool Entry Note Question Answer Reason) (result : Entry → Result) (entries : List Entry)
    (today : Question → Option Answer) (i : Nat), tool.decide today entries = .reuse i →
    ∃ entry, entries[i]? = some entry ∧ ∀ (task : Task Question Answer Result) (world : Question → Answer),
      tool.CameFrom result entry task → tool.FoundIn world today entry → task.run world = result entry

/-- **The same for a list.** That the list has one answer to each question is not assumed, since `check` sees to it. -/
def ListSound : Prop :=
  ∀ {Entry Note Question Answer Reason Result : Type} [DecidableEq Question] [DecidableEq Answer]
    (tool : Tool Entry Note Question Answer Reason) (result : Entry → Result) (entries : List Entry)
    (found : List (Question × Option Answer)) (i : Nat), tool.check found entries = some (.reuse i) →
    ∃ entry, entries[i]? = some entry ∧ ∀ (task : Task Question Answer Result) (world : Question → Answer),
      tool.CameFrom result entry task →
      (∀ k h answer, (tool.question (tool.note entry k h), some answer) ∈ found →
        world (tool.question (tool.note entry k h)) = answer) →
      task.run world = result entry

/-- A list is refused exactly when it has two different answers to one question. -/
def RefusedExact : Prop :=
  ∀ {Entry Note Question Answer Reason : Type} [DecidableEq Question] [DecidableEq Answer]
    (tool : Tool Entry Note Question Answer Reason) (found : List (Question × Option Answer)) (entries : List Entry),
    tool.check found entries = none ↔ ∃ question a b, (question, a) ∈ found ∧ (question, b) ∈ found ∧ a ≠ b

/-- Where a list is not refused, there is a world in which all that it says is so. So no list that `ListSound` speaks of
contradicts itself. -/
def ListCanBeTrue : Prop :=
  ∀ {Entry Note Question Answer Reason : Type} [DecidableEq Question] [DecidableEq Answer] [Nonempty Answer]
    (tool : Tool Entry Note Question Answer Reason) (found : List (Question × Option Answer)) (entries : List Entry),
    tool.check found entries ≠ none →
      ∃ world : Question → Answer, ∀ question answer, (question, some answer) ∈ found → world question = answer

/-- An entry that nothing excludes and whose notes all hold. -/
def Tool.Usable [DecidableEq Answer] (tool : Tool Entry Note Question Answer Reason) (today : Question → Option Answer)
    (entry : Entry) : Prop :=
  tool.excluded entry = none ∧ ∀ i h, tool.holds today (tool.note entry i h) = true

/-- The rule uses an entry exactly when it is usable and none before it is. -/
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

/-- Without the second duty the rule is wrong. Here is work that asks a question, and its entry has no note at all: the
rule uses the entry, and a run today gives another result. -/
def NotesNeeded : Prop :=
  ∃ (tool : Tool Unit Unit Unit Bool Unit) (result : Unit → Bool) (task : Task Unit Bool Bool)
    (before world : Unit → Bool) (today : Unit → Option Bool), tool.count () = 0 ∧ task.run before = result () ∧
      tool.FoundIn world today () ∧ tool.decide today [()] = .reuse 0 ∧ task.run world ≠ result ()

end Incremental
