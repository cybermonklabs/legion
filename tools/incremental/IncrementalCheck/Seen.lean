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

/-- The numbers of a kind and of a name, as the engine has them. `x` and `z` differ in their kind alone, and `w` has the
numbers of `z`. -/
def hash : Name → Nat × Nat
  | .x => (1, 1)
  | .y => (1, 2)
  | .z => (2, 1)
  | .w => (2, 1)

/-- Keys with one name are alike. -/
def alike (one other : Nat × Nat) : Bool := one.2 == other.2

/-- The names that a module gives, each with a number. -/
abbrev Names := List (Name × Nat)

/-- A name gives the numbers that all modules have for it, in their order. -/
def lookup : Lookup Module Names Name Nat (List Nat) where
  gives _ names name := names.lookup name
  start := []
  step found one := found ++ [one.2]

def differs (pair : Pair Module Names) : Option (List (Nat × Nat)) :=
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
  .ask (.keys [.x]) fun
    | .reply [] => .ask (.keys [.y]) fun
      | .reply found => .done found
      | _ => .done []
    | .reply found => .done found
    | _ => .done []

def result (work : Work) (list : List (Entry Module Names)) : List Nat := work.run (lookup.world nofun list)

/-- What the rule says where the questions in `stays` keep their order. -/
def verdict (differs : Pair Module Names → Option (List (Nat × Nat))) (used : Option (Used (Nat × Nat)))
    (stays : List Module) (saw now : List (Entry Module Names)) : Option (Fault Module Names (Nat × Nat)) :=
  fault differs alike used (lineUp stays saw now)

def saw : List (Entry Module Names) :=
  [(.a, some [(.x, 1), (.z, 5)]), (.b, some [(.y, 2)]), (.c, some [(.x, 3)]), (.d, none)]

/-- `a` gives another `z`, `c` passed `b`, `d` has something now, and `a` comes again. -/
def now : List (Entry Module Names) :=
  [(.a, some [(.x, 1), (.z, 6)]), (.c, some [(.x, 3)]), (.b, some [(.y, 2)]), (.d, some [(.w, 4)]), (.a, none)]

/-- The run that saw `saw` looked for `x` alone. `c` gives `x` and moved, and `b`, which it passed, does not. -/
example : result work now = [1, 3] :=
  Incremental.Seen.sound lookup hash differs alike [] (some ⟨[hash .x], false⟩) saw now [1, 3] work nofun
    ⟨[(.keys [.x], .reply [1, 3])], .ask _ _ _ _ _ (.done _), by simp [Noted, alike]; decide⟩ right nofun
    (.kept .saw (line_up_enough saw now [.a, .b, .d] (by decide) (by decide)) (by decide))

/-- A name that it used is gone. -/
example : verdict differs (some ⟨[hash .x], false⟩) [.a] [(.a, some [(.x, 1)])] [(.a, some [])] =
      some (.used ⟨.a, some [(.x, 1)], some []⟩ (hash .x)) ∧
    result work [(.a, some [(.x, 1)])] ≠ result work [(.a, some [])] := by decide

/-- The plug-in does not know where two answers differ. -/
example : verdict (fun _ => none) (some ⟨[hash .x], false⟩) [.a] [(.a, some [(.x, 1)])] [(.a, some [(.x, 2)])] =
      some (.unknown ⟨.a, some [(.x, 1)], some [(.x, 2)]⟩) ∧
    result work [(.a, some [(.x, 1)])] ≠ result work [(.a, some [(.x, 2)])] := by decide

/-- Two modules that give a name that it used changed places. -/
example : verdict differs (some ⟨[hash .x], false⟩) [.a] [(.a, some [(.x, 1)]), (.b, some [(.x, 2)])]
      [(.b, some [(.x, 2)]), (.a, some [(.x, 1)])] =
        some (.moved (.b, some [(.x, 2)]) (.a, some [(.x, 1)]) (hash .x)) ∧
    result work [(.a, some [(.x, 1)]), (.b, some [(.x, 2)])] ≠
      result work [(.b, some [(.x, 2)]), (.a, some [(.x, 1)])] := by decide

/-- Puts together what stands under `x` and under `z`. -/
def together : Work := .ask (.keys [.x, .z]) fun
  | .reply found => .done found
  | _ => .done []

/-- So keys that a run puts together have to be alike: one of the two modules gives `x`, and the other one `z`. -/
example :
    let saw : List (Entry Module Names) := [(.a, some [(.x, 1)]), (.b, some [(.z, 2)])]
    let now : List (Entry Module Names) := [(.b, some [(.z, 2)]), (.a, some [(.x, 1)])]
    let used := some ⟨[hash .x, hash .z], false⟩
    fault differs alike used (lineUp [.a] saw now) =
      some (.moved (.b, some [(.z, 2)]) (.a, some [(.x, 1)]) (hash .x)) ∧
    fault differs (· == ·) used (lineUp [.a] saw now) = none ∧ result together saw ≠ result together now := by decide

/-- Three modules in the reverse order: one of them stays, and the two others, which give `x`, passed each other. -/
def three : List (Entry Module Names) := [(.c, some []), (.a, some [(.x, 1)]), (.b, some [(.x, 2)])]

example : Longest [.c] (questions three) (questions three.reverse) := by
  refine ⟨by decide, by decide, fun
    | [], _, _ => by simp
    | [_], _, _ => by simp
    | one :: other :: rest, h, h' => ?_⟩
  have pair : [one, other].Sublist (one :: other :: rest) := ((List.nil_sublist rest).cons_cons other).cons_cons one
  have h := pair.trans h
  have h' := pair.trans h'
  exfalso
  revert h h'
  cases one <;> cases other <;> decide

/-- So one that moved has to count among those that another one passed. -/
example : verdict differs (some ⟨[hash .x], false⟩) [.c] three three.reverse =
      some (.moved (.b, some [(.x, 2)]) (.a, some [(.x, 1)]) (hash .x)) ∧
    (let changes := lineUp [.c] three three.reverse
     let of_stays := changes.moved.map fun (entry, passed) => (entry, passed.filter (·.1 = .c))
     fault differs alike (some ⟨[hash .x], false⟩) { changes with moved := of_stays } = none) ∧
    result work three ≠ result work three.reverse := by decide

/-- `a` passed `b`, which gives `x` only since then. With its answer from before the move does not count, and need not:
that its two answers differ is a reason. -/
example :
    let saw : List (Entry Module Names) := [(.a, some [(.x, 1)]), (.b, some [])]
    let now : List (Entry Module Names) := [(.b, some [(.x, 2)]), (.a, some [(.x, 1)])]
    let from_before : Changes Module Names :=
      ⟨changed saw now, [((.a, some [(.x, 1)]), [(.b, some [])])], true⟩
    crossing differs alike ⟨[hash .x], false⟩ (.a, some [(.x, 1)]) (.b, some []) = none ∧
    fault differs alike (some ⟨[hash .x], false⟩) from_before =
      some (.used ⟨.b, some [], some [(.x, 2)]⟩ (hash .x)) ∧
    result work saw ≠ result work now := by decide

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
