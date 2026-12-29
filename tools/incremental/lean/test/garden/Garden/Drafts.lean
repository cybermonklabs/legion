import Lean.Elab.Command

/-! Compile-time code that makes a directory for itself, looks at what is there, and removes it. -/

open Lean Elab Command

run_cmd do
  let dir ← IO.FS.createTempDir
  IO.FS.writeFile (dir / "draft") "two rows of beans"
  let names := (← dir.readDir).map (·.fileName)
  let text ← IO.FS.readFile (dir / "draft")
  let isThere ← (dir / "other").pathExists
  IO.FS.removeDirAll dir
  logInfo m!"{names}: {text}, {isThere}"
