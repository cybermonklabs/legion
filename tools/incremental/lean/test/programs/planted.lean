import LeanPlug

/-! The plug-in with one thing left out of what a module sees, to show which test finds it: `planted CACHE order`
forgets the order of the imports, and `planted CACHE empty` forgets the modules that declare nothing. -/

open Lean Lake.Usage

def main (args : List String) : IO UInt32 := do
  match args with
  | [cache, "order"] => LeanPlug.serve (← (← LeanPlug.Project.load cache).backend) fun c =>
      LeanPlug.standpoint {c with modules := c.modules.qsort (Name.quickLt ·.name ·.name)}
  | [cache, "empty"] => LeanPlug.serve (← (← LeanPlug.Project.load cache).backend) fun c =>
      LeanPlug.standpoint {c with modules := c.modules.filter fun m => !m.loaded.contrib.consts.isEmpty}
  | _ => IO.eprintln "usage: planted CACHE order|empty"; return 2
