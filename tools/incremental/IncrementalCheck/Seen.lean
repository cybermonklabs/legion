import Incremental

/-!
A small language, for which all that `Seen.Sound` assumes is true. One result is used again although much of what the
work sees is another one, and `sound` says that a run would give it too. Then comes a case for each reason to run: the
work gives another result there, so a rule without that reason is wrong.
-/

open Incremental Incremental.Seen

namespace IncrementalCheck.Seen

inductive Module where
  | a | b | c | d
  deriving DecidableEq

inductive Name where
  | x | y | z | w
  deriving DecidableEq

/-- Two names have one hash. -/
def hash : Name → Nat
  | .x => 1
  | .y => 2
  | .z => 3
  | .w => 3

/-- The names that a module gives, each with a number. -/
abbrev Names := List (Name × Nat)

/-- A name gives the numbers that all modules have for it, in their order. -/
def lookup : Lookup Module Names Name Nat (List Nat) where
  gives _ names name := names.lookup name
  start := []
  step found one := found ++ [one]

def differs (pair : Pair Module Names) : Option (List Nat) :=
  let differ := fun name => lookup.side pair.question pair.before name ≠ lookup.side pair.question pair.now name
  some (([Name.x, .y, .z, .w].filter differ).map hash)

theorem right : Right lookup hash differs := by
  intro pair named says name out
  cases says
  refine Classical.byContradiction fun differ => out (List.mem_map_of_mem (List.mem_filter.mpr ⟨?_, ?_⟩))
  · cases name <;> simp
  · simpa using differ

abbrev Work := Task (Look Empty Name) (Got Empty Module Names (List Nat)) (List Nat)

/-- Looks for `x`, and for `y` where nothing gives `x`. -/
def work : Work :=
  .ask (.key .x) fun
    | .reply [] => .ask (.key .y) fun
      | .reply found => .done found
      | _ => .done []
    | .reply found => .done found
    | _ => .done []

def result (work : Work) (list : List (Entry Module Names)) : List Nat := work.run (lookup.world nofun list)

/-- What the rule says where the questions in `stays` keep their order. -/
def verdict (differs : Pair Module Names → Option (List Nat)) (used : Option (Used Nat)) (stays : List Module)
    (saw now : List (Entry Module Names)) : Option (Fault Module Names Nat) :=
  fault differs used (around stays saw now) (decide (questions saw ≠ stays ∨ questions now ≠ stays))

def saw : List (Entry Module Names) :=
  [(.a, some [(.x, 1), (.z, 5)]), (.b, some [(.y, 2)]), (.c, some [(.x, 3)]), (.d, none)]

/-- `a` gives another `z`, `b` moved, `d` has something now, and `a` comes again. -/
def now : List (Entry Module Names) :=
  [(.a, some [(.x, 1), (.z, 6)]), (.c, some [(.x, 3)]), (.b, some [(.y, 2)]), (.d, some [(.w, 4)]), (.a, none)]

/-- The run that saw `saw` looked for `x` alone. -/
example : result work now = [1, 3] :=
  Incremental.Seen.sound lookup hash differs [] (some ⟨[hash .x], false⟩) saw now [1, 3] work nofun
    ⟨[(.key .x, .reply [1, 3])], .ask _ _ _ _ _ (.done _), by simp [Noted]; decide⟩ right nofun
    (.kept (stays := [.a, .c, .d]) .saw ⟨by decide, by decide, fun _ => id, decide_eq_true_iff⟩ (by decide))

/-- A name that it used is gone. -/
example : verdict differs (some ⟨[hash .x], false⟩) [.a] [(.a, some [(.x, 1)])] [(.a, some [])] =
      some (.used ⟨.a, some [(.x, 1)], some []⟩ (hash .x)) ∧
    result work [(.a, some [(.x, 1)])] ≠ result work [(.a, some [])] := by decide

/-- Two modules that give a name that it used changed places. -/
example : verdict differs (some ⟨[hash .x], false⟩) [.a] [(.a, some [(.x, 1)]), (.b, some [(.x, 2)])]
      [(.b, some [(.x, 2)]), (.a, some [(.x, 1)])] = some (.used ⟨.b, none, some [(.x, 2)]⟩ (hash .x)) ∧
    result work [(.a, some [(.x, 1)]), (.b, some [(.x, 2)])] ≠
      result work [(.b, some [(.x, 2)]), (.a, some [(.x, 1)])] := by decide

/-- The plug-in does not know where two answers differ. -/
example : verdict (fun _ => none) (some ⟨[hash .x], false⟩) [.a] [(.a, some [(.x, 1)])] [(.a, some [(.x, 2)])] =
      some (.unknown ⟨.a, some [(.x, 1)], some [(.x, 2)]⟩) ∧
    result work [(.a, some [(.x, 1)])] ≠ result work [(.a, some [(.x, 2)])] := by decide

/-- Says how many modules there are. -/
def counts : Work := .ask .list fun
  | .list modules => .done [modules.length]
  | _ => .done []

/-- The run used the list, and a module that gives nothing joined it. -/
example : verdict differs (some ⟨[], true⟩) [.a] [(.a, some [])] [(.a, some []), (.b, some [])] = some .list ∧
    result counts [(.a, some [])] ≠ result counts [(.a, some []), (.b, some [])] := by decide

/-- Says how many names the first module gives. -/
def reads : Work := .ask .all fun
  | .all ((_, some names) :: _) => .done [names.length]
  | _ => .done []

/-- The run did not say what it used. -/
example : verdict differs none [.a] [(.a, some [])] [(.a, some [(.w, 1)])] =
      some (.unsaid ⟨.a, some [], some [(.w, 1)]⟩) ∧
    result reads [(.a, some [])] ≠ result reads [(.a, some [(.w, 1)])] := by decide

end IncrementalCheck.Seen
