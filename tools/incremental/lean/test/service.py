#!/usr/bin/env python3
"""Builds a small project on a build service with `leanplug` and with `lake build`, and here with `leanplug`.

    service.py --work DIR --toolchain DIR --program LEANPLUG [--with NAME=VALUE]... [--blobs DIR]

The variables `LAKE_REMOTE_EXEC...` of this script name the service, as for Lake. Without them it ends with 3, since nothing was looked
at. `lakeside` and `farside` have to lie where `build.sh` puts them. --with gives each build on the service another variable.
--blobs is the directory in which the service keeps its files, each by its SHA-256: with it one that is gone is a case too.

After each build on the service every file of the compiler has to be the one that `lake build` on the same service leaves at the same
path, and the one that `leanplug` leaves here. The controls: a file with another byte is found, and another option of the compiler
finds nothing on the service. Exit status 0: every case holds, and the controls are found.
"""

import argparse
import hashlib
import os
import pathlib
import re
import secrets
import shutil
import subprocess
import sys

HERE = pathlib.Path(__file__).resolve().parent.parent
# An option of the compiler that no build before had: the service keeps its results, and one of an earlier test is no evidence.
DEPTH = 1000 + secrets.randbelow(10**9)
LAKEFILE = f"""name = "look"
moreLeanArgs = ["-DmaxRecDepth={DEPTH}"]
defaultTargets = ["Look"]

[[input_file]]
name = "data"
path = "data.txt"
text = true

[[lean_lib]]
name = "Look"
needs = ["data"]

[[lean_lib]]
name = "Fast"
precompileModules = true
srcDir = "quick"
"""
FILES = {
    "lakefile.toml": LAKEFILE,
    "data.txt": "one line\n",
    "quick/Fast.lean": "def fast (n : Nat) : Nat := n + 1\n",
    "Look.lean": "import Look.A\nimport Look.B\nimport Look.C\nimport Look.D\nimport Look.N\n",
    "Look/A.lean": "def a : Nat := 1\ntheorem a_pos : 0 < a := by decide\n",
    "Look/B.lean": "import Look.A\ndef b : Nat := a + 1\ntheorem b_pos : 0 < b := Nat.succ_pos a\n",
    # native code that its compile loads, `#eval`, and a warning
    "Look/C.lean": "import Look.B\nimport Fast\ntheorem c : b = 2 := rfl\n#eval fast b\ntheorem open_ : b = b := by sorry\n",
    # a file that its library declares
    "Look/D.lean": 'import Look.B\ndef text : String := include_str "../data.txt"\n#print axioms b_pos\n',
    "Look/M.lean": "module\npublic def m : Nat := 3\n",
    "Look/N.lean": "module\npublic import Look.M\npublic def n : Nat := m + 1\n",
    # a file that nobody declares; no default target needs this module
    "Look/Asks.lean": 'import Look.A\n#eval (System.FilePath.pathExists "secret.txt" : IO Bool)\n',
}
MODULES = ["Fast", "Look", "Look.A", "Look.B", "Look.C", "Look.D", "Look.M", "Look.N"]
ENDINGS = ("olean", "olean.server", "olean.private", "ir", "ir.sig", "ilean", "c", "qcontrib")


def main():
    options = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("--work", "--toolchain", "--program", "--blobs"):
        options.add_argument(name, type=lambda path: pathlib.Path(path).resolve(), required=name != "--blobs")
    options.add_argument("--with", action="append", default=[], dest="more")
    options = options.parse_args()
    service = {name: value for name, value in os.environ.items() if name.startswith("LAKE_REMOTE_EXEC")}
    if not service.get("LAKE_REMOTE_EXEC"):
        print("UNKNOWN: LAKE_REMOTE_EXEC names no build service, so nothing was looked at")
        return 3
    # Lake leaves the files on the service with this, and they are compared here.
    service |= {"LAKE_REMOTE_EXEC_LAZY": "0"} | dict(pair.split("=", 1) for pair in options.more)
    shutil.rmtree(options.work, ignore_errors=True)
    tree, failed = options.work / "tree", []
    sides = ("ours", "lake", "here")
    for side in sides:
        (options.work / f"{side}-home").mkdir(parents=True)
        for file, text in FILES.items():
            (options.work / side / file).parent.mkdir(parents=True, exist_ok=True)
            (options.work / side / file).write_text(text)

    def build(side, *names, more=None):
        """Builds these modules in the sources of that side, at the path that all have while they build."""
        env = {"HOME": str(options.work / f"{side}-home"), "PATH": f"{options.toolchain}/bin:/usr/bin:/bin"}
        env |= {"LAKESIDE": str(HERE / ".lake/build/bin/lakeside"), "FARSIDE": str(HERE / ".lake/build/bin/farside")}
        env |= (service if side != "here" else {}) | (more or {})
        ours = [options.program, "run", "--store", options.work / f"{side}-store", "--root", tree, *names]
        lake = [options.toolchain / "bin/lake", "build", *(f"+{name}" for name in names)]
        (options.work / side).rename(tree)
        done = subprocess.run([str(part) for part in (lake if side == "lake" else ours)], cwd=tree, env=env, text=True, capture_output=True, timeout=600)
        tree.rename(options.work / side)
        return done

    def files(side):
        root = options.work / side / ".lake/build"
        found = (file for ending in ENDINGS for file in root.rglob(f"*.{ending}"))
        return {str(file.relative_to(root)): hashlib.sha256(file.read_bytes()).hexdigest() for file in found}

    def differ(one, two):
        one, two = files(one), files(two)
        return sorted(name for name in one.keys() | two.keys() if one.get(name) != two.get(name)) if one and two else "a side has no files"

    def ran(done):
        return sorted(name for name in re.findall(r"^ran +(\S+): ", done.stdout, re.M) if ":" not in name)

    def on_service(done):
        """How many modules the service compiled in this build, and how many results it had."""
        said = re.search(r"the build service compiled (\d+) modules, and had the results of (\d+) more", done.stderr)
        return tuple(map(int, said.groups())) if said else (0, 0)

    def case(what, is_right, got):
        print(f"{'holds ' if is_right else 'FAILED'} {what}" + ("" if is_right else f": {got}"))
        failed.extend([] if is_right else [what])

    def write(file, text):
        for side in sides:
            (options.work / side / file).write_text(text)

    def said(done):
        return done.returncode, ran(done), on_service(done), (done.stdout + done.stderr)[-1500:]

    lake = build("lake")
    ours = build("ours")
    case("a build from nothing on the service: every module", (lake.returncode, ours.returncode, ran(ours)) == (0, 0, MODULES), (lake.stderr[-600:], said(ours)))
    case("its files are those of Lake on the service", differ("ours", "lake") == [], differ("ours", "lake"))
    # Two load a library that is linked here, and with Lake it is linked on the service: it can have other bytes.
    found = on_service(ours)[1]
    case(f"Lake had compiled them there, so the service had the results: of {found} of {len(MODULES)}", found >= len(MODULES) - 2, said(ours))
    here = build("here")
    case("a build from nothing here leaves the same files", here.returncode == 0 and differ("ours", "here") == [], (said(here), differ("ours", "here")))
    done = build("ours")
    case("nothing changed: nothing compiles", (done.returncode, ran(done), on_service(done)) == (0, [], (0, 0)), said(done))

    write("Look/A.lean", FILES["Look/A.lean"].replace("by decide", "Nat.one_pos"))
    lake, ours, here = build("lake"), build("ours"), build("here")
    case("an edit of a proof: that module alone", (ours.returncode, ran(ours), ran(here)) == (0, ["Look.A"], ["Look.A"]), said(ours))
    case("and the same files", differ("ours", "lake") == [] == differ("ours", "here"), (differ("ours", "lake"), differ("ours", "here")))
    write("data.txt", "another line\n")
    lake, ours, here = build("lake"), build("ours"), build("here")
    # Native code can read each file that its library needs, and no record says so.
    asked = ["Look", "Look.C", "Look.D"]
    case("an edit of a file that a module reads: it, and the two that load native code", (ours.returncode, ran(ours), ran(here)) == (0, asked, asked), (said(ours), said(here)))
    case("and the same files", differ("ours", "lake") == [] == differ("ours", "here"), (differ("ours", "lake"), differ("ours", "here")))

    for which in ("first", "second"):
        done = build("ours", "Look.Asks")
        is_told = "it looked at secret.txt on the build service" in done.stdout
        case(f"a module that looks at a file that nobody declares compiles in every build, the {which}", (done.returncode, ran(done), on_service(done), is_told) == (0, ["Look.Asks"], (1, 0), which == "second"), said(done))
    build("lake", "Look.Asks"), build("here", "Look.Asks")

    if options.blobs:
        name = ".lake/build/lib/lean/Look/B.olean"
        digest = hashlib.sha256((options.work / "ours" / name).read_bytes()).hexdigest()
        lost = [file for file in options.blobs.rglob(f"*{digest}*") if file.is_file()]
        for file in lost:
            file.unlink()
        write("Look/C.lean", FILES["Look/C.lean"].replace("#eval fast b", "#eval fast a"))
        done = build("ours")
        case("the service lost an import: it goes there again", bool(lost) and (done.returncode, ran(done)) == (0, ["Look.C"]), (lost, said(done)))
        build("lake"), build("here")
        case("and the same files", differ("ours", "lake") == [] == differ("ours", "here"), (differ("ours", "lake"), differ("ours", "here")))

    write("Look/B.lean", FILES["Look/B.lean"] + "theorem wrong : b = 3 := rfl\n")
    done = build("ours")
    case("an error of the compiler is told", done.returncode == 1 and "Look/B.lean:4:" in done.stdout, said(done))
    write("Look/B.lean", FILES["Look/B.lean"])
    done = build("ours")
    case("without it: what stood before comes back", (done.returncode, on_service(done)[0]) == (0, 0), said(done))
    done = build("ours", more={"LAKE_REMOTE_EXEC": "grpc://127.0.0.1:1", "LAKE_REMOTE_EXEC_RECLIENT_DIR": "/nowhere", "LAKE_REMOTE_EXEC_FALLBACK": "fail"})
    case("a service that can not be reached is told, and nothing is done", done.returncode == 2 and "build service" in done.stderr, said(done))

    write("lakefile.toml", LAKEFILE.replace(str(DEPTH), str(DEPTH + 1)))
    done = build("ours")
    case("the control: with another option of the compiler the service has no result", done.returncode == 0 and on_service(done) == (len(MODULES), 0), said(done))
    with (options.work / "ours/.lake/build/lib/lean/Look/A.olean").open("ab") as file:
        file.write(b"x")
    case("the control: a file with another byte is found", "lib/lean/Look/A.olean" in differ("ours", "lake"), "it is not found")
    print(f"{len(failed)} failed")
    return bool(failed)


if __name__ == "__main__":
    sys.exit(main())
