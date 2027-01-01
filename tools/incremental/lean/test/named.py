#!/usr/bin/env python3
"""Builds modules of a small project by their names with `leanplug`, among them one that no default target needs.

    named.py --work DIR --toolchain DIR --program LEANPLUG

`lakeside` has to lie where the README builds it. After each build every file of the compiler has to be the one that `lake build`
of the same targets leaves in a copy at the same path. The control adds a byte to one file. Exit status 0: every case holds, and the
control is found.
"""

import argparse
import hashlib
import pathlib
import re
import shutil
import subprocess
import sys

HERE = pathlib.Path(__file__).resolve().parent.parent
FILES = {
    "lakefile.toml": 'name = "look"\ndefaultTargets = ["Look"]\n\n[[lean_lib]]\nname = "Look"\n\n[[lean_lib]]\nname = "Fast"\nprecompileModules = true\n',
    "Look.lean": "import Look.A\n",
    "Look/A.lean": "def a : Nat := 1\n",
    "Look/Below.lean": "import Look.A\ndef below : Nat := a + 1\n",
    "Look/Alone.lean": "import Look.Below\ntheorem alone : below = 2 := rfl\n",
    "Look/Loads.lean": "import Fast.A\ndef loads : Nat := fast\n",
    "Fast.lean": "import Fast.A\n",
    "Fast/A.lean": "def fast : Nat := 1\n",
}


def main():
    options = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("--work", "--toolchain", "--program"):
        options.add_argument(name, type=lambda path: pathlib.Path(path).resolve(), required=True)
    options = options.parse_args()
    shutil.rmtree(options.work, ignore_errors=True)
    tree, failed = options.work / "tree", []
    for side in ("ours", "lake"):
        (options.work / f"{side}-home").mkdir(parents=True)
        for file, text in FILES.items():
            (options.work / side / file).parent.mkdir(parents=True, exist_ok=True)
            (options.work / side / file).write_text(text)

    def build(side, *command):
        """Runs this in the sources of that side, at the path that both have while they build."""
        env = {"HOME": str(options.work / f"{side}-home"), "PATH": f"{options.toolchain}/bin:/usr/bin:/bin", "LAKESIDE": str(HERE / ".lake/build/bin/lakeside")}
        (options.work / side).rename(tree)
        done = subprocess.run([str(part) for part in command], cwd=tree, env=env, text=True, capture_output=True, timeout=300)
        tree.rename(options.work / side)
        return done

    def files(side):
        root = options.work / side / ".lake/build"
        found = (file for ending in ("olean", "ilean", "c", "so", "export") for file in root.rglob(f"*.{ending}"))
        return {str(file.relative_to(root)): hashlib.sha256(file.read_bytes()).hexdigest() for file in found}

    def case(what, is_right, got):
        print(f"{'holds ' if is_right else 'FAILED'} {what}" + ("" if is_right else f": {got}"))
        failed.extend([] if is_right else [what])

    def both(what, names, compiled):
        ours = build("ours", options.program, "run", "--store", options.work / "store", "--root", tree, *names)
        lake = build("lake", options.toolchain / "bin/lake", "build", *(f"+{name}" for name in names))
        ran = sorted(re.findall(r"^ran +(\S+): ", ours.stdout, re.M))
        is_same = bool(files("ours")) and files("ours") == files("lake")
        got = (ours.returncode, lake.returncode, ran, is_same, (ours.stdout + ours.stderr + lake.stderr)[-600:])
        case(what, got[:4] == (0, 0, compiled, True), got)

    both("a module that no default target needs compiles with what it imports, and nothing else does", ["Look.Alone"], ["Look.A", "Look.Alone", "Look.Below"])
    both("without a name the default targets compile, and the files of the other modules stay", [], ["Look"])
    both("the same name again: nothing compiles", ["Look.Alone"], [])
    steps = ["Fast.A:c.o", "Fast.A:dynlib", "Fast:c.o", "Fast:shared"]
    both("a module that loads native code, which no default target needs", ["Look.Loads"], ["Fast", "Fast.A", *steps, "Look.Loads"])
    both("without a name: nothing runs, and that native code stays", [], [])
    both("the same name again: nothing runs", ["Look.Loads"], [])
    for side in ("ours", "lake"):
        (options.work / side / "Look/Below.lean").write_text("import Look.A\ndef below : Nat := 2 * a\n")
    both("an edit below it, and two names: only what the edit changes compiles", ["Look", "Look.Alone"], ["Look.Alone", "Look.Below"])

    done = build("ours", options.program, "run", "--store", options.work / "store", "--root", tree, "Look.Nobody")
    case("a name that is no module is refused", done.returncode == 2 and "Look.Nobody" in done.stderr, (done.returncode, done.stderr[-300:]))
    with (options.work / "ours/.lake/build/lib/lean/Look/Alone.olean").open("ab") as file:
        file.write(b"x")
    case("the control: a file with another byte is found", files("ours") != files("lake"), "the files are the same")
    print(f"{len(failed)} failed")
    return bool(failed)


if __name__ == "__main__":
    sys.exit(main())
