import LeanPlug

/-- `leanplug CACHE`: the plug-in, for the Lake project in the current directory. `CACHE` is a directory for the
toolchain's index, which takes seconds to make. -/
def main (args : List String) : IO UInt32 := do
  let [cache] := args | IO.eprintln "usage: leanplug CACHE"; return 2
  LeanPlug.serve (← (← LeanPlug.Project.load cache).backend)
