import LeanPlug.Toolchain

/-!
# What is below a module, found once for each

A closure has thousands of modules, and nearly every module of a project has one. So what is asked of each module at
each build is found from its direct imports alone, and from what was found for each of them:

- `graph`: which modules come along, in which order and how each is imported. While it is the same, so is the closure
  as `standpoint` holds it, since Lake's walk (`Closure.ofSetup`) reads nothing else, but for the records of the modules that
  give more than Lake answers (`givesMore`).
- `deep`: the same with the content of every record. While it is the same, a closure that was made is still good.
- why Lake takes no answer from the records for anybody who loads it, by its own check of each record (`checkClosure`).

**When a module is looked at.** It is looked at when a module above it is asked about first. The engine asks about a
module only when all that it needs is settled, so what is below it changes no more. Where it does change all the same
(someone compiles it again), `changed` forgets what rests on it.
-/

open Lean Lean.ModuleUsage Lake Lake.Usage System

namespace LeanPlug

/-- A project module that has a record, by itself. -/
structure Node where
  isModule : Bool
  imports : Array Import
  /-- The SHA-256 of its record. -/
  content : String
  /-- Why Lake takes no answer for who loads it: who may be strict (`mayBeStrict`), and who may not. -/
  forStrict? : Option Reason := none
  forOthers? : Option Reason := none

/-- A module, or a list of imports, with all that is below. -/
structure Below where
  graph : Digest
  deep : Digest
  /-- The module there that has no record. -/
  without? : Option Name := none
  forStrict? : Option Reason := none
  forOthers? : Option Reason := none

def Below.refusal? (b : Below) (strict : Bool) : Option Reason := if strict then b.forStrict? else b.forOthers?

/-- Where the modules come from. -/
structure Nodes where
  /-- Whether the project has a module of this name. All others are the toolchain's. -/
  inProject : Name → IO Bool
  /-- The module as it is now, or none if it has no record. -/
  node? : Name → IO (Option Node)

structure Graph where
  found : IO.Ref (Std.HashMap Name Below)
  /-- The modules on which something in `found` rests. -/
  used : IO.Ref (Std.HashSet Name)

def Graph.new : BaseIO Graph := return {found := ← IO.mkRef {}, used := ← IO.mkRef {}}

def Graph.forget (g : Graph) : BaseIO Unit := do
  g.found.set {}
  g.used.set {}

/-- Module `m` has another record now. -/
def Graph.changed (g : Graph) (m : Name) : BaseIO Unit := do
  if (← g.used.get).contains m then g.forget else g.found.modify (·.erase m)

mutual

/-- These imports, in their order, with all that is below them. `own` is what else decides how they are read. -/
partial def Graph.imported (g : Graph) (nodes : Nodes) (own : Enc) (imports : Array Import) : IO Below := do
  let mut rows := Array.emptyWithCapacity imports.size
  let mut without? := none
  let mut forStrict? := none
  let mut forOthers? := none
  for i in imports do
    if ← nodes.inProject i.module then
      let b ← g.below nodes i.module
      rows := rows.push (i, some b)
      without? := without? <|> b.without?
      forStrict? := forStrict? <|> b.forStrict?
      forOthers? := forOthers? <|> b.forOthers?
    else rows := rows.push (i, none)
  let digest (part : Below → Digest) : Digest :=
    (own.varray rows fun e (i, b?) =>
      e.name i.module |>.bool i.importAll |>.bool i.isExported |>.bool i.isMeta |>.opt (b?.map part) Enc.digest).finish
  return {graph := digest (·.graph), deep := digest (·.deep), without?, forStrict?, forOthers?}

/-- The project module `m` with all that is below it. -/
partial def Graph.below (g : Graph) (nodes : Nodes) (m : Name) : IO Below := do
  if let some b := (← g.found.get)[m]? then return b
  let node? ← nodes.node? m
  g.used.modify (·.insert m)
  let some n := node? | return {graph := .absent, deep := .absent, without? := m}
  let b ← g.imported nodes (({} : Enc).str "leanplug" |>.str "below" |>.bool n.isModule) n.imports
  let b := {b with
    deep := ((({} : Enc).str n.content).digest b.deep).finish
    forStrict? := n.forStrict? <|> b.forStrict?, forOthers? := n.forOthers? <|> b.forOthers?}
  g.found.modify (·.insert m b)
  return b

end

/-- How many closures are kept. The engine asks about all modules that are ready at once, and then runs them. -/
def closuresKept : Nat := 256

/-- The closures that were made last, each with the module that asked and what it was made from. -/
abbrev Recent (α : Type) := IO.Ref (Array (Name × Digest × α))

/-- What was made for `m` from `key`, or what `make` makes. -/
def Recent.get (r : Recent α) (m : Name) (key : Digest) (make : IO α) : IO α := do
  if let some (_, _, a) := (← ST.Ref.get r).find? fun (n, k, _) => n == m && k == key then return a
  let a ← make
  ST.Ref.modify r fun all =>
    let all := all.filter (·.1 != m)
    (if all.size < closuresKept then all else all.extract 1 all.size).push (m, key, a)
  return a

end LeanPlug
