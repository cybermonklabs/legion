import Incremental
import IncrementalCheck.Audit
import IncrementalCheck.Cases
import IncrementalCheck.Seen

/-! Holds the whole package to `IncrementalCheck.Audit`, and each statement to a proof. -/

open Lean IncrementalCheck

run_cmd Elab.Command.liftCoreM do
  let env ← getEnv
  let own := ownDeclarations env
  if own.isEmpty then throwError "no declaration of the package was read"
  for name in own do
    let why ← refusals name
    unless why.isEmpty do throwError "{name} is refused: {", ".intercalate why}"
  for file in [`Incremental.Rule, `Incremental.Seen] do
    let claimed := statements env file
    if claimed.isEmpty then throwError "no statement of {file} was read"
    for statement in claimed do
      unless isProved env statement do throwError "{statement} has no proof"
