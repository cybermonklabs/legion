import Lake

/-!
# The Lean and the Lake of the environment, as `lake` finds them

For the programs `lakeside` and `farside`.
-/

open Lake System

namespace LeanPlug

/-- The toolchain that Lake finds by the `lean` on the `PATH`, where it is the one whose libraries this program runs with:
what its `lean` would print as its prefix. None where Lake looks elsewhere first (`findLeanInstall?`), and none where it is
not known: another toolchain, an `elan`, a system without `/proc`. -/
def ownToolchain? : IO (Option FilePath) := do
  if (← findLakeLeanJointHome?).isSome then return none
  for name in #["LEAN_SYSROOT", "LEAN"] do
    if (← IO.getEnv name).isSome then return none
  for dir in System.SearchPath.parse ((← IO.getEnv "PATH").getD "") do
    -- An empty name is the current directory.
    let lean := (if dir.toString.isEmpty then FilePath.mk "." else dir) / "lean"
    unless ← lean.pathExists do continue
    let lean ← IO.FS.realPath lean
    let some root := lean.parent.bind (·.parent) | return none
    if lean != leanExe root then return none
    -- A toolchain has two copies of the library, and its own programs run with the first.
    let copies := #[root / "lib", leanSharedLibDir root].map fun dir => s!" {dir / leanSharedLib}"
    let .ok maps ← (IO.FS.readFile "/proc/self/maps").toBaseIO | return none
    return if (maps.splitOn "\n").any fun line => copies.any (line.endsWith ·) then some root else none
  return none

/-- Lake's `findInstall?`. It starts `lean` twice, for its prefix and its githash. Nothing is started where this program has
that toolchain's libraries itself (`ownToolchain?`): Lake takes the githash from them too where it lies beside its `lean`.
Whether each file of the toolchain is the one of its manifest, `lean` included, is asked after that (`toolchainOf`). -/
def installOf : IO (Option ElanInstall × Option LeanInstall × Option LakeInstall) := do
  let some root ← ownToolchain? | findInstall?
  return (← findElanInstall?, some (← LeanInstall.get root (collocated := true)), ← findLakeInstall?)

/-- Lake's environment (`Lake.Env`), with the settings that it reads from variables. -/
def envOf : IO Lake.Env := do
  let (elan?, lean?, lake?) ← installOf
  let some lean := lean? | throw <| IO.userError "no Lean toolchain is found"
  match ← (Env.compute (lake?.getD (LakeInstall.ofLean lean)) lean elan?).toBaseIO with
  | .ok env => return env
  | .error why => throw <| IO.userError s!"Lake's environment: {why}"

end LeanPlug
