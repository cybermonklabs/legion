"""Cases of an independent reader. `mine.py GROUP --toolchain DIR --work DIR --engine PROGRAM --plugin PROGRAM`."""

import argparse
import fcntl
import json
import pathlib
import shutil
import sys
import tomllib

import edits as E
import run_edits as R

HERE = pathlib.Path(__file__).resolve().parent
replace, write = E.replace, E.write
ROOT_TARGETS, ROOT_LIB = 'defaultTargets = ["Garden"]\n', 'name = "Garden"\n'


def key(text):
    return replace("lakefile.toml", ROOT_TARGETS, ROOT_TARGETS + text)


def append(path, text):
    def do(root):
        file = root / path
        file.write_text(file.read_text() + text)

    return do


def dirs(pkg):
    config = tomllib.loads((pkg / "lakefile.toml").read_text())
    build = pkg / config.get("buildDir", ".lake/build")
    return build / config.get("leanLibDir", "lib/lean"), build / config.get("irDir", "ir")


def files(tree):
    """As in run_edits.py, but a C file counts only in irDir and any other only in leanLibDir, and each package below counts."""
    found = {}
    pkgs = [tree, *(p.parent for p in tree.glob("*/lakefile.toml"))]
    for pkg in pkgs:
        inner = [p for p in pkgs if p != pkg and pkg in p.parents]
        mine = [p for p in pkg.rglob("*.lean") if ".lake" not in p.parts and not any(i in p.parents for i in inner)]
        modules = {p.relative_to(pkg).with_suffix("") for p in mine}
        lib, ir = dirs(pkg)
        for root, parts in ((lib, [p for p in R.PARTS if p != ".c"]), (ir, [".c"])):
            for file in root.rglob("*") if root.exists() else []:
                name = str(file.relative_to(root))
                part = next((p for p in sorted(parts, key=len, reverse=True) if name.endswith(p)), None)
                if part and pathlib.Path(name[: -len(part)]) in modules:
                    found[str(file.relative_to(tree))] = R.hashlib.sha256(file.read_bytes()).hexdigest()
    return found


def verdict(ours, our_errors, theirs, their_errors):
    if our_errors or their_errors:
        # what the build from nothing could make has to be there
        differ = [k for k in theirs if ours.get(k) != theirs[k]]
        same = "the same errors" if our_errors == their_errors else {"errors": our_errors, "from nothing": their_errors}
        return {"fails": same, "of what was built from nothing it differs in": differ, "compared": len(theirs)}
    differ = R.compare(ours, theirs)
    return "equal" if differ == [] else differ


BODY = E.EDITS["body"][1]
STD = {
    "none": ("nothing changed", []),
    "exe": (
        "a program beside the library, which `lake build` builds too",
        [
            replace("lakefile.toml", ROOT_TARGETS, 'defaultTargets = ["Garden", "main"]\n'),
            append("lakefile.toml", '\n[[lean_exe]]\nname = "main"\nroot = "Main"\n'),
            write("Main.lean", "import Garden.Num\n\ndef main : IO Unit := IO.println (repr (Garden.double 2))\n"),
        ],
    ),
    "needs-file": (
        "the library needs a file that a module reads",
        [replace("lakefile.toml", ROOT_LIB, ROOT_LIB + 'needs = ["notes"]\n'), append("lakefile.toml", '\n[[input_file]]\nname = "notes"\npath = "notes.txt"\ntext = true\n')],
    ),
    "needs-missing": (
        "the library needs a file that is not there",
        [replace("lakefile.toml", ROOT_LIB, ROOT_LIB + 'needs = ["paper"]\n'), append("lakefile.toml", '\n[[input_file]]\nname = "paper"\npath = "paper.txt"\ntext = true\n')],
    ),
    "second-lib": (
        "a second library has a module too, with another way to compile it",
        [append("lakefile.toml", '\n[[lean_lib]]\nname = "Extra"\nglobs = ["Garden.Notes"]\nmoreLeanArgs = ["-Dcompiler.extract_closed=false"]\n')],
    ),
    "second-src": (
        "a second library has a module of the same name from another file",
        [
            append("lakefile.toml", '\n[[lean_lib]]\nname = "Extra"\nsrcDir = "extra"\nglobs = ["Garden.Notes"]\n'),
            write("extra/Garden/Notes.lean", 'import Garden.Tools\n\ndef Garden.notes : String := "of the other file"\n'),
        ],
    ),
    "other-lib": (
        "a library that nobody asked to build does not compile",
        [append("lakefile.toml", '\n[[lean_lib]]\nname = "Shelf"\n'), write("Shelf.lean", "theorem wrong : 1 = 2 := rfl\n")],
    ),
    "dotdot": ("a directory below the project by a way through its parent", [key('buildDir = ".lake/../out"\n')]),
    "lib-dir": ("the .olean files go into another directory", [key('leanLibDir = "lib2"\n')]),
    "swap": ("each of the two directories is where the other one was", [key('leanLibDir = "ir"\nirDir = "lib/lean"\n')]),
    "package-name": ("the package has another name", [replace("lakefile.toml", 'name = "garden"\n', 'name = "yard"\n')]),
    "c-outside": ("the C files go into a directory outside the project", [key('irDir = "/work/w/outside/ir"\n')]),
    "odd-name": (
        "a new module whose name is no plain word",
        [write("Garden/Far-away.lean", "import Garden.Num\n\ntheorem Garden.far : double 1 = 2 := rfl\n"), replace("Garden.lean", "import Garden.Fast\n", "import Garden.Fast\nimport Garden.«Far-away»\n")],
    ),
    "typo": ("an import that is not there", [replace("Garden/Fast.lean", "import Garden.Num\n", "import Garden.Nun\n")]),
    "broken": E.EDITS["broken"],
    "clash": E.EDITS["clash"],
}
C_IN_LIB = key('irDir = "lib/lean/c"\n')
STD_BACK = {
    "c-in-lib": ("the C files below the .olean files, with another body, and then the body with the old directories", [C_IN_LIB, *BODY], BODY),
    "c-is-lib": ("both in one directory, with another body, and then the body with the old directories", [key('irDir = "lib/lean"\n'), *BODY], BODY),
    "lib-leaves": (
        "the C files below the .olean files, and then the .olean files elsewhere",
        [C_IN_LIB, *BODY],
        [key('leanLibDir = "lib2"\nirDir = "lib/lean/c"\n'), *BODY],
    ),
    "module-and-back": ("a plain file becomes one of the module system, and then the old one again", [replace("Garden/Each.lean", "namespace Garden\n\n/--", "module\n\npublic section\n\nnamespace Garden\n\n/--")], []),
}

DEP = {
    "none": ("nothing changed", []),
    "dep-body": ("another body in the package below", [replace("dep/Dep/Core.lean", "n + n", "2 * n")]),
    "dep-note": ("a file that a module of the package below reads by its working directory", [write("dep/note.txt", "peas\n")]),
    "dep-dir": ("the package below builds into another directory", [replace("dep/lakefile.toml", 'defaultTargets = ["Dep"]\n', 'defaultTargets = ["Dep"]\nbuildDir = "made"\n')]),
    "root-dir": ("the project builds into another directory", [key('buildDir = "made"\n')]),
    "two-providers": (
        "the package below has another module of a name that the project has, which Lake refuses",
        [append("dep/lakefile.toml", '\n[[lean_lib]]\nname = "DepGarden"\nroots = ["Garden.Size"]\n'), write("dep/Garden/Size.lean", "def Garden.Size.other : Nat := 1\n")],
    ),
}


def garden(to, extra):
    shutil.rmtree(to, ignore_errors=True)
    shutil.copytree(HERE / "garden", to / "garden")
    E.apply(extra, to / "garden")
    return to


def with_edits(options, there, extra, some, back):
    R.HERE = garden(there, extra)
    R.files, R.verdict, R.places = files, verdict, dirs
    E.EDITS, E.THERE_AND_BACK = some, back
    sys.argv = ["run_edits.py", "--toolchain", options.toolchain, "--work", options.work, "--engine", options.engine, "--plugin", options.plugin, "--jobs", "8", *(options.edits or [*some, *back])]
    return R.main()


DEP_BASE = [
    append("lakefile.toml", '\n[[require]]\nname = "dep"\npath = "dep"\n'),
    write("dep/lakefile.toml", 'name = "dep"\ndefaultTargets = ["Dep"]\n\n[[lean_lib]]\nname = "Dep"\n'),
    write("dep/Dep.lean", "import Dep.Core\nimport Dep.Note\n"),
    write("dep/Dep/Core.lean", "def Dep.twice (n : Nat) : Nat := n + n\n\ntheorem Dep.twice_zero : Dep.twice 0 = 0 := rfl\n"),
    write(
        "dep/Dep/Note.lean",
        'import Lean\n\nopen Lean Elab Term\n\nelab "noteHere!" : term => return mkStrLit (← IO.FS.readFile "note.txt")\n\n'
        'def Dep.note : String := noteHere!\n\ndef Dep.noteBeside : String := include_str "../note.txt"\n\n#eval Dep.note\n',
    ),
    write("dep/note.txt", "beans\n"),
    write("Garden/UseDep.lean", "import Dep\n\ntheorem Garden.four : Dep.twice 2 = 4 := rfl\n\ndef Garden.said : String := Dep.note ++ Dep.noteBeside\n"),
    replace("Garden.lean", "import Garden.Weeds\n", "import Garden.UseDep\nimport Garden.Weeds\n"),
]

LOCK_BASE = [
    write("gate.txt", "a gate\n"),
    write(
        "Garden/Gate.lean",
        'import Lean\n\nopen Lean Elab Term\n\nelab "gateIsFree!" : term => do\n  let h ← IO.FS.Handle.mk "gate.txt" .read\n  return toExpr (← h.tryLock)\n\n'
        "def Garden.gateIsFree : Bool := gateIsFree!\n\n#eval Garden.gateIsFree\n",
    ),
    write(
        "Garden/Dice.lean",
        'import Lean\n\nopen Lean Elab Term\n\nelab "roll!" : term => do\n  let h ← IO.FS.Handle.mk "/dev/urandom" .read\n  let bytes ← h.read 4\n'
        "  return toExpr (bytes.toList.foldl (init := 0) fun n b => 256 * n + b.toNat)\n\ndef Garden.rolled : Nat := roll!\n\n#eval Garden.rolled\n",
    ),
    write("Garden.lean", "import Garden.Gate\nimport Garden.Dice\n"),
]


def lock(options, there):
    """A compile that asks whether somebody else holds a lock, and one that reads a device."""
    source = garden(there, LOCK_BASE) / "garden"
    builds = R.Builds(argparse.Namespace(work=options.work, toolchain=options.toolchain, engine=options.engine, plugin=options.plugin, wrap="", jobs=8))
    shutil.rmtree(builds.work, ignore_errors=True)
    builds.work.mkdir(parents=True)
    wrong = False
    trees = {who: builds.work / who for who in ("engine", "lake", "nothing")}
    for who in ("engine", "lake", "nothing"):
        shutil.copytree(source, trees[who])
        build = builds.with_engine if who == "engine" else lambda tree: builds.with_lake(tree, builds.work / f"{tree.name}-cache")
        for step in ("held", "free") if who != "nothing" else ("free",):
            with (trees[who] / "gate.txt").open() as gate:
                if step == "held":
                    fcntl.flock(gate, fcntl.LOCK_EX)
                ran, done, took = build(trees[who])
            said = {name: log for name, log in R.messages(trees[who]).items() if name in ("Garden/Gate", "Garden/Dice")}
            print(f"{who}, the lock is {step}: exit {done.returncode}, ran {sorted(ran)}; {json.dumps(said)}", flush=True)
            if done.returncode:
                print(done.stdout[-1500:], done.stderr[-1500:])
        if who == "engine":
            wrong = said["Garden/Gate"][0][1].strip().endswith("false")
    print(f"kept what the compile said of the lock: {wrong}")
    return 0


def blind(options, there):
    """Does run_edits.py, as it is, see an engine that dies at once in each build after the base?"""
    there.mkdir(parents=True, exist_ok=True)
    mark, wrapper = there / "ran", there / "engine.sh"
    mark.unlink(missing_ok=True)
    wrapper.write_text(f'#!/bin/bash\nif [ -e {mark} ]; then echo "incremental: it died" >&2; exit 2; fi\ntouch {mark}\nexec {options.engine} "$@"\n')
    wrapper.chmod(0o755)
    sys.argv = ["run_edits.py", "--toolchain", options.toolchain, "--work", options.work, "--engine", str(wrapper), "--plugin", options.plugin, "--jobs", "8", "none", "comment", "body"]
    status = R.main()
    print(f"run_edits.py ends with {status}")
    return 0


def sequence(options, name, base, steps, final=None, env=None, elsewhere=False, show=()):
    """Builds one tree by the engine after each step, and at the end what is there then from nothing by Lake."""
    source = garden(pathlib.Path(options.work).with_name(f"{pathlib.Path(options.work).name}.{name}.source"), base) / "garden"
    builds = R.Builds(argparse.Namespace(work=f"{options.work}/{name}", toolchain=options.toolchain, engine=options.engine, plugin=options.plugin, wrap="", jobs=8))
    builds.env |= env or {}
    shutil.rmtree(builds.work, ignore_errors=True)
    builds.work.mkdir(parents=True)
    tree, fresh = builds.work / "engine", builds.work / "nothing"
    shutil.copytree(source, tree)
    shutil.copytree(source, fresh)
    says = lambda at: {k: v for k, v in R.messages(at).items() if k in show}
    for label, step in steps:
        E.apply(step, tree)
        E.apply(step, fresh)
        command = [options.engine, "run", "--store", str(builds.work / "engine-store"), "--root", str(tree), "--jobs", "8", "--", options.plugin, str(builds.cache)]
        done, _ = builds.run(command, builds.work if elsewhere else tree, {})
        lines = [line for line in done.stdout.splitlines() if not line.startswith(("kept", "restored"))]
        print(f"{name}, {label}: the engine ends with {done.returncode}; {json.dumps(says(tree), ensure_ascii=False)}")
        for line in [*lines, *done.stderr.splitlines()][:12]:
            print("    " + line[:500])
    _, done, _ = builds.with_lake(fresh, builds.work / "nothing-cache")
    print(f"{name}, from nothing by Lake: exit {done.returncode}; {json.dumps(says(fresh), ensure_ascii=False)}")
    if done.returncode:
        print("    " + "\n    ".join(line[:500] for line in (done.stdout + done.stderr).splitlines() if "error" in line or "✖" in line))
    print(f"{name}: differs in {R.compare(R.files(tree) | R.messages(tree), R.files(fresh) | R.messages(fresh))}", flush=True)


def path(options, there):
    """`LAKE_LEAN_ENV=PATH`: a compile gets the PATH of who builds. That one has a directory more than Lake's own."""
    R.files, R.places = files, dirs
    sequence(
        options, "path",
        [write("Garden/Way.lean", 'import Lean.Elab.Command\n\n#eval show IO Unit from do IO.println ((← IO.getEnv "PATH").getD "none")\n'), write("Garden.lean", "import Garden.Way\n")],
        [("first", [])], env={"LAKE_LEAN_ENV": "PATH", "PATH": f"{options.toolchain}/bin:/opt/mine:/usr/local/bin:/usr/bin:/bin"}, show=("Garden/Way",),
    )
    return 0


def odd(options, there):
    R.files, R.places = files, dirs
    only = lambda text: write("Garden.lean", text)
    sequence(
        options, "proc",
        [write("Garden/Self.lean", 'def Garden.selfNotes : String := include_str "/proc/self/cwd/notes.txt"\n\n#eval Garden.selfNotes\n'), only("import Garden.Self\n")],
        [("first", []), ("again", []), ("once more", []), ("after an edit of notes.txt", [write("notes.txt", "peas\n")]), ("and again", [])],
        elsewhere=True, show=("Garden/Self",),
    )
    sequence(
        options, "path",
        [write("Garden/Way.lean", 'import Lean.Elab.Command\n\n#eval show IO Unit from do IO.println ((← IO.getEnv "PATH").getD "none")\n'), only("import Garden.Way\n")],
        [("first", [])], env={"LAKE_LEAN_ENV": "PATH"}, show=("Garden/Way",),
    )
    sequence(
        options, "native",
        [
            append("lakefile.toml", '\n[[lean_lib]]\nname = "Native"\nprecompileLibrary = true\n'),
            write("Native.lean", '@[extern "lean_nat_add"] opaque fastAdd : @& Nat → @& Nat → Nat\n'),
            write("Garden/UseNative.lean", "import Native\n\n#eval fastAdd 1 2\n"), only("import Garden.UseNative\n"),
        ],
        [("first", [])], show=("Garden/UseNative",),
    )
    sequence(
        options, "gone",
        [
            replace("lakefile.toml", ROOT_LIB, ROOT_LIB + 'needs = ["notes"]\n'), append("lakefile.toml", '\n[[input_file]]\nname = "notes"\npath = "notes.txt"\ntext = true\n'),
            only("import Garden.Basic\n"),
        ],
        [("first", []), ("after notes.txt is gone", [E.remove("notes.txt")])],
    )
    return 0


def rows(options, there):
    """What Lean itself writes down of the two compiles of `lock`."""
    source = garden(there, LOCK_BASE) / "garden"
    for name in ("Gate", "Dice"):
        out = there / f"{name}.json"
        command = [f"{options.toolchain}/bin/lean", f"--reads={out}", f"Garden/{name}.lean"]
        done = R.subprocess.run(command, cwd=source, capture_output=True, text=True, check=False)
        found = [row for row in json.loads(out.read_text())["reads"] if "gate" in row[0] or "random" in row[0]]
        print(name, done.returncode, done.stdout.strip()[:200], found)
    return 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("group")
    for name in ("work", "toolchain", "engine", "plugin"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("edits", nargs="*")
    options = parser.parse_args()
    there = pathlib.Path(options.work).with_name(pathlib.Path(options.work).name + ".source")
    if options.group == "std":
        return with_edits(options, there, [], STD, STD_BACK)
    if options.group == "dep":
        status = with_edits(options, there, DEP_BASE, DEP, {})
        for row in json.loads((pathlib.Path(options.work) / "rows.json").read_text()):
            if row["edit"] == "none":
                print("with nothing changed the engine ran", row["engine"], "and Lake", row["lake"])
        return status
    return {"lock": lock, "blind": blind, "odd": odd, "rows": rows, "path": path}[options.group](options, there)


if __name__ == "__main__":
    sys.exit(main())
