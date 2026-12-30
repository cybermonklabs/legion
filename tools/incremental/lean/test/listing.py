#!/usr/bin/env python3
"""Whether the plug-in knows of each module what Lake says of it, though `lakeside` says most of it with the name alone.

    listing.py --lakeside PROGRAM --listing PROGRAM --work DIR

`--listing` is the example `listing`. This makes a project in DIR whose modules have odd names, a library with its own
directory of sources, one with its own options, a module that two libraries have, and one that two packages have. It ends with
1 where a value of a module is another one than Lake's, or where the project does not show one of these cases. `lake` and both
programs have to find the same toolchain on the PATH.
"""

import argparse
import pathlib
import shutil
import subprocess
import sys

LAKEFILE = """
name = "listed"
defaultTargets = ["Plain", "Own", "Options", "One", "Two", "Several"]
[[require]]
name = "beside"
path = "beside"
[[lean_lib]]
name = "Plain"
[[lean_lib]]
name = "Own"
srcDir = "own/src"
[[lean_lib]]
name = "Options"
leanOptions = { autoImplicit = false }
[[lean_lib]]
name = "One"
globs = ["One", "Both.+"]
[[lean_lib]]
name = "Two"
globs = ["Two", "Both.+"]
leanOptions = { autoImplicit = false }
[[lean_lib]]
name = "Several"
"""

FILES = [
    "Plain.lean",
    "Plain/A1/B.lean",
    "Plain/with_under__scores_.lean",
    "Plain/_first.lean",
    "Plain/a.b.lean",
    "Plain/Größe.lean",
    "Plain/1.lean",
    "Plain/a b.lean",
    "own/src/Own.lean",
    "own/src/Own/Below.lean",
    "Options.lean",
    "One.lean",
    "Two.lean",
    "Both/Shared.lean",
    "Several.lean",
    "beside/Several.lean",
    "beside/Beside.lean",
]

# What has to stand in the line of a module, for each case that the project is to show
CASES = {
    "a dot in a part of the name": ['name: "Plain.«a.b»"', "Plain/a.b.lean"],
    "a letter that is not ASCII": ["Größe", "Plain/Größe.lean"],
    "a part that is a number": ['name: "Plain.«1»"', "Plain/1.lean"],
    "a space in the name": ['name: "Plain.«a b»"', "Plain/a b.lean"],
    "underscores": ['name: "Plain.with_under__scores_"', "with__under____scores__"],
    "its own directory of sources": ['name: "Own.Below"', "own/src/Own/Below.lean", " in Own "],
    "its own options": ['name: "Options"', " in Options ", '"autoImplicit"'],
    "two libraries have it": ['name: "Both.Shared"', "both have it", " in One "],
    "two packages have it": ['name: "Several"', "several: true"],
}


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("lakeside", "listing", "work"):
        parser.add_argument(f"--{name}", type=pathlib.Path, required=True)
    given = parser.parse_args()
    root = given.work.resolve() / "listed"
    shutil.rmtree(root, ignore_errors=True)
    for name in FILES:
        file = root / name
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text("prelude\n")
    (root / "lakefile.toml").write_text(LAKEFILE)
    (root / "beside/lakefile.toml").write_text('name = "beside"\n[[lean_lib]]\nname = "Several"\n[[lean_lib]]\nname = "Beside"\n')
    # The two packages of this project have no entry in a manifest yet.
    subprocess.run(["lake", "update"], cwd=root, check=True, capture_output=True)
    ran = subprocess.run([given.listing.resolve(), given.lakeside.resolve(), root, root / "cache"], cwd=root, text=True, capture_output=True)
    print(ran.stdout + ran.stderr, end="")
    modules = [line for line in ran.stdout.splitlines() if line.startswith("Module ")]
    missing = [case for case, texts in CASES.items() if not any(all(text in line for text in texts) for line in modules)]
    for case in missing:
        print(f"the project does not show this: {case}")
    return 1 if missing else ran.returncode


if __name__ == "__main__":
    sys.exit(main())
