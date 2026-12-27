import Incremental
import Lean.Data.Json
import Lean.Elab.Command

/-!
The build of this file fails where

- a statement of `Incremental.Rule` has no proof, or its proof needs an axiom that Lean's own library does not;
- `Tool.check` gives another verdict than a case of `cases.json`;
- a mistake in `cases.json` does not make the rule use a result that it should not.

The end shows one piece of work for which everything that `ListSound` assumes is true.
-/

open Lean Incremental

namespace IncrementalCheck

/-- A statement is a definition of `Incremental.Rule` that is a proposition by itself. -/
def statements (env : Environment) : List Name :=
  match env.getModuleIdx? `Incremental.Rule with
  | none => []
  | some rule => env.constants.map₁.fold (init := []) fun names name info =>
    if env.getModuleIdxFor? name == some rule && info.isDefinition && info.type.isProp then name :: names else names

run_cmd
  let env ← getEnv
  let names := statements env
  if names.isEmpty then throwError "no statement was read"
  for statement in names do
    let proofs := env.constants.map₁.fold (init := []) fun proofs name info =>
      if info.isTheorem && info.type == .const statement [] then name :: proofs else proofs
    if proofs.isEmpty then throwError "{statement} has no proof"
    for proof in proofs do
      for used in ← collectAxioms proof do
        unless used ∈ [``propext, ``Classical.choice, ``Quot.sound] do throwError "{proof} needs the axiom {used}"

inductive Answer where
  | absent
  | text (found : String)
  deriving DecidableEq, Repr

abbrev Note := String × Option Answer

structure Entry where
  excluded : Option String
  notes : Array Note

def tool : Tool Entry Note String Answer String where
  excluded := (·.excluded)
  count entry := entry.notes.size
  note entry i h := entry.notes[i]
  question := (·.1)
  answer := (·.2)

/-- `none` where the rule refuses. -/
abbrev Outcome := Option (Verdict Note String)

structure Case where
  found : List Note
  entries : List Entry
  verdict : Outcome

def Case.outcome (c : Case) : Outcome := tool.check c.found c.entries

def readNote (json : Json) : Except String Note := do
  match json with
  | .arr #[.str question, .null] => return (question, none)
  | .arr #[.str question, .bool false] => return (question, some .absent)
  | .arr #[.str question, .str found] => return (question, some (.text found))
  | _ => throw s!"no question with its answer: {json.compress}"

/-- Refuses a key that it does not know, so that a misspelt one is not passed over. -/
def onlyKeys (json : Json) (keys : List String) : Except String Unit := do
  for (key, _) in (← json.getObj?).toArray do
    unless key ∈ keys do throw s!"unknown key {key} in {json.compress}"

def readEntry (json : Json) : Except String Entry := do
  onlyKeys json ["excluded", "notes"]
  let excluded ← match json.getObjVal? "excluded" with
    | .ok reason => some <$> reason.getStr?
    | .error _ => pure none
  return { excluded, notes := ← (← json.getObjValAs? (Array Json) "notes").mapM readNote }

def readOutcome (json : Json) : Except String Outcome := do
  if json == .str "refused" then return none
  onlyKeys json ["reuse", "run"]
  if let .ok place := json.getObjValAs? Nat "reuse" then return some (.reuse place)
  let why ← json.getObjVal? "run"
  if why.isNull then return some (.run none)
  onlyKeys why ["excluded", "changed"]
  if let .ok reason := why.getObjValAs? String "excluded" then return some (.run (some (.excluded reason)))
  return some (.run (some (.changed (← readNote (← why.getObjVal? "changed")))))

def readCase (json : Json) : Except String Case := do
  return {
    found := (← (← json.getObjValAs? (Array Json) "found").mapM readNote).toList
    entries := (← (← json.getObjValAs? (Array Json) "entries").mapM readEntry).toList
    verdict := ← readOutcome (← json.getObjVal? "verdict") }

def holdCase (name : String) (json : Json) : Except String Case := do
  let c ← (readCase json).mapError (s!"{name}: {·}")
  unless c.outcome = c.verdict do
    throw s!"{name}: the rule gives {repr c.outcome}, and the case says {repr c.verdict}"
  return c

def isReuse : Outcome → Bool
  | some (.reuse _) => true
  | _ => false

def holdAll (file : Json) : Except String (Nat × Nat) := do
  onlyKeys file ["read", "rule", "tool"]
  let rule ← file.getObjValAs? (Array Json) "rule"
  let mistakes ← file.getObjValAs? (Array Json) "tool"
  if rule.isEmpty || mistakes.isEmpty then throw "no case was read"
  for json in rule do
    onlyKeys json ["name", "fault", "found", "entries", "verdict"]
    discard <| json.getObjValAs? String "fault"
    discard <| holdCase (← json.getObjValAs? String "name") json
  for json in mistakes do
    onlyKeys json ["name", "fault", "right", "wrong"]
    discard <| json.getObjValAs? String "fault"
    let name ← json.getObjValAs? String "name"
    for side in ["right", "wrong"] do onlyKeys (← json.getObjVal? side) ["found", "entries", "verdict"]
    let right ← holdCase s!"{name} (right)" (← json.getObjVal? "right")
    let wrong ← holdCase s!"{name} (wrong)" (← json.getObjVal? "wrong")
    if isReuse right.verdict || !isReuse wrong.verdict then
      throw s!"{name}: the mistake does not make the rule use a result that it should not"
  return (rule.size, mistakes.size)

run_cmd
  match Json.parse (include_str "cases.json") >>= holdAll with
  | .ok _ => pure ()
  | .error message => throwError message

/-- Says whether something is at `a`. -/
def work : Task String Answer Bool :=
  .ask "a" fun
    | .absent => .done false
    | .text _ => .done true

def world (question : String) : Answer := if question = "a" then .text "1" else .absent

/-- `work` ran when `a` was the same as today. The rule uses its result, and `list_sound` gives that a run today would
give it too. -/
example : tool.check [("a", some (.text "1")), ("b", some .absent)] [⟨none, #[("a", some (.text "1"))]⟩] =
    some (.reuse 0) ∧ work.run world = true := by
  have reuse : tool.check [("a", some (.text "1")), ("b", some .absent)] [⟨none, #[("a", some (.text "1"))]⟩] =
      some (.reuse 0) := by
    simp [Tool.check, OneAnswer, Tool.decide, Tool.decideFrom, Tool.failure, Tool.firstChanged, Tool.holds, listed, tool]
  refine ⟨reuse, ?_⟩
  have found : ∀ question answer, (question, some answer) ∈ [("a", some (.text "1")), ("b", some .absent)] →
      world question = answer := by
    intro question answer h
    simp only [List.mem_cons, Prod.mk.injEq, Option.some.injEq, List.not_mem_nil, or_false] at h
    rcases h with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ <;> simp [world]
  obtain ⟨_, _, same⟩ := list_sound tool (fun _ => true) work _ _ world found (fun entry h _ => by
    simp only [List.mem_singleton] at h
    subst h
    exact ⟨[("a", .text "1")], .ask _ _ _ _ _ (.done true), by simp [tool]⟩) 0 reuse
  exact same

end IncrementalCheck
