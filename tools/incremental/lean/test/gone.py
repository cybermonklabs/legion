#!/usr/bin/env python3
"""Files of units that left a Lean project: whether a build keeps something wrongly through them, takes away what is a person's, or
names what it should name.

    gone.py --work DIR --toolchain DIR --program NAME=COMMAND [--program ...] [--helper older=COMMAND] [--jobs N] [--lanes N] [SCENE...]

Each scene is a series of states of one small project (`gp`: a library `Fast` with native code of its modules, `Imp`, which
imports it and so loads that code, and `Use.Read`, whose compile looks at the paths where `Fast`'s modules leave their files:
whether each is there, its bytes, and the listings of their directories). Between states a person can act on the build
directory. After each judged run, the tree is held against a build from nothing of the same sources, with the same things of
the person in place, by the first program: the files of each module that is there now (`.olean`, `.ilean`, `.c`), the native
files that are there, what `Use.Read` saw, what is left that a build from nothing does not have and what is missing that it
has, and each thing of the person.

The scenes: a module renamed (and a run with nothing changed after it), deleted, renamed and back; the library renamed or
deleted; a build that asks for one module only; a person's file at the old place of a renamed module's outputs, appended
to, made anew, with the same bytes, a link to a file or to a directory, a directory, a directory with a file; a second
checkout that puts everything back from the store; a person who takes away what a gone module's compile left beside its
outputs (`beside-files`, `beside-dir`); a build directory of an older version that put the setup and the times of each compile
beside its outputs (`upgrade`, with the helper `older`), held against a build from nothing once as it is (said) and once after a
person took those files away (judged); `lake build` after this program in the same build directory and before it (`lake-after`,
`lake-before`), where either failing is wrong; and two projects with one store (`two`, `two-same`), where B never had the
module X that A has.

Wrong: another output than from nothing (KEPT WRONGLY where the run kept or put back the module), a person's thing gone or
changed, a run that fails where from nothing does not, no line where a person's changed file stays that a gone module left
(`person-append`, `person-anew`), and in `two` a line of B that names X, or a file of A's that goes. Leftovers and missing
files are said, and are wrong only where a reader saw them. What becomes of a person's file with the bytes that the gone
module left is said, not judged: nobody can tell it from the module's. A program whose name begins with `control` has to be
found wrong in some scene in which the first program is not.
"""

import argparse
import concurrent.futures
import os
import pathlib
import shutil
import subprocess
import sys
import threading

HERE = pathlib.Path(__file__).resolve().parent
B = ".lake/build"

LOOK = """import Lean
open Lean Elab Term

/-- What is at a path, as compile-time code sees it: nothing, a listing, or the size and a sum of the bytes. -/
def look (p : System.FilePath) : IO String := do
  if !(← p.pathExists) then return s!"{p}: none"
  if ← p.isDir then
    let names := (← p.readDir).map (·.fileName) |>.qsort (· < ·)
    return s!"{p}: dir {names.toList}"
  let b ← IO.FS.readBinFile p
  let sum := b.foldl (fun acc x => (acc * 31 + x.toNat) % 1000000007) 7
  return s!"{p}: file {b.size} {sum}"

elab "seen!" p:str : term => do
  return toExpr (← look p.getString)
"""


def fast_files(module):
    """The files that a module of `Fast` leaves, by the build directory."""
    return [f"lib/lean/Fast/{module}.olean", f"lib/lean/Fast/{module}.ilean", f"ir/Fast/{module}.c", f"ir/Fast/{module}.c.o.export", f"lib/lean/gp_Fast_{module}.so"]


WATCHED = ["A", "B", "C", "A2", "C2", "X"]
LISTED = ["lib/lean/Fast", "ir/Fast", "lib/lean"]
ROOT_FILES = ["lib/lean/Fast.olean", "lib/lean/Fast.ilean", "ir/Fast.c", "ir/Fast.c.o.export", "lib/lean/gp_Fast.so"]


def sources(modules=("A", "B", "C"), lib="Fast", has_lib=True):
    """The sources of the project: the library `lib` with native code, its root module of that name, which imports these
    modules below it, `Imp`, which imports the root and so loads its native code, and `Use`."""
    files = {}
    targets = ([lib] if has_lib else []) + ["Imp", "Use"]
    lakefile = f'name = "gp"\ndefaultTargets = {targets!r}\n'.replace("'", '"')
    if has_lib:
        lakefile += f'\n[[lean_lib]]\nname = "{lib}"\nprecompileModules = true\n'
        for number, module in enumerate(modules):
            files[f"{lib}/{module}.lean"] = f"def val{module} : Nat := {number + 1}\n"
        files[f"{lib}.lean"] = "".join(f"import {lib}.{module}\n" for module in modules) + "\ndef top : Nat := " + " + ".join(f"val{module}" for module in modules) + "\n"
        files["Imp.lean"] = f"import {lib}\n\n#eval top\n\ndef imp : Nat := top\n"
    else:
        files["Imp.lean"] = "def imp : Nat := 0\n"
    lakefile += '\n[[lean_lib]]\nname = "Imp"\n\n[[lean_lib]]\nname = "Use"\nglobs = ["Use.+"]\n'
    files["lakefile.toml"] = lakefile
    files["Use/Look.lean"] = LOOK
    paths = [path for module in WATCHED for path in fast_files(module)] + ROOT_FILES + LISTED
    files["Use/Read.lean"] = "import Use.Look\nimport Imp\n\ndef seen : List String := [\n" + ",\n".join(f'  seen! "{B}/{path}"' for path in paths) + "\n]\n"
    return files


# What a person does in the build directory, by the path below it. Each gives what has to be there afterwards.
def p_append(tree, path):
    file = tree / B / path
    file.write_bytes(file.read_bytes() + b"a person's bytes")


def p_anew(tree, path):
    file = tree / B / path
    file.unlink()
    file.write_bytes(b"a person's own file, put in its place")


def p_same(tree, path):
    file = tree / B / path
    data = file.read_bytes()
    file.unlink()
    file.write_bytes(data)


def p_link_file(tree, path):
    (tree / "person.txt").write_text("a person's text\n")
    file = tree / B / path
    file.unlink()
    file.symlink_to(tree / "person.txt")


def p_link_dir(tree, path):
    (tree / "person-dir").mkdir(exist_ok=True)
    (tree / "person-dir/note.txt").write_text("a person's note\n")
    file = tree / B / path
    file.unlink()
    file.symlink_to(tree / "person-dir", target_is_directory=True)


def p_dir(tree, path):
    file = tree / B / path
    file.unlink()
    file.mkdir()


def p_dir_file(tree, path):
    file = tree / B / path
    file.unlink()
    file.mkdir()
    (file / "mine.txt").write_text("a person's file in a directory of his own\n")


def p_remove(tree, path):
    """A person takes away what is at this path, a file or a directory."""
    at = tree / B / path
    if at.is_dir() and not at.is_symlink():
        shutil.rmtree(at)
    elif at.exists() or at.is_symlink():
        at.unlink()


PERSON = {"append": p_append, "anew": p_anew, "same": p_same, "link-file": p_link_file, "link-dir": p_link_dir, "dir": p_dir, "dir-file": p_dir_file}
RENAMED = sources(("A2", "B", "C"))
# What a compile of Fast.A leaves beside its outputs, and of the library's root
BESIDE_A = ["ir/Fast/A.setup.json", "lib/lean/Fast/A.qtimes"]
BESIDE_LIB = ["lib/lean/Fast", "ir/Fast", "lib/lean/Fast.qtimes", "ir/Fast.setup.json"]


def person_scene(kind):
    return [("state", sources()), ("run", None), ("person", (kind, ["lib/lean/Fast/A.olean", "ir/Fast/A.c"])), ("state", RENAMED), ("judge", None)]


SCENES = {
    "rename": ("a module is renamed; then a run with nothing changed", [("state", sources()), ("run", None), ("state", RENAMED), ("judge", None), ("judge", None)]),
    "delete": ("a module is deleted", [("state", sources()), ("run", None), ("state", sources(("A", "C"))), ("judge", None)]),
    "back": ("a module is renamed, and then back", [("state", sources()), ("run", None), ("state", sources(("A", "B", "C2"))), ("judge", None), ("state", sources()), ("judge", None)]),
    "lib-rename": ("the library with native code is renamed, with its root and its modules (Fast to Quick)", [("state", sources()), ("run", None), ("state", sources(lib="Quick")), ("judge", None)]),
    "lib-delete": ("the library with native code is deleted, with its modules", [("state", sources()), ("run", None), ("state", sources(has_lib=False)), ("judge", None)]),
    "some": ("a build that asks for one module only, after a module was renamed", [("state", sources()), ("run", None), ("state", RENAMED), ("only", ["Fast.C"]), ("judge-none-went", None)]),
    **{f"person-{kind}": (f"a person's {kind} at the place of an output of a module that is renamed", person_scene(kind)) for kind in PERSON},
    "restore": (
        "a second checkout of the same sources with the same store, from an empty build directory; then a run with nothing changed",
        [("state", sources()), ("run", None), ("fresh", None), ("judge", None), ("judge", None)],
    ),
    "beside-files": (
        "a module is renamed; after the run a person takes away the two files that its compile left beside its outputs",
        [("state", sources()), ("run", None), ("state", RENAMED), ("run", None), ("remove", BESIDE_A), ("judge", None)],
    ),
    "beside-dir": (
        "the library is deleted; after the run a person takes away its old directories and the two files of its root",
        [("state", sources()), ("run", None), ("state", sources(has_lib=False)), ("run", None), ("remove", BESIDE_LIB), ("judge", None)],
    ),
    "upgrade": (
        "a build directory of an older version (`--helper older`, which writes the setup and the times beside the outputs); then a module is renamed and this program runs; then a person takes those files away",
        [("state", sources()), ("run-with", "older"), ("state", RENAMED), ("judge-say", None), ("remove", ["ir/**/*.setup.json", "lib/**/*.qtimes"]), ("judge", None)],
    ),
    "lake-after": (
        "`lake build` in the build directory of this program, and then this program again",
        [("state", sources()), ("run", None), ("lake", None), ("run-say", None)],
    ),
    "lake-before": (
        "this program in the build directory of `lake build`, and then `lake build` again",
        [("state", sources()), ("lake", None), ("run-say", None), ("lake", None)],
    ),
    "two": ("two projects with one store: A has Fast.X, B has not; A, A from an empty build directory, then B with a person's file at X's place, then A, then A from an empty build directory", [("two", "other")]),
    "two-same": ("as `two`, and the person's file at X's place in B has the bytes that A's X left", [("two", "same")]),
}


class Run:
    def __init__(self, done, tree):
        self.exit, self.out, self.err = done.returncode, done.stdout, done.stderr
        self.ends = {}
        for line in done.stdout.splitlines():
            word, _, rest = line.partition(" ")
            if word == "no" and rest.startswith("run"):
                word, rest = "no-run", rest[3:]
            unit = rest.strip().split(": ")[0].split(" (")[0].rstrip(":").strip()
            if word in ("kept", "restored", "ran", "failed", "no-run"):
                self.ends[unit] = word
        self.tree = tree


class Lab:
    def __init__(self, options):
        self.options, self.lock = options, threading.Lock()
        self.env = {"PATH": f"{options.toolchain}/bin:/usr/bin:/bin", "HOME": os.environ.get("HOME", "/tmp"), "TMPDIR": os.environ.get("TMPDIR", "/tmp"), "LAKE_ARTIFACT_CACHE": "false"}
        self.references, self.building = {}, {}

    def leanplug(self, command, tree, store, modules=()):
        argv = [*command.split(), "run", "--store", str(store), "--root", str(tree), "--jobs", str(self.options.jobs), *modules]
        env = dict(self.env)
        while argv and "=" in argv[0] and not argv[0].startswith("/"):
            name, _, value = argv.pop(0).partition("=")
            env[name] = value
        done = subprocess.run(argv, cwd=tree, env=env, capture_output=True, text=True, timeout=1800)
        return Run(done, tree)

    def lake(self, tree):
        """`lake build` of the toolchain in this tree, with no cache of Lake's beside it."""
        env = self.env | {"XDG_CACHE_HOME": str(tree.parent / "lake-cache")}
        return subprocess.run(["lake", "build", "-v"], cwd=tree, env=env, capture_output=True, text=True, timeout=1800)

    def show(self, tree):
        """What `Use.Read` saw, from its own record."""
        show = tree / ".show.lean"
        show.write_text("import Use.Read\n\n#eval seen.forM IO.println\n")
        env = self.env | {"LEAN_PATH": str(tree / B / "lib/lean")}
        done = subprocess.run(["lean", str(show)], cwd=tree, env=env, capture_output=True, text=True, timeout=600)
        show.unlink()
        return done.stdout.splitlines() if done.returncode == 0 else [f"NOT SHOWN: {done.stderr[-300:]}{done.stdout[-300:]}"]

    def reference(self, key, make):
        """A build from nothing of these sources, with the person's things in place, by the first program."""
        with self.lock:
            building = self.building.setdefault(key, threading.Lock())
        with building:
            if key in self.references:
                return self.references[key]
            return self.build_reference(key, make)

    def build_reference(self, key, make):
        dir = self.options.work / "nothing" / key
        shutil.rmtree(dir, ignore_errors=True)
        tree = dir / "tree"
        tree.mkdir(parents=True)
        make(tree)
        run = self.leanplug(self.options.programs[0][1], tree, dir / "store")
        result = (run, files(tree), self.show(tree) if (tree / B / "lib/lean/Use/Read.olean").exists() else ["no Use.Read"])
        self.references[key] = result
        return result


def put(tree, texts):
    """Puts these sources in the tree in place of the ones there."""
    for file in list(tree.rglob("*.lean")) + [tree / "lakefile.toml"]:
        if B not in str(file) and file.exists() and file.relative_to(tree).as_posix() not in texts and not file.name.startswith("."):
            file.unlink()
    for path, text in texts.items():
        file = tree / path
        file.parent.mkdir(parents=True, exist_ok=True)
        if not file.exists() or file.read_text() != text:
            file.write_text(text)


def files(tree):
    """The files of the build directory, by path: bytes, or what a link points to, or that it is a directory."""
    out = {}
    root = tree / B
    if not root.exists():
        return out
    for path in sorted(root.rglob("*")):
        name = path.relative_to(root).as_posix()
        if path.is_symlink():
            out[name] = ("link", os.readlink(path))
        elif path.is_dir():
            out[name] = ("dir", None)
        else:
            out[name] = ("file", path.read_bytes())
    return out


def is_lock(name):
    """Whether this is a file that Lake locks while it writes the outputs of a unit. It has no bytes, and Lake too leaves that of a unit that is gone."""
    return name.startswith("stage/") and name.endswith(".lock")


def compared(ours, right, person):
    """What differs between the build directory and one from nothing: outputs, files that are left, files that are missing."""
    wrong, left, missing = [], [], []
    for name, (kind, data) in right.items():
        if kind != "file" or not name.endswith((".olean", ".ilean", ".c")):
            continue
        mine = ours.get(name)
        if mine is None:
            wrong.append((name, "MISSING"))
        elif mine != (kind, data):
            wrong.append((name, "OTHER BYTES"))
    for name, (kind, _) in ours.items():
        if name not in right and kind != "dir" and not is_lock(name) and not any(name == one or name.startswith(one + "/") for one in person):
            left.append(name)
    for name, (kind, _) in right.items():
        if name not in ours and kind != "dir" and not any(name == one or name.startswith(one + "/") for one in person):
            missing.append(name)
    return wrong, left, missing


def judge(lab, label, run, sources_now, person_things, make_reference):
    """The findings of one judged run."""
    tree = run.tree
    found = []
    key = label
    ref_run, right, ref_seen = lab.reference(key, make_reference)
    if ref_run.exit != run.exit:
        found.append(f"WRONG exit {run.exit}, from nothing {ref_run.exit}: {run.err[-400:]}")
    ours = files(tree)
    wrong, left, missing = compared(ours, right, person_things.keys())
    def module_of(name):
        for prefix in ("lib/lean/", "ir/"):
            if name.startswith(prefix):
                return name[len(prefix):].rsplit(".", 1)[0].replace("/", ".")
        return name
    for name, how in wrong:
        unit = module_of(name)
        end = run.ends.get(unit, "?")
        found.append(f"{'KEPT WRONGLY' if end in ('kept', 'restored') else 'WRONG'} {name}: {how}; the run: {end} {unit}")
    seen = lab.show(tree) if (tree / B / "lib/lean/Use/Read.olean").exists() else ["no Use.Read"]
    if seen != ref_seen:
        differs = [f"{a}  <>  {b}" for a, b in zip(seen, ref_seen, strict=False) if a != b] or [f"{seen[-2:]} <> {ref_seen[-2:]}"]
        found.append(f"{'KEPT WRONGLY' if run.ends.get('Use.Read') in ('kept', 'restored') else 'WRONG'} Use.Read ({run.ends.get('Use.Read', '?')}) saw: " + " | ".join(differs[:4]))
    now_things = person_state(tree, person_things)
    for path, (kind, data) in person_things.items():
        now = now_things.get(path)
        if now != (kind, data):
            found.append(f"PERSON'S {kind.upper()} {'GONE' if now is None else 'CHANGED'}: {path}")
        if kind == "link":
            target = pathlib.Path(data)
            if not target.exists():
                found.append(f"THE PERSON'S LINK TARGET GONE: {data}")
            elif target.is_dir() and not (target / "note.txt").exists():
                found.append(f"THE PERSON'S FILE IN THE LINKED DIRECTORY GONE: {data}/note.txt")
    lines = [line for line in run.err.splitlines() if "stays" in line or "left" in line]
    # Directories with nothing in them that a build from nothing does not have: `compared` leaves directories out
    empty = sorted(
        name
        for name, (kind, _) in ours.items()
        if kind == "dir" and name not in right and not any(other.startswith(name + "/") for other in ours) and not any(name == one or name.startswith(one + "/") for one in person_things)
    )
    return found, left, missing, lines, empty


def runs_each_time(found, left, missing, lines, empty):
    """Whether all that differs from a build from nothing is an empty directory that stays, which a line names, with
    outputs of units that ran, and a line says that the unit that looked there runs each time. Then nothing is kept
    wrongly, and the run says what stays and what it costs."""
    if not found or not empty or left or missing:
        return False
    ran = all(one.startswith("WRONG ") and not one.startswith("WRONG exit") and ("; the run: ran " in one or " (ran) saw: " in one) for one in found)
    named = all(any(f"{B}/{dir}, which" in line and "it is empty" in line for line in lines) for dir in empty)
    return ran and named and any("runs each time until somebody deletes" in line for line in lines)


def person_state(tree, paths):
    """What is at these paths of the build directory now, to be held against what is there afterwards."""
    out = {}
    for path in paths:
        at = tree / B / path
        if at.is_symlink():
            out[path] = ("link", os.readlink(at))
        elif at.is_dir():
            out[path] = ("dir", [(one.name, one.read_bytes()) for one in at.iterdir() if one.is_file()])
        elif at.exists():
            out[path] = ("file", at.read_bytes())
    return out


def scene(lab, name, program, command):
    """Plays one scene with one program. Gives lines of findings, and whether something is wrong."""
    steps = SCENES[name][1]
    dir = lab.options.work / "scenes" / name / program
    shutil.rmtree(dir, ignore_errors=True)
    tree, store = dir / "tree", dir / "store"
    tree.mkdir(parents=True)
    report, bad = [], False
    if steps[0][0] == "two":
        return two(lab, name, program, command, steps[0][1])
    now, person, made, judged, named = None, {}, [], 0, False
    for kind, arg in steps:
        if kind == "state":
            now = arg
            put(tree, now)
        elif kind == "run":
            run = lab.leanplug(command, tree, store)
            if run.exit:
                return [f"UNKNOWN: a run before the scene failed: {why(run)}"], None
        elif kind == "fresh":
            # Another checkout of the same sources, with the same store
            tree = dir / "tree2"
            tree.mkdir(parents=True)
            put(tree, now)
        elif kind == "run-with":
            helper = dict(lab.options.helper or []).get(arg)
            if helper is None:
                return [f"UNKNOWN: no --helper {arg}"], None
            run = lab.leanplug(helper, tree, store)
            report.append(f"  a run of {arg}: exit {run.exit}; {len(run.ends)} units; beside the outputs: {len(beside(tree))} files")
            if run.exit:
                return [*report, f"UNKNOWN: {why(run)}"], None
        elif kind == "remove":
            there = [path for path in arg if (tree / B / path).exists() or (tree / B / path).is_symlink()]
            there += [one for pattern in arg if "*" in pattern for one in beside(tree, pattern)]
            report.append(f"  a person takes away {there}")
            if not there:
                # This program left none of them: the judge below still holds the tree against one from nothing
                report.append("  none of them is there")
            for path in arg:
                if "*" in path:
                    for one in beside(tree, path):
                        p_remove(tree, one)
                else:
                    p_remove(tree, path)
        elif kind == "lake":
            done = lab.lake(tree)
            built = [line for line in done.stdout.splitlines() if " Built " in line or " Replayed " in line]
            said = [line for line in (done.stdout + done.stderr).splitlines() if "setup" in line.lower() or "error" in line.lower() or "warning" in line.lower()]
            report.append(f"  lake build: exit {done.returncode}; {sum(' Built ' in line for line in built)} built, {sum(' Replayed ' in line for line in built)} replayed")
            report.extend(f"    lake: {line[:300]}" for line in said[:8])
            report.append(f"  beside the outputs now: {len(beside(tree))} files")
            if done.returncode:
                bad = True
                report.append(f"  WRONG: lake build fails after this program: {done.stderr[-600:]}")
        elif kind == "run-say":
            run = lab.leanplug(command, tree, store)
            ends = " ".join(f"{word}:{unit}" for unit, word in sorted(run.ends.items()))
            report.append(f"  then this program: exit {run.exit}; {ends}")
            report.extend(f"    {line[:300]}" for line in run.err.splitlines()[:6])
            report.append(f"  beside the outputs now: {len(beside(tree))} files")
            if run.exit:
                bad = True
                report.append(f"  WRONG: this program fails after lake build: {why(run)}")
        elif kind == "person":
            what, paths = arg
            for path in paths:
                PERSON[what](tree, path)
            made.append((what, paths))
            person = person_state(tree, paths)
        elif kind == "only":
            before = files(tree)
            run = lab.leanplug(command, tree, store, arg)
        elif kind == "judge-none-went":
            after = files(tree)
            went = sorted(name for name in before if name not in after and not name.startswith(("lib/lean/Fast/A.", "ir/Fast/A.", "lib/lean/gp_Fast_A.")))
            changed = sorted(name for name in before if name in after and before[name] != after[name] and not name.startswith(("lib/lean/Fast/A.", "ir/Fast/A.", "lib/lean/gp_Fast_A.")) and not name.endswith((".setup.json", ".trace", ".log", ".hash")))
            report.append(f"  asked for {arg} only: exit {run.exit}; ends {run.ends}; {len(went)} files of other units went, {len(changed)} changed")
            if went:
                bad = True
                report.append(f"  WRONG: files of units that are there went: {went[:8]}")
            left_a = sorted(name for name in after if name.startswith(("lib/lean/Fast/A.", "ir/Fast/A.", "lib/lean/gp_Fast_A.")))
            report.append(f"  the renamed module's files after it: {left_a}")
        elif kind in ("judge", "judge-say"):
            run = lab.leanplug(command, tree, store)
            label = f"{name}-{judged}"
            judged += 1
            sources_now = dict(now)
            if name == "person-same":
                went = [path for path in person if path not in person_state(tree, person)]
                report.append(f"  SAID: the person's files with the bytes that the gone module left: went {went}, stayed {[path for path in person if path not in went]}")
                person = {path: what for path, what in person.items() if path not in went}
                label += f"-went{len(went)}"

            def make_reference(ref, sources_now=sources_now, person=dict(person), tree=tree):  # noqa: B006
                # The person's things as they are in this tree, put there before a build from nothing.
                put(ref, sources_now)
                for path, (what, data) in person.items():
                    at = ref / B / path
                    at.parent.mkdir(parents=True, exist_ok=True)
                    if what == "file":
                        at.write_bytes(data)
                    elif what == "link":
                        target = pathlib.Path(data)
                        if target.is_relative_to(tree):
                            new_target = ref / target.relative_to(tree)
                            if (tree / target.relative_to(tree)).is_dir():
                                shutil.copytree(tree / target.relative_to(tree), new_target, dirs_exist_ok=True)
                            else:
                                new_target.write_bytes((tree / target.relative_to(tree)).read_bytes())
                            at.symlink_to(new_target)
                        else:
                            at.symlink_to(target)
                    else:
                        at.mkdir(parents=True, exist_ok=True)
                        for inner, bytes_ in data:
                            (at / inner).write_bytes(bytes_)

            found, left, missing, lines, empty = judge(lab, label, run, now, person, make_reference)
            ends = " ".join(f"{word}:{unit}" for unit, word in sorted(run.ends.items()))
            report.append(f"  judged run {judged}: exit {run.exit}; {ends}")
            if name == "restore":
                report.extend(f"    {line[:300]}" for line in [line for line in run.out.splitlines() if line.startswith("ran ")][:4])
            report.extend(f"  {one}" for one in found)
            if left:
                report.append(f"  left, which a build from nothing has not: {left}")
            if missing:
                report.append(f"  missing, which a build from nothing has: {missing}")
            if lines:
                report.extend(f"  line: {line[:300]}" for line in lines[:8])
            if name.startswith("person-") and name.split("-", 1)[1] in ("append", "anew"):
                for path in person:
                    if not any(path.split("/")[-1] in line for line in lines):
                        found.append(f"NO LINE names the person's {path}")
                        report.append(f"  NO LINE names the person's {path}")
            if kind == "judge" and runs_each_time(found, left, missing, lines, empty):
                report.append(f"  RUNS EACH TIME, NAMED: only the empty {empty} differ from nothing; a line names each, the units that looked there ran, and nothing is kept wrongly")
                named = True
            elif kind == "judge":
                bad |= bool(found)
            else:
                report.append("  SAID, not judged: the run above is in a build directory of an older version")
    return report, ("named" if named and not bad else bad)


def two(lab, name, program, command, how):
    """Two projects with one store."""
    dir = lab.options.work / "scenes" / name / program
    store, a, b = dir / "store", dir / "a", dir / "b"
    report, bad = [], False
    with_x = sources(("A", "B", "C", "X"))
    without = sources(("A", "B", "C"))
    for tree, texts in ((a, with_x), (b, without)):
        tree.mkdir(parents=True)
        put(tree, texts)
    first = lab.leanplug(command, a, store)
    if first.exit:
        return [f"UNKNOWN: A from nothing failed: {why(first)}"], None
    x_olean = (a / B / "lib/lean/Fast/X.olean").read_bytes()
    # What comes back to A from the store with no B in between: the run at the end is held against this
    seen_first, files_first = lab.show(a), files(a)
    shutil.rmtree(a / B)
    base = lab.leanplug(command, a, store)
    ends = " ".join(f"{word}:{unit}" for unit, word in sorted(base.ends.items()))
    report.append(f"  A from an empty build directory, before B: exit {base.exit}; {ends}")
    if base.exit:
        return [*report, f"UNKNOWN: {why(base)}"], None
    ran_base = {unit for unit, word in base.ends.items() if word not in ("restored", "kept")}
    seen_base, files_base = lab.show(a), files(a)
    gone_back = sorted(name for name in files_first if name not in files_base and files_first[name][0] != "dir")
    report.append(f"    files that the build from nothing had and this one has not: {gone_back}")
    for one, other in zip(seen_first, seen_base, strict=False):
        if one != other:
            report.append(f"    Use.Read saw from nothing: {one[:300]}")
            report.append(f"    Use.Read saw now:          {other[:300]}")
    target = b / B / "lib/lean/Fast/X.olean"
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_bytes(x_olean if how == "same" else b"B's person's own file at the place of X")
    mine = target.read_bytes()
    second = lab.leanplug(command, b, store)
    ends = " ".join(f"{word}:{unit}" for unit, word in sorted(second.ends.items()))
    report.append(f"  B: exit {second.exit}; {ends}")
    lines = [line for line in second.err.splitlines() if "X" in line]
    report.extend(f"  B line: {line[:300]}" for line in lines[:6])
    still = target.read_bytes() if target.exists() else None
    if still != mine:
        report.append(f"  {'WRONG' if how != 'same' else 'SAID'}: B's person's file at X's place {'went' if still is None else 'changed'}")
        bad |= how != "same"
    if lines and how != "same":
        report.append("  WRONG: B names a file that only its person put at X's place")
        bad = True
    before = files(a)
    third = lab.leanplug(command, a, store)
    ends = " ".join(f"{word}:{unit}" for unit, word in sorted(third.ends.items()))
    report.append(f"  A again: exit {third.exit}; {ends}")
    not_kept = sorted(unit for unit, word in third.ends.items() if word != "kept")
    went = sorted(one for one in before if one not in files(a))
    if not_kept or went or third.exit:
        report.append(f"  WRONG: A again does not keep all: {not_kept}; files that went: {went[:8]}")
        bad = True
    shutil.rmtree(a / B)
    fourth = lab.leanplug(command, a, store)
    ends = " ".join(f"{word}:{unit}" for unit, word in sorted(fourth.ends.items()))
    report.append(f"  A from an empty build directory: exit {fourth.exit}; {ends}")
    ran = sorted(unit for unit, word in fourth.ends.items() if word not in ("restored", "kept") and unit not in ran_base)
    if ran or fourth.exit:
        report.append(f"  WRONG: A's results do not all come back from the store, as they did before B: {ran}")
        bad = True
    if (a / B / "lib/lean/Fast/X.olean").exists() and (a / B / "lib/lean/Fast/X.olean").read_bytes() != x_olean:
        report.append("  WRONG: A's X.olean has other bytes than A from nothing")
        bad = True
    return report, bad


def beside(tree, pattern=None):
    """The files of the build directory that a compile leaves beside its outputs and that no record names, or those of a
    pattern below it."""
    root = tree / B
    if pattern is not None:
        return sorted(path.relative_to(root).as_posix() for path in root.glob(pattern))
    return sorted(path.relative_to(root).as_posix() for path in [*(root / "ir").rglob("*.setup.json"), *(root / "lib").rglob("*.qtimes")])


def why(run):
    """What a run that failed said: its lines of units that did not end well, and the end of what it wrote to stderr."""
    lines = [line for line in run.out.splitlines() if not line.startswith(("kept", "restored", "ran "))]
    return f"exit {run.exit}; " + " | ".join(lines[:6])[:1500] + " || " + run.err[-1500:]


def named(text):
    name, _, command = text.partition("=")
    return name, command


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", type=pathlib.Path, required=True)
    parser.add_argument("--toolchain", type=pathlib.Path, required=True)
    parser.add_argument("--program", type=named, action="append", required=True, metavar="NAME=COMMAND")
    parser.add_argument("--helper", type=named, action="append", metavar="NAME=COMMAND", help="a program that a scene runs by name (`upgrade`: `older`)")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=8)
    parser.add_argument("scenes", nargs="*", default=list(SCENES))
    options = parser.parse_args()
    if unknown := [one for one in options.scenes if one not in SCENES]:
        parser.error(f"no such scene: {unknown}; the scenes: {list(SCENES)}")
    options.work, options.toolchain, options.programs = options.work.resolve(), options.toolchain.resolve(), options.program
    shutil.rmtree(options.work, ignore_errors=True)
    options.work.mkdir(parents=True)
    lab = Lab(options)
    jobs = [(name, program, command) for name in options.scenes for program, command in options.programs]
    results = {}
    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        futures = {pool.submit(scene, lab, *job): job for job in jobs}
        for future in concurrent.futures.as_completed(futures):
            name, program, _ = futures[future]
            try:
                report, bad = future.result()
            except Exception as error:  # noqa: BLE001
                report, bad = [f"UNKNOWN: {error!r}"], None
            results[(name, program)] = bad
            word = {None: "UNKNOWN", True: "RED", False: "green", "named": "RUNS EACH TIME, NAMED"}[bad]
            print(f"== {name} {program}: {word} ({SCENES[name][0]})", flush=True)
            print("\n".join(report), flush=True)
    failed = 0
    first = options.programs[0][0]
    for program, _ in options.programs:
        reds = sorted(name for (name, one), bad in results.items() if one == program and bad is True)
        unknown = sorted(name for (name, one), bad in results.items() if one == program and bad is None)
        each_time = sorted(name for (name, one), bad in results.items() if one == program and bad == "named")
        print(f"{program}: {len(reds)} of {len(options.scenes)} scenes red: {reds}; unknown: {unknown}; runs each time, named: {each_time}")
        if program.startswith("control"):
            # A scene in which the first program is red too can't show that this one is found wrong for its fault
            only = [name for name in reds if results.get((name, first)) is False]
            print(f"{program}: red where {first} is green: {only}")
            failed |= not only
        else:
            failed |= bool(reds or unknown)
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
