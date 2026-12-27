"""Puts the smallest repairs that the reader proposes into a copy of the plug-in: `repair.py DIR`."""

import pathlib
import sys

at = pathlib.Path(sys.argv[1]) / "LeanPlug"


def replace(file, old, new):
    text = (at / file).read_text()
    if text.count(old) != 1:
        raise SystemExit(f"{file} holds {old!r} {text.count(old)} times")
    (at / file).write_text(text.replace(old, new))


# the place of a file follows from what it is, and not from which directory its path begins with
replace(
    "Project.lean",
    """def outputOf (pkg : Package) (file : FilePath) : Json := Id.run do
  for (name, dir) in placesOf pkg do
    let start := dir.toString ++ "/"
    if file.toString.startsWith start then return .arr #[.str name, .str (file.toString.drop start.length).toString]
  return .str file.toString
""",
    """def outputOf (pkg : Package) (part : String) (file : FilePath) : Json :=
  let (name, dir) := if part == "c" then (s!"ir {pkg.keyName}", pkg.irDir) else (s!"lib {pkg.keyName}", pkg.leanLibDir)
  .arr #[.str name, .str (file.toString.drop (dir.toString.length + 1)).toString]
""",
)
replace("Compile.lean", "(n, outputOf mod.pkg f)", "(n, outputOf mod.pkg n f)")
# what the reads through a file came to, and what is no file
replace("Compile.lean", "let #[path, op, phases, state, _, _, _, _] := r", "let #[path, op, phases, state, _, _, _, read] := r")
replace("Compile.lean", """    if state == "varied" then
      missing := missing.push s!"{path} changed while it compiled"
      continue
""", """    if state == "varied" || read == "varied" then
      missing := missing.push s!"{path} changed while it compiled, or it asked who holds a lock on it"
      continue
    if state.startsWith "other" || path.startsWith "/proc/" then
      missing := missing.push s!"no question stands for what it read from {path}"
      continue
""")
replace("Project.lean", "if m.shouldPrecompile || m.shouldPrecompileImports then", "if m.lib.shouldPrecompile || m.shouldPrecompileImports then")
replace("Project.lean", """  else if (FilePath.mk (p.name m.oleanFile)).isAbsolute then
""", """  else if let some i := s.imports.find? fun i => (p.ws.packages.filter fun pkg => (pkg.findModule? i.module).isSome).size > 1 then
    some s!"several packages have {i.module}, which it imports, and only `lake build` compares them"
  else if (FilePath.mk (p.name m.oleanFile)).isAbsolute then
""")
