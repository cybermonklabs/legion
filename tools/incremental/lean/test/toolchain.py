#!/usr/bin/env python3
"""A small project after somebody wrote to a file of the toolchain, before a build or during one.

    toolchain.py --work DIR --toolchain DIR --program LEANPLUG [--jobs N]

DIR gets a copy of the toolchain, about 4 GB, whose files change here. A file that comes out with the bytes that it had changes
nothing. With other bytes, or where a file is gone, the build stops before it does anything, and says which file it is. Where
one is written during a build, whatever ends after that fails, and nothing of it is used later.
"""

import argparse
import os
import pathlib
import shutil
import subprocess
import sys
import threading
import time

from run_edits import UNIT, built, compare

# A message of Lean's own, in `libleanshared.so`, and a module that puts it into its outputs
SAYS, SAYS_ELSE = b"declaration uses `", b"declaration USES `"
PLOT = {
    "lakefile.toml": 'name = "plot"\ndefaultTargets = ["Garden"]\n\n[[lean_lib]]\nname = "Garden"\n',
    "Garden.lean": "import Garden.B\n",
    "Garden/A.lean": "import Lean.Elab.Command\n\nrun_cmd IO.sleep 12000\n",
    "Garden/B.lean": """import Garden.A
import Lean

open Lean Elab Term

elab "the_warning" : term => do
  let before := (← getThe Core.State).messages
  modifyThe Core.State fun s => {s with messages := {}}
  let value := mkApp2 (mkConst ``sorryAx [levelZero]) (mkConst ``False) (mkConst ``Bool.true)
  warnIfUsesSorry (.thmDecl {name := `gap, levelParams := [], type := mkConst ``False, value})
  let said ← (← getThe Core.State).messages.toList.mapM fun m => m.data.toString
  modifyThe Core.State fun s => {s with messages := before}
  return mkStrLit (String.intercalate " " said)

def gapWarning : String := the_warning
""",
}
MODULES = {"Garden", "Garden.A", "Garden.B"}
failures = []


def check(what, holds, seen=""):
    print(f"{'ok  ' if holds else 'FAIL'} {what}" + ("" if holds else f": {seen}"), flush=True)
    if not holds:
        failures.append(what)


def plot(at):
    shutil.rmtree(at, ignore_errors=True)
    for path, text in PLOT.items():
        (at / path).parent.mkdir(parents=True, exist_ok=True)
        (at / path).write_text(text)
    return at


def write_again(file, content):
    """Writes a file with this content, and waits until its times differ from those that it had."""
    was = file.stat().st_ctime_ns
    file.write_bytes(content)
    while file.stat().st_ctime_ns == was:
        file.write_bytes(content)


def put_another(file, content):
    """Puts another file with this content in its place."""
    other = file.with_name(file.name + ".other")
    other.write_bytes(content)
    shutil.copymode(file, other)
    other.replace(file)


def main():
    parser = argparse.ArgumentParser()
    for name in ("work", "toolchain", "program"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--jobs", type=int, default=4)
    options = parser.parse_args()
    work = pathlib.Path(options.work).resolve()
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)
    toolchain = work / "toolchain"
    shutil.copytree(options.toolchain, toolchain, symlinks=True)
    env = {name: os.environ[name] for name in ("TMPDIR", "LANG", "USER", "LAKESIDE") if name in os.environ}
    env |= {"HOME": str(work), "PATH": f"{toolchain}/bin:/usr/bin:/bin", "LAKE_ARTIFACT_CACHE": "false"}

    def build(tree, store="store"):
        """What became of each module, how the build ended, what it said, and how long it took."""
        command = [options.program, "run", "--store", work / store, "--root", tree, "--jobs", str(options.jobs)]
        began = time.monotonic()
        done = subprocess.run(list(map(str, command)), env=env, capture_output=True, text=True, check=False)
        lines = (UNIT.match(line) for line in done.stdout.splitlines())
        ends = {found[2]: found[1] for found in lines if found}
        return ends, done.returncode, done.stdout + done.stderr, time.monotonic() - began

    def lake(tree):
        cache = work / f"{tree.name}-cache"
        return subprocess.run(["lake", "build"], cwd=tree, env=env | {"LAKE_CACHE_DIR": str(cache)}, capture_output=True, text=True, check=False)

    done = subprocess.run([toolchain / "bin/lean", "--verify-toolchain"], env=env, capture_output=True, text=True, check=False)
    check("the copy is a toolchain", done.returncode == 0, done.stderr[-300:])
    right = plot(work / "lake")
    done = lake(right)
    right = built(right)
    check("Lake builds the project", done.returncode == 0 and right, done.stderr[-300:])

    tree = plot(work / "plot")
    ends, code, said, _ = build(tree)
    check("the project is built", code == 0 and ends == dict.fromkeys(MODULES, "ran"), said[-600:])
    check("as Lake builds it", (differ := compare(built(tree), right)) == [], differ)
    kept = dict.fromkeys(MODULES, "kept")
    ends, code, _, usual = build(tree)
    check("and kept", (ends, code) == (kept, 0), ends)

    core = toolchain / "lib/lean/Init/Core.olean"
    for how, change in (("was written again", write_again), ("has another file in its place", put_another)):
        change(core, core.read_bytes())
        ends, code, said, first = build(tree)
        check(f"where a file {how} with the bytes that it had, all is kept", (ends, code) == (kept, 0), said[-600:])
        _, _, _, second = build(tree)
        print(f"     {usual:.1f} s as usual, {first:.1f} s after a file {how}, {second:.1f} s the next time", flush=True)

    # A file that no compile here reads, the record of a module that every other one imports, and one that is gone
    changes = {
        "include/lean/lean.h": lambda file, whole: file.write_bytes(whole + b"\n"),
        "lib/lean/Init/Core.qcontrib": lambda file, whole: file.write_bytes(whole[: len(whole) // 2]),
        "lib/lean/Init/Core.ilean": lambda file, whole: file.unlink(),
    }
    left = built(tree)
    for path, change in changes.items():
        file = toolchain / path
        whole = file.read_bytes()
        change(file, whole)
        ends, code, said, _ = build(tree)
        check(f"with {path} changed the build stops and names it", code == 2 and ends == {} and str(file) in said, (ends, code, said[-600:]))
        check("and leaves the outputs as they were", compare(built(tree), left) == [])
        file.write_bytes(whole)
        ends, code, said, _ = build(tree)
        check(f"with {path} as it was, all is kept", (ends, code) == (kept, 0), said[-600:])

    # Another Lean comes while a build runs, and goes again
    library = toolchain / "lib/lean/libleanshared.so"
    aside, whole = work / "libleanshared.so", library.read_bytes()

    def swap():
        library.rename(aside)
        library.write_bytes(whole.replace(SAYS, SAYS_ELSE))
        shutil.copymode(aside, library)

    swap()
    other = plot(work / "lake-other")
    lake(other)
    says = SAYS_ELSE[:16] in (other / ".lake/build/lib/lean/Garden/B.olean").read_bytes()
    check("the other Lean makes something else", says)
    aside.replace(library)

    during = plot(work / "during")

    def change():
        # a compile has a directory here from its start, and files in it only at its end
        while not list((during / ".lake/build/leanplug").glob("Garden.A.*")):
            time.sleep(0.05)
        time.sleep(4)
        swap()

    thread = threading.Thread(target=change, daemon=True)
    thread.start()
    ends, code, said, _ = build(during, "store-during")
    thread.join(60)
    failed = [module for module, end in ends.items() if end == "failed"]
    check("where a file is written during a build, what ends after that fails and names it", code == 1 and failed == ["Garden.A"] and "ran" not in ends.values() and str(library) in said, (ends, said[-600:]))
    aside.replace(library)
    ends, code, said, _ = build(during, "store-during")
    check("with the right file again all of it is built", code == 0 and ends == dict.fromkeys(MODULES, "ran"), (ends, said[-600:]))
    check("as Lake builds it", (differ := compare(built(during), right)) == [], differ)
    print(f"{len(failures)} failed")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
