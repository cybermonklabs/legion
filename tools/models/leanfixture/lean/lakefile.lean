import Lake
open Lake DSL System

/-!
`lake build` builds the fixture's copy with its proofs and `leanfixture-model`, the executable the
manifest names. `lake build cgo` lays out `.lake/build/cgo`, which the `leanlink` build of the Go
tests links outside Bazel (`answer.go` in the parent directory):

* `.lake/build/cgo/include/lean`: the toolchain's C headers;
* `.lake/build/cgo/libleanfixturelink.a`: a GNU ld linker script, not an archive, that names the
  archive of `LeanFixture` and the toolchain's static runtime (`libInit`, `libleanrt`, `libc++`,
  `libc++abi`, `libunwind`, `libgmp`, `libuv`) by their absolute paths in one group, with `-lm`,
  which `libInit`'s Float module needs. `libunwind` is there because the Zig C compiler of CI's
  Bazel tests links no unwinder.

`cgo` is no default target: `lake build` of a Bazel action does not build it, so no absolute path
of this machine reaches the action's exported `.lake`. The models runner builds it by name.
-/

package leanfixture

/-- The fixture's function (`LeanFixture.Answer`) and its proof (`LeanFixture.Proofs`). -/
@[default_target]
lean_lib LeanFixture where
  defaultFacets := #[LeanLib.staticFacet]

@[default_target]
lean_exe «leanfixture-model» where
  root := `Main

/-- Copies the regular files under `src` to `dst`, keeping the tree. -/
partial def copyTree (src dst : FilePath) : IO Unit := do
  IO.FS.createDirAll dst
  for entry in ← src.readDir do
    if ← entry.path.isDir then copyTree entry.path (dst / entry.fileName)
    else IO.FS.writeBinFile (dst / entry.fileName) (← IO.FS.readBinFile entry.path)

/-- The layout `models run` hands to the Go link outside Bazel. -/
target cgo pkg : FilePath := do
  let copy ← (← LeanFixture.get).static.fetch
  let sysroot ← getLeanSysroot
  let leanLib ← getLeanLibDir
  let leanInclude ← getLeanIncludeDir
  let dir := pkg.buildDir / "cgo"
  copy.mapM fun archive => do
    copyTree (leanInclude / "lean") (dir / "include" / "lean")
    let archives := #[archive, leanLib / "libInit.a", leanLib / "libleanrt.a",
      sysroot / "lib" / "libc++.a", sysroot / "lib" / "libc++abi.a", sysroot / "lib" / "libunwind.a",
      sysroot / "lib" / "libgmp.a", sysroot / "lib" / "libuv.a"]
    let paths := " ".intercalate (archives.map (·.toString)).toList
    IO.FS.writeFile (dir / "libleanfixturelink.a") s!"GROUP ( {paths} -lm )\n"
    return dir
