import Lean.Util.CollectAxioms
import Lean.Compiler.ExternAttr
import Lean.Compiler.ImplementedByAttr

/-! What the build refuses in this package: a declaration that runs as something other than what the proofs speak of, and
one that takes something without proof. -/

open Lean

namespace IncrementalCheck

def allowedAxioms : List Name := [``propext, ``Classical.choice, ``Quot.sound]

/-- Lean compiles each recursive definition through a helper of this name, which it marks partial. For a `partial def`
the declaration beside the helper is opaque. -/
def helper (name : Name) : Name := name.str "_unsafe_rec"

/-- Why the build refuses a declaration. -/
def refusals (name : Name) : CoreM (List String) := do
  let env ← getEnv
  let some info := env.find? name | return ["there is no such declaration"]
  let mut why := []
  if info.isUnsafe then why := "it is unsafe" :: why
  if info.isPartial && name != helper name.getPrefix then why := "it is partial" :: why
  if let .opaqueInfo _ := info then why := (if env.contains (helper name) then "it is partial" else "it is opaque") :: why
  if isExtern env name then why := "it is extern" :: why
  if let some other := Compiler.getImplementedBy? env name then why := s!"it runs as {other}" :: why
  for used in ← collectAxioms name do
    unless used ∈ allowedAxioms do why := s!"it needs the axiom {used}" :: why
  return why

/-- The declarations of every module that is not of Lean's own distribution. -/
def ownDeclarations (env : Environment) : List Name :=
  let own := env.header.moduleNames.map fun name => ![`Init, `Std, `Lean].contains name.getRoot
  env.constants.map₁.fold (init := []) fun names name _ =>
    if (env.getModuleIdxFor? name).any fun index => own[index.toNat]?.getD false then name :: names else names

/-- The definitions of a module that are propositions by themselves: its statements. -/
def statements (env : Environment) (module : Name) : List Name :=
  match env.getModuleIdx? module with
  | none => []
  | some index => env.constants.map₁.fold (init := []) fun names name info =>
    if env.getModuleIdxFor? name == some index && info.isDefinition && info.type.isProp then name :: names else names

def isProved (env : Environment) (statement : Name) : Bool :=
  env.constants.map₁.fold (init := false) fun found _ info =>
    found || info.isTheorem && info.type == .const statement []

end IncrementalCheck
