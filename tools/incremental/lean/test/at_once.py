#!/usr/bin/env python3
"""Two builds at once: in one checkout, in two checkouts with one store, with one of them killed, with two versions of one
module, with a dependency by path that another build writes, with native code of two versions in one place, with a build on the
build service beside one without it, with a file that a library needs and that changes, and two that bring the files of the
build service; a note of the build service beside the files of another version, put there by hand, and notes that one build
takes away or puts in place while the other puts back a result; and 20 checkouts.
Each build is held against `lake build` from nothing of the sources that it had.

    at_once.py --work DIR --toolchain DIR --program COMMAND [--holds COMMAND] [--with NAME=VALUE]... [--blobs DIR] [--jobs N]
        [--lanes N] [CASE...]

COMMAND is `leanplug`, with variables before it where it needs some. `lakeside` is beside it, where LAKESIDE says, or where
`build.sh` puts it, and so is `farside`. `--holds` is a `leanplug` built with debug assertions, which stops at a place that
LEANPLUG_HOLDS names (`src/hold.rs`): the cases that need such a stop run with it, and say UNKNOWN where it never stops.
`--with` gives each build of the plug-in another variable: with those of `LAKE_REMOTE_EXEC...` the modules compile on a build
service, and where LAKE_REMOTE_EXEC_LAZY is 1 each build that is held against a build from nothing is one with `--files`.
`--blobs` is the directory in which the build service keeps its files, each by its SHA-256. The cases:

    same-checkout        a second build in the same checkout while the first compiles Plot.Slow
    two-checkouts        two checkouts with one store and the same sources build at once; a third one takes all from the store
    killed-compiling     the same, and one of the two is killed while its `lean` compiles Plot.Slow
    killed-placing       the same, killed once the first file of Plot.Slow is in its place and the others are not (a stop)
    killed-ran           the same, killed once Plot.Slow's files are in place and before the engine took its end (a stop)
    two-versions         two checkouts with one store compile Plot.Say against two versions of Plot.A: its `.olean` is the
                         same in both, and its message is not. The first is stopped after the compile, before the engine
                         took its end, while the second builds to its end. Then each takes the other's sources
    two-versions-killed  the same, and the first is killed where it was stopped. Where the build service keeps the files,
                         the first is known to have ended the compile by the note of them in their place (`.there`)
    two-versions-modules, two-versions-modules-killed  the same two with `module` files
    shared-dependency    a package `dep` inside the project, which another build (with `dep` as its root) compiles anew
                         while the project's build compiles Plot.Slow: Dep.B gets another value. Then the project builds
                         again, and once more
    shared-dependency-back  the same, and the source of Dep.B is as before when the project builds again
    shared-dependency-modules  the same with `module` files in `dep`: Dep.K makes a value of Dep.L an instance, which changes
                         no code, and the modules that the project decides after it find another instance
    shared-dependency-many  the same with 12 more modules that are decided at once after Plot.Slow: each has to get the same
                         decision in the race
    native-shared        `dep` has native code (`precompileModules`), and its object file says its version. The project's
                         build is stopped right after the object file of version 2 came to its place (`test/reads/halt.c`),
                         while the build of `dep` makes those of version 3 there; then the sources of `dep` are those of
                         version 2 again, and the project's build goes on. Then each builds again, and the project once
                         with each version, and the object file and the library have to hold its version alone
    native-shared-library  the same, stopped right after the library came to its place
    service-and-here     on a build service (else UNKNOWN), and `dep` in the project builds here, without it, with the same
                         store: the project's build of version 2 took the library of `dep` away and is stopped right before
                         its note comes to its place, while `dep` builds version 3 here, which puts its library there and
                         takes the note away. Then the sources of `dep` are those of version 2 again, and the project's build
                         puts its note there. Then each builds again, and `dep` once with version 3, after which the project
                         puts back its result of version 2. Before a build with `--files` no file of another version may lie
                         beside a note
    service-and-here-module  the same with the `.olean` of Dep.T and its note (only with LAKE_REMOTE_EXEC_LAZY=1; else UNKNOWN)
    stale-note           on a build service (else UNKNOWN): the note of Plot.A of version 2, whose `.olean` stayed there,
                         is put beside the files here of version 3, which have none. Then Plot.Say changes, and its compile
                         on the service has to see version 3, and so does a third checkout with the store
    stale-note-cleared   the same, where a build of version 2 puts its result back and is killed right before the first file of
                         Plot.A gets its name (`test/reads/halt.c`). After the next build no file of version 2 may lie there
    stale-note-half      the same, where that build is killed right after the first file of Plot.A got its name
    note-taken           on a build service (else UNKNOWN): the build of `dep` keeps Dep.B of version 3, whose files are here,
                         and is stopped before it tells that; the project's build of version 2 puts Dep.B back with its note
                         and is stopped at the same place. Then the first goes on until it looked at the notes, and the second
                         compiles a module that imports Dep.B on the service (stops of the debug build)
    note-late            on a build service (else UNKNOWN): the build of `dep` compiles Dep.B of version 2 and is stopped right
                         before its note comes to its place; the project's build puts version 3 back and compiles Plot.Edited,
                         which imports it, after that note came (stops of the debug build)
    back-kept            on a build service that keeps files there (else UNKNOWN): Plot.A comes back from the store with its
                         note, and Plot.Say, which imports it, compiles in the same build; the next build compiles nothing
    handed-state         two checkouts with one store, whose library needs the file `notes.txt` (`[[input_file]]`) and the
                         directory `dir` (`[[input_dir]]`), which Plot.Look reads while it compiles: in one the file changes
                         after that read, and the other has other bytes in it and builds at once
    handed-state-before  the same, and the file changes while Plot.Wait, which Plot.Look imports, compiles
    handed-state-member  the same, and `dir/new.txt` comes while Plot.Wait compiles; the other has it with other bytes
    bring-at-once        two checkouts with one store whose files the build service keeps bring them with `--files` at the
                         same time (only with LAKE_REMOTE_EXEC_LAZY=1; else UNKNOWN)
    many-checkouts       20 checkouts with one store, each with another value of Plot.A, build at once; then a new
                         checkout of each value
    late-files           on a build service (else UNKNOWN): `dep` has native code; the project's build of version 2 leaves its
                         files on the service, and a build with `--files` is stopped right before it asks for them, while
                         `dep`, with another store, makes version 3 on the service. Then the download goes on. No file of
                         version 2 may lie beside a note of version 3, then and after the next build of `dep` (a stop)
    native-killed        on a build service (else UNKNOWN): the project's build of version 2 leaves a note at the place of
                         the library of Dep.T; `dep` builds version 3 here, with another store, and is killed right after
                         its library came to its place (`test/reads/halt.c`). Then the project builds version 2 again: no
                         library of another version may lie beside its note
    taken-note           on a build service (else UNKNOWN): the note of Plot.A of version 2 lies there, and a build with
                         `--taken` takes the files of version 3 from a checkout that built them here. After it no note may
                         lie beside them
    side-by-side         two builds of two versions of `dep` side by side, 20 times: while the project's build compiles
                         Plot.Slow, the build of `dep` puts the other version back (with the sources of that version), and
                         then the sources are those of the project again. Both have to end well each time, and after the
                         project's next build it has to hold what a build from nothing of its sources leaves
    side-by-side-here    the same on a build service (else UNKNOWN), where the project builds here and `dep` on the service
                         with LAKE_REMOTE_EXEC_LAZY=1
    side-by-side-there   the same, where the project builds on the service with LAKE_REMOTE_EXEC_LAZY=1 and `dep` here
    note-adopted         on a build service (else UNKNOWN): `dep` with another store compiles Dep.B of version 2 and is stopped
                         right before its note comes to its place; the project's build puts version 3 back and is stopped
                         right after that; the build of `dep` puts its note there and is killed right after it. Then the
                         project's build goes on, and Plot.Edited, which imports Dep.B, has to hold version 3 (stops of the
                         debug build, `test/reads/halt.c`)
    olean-adopted        the same with the `.olean` of Dep.B, which `dep` writes here (also without a build service)
    note-gone            on a build service (else UNKNOWN): the note of Plot.A of version 2 lies beside its files of version 3
                         when a build takes the digests of Plot.A; then the note goes, as another build takes it away, before
                         the build looks at it. Plot.Say has to say version 3 (stops of the debug build)
    import-gone          on a build service (else UNKNOWN): the project builds here and `dep` on the service with
                         LAKE_REMOTE_EXEC_LAZY=1. Both compile the new Dep.B; the project's `lean` of a module that imports it
                         is stopped right before it starts, and then `dep` puts its result there, which takes the `.olean`
                         away here (stops of the debug build). Both builds have to end well, and the project has to hold
                         what a build from nothing leaves
    upload-changed       on a build service with `--blobs` (else UNKNOWN): the service lost the `.olean` of Plot.A, so a
                         compile sends the file here by its path; after its digest was taken the file gets other bytes of
                         the same size. The service may keep no other bytes under that digest, and the build has to end well
                         or name what failed (a stop of the debug build)

In each case every build has to end well, or say why, and each checkout has to hold, after its last build, every file and
message that `lake build` from nothing of its sources leaves; where nothing changed after that, a build compiles nothing. A
checkout that nobody built again after a case's race is held against a build from nothing of the sources that it had then.
The files of a checkout are compared once more with a byte put into one of them: that has to be found, else the case can not
see anything and is UNKNOWN. In a case of two versions the messages of a module that the other version gives are put in place
of the checkout's too, and have to be found. A case that could not make its situation, such as a kill that came after the
compile had ended, is UNKNOWN too. Ends with 1 where something failed, 2 where something could not be told, and 0 where all is
well.
"""

import argparse
import concurrent.futures
import fcntl
import hashlib
import os
import pathlib
import re
import secrets
import shutil
import signal
import subprocess
import sys
import threading
import time

from run_edits import built, settings, within

HERE = pathlib.Path(__file__).resolve().parent.parent
LIMIT = 600
# How long Plot.Slow compiles: the time in which the other build, the kill or the stop comes
SLEEP = 8000
# In each module that has to compile for long: a build service gives at once what it made of the same inputs before
RUN = f"-- run {secrets.token_hex(6)}\n"
LAKEFILE = 'name = "plot"\ndefaultTargets = ["Plot"]\n\n[[lean_lib]]\nname = "Plot"\n'
WITH_DEP = 'name = "plot"\ndefaultTargets = ["Plot"]\n\n[[require]]\nname = "dep"\npath = "dep"\n\n[[lean_lib]]\nname = "Plot"\n'
# Only Dep.B, so that the build of `dep` makes no module that the project's does not make
DEP = 'name = "dep"\ndefaultTargets = ["Dep"]\n\n[[lean_lib]]\nname = "Dep"\nroots = ["Dep.B"]\n'
DEP_MODULES = 'name = "dep"\ndefaultTargets = ["Dep"]\n\n[[lean_lib]]\nname = "Dep"\nroots = ["Dep.L", "Dep.K"]\n'
DEP_NATIVE = 'name = "dep"\ndefaultTargets = ["Dep"]\n\n[[lean_lib]]\nname = "Dep"\nroots = ["Dep.T", "Dep.U"]\nprecompileModules = true\n'
NEEDS = (
    'name = "plot"\ndefaultTargets = ["Plot"]\n\n[[lean_lib]]\nname = "Plot"\nneeds = ["notes", "dir"]\n\n'
    '[[input_file]]\nname = "notes"\npath = "notes.txt"\n\n[[input_dir]]\nname = "dir"\npath = "dir"\n'
)
# The same without the directory, which the build service does not take
NEEDS_FILE = 'name = "plot"\ndefaultTargets = ["Plot"]\n\n[[lean_lib]]\nname = "Plot"\nneeds = ["notes"]\n\n[[input_file]]\nname = "notes"\npath = "notes.txt"\n'
# Says what the needed file and a file of the needed directory hold, as the compile reads them (each is one word, with no end of line)
LOOK = """import Plot.Wait
import Lean.Elab.Command

run_cmd do
  let notes ← IO.FS.readFile "notes.txt"
  let new : System.FilePath := "dir/new.txt"
  let mut more := "none"
  if (← new.pathExists) then
    more ← IO.FS.readFile new
  Lean.logInfo s!"{notes} {more}"
"""
# The same for a library that needs the file alone: it does not look into `dir`, which is no input then
LOOK_FILE = """import Plot.Wait
import Lean.Elab.Command

run_cmd do
  let notes ← IO.FS.readFile "notes.txt"
  Lean.logInfo s!"{notes} none"
"""
# The native files of Dep.T in the directory of `dep`: its object file, and its library, which the compile of Dep.U loads
NATIVE = {"object": ".lake/build/ir/Dep/T.c.o.export", "library": ".lake/build/lib/lean/dep_Dep_T.so"}
# a line of the engine about a module: what became of it and its name
UNIT = re.compile(r"^(kept|restored|ran|failed|no run)\s+(\S+?)(?::\s| \(|:?$)", re.MULTILINE)


def plot(a=1, say="", slow=""):
    """The sources of the project: Plot.Say has a message that gives the value of Plot.a, and its `.olean` does not hold it."""
    return {
        "lakefile.toml": LAKEFILE,
        "Plot.lean": "import Plot.Top\n",
        "Plot/A.lean": f"def Plot.a : Nat := {a}\n",
        "Plot/Say.lean": "import Plot.A\n\n#eval Plot.a\n\ndef Plot.say : Nat := 7\n" + say,
        "Plot/Slow.lean": f"import Plot.A\nimport Lean.Elab.Command\n\nrun_cmd IO.sleep {SLEEP}\n\ndef Plot.slow : Nat := Plot.a + 1\n" + RUN + slow,
        "Plot/Top.lean": "import Plot.Slow\nimport Plot.Say\n\n#eval Plot.slow + Plot.say\n\ndef Plot.top : Nat := Plot.slow + Plot.say\n",
    }


def with_dep(b=1, slow="", edited=""):
    """A project that requires the package `dep` in its directory. Plot.Late and Plot.Edited are decided after Plot.Slow, and
    say the value of Dep.b; the source of Plot.Edited changes with each race, and that of Plot.Late does not. Plot.Slow imports
    Dep.B, so that Dep.B is decided before Plot.Slow compiles."""
    return {
        "lakefile.toml": WITH_DEP,
        "Plot.lean": "import Plot.Late\nimport Plot.Edited\n",
        "Plot/Slow.lean": f"import Dep.B\nimport Lean.Elab.Command\n\nrun_cmd IO.sleep {SLEEP}\n\ndef Plot.slow : Nat := 1\n" + RUN + slow,
        "Plot/Late.lean": "import Plot.Slow\nimport Dep.B\n\n#eval Dep.b\n\ndef Plot.late : Nat := Dep.b + Plot.slow\n",
        "Plot/Edited.lean": "import Plot.Slow\nimport Dep.B\n\n#eval Dep.b + 1\n\ndef Plot.edited : Nat := Dep.b\n" + edited,
        "dep/lakefile.toml": DEP,
        "dep/Dep/B.lean": f"def Dep.b : Nat := {b}\n",
    }


def module_file(imports, body, runs=False):
    """A `module` file as Lake's tests write one: each import public, each declaration public and exposed, and a `meta import` of
    each import where the file runs code while it compiles."""
    head = "".join(f"public import {name}\n" for name in imports) + "".join(f"meta import {name}\n" for name in imports if runs)
    return f"module\n\n{head}\n@[expose] public section\n\n{body}"


def plot_modules(a=1, say="", slow=""):
    """`plot` with `module` files."""
    return {
        "lakefile.toml": LAKEFILE,
        "Plot.lean": module_file(["Plot.Top"], ""),
        "Plot/A.lean": module_file([], f"def Plot.a : Nat := {a}\n"),
        "Plot/Say.lean": module_file(["Plot.A"], "#eval Plot.a\n\ndef Plot.say : Nat := 7\n" + say, runs=True),
        "Plot/Slow.lean": module_file(["Plot.A", "Lean.Elab.Command"], f"run_cmd IO.sleep {SLEEP}\n\ndef Plot.slow : Nat := Plot.a + 1\n" + RUN + slow, runs=True),
        "Plot/Top.lean": module_file(["Plot.Slow", "Plot.Say"], "#eval Plot.slow + Plot.say\n\ndef Plot.top : Nat := Plot.slow + Plot.say\n", runs=True),
    }


def with_dep_modules(b=1, slow="", edited="", many=0):
    """`with_dep` with `module` files in `dep`. Dep.L has the class Dep.C with an instance of low priority, whose value is 1, and
    Dep.l, whose value is 2. Dep.K imports it, and where b is 2 makes Dep.l an instance too: an entry of a table of another
    module's name, and no code. Plot.Late and Plot.Edited say the value of the instance that they find, and so do `many` modules
    Plot.I<n> more, which are decided at once after Plot.Slow."""
    say = "#eval (inferInstance : Dep.C).c\n"
    more = {f"Plot/I{n}.lean": f"import Plot.Slow\nimport Dep.K\n\n#eval (inferInstance : Dep.C).c + {n}\n\ndef Plot.i{n} : Nat := {n}\n" for n in range(1, many + 1)}
    return {
        "lakefile.toml": WITH_DEP,
        "Plot.lean": "import Plot.Late\nimport Plot.Edited\n" + "".join(f"import Plot.I{n}\n" for n in range(1, many + 1)),
        "Plot/Slow.lean": f"import Dep.K\nimport Lean.Elab.Command\n\nrun_cmd IO.sleep {SLEEP}\n\ndef Plot.slow : Nat := 1\n" + RUN + slow,
        "Plot/Late.lean": "import Plot.Slow\nimport Dep.K\n\n" + say + "\ndef Plot.late : Nat := Plot.slow\n",
        "Plot/Edited.lean": "import Plot.Slow\nimport Dep.K\n\n" + say + "\ndef Plot.edited : Nat := Plot.slow\n" + edited,
        "dep/lakefile.toml": DEP_MODULES,
        "dep/Dep/L.lean": module_file([], "class Dep.C where\n  c : Nat\n\ninstance (priority := low) Dep.low : Dep.C := ⟨1⟩\n\ndef Dep.l : Dep.C := ⟨2⟩\n"),
        "dep/Dep/K.lean": module_file(["Dep.L"], "def Dep.k : Nat := 0\n" + ("\nattribute [instance] Dep.l\n" if b == 2 else "")),
    } | more


def with_native(b=1):
    """A project that requires `dep` in its directory, whose library is compiled to native code (`precompileModules`). The value
    of Dep.T says its version, and so do its C file, its object file and its library. The compile of Dep.U loads that library
    and runs Dep.T (its value then comes from the `.olean`, not from the library), and Plot.Use runs Dep.U."""
    return {
        "lakefile.toml": WITH_DEP,
        "Plot.lean": "import Plot.Use\n",
        "Plot/Use.lean": "import Dep.U\n\n#eval Dep.u\n\ndef Plot.use : String := Dep.u\n",
        "dep/lakefile.toml": DEP_NATIVE,
        "dep/Dep/T.lean": f'def Dep.tag : String := "native-version-{b}"\n',
        "dep/Dep/U.lean": "import Dep.T\n\n#eval Dep.tag\n\ndef Dep.u : String := Dep.tag\n",
    }


def with_notes(notes="one", new=None, slow="", dirs=True):
    """A project whose library needs the file `notes.txt` and the directory `dir` (without `dirs` only the file). Plot.Wait waits
    while it compiles; then Plot.Look, which imports it, reads `notes.txt` and `dir/new.txt`, says what it found, and waits."""
    return {
        "lakefile.toml": NEEDS if dirs else NEEDS_FILE,
        "notes.txt": notes,
        "dir/one.txt": "one\n",
        "Plot.lean": "import Plot.Look\n",
        "Plot/Wait.lean": f"import Lean.Elab.Command\n\nrun_cmd IO.sleep {SLEEP}\n" + RUN + slow,
        "Plot/Look.lean": (LOOK if dirs else LOOK_FILE) + f"\nrun_cmd IO.sleep {SLEEP}\n" + RUN + slow,
    } | ({"dir/new.txt": new} if new else {})


def with_importers(b, edited="", many=12):
    """A project that requires the package `dep` in its directory, with `many` modules Plot.I<n> that import Dep.B alone and say
    the value of Dep.b + n."""
    more = {f"Plot/I{n}.lean": f"import Dep.B\n\n#eval Dep.b + {n}\n\ndef Plot.i{n} : Nat := Dep.b + {n}\n" + edited for n in range(1, many + 1)}
    plot = "".join(f"import Plot.I{n}\n" for n in range(1, many + 1))
    return {"lakefile.toml": WITH_DEP, "Plot.lean": plot, "dep/lakefile.toml": DEP, "dep/Dep/B.lean": f"def Dep.b : Nat := {b}\n"} | more


def of_dep(files):
    """The sources of `dep`, as a project of its own."""
    return {path.removeprefix("dep/"): text for path, text in files.items() if path.startswith("dep/")}


def short(names, most=6):
    names = sorted(names)
    return ", ".join(names[:most]) + (f" and {len(names) - most} more" if len(names) > most else "") if names else "nothing"


def differ(ours, theirs):
    return sorted(name for name in ours.keys() | theirs.keys() if ours.get(name) != theirs.get(name))


def until(found, seconds=LIMIT, while_=lambda: True):
    """Waits until `found` gives something, at most so long and while `while_` holds, and gives that, or None."""
    end = time.monotonic() + seconds
    while time.monotonic() < end and while_():
        if there := found():
            return there
        time.sleep(0.02)
    return found()


# What a build says of a module whose source another one changed after the build read its header, in `failed` lines.
SOURCE_CHANGED = "its source changed since its header was read"

# How long a build may be neither at its stop nor ended before it counts as waiting for the lock of a stopped build (`waits`).
WAITS = 10


def waits(checkout, process, place=None):
    """Whether a build waits for a lock that a stopped build holds (Lake's locks, `leanplug`'s `lock.rs`): after WAITS seconds it
    is neither ended nor at its stop `place`. The caller then lets the stopped build go on first."""
    return not until(lambda: process.poll() is not None or (place is not None and checkout.reached(place)), seconds=WAITS)


class Build:
    """What one build of the plug-in came to."""

    def __init__(self, code, text):
        self.code, self.text = code, text
        lines = [(found[1], found[2]) for found in UNIT.finditer(text) if ":" not in found[2]]
        self.ran = sorted(name for what, name in lines if what in ("ran", "failed"))
        self.restored = sorted(name for what, name in lines if what == "restored")
        # A step of native code that failed is named as well (`Dep:shared`)
        self.failed = sorted(found[2] for found in UNIT.finditer(text) if found[1] == "failed")

    def __str__(self):
        return f"ended with {self.code}; compiled {short(self.ran)}; put back {short(self.restored)}"

    def said(self, most=3):
        """Its lines of standard error, those of the plug-in first."""
        lines = [line for line in self.text.splitlines() if line.strip() and not UNIT.match(line) and not line.startswith("lake: ")]
        return sorted(lines, key=lambda line: not line.startswith("leanplug:"))[:most]


class Nothing:
    """The builds from nothing: `lake build` in a new directory, once for each text of the sources."""

    def __init__(self, options):
        self.dir, self.toolchain = options.work / "nothing", options.toolchain
        self.done, self.lock = {}, threading.Lock()

    def tree(self, files):
        """The directory in which `lake build` built these sources from nothing ([`Nothing.of`])."""
        return self.dir / hashlib.sha256(repr(sorted(files.items())).encode()).hexdigest()[:16] / "tree"

    def of(self, files):
        """All that `lake build` from nothing leaves of these sources, and of the package `dep` if they have it."""
        tree = self.tree(files)
        key = tree.parent.name
        with self.lock:
            entry = self.done.setdefault(key, [threading.Lock(), None])
        with entry[0]:
            if entry[1] is None:
                shutil.rmtree(tree.parent, ignore_errors=True)
                write(tree, files)
                env = settings(
                    HOME=str(tree.parent),
                    PATH=f"{self.toolchain}/bin:/usr/local/bin:/usr/bin:/bin",
                    LEAN_SYSROOT=str(self.toolchain),
                    LAKE_ARTIFACT_CACHE="false",
                    XDG_CACHE_HOME=str(tree.parent / "cache"),
                    LAKE_CACHE_DIR=str(tree.parent / "cache/lake"),
                )
                done = within(["lake", "build"], LIMIT, cwd=tree, env=env, stderr=subprocess.STDOUT)
                entry[1] = (done.returncode, whole(tree), (done.stdout or "")[-600:])
        return entry[1]


def write(tree, files):
    for path, text in files.items():
        (tree / path).parent.mkdir(parents=True, exist_ok=True)
        (tree / path).write_text(text)


def whole(tree):
    """The files and messages of the modules of a tree, and those of its package `dep`."""
    found = built(tree)
    if (tree / "dep").is_dir():
        found |= {f"dep: {name}": value for name, value in built(tree / "dep").items()}
    return found


class Checkout:
    """A project in a directory of its own, which the plug-in builds with a store that other checkouts can have too. One that is
    `here` builds without the build service, where the others build on it, with the files left there as `lazy` says (else as
    the run says)."""

    def __init__(self, case, name, store, root=None, here=False, lazy=None):
        self.case, self.name, self.here, self.lazy = case, name, here, lazy
        self.tree = root or case.dir / name
        self.store, self.files, self.holds = store, {}, case.dir / f"holds-{name}"
        self.holds.mkdir(parents=True, exist_ok=True)

    def put(self, files):
        """Makes the sources these, with a new time of change for each file that changes."""
        for path, text in files.items():
            file = self.tree / path
            if not file.exists() or file.read_text() != text:
                file.parent.mkdir(parents=True, exist_ok=True)
                new = file.with_name(file.name + ".new")
                new.write_text(text)
                new.replace(file)
        self.files = dict(files)

    def command(self, held=False, more=()):
        options = self.case.options
        program = options.holds if held else options.program
        words = program.split()
        count = next(k for k, word in enumerate(words) if not re.match(r"\w+=", word))
        env = self.case.env | dict(word.split("=", 1) for word in words[:count]) | ({} if self.here else options.service)
        if not self.here and self.lazy is not None:
            env |= {"LAKE_REMOTE_EXEC_LAZY": "1" if self.lazy else "0"}
        env |= {"HOME": str(self.case.dir / "home"), "LEANPLUG_HOLDS": str(self.holds)}
        command = [*words[count:], "run", "--store", str(self.store), "--root", str(self.tree), "--jobs", str(options.jobs), *more]
        return command, env

    def build(self, held=False, more=(), more_env=None):
        command, env = self.command(held, more)
        done = within(command, LIMIT, cwd=self.tree, env=env | (more_env or {}), stderr=subprocess.STDOUT)
        return Build(done.returncode, done.stdout or "")

    def start(self, held=False, more=(), more_env=None):
        command, env = self.command(held, more)
        env |= more_env or {}
        self.log = self.case.dir / f"{self.name}-{time.monotonic_ns()}.log"
        return subprocess.Popen(command, cwd=self.tree, env=env, stdout=self.log.open("w"), stderr=subprocess.STDOUT, start_new_session=True)

    def ended(self, process, kill=False):
        """Waits for a build that was started, or kills it first: the program alone, so that its `lean` goes on."""
        if kill:
            os.kill(process.pid, signal.SIGKILL)
        try:
            process.wait(LIMIT)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.wait()
        return Build(process.returncode, self.log.read_text())

    def compiling(self, module, package=""):
        """The directory in which the plug-in of this checkout compiles the module now, if it does: it is there from before
        the compile starts until its files are in their places."""
        stages = self.tree / package / ".lake/build/leanplug"
        return next(iter(sorted(stages.glob(f"{module}.*.*"))), None) if stages.is_dir() else None

    def arm(self, place):
        (self.holds / f"{place}.reached").unlink(missing_ok=True)
        (self.holds / f"{place}.hold").touch()

    def reached(self, place):
        return (self.holds / f"{place}.reached").exists()

    def let_go(self, place):
        (self.holds / f"{place}.hold").unlink(missing_ok=True)

    def outputs(self):
        """Its files and messages. Where the build service keeps files, a build with `--files` brings them first."""
        if (self.case.options.lazy if self.lazy is None else self.lazy) and not self.here:
            done = self.build(more=("--files",))
            self.case.say(f"{self.name}: the build that brings the files: {done}")
        return whole(self.tree)


class Case:
    """One case, in a directory of its own, with what it found."""

    def __init__(self, options, name, nothing):
        self.options, self.name, self.nothing = options, name, nothing
        self.dir = options.work / "cases" / name
        self.lines, self.fails, self.unknown = [], [], []
        self.env = settings(
            "LAKESIDE",
            "FARSIDE",
            PATH=f"{options.toolchain}/bin:/usr/local/bin:/usr/bin:/bin",
            LEAN_SYSROOT=str(options.toolchain),
            LAKE_ARTIFACT_CACHE="false",
        )
        for program in ("lakeside", "farside"):
            if program.upper() not in self.env and (HERE / ".lake/build/bin" / program).exists():
                self.env[program.upper()] = str(HERE / ".lake/build/bin" / program)
        shutil.rmtree(self.dir, ignore_errors=True)
        (self.dir / "home").mkdir(parents=True)

    def say(self, line):
        self.lines.append(f"   {line}")

    def check(self, what, holds, seen=""):
        self.lines.append(f"{'ok  ' if holds else 'FAIL'} {self.name}: {what}" + ("" if holds else f": {seen}"))
        if not holds:
            self.fails.append(what)
        return holds

    def known(self, what, holds, seen=""):
        """A check of the situation itself, without which nothing can be told."""
        if not holds:
            self.lines.append(f"UNKNOWN {self.name}: {what}" + (f": {seen}" if seen else ""))
            self.unknown.append(what)
        return holds

    def ends_well(self, who, done):
        self.say(f"{who}: {done}")
        for line in done.said():
            self.say(f"   it says: {line[:300]}")
        return self.check(f"{who} ends well", done.code == 0, done.text[-600:])

    def same(self, one, when, files=None):
        """Whether the checkout holds what a build from nothing of these sources leaves (of its own by default)."""
        code, theirs, text = self.nothing.of(files or one.files)
        if not self.known("the build from nothing ends well", code == 0, text):
            return False
        ours = one.outputs()
        other = differ(ours, theirs)
        return self.check(f"{when}, {one.name} holds what a build from nothing of its sources leaves", not other, short(other))

    def sees(self, one, files=None):
        """The control of the comparison: a byte more in a file of the checkout has to be found."""
        _, theirs, _ = self.nothing.of(files or one.files)
        lib = one.tree / ".lake/build/lib/lean"
        file = next((file for file in sorted(lib.rglob("*.olean"))), None)
        if not self.known("the checkout has an .olean, into which the control can put a byte", file is not None):
            return
        was = file.read_bytes()
        file.write_bytes(was + b"x")
        try:
            other = differ(whole(one.tree), theirs)
        finally:
            file.write_bytes(was)
        self.known(f"the control: a byte more in {file.name} of {one.name} is found", str(file.relative_to(one.tree)) in other, short(other))

    def sees_other(self, one, module, files):
        """The control of a race of two versions: the messages that a compile of the other sources (`files`) gives the module, put
        in place of those of the checkout, have to be found, though all its files stay. A checkout of those sources with the same
        store gives them."""
        other = Checkout(self, f"{one.name}-other", one.store)
        other.put(files)
        done = other.build()
        if not self.known("the control: a checkout with the other sources is built", done.code == 0, done.text[-600:]):
            return
        other.outputs()
        log = pathlib.Path(".lake/build/lib/lean", *module.split(".")).with_suffix(".log.json")
        mine, foreign = one.tree / log, other.tree / log
        name = f"messages of {module.replace('.', '/')}"
        _, theirs, _ = self.nothing.of(one.files)
        if mine.exists() and foreign.exists() and mine.read_bytes() == foreign.read_bytes():
            # The checkout holds the messages of the other sources already, which is the fault that the case looks for: nothing
            # can be put in their place. The comparison sees them where a build from nothing of its own sources gives others.
            ours_from_nothing, the_others = theirs.get(name), whole(other.tree).get(name)
            self.known(
                f"the control: {one.name} holds the messages of {module} of the other sources, and a build from nothing of its own gives others",
                ours_from_nothing is not None and the_others is not None and ours_from_nothing != the_others,
            )
            return
        if not self.known(f"the control: the other sources give {module} other messages", mine.exists() and foreign.exists()):
            return
        was = mine.read_bytes()
        mine.write_bytes(foreign.read_bytes())
        try:
            found = differ(whole(one.tree), theirs)
        finally:
            mine.write_bytes(was)
        self.known(f"the control: the messages of {module} of the other sources in {one.name} are found", name in found, short(found))

    def quiet(self, one, when):
        """A build where nothing changed compiles nothing, and leaves what it found."""
        done = one.build()
        self.say(f"{when}, {one.name}: {done}")
        return self.check(f"{when}, {one.name} compiles nothing and ends well", done.code == 0 and not done.ran, done.text[-600:])


def based(case, names, files, store="store"):
    """Checkouts with these names and one store, each with these sources and built once, one after the other."""
    all_of = [Checkout(case, name, case.dir / store) for name in names]
    for one in all_of:
        one.put(files)
        done = one.build()
        if not case.known(f"{one.name} is built before the race", done.code == 0, done.text[-600:]):
            return None
    return all_of


def same_checkout(case):
    """A second build in the same checkout while the first compiles Plot.Slow: it may wait for the first or end at once with
    the reason, and neither may leave anything wrong."""
    made = based(case, ["one"], plot())
    if not made:
        return
    (one,) = made
    one.put(plot(slow="-- 1\n"))
    first = one.start()
    stage = until(lambda: one.compiling("Plot.Slow"), while_=lambda: first.poll() is None)
    if not case.known("the first build compiles Plot.Slow", stage is not None):
        one.ended(first)
        return
    began = time.monotonic()
    second = one.build()
    took = time.monotonic() - began
    is_during = stage.exists()
    done = one.ended(first)
    case.known("the second build came while Plot.Slow still compiled", is_during or took > 1)
    case.say(f"the second build: {second} after {took:.1f} s")
    for line in second.said():
        case.say(f"   it says: {line[:300]}")
    waits = second.code == 0
    refuses = second.code == 2 and "another engine works in" in second.text and not second.ran
    case.check("the second build waits for the first and ends well, or ends at once and says why", waits or refuses, second.text[-600:])
    case.ends_well("the first build", done)
    case.same(one, "after both")
    case.sees(one)
    case.quiet(one, "then")


def two_checkouts(case):
    """Two checkouts with one store and the same sources build at once; then a third one takes all from the store."""
    made = based(case, ["one", "two"], plot())
    if not made:
        return
    one, two = made
    for each in made:
        each.put(plot(say="-- 1\n", slow="-- 1\n"))
    first, second = one.start(), two.start()
    both = until(lambda: one.compiling("Plot.Slow") and two.compiling("Plot.Slow"), while_=lambda: first.poll() is None and second.poll() is None)
    case.known("both compile Plot.Slow at the same time", bool(both))
    for each, process in ((one, first), (two, second)):
        case.ends_well(f"the build of {each.name}", each.ended(process))
        case.same(each, "after both")
    case.sees(one)
    for each in made:
        case.quiet(each, "then")
    three = Checkout(case, "three", one.store)
    three.put(one.files)
    done = three.build()
    case.ends_well("a third checkout with the same sources and the store", done)
    case.check("it compiles nothing", not done.ran, done.ran)
    case.same(three, "after it")


def killed(case, at):
    """Two checkouts with one store build at once, and the first is killed: while its `lean` compiles Plot.Slow, or at a stop
    of the plug-in after that compile. The second goes on; then the first builds again."""
    place = {"compiling": None, "placing": "one file is in place", "ran": "ran"}[at]
    made = based(case, ["one", "two"], plot())
    if not made:
        return
    one, two = made
    for each in made:
        each.put(plot(slow="-- 1\n"))
    if place:
        one.arm(place)
    first = one.start(held=bool(place))
    second = two.start()
    if place:
        stop = until(lambda: one.reached(place), while_=lambda: first.poll() is None)
        case.known(f"the first build stopped at `{place}`", stop, "is it built with debug assertions?")
    else:
        stage = until(lambda: one.compiling("Plot.Slow"), while_=lambda: first.poll() is None)
        time.sleep(1)
        case.known("the first build compiles Plot.Slow", stage is not None and stage.exists())
    before = sorted(path.name for path in (one.tree / ".lake/build/lib/lean/Plot").glob("Slow.*"))
    done = one.ended(first, kill=True)
    case.known("the first build ended by the kill", done.code == -signal.SIGKILL, done)
    case.say(f"the first build was killed {'while Plot.Slow compiled' if not place else 'at ' + repr(place)}; Plot.Slow had then {short(before, 9)}")
    if place:
        one.let_go(place)
    case.ends_well("the build of two", two.ended(second))
    case.same(two, "after it")
    # A `lean` that the killed build left can still run beside the next build, and writes into its own directory.
    again = one.build()
    case.ends_well("the build of one after the kill", again)
    case.same(one, "after it")
    case.sees(one)
    for each in made:
        case.quiet(each, "then")
    three = Checkout(case, "three", one.store)
    three.put(one.files)
    done = three.build()
    case.ends_well("a third checkout with the same sources and the store", done)
    case.same(three, "after it")


def two_versions(case, kill, sources=plot):
    """Two checkouts with one store compile Plot.Say against two versions of Plot.A. The first is stopped once its compile of
    Plot.Say ended and its files are in their places, before the engine took that end, while the second builds to its end;
    then the first goes on, or is killed and builds again. At last each takes the sources of the other."""
    made = based(case, ["one", "two"], sources(a=1))
    if not made:
        return
    one, two = made
    one.put(sources(a=1, say="-- again\n"))
    two.put(sources(a=2, say="-- again\n"))
    code = [case.nothing.of(each.files) for each in made]
    say = "lib/lean/Plot/Say.olean"
    case.known(
        "the two versions give Plot.Say the same .olean and another message",
        code[0][1].get(f".lake/build/{say}") == code[1][1].get(f".lake/build/{say}") and code[0][1].get("messages of Plot/Say") != code[1][1].get("messages of Plot/Say"),
    )
    one.arm("ran")
    started = time.time()
    first = one.start(held=True)
    stop = until(lambda: one.reached("ran"), while_=lambda: first.poll() is None)
    if not case.known("the first build stopped once a compile ended", stop, "is it built with debug assertions?"):
        one.let_go("ran")
        one.ended(first)
        return
    # Where the build service keeps the files, the compile leaves a note of them in their place
    placed = one.tree / ".lake/build" / ("lib/lean/Plot/Say.there" if case.options.lazy else say)
    case.known("the compile that ended is that of Plot.Say", placed.exists() and not one.compiling("Plot.Say") and placed.stat().st_mtime >= started - 1)
    done = two.build()
    case.ends_well("the build of two, while one is stopped", done)
    if kill:
        ended = one.ended(first, kill=True)
        case.known("the first build ended by the kill", ended.code == -signal.SIGKILL, ended)
        one.let_go("ran")
        ended = one.build()
    else:
        one.let_go("ran")
        ended = one.ended(first)
    case.ends_well("the build of one", ended)
    for each in made:
        case.same(each, "after both")
    case.sees(one)
    mine, theirs = one.files, two.files
    one.put(theirs)
    case.ends_well("one with the sources of two", one.build())
    case.same(one, "then")
    two.put(mine)
    case.ends_well("two with the sources of one", two.build())
    case.same(two, "then")
    one.put(mine)
    case.ends_well("one with its own sources again", one.build())
    case.same(one, "then")
    case.sees_other(one, "Plot.Say", theirs)


def shared_dependency(case, back, sources=with_dep, changes="Dep.B", many=0):
    """The project's package `dep` lies in its directory, and a build with `dep` as its root compiles a module of it (`changes`)
    anew with another value while the project's build compiles Plot.Slow, after it decided that module. Then the project builds
    again, with the sources of `dep` as the other build left them, or as they were before. The modules Plot.I<n> (`many`) are
    decided at once after Plot.Slow, and have to get the same decision in the race."""
    version = (lambda b, **more: sources(b=b, many=many, **more)) if many else sources
    project = Checkout(case, "project", case.dir / "store")
    project.put(version(1))
    dep = Checkout(case, "dep", case.dir / "store-dep", root=project.tree / "dep")
    dep.files = of_dep(project.files)
    late = [case.nothing.of(version(b))[1].get("messages of Plot/Late") for b in (1, 2)]
    case.known("the two versions of `dep` give Plot.Late another message", late[0] != late[1], late)
    for each in (project, dep):
        done = each.build()
        if not case.known(f"the {each.name} is built before the race", done.code == 0, done.text[-600:]):
            return
    before = dict(project.files)
    project.put(version(1, slow="-- 1\n", edited="-- 1\n"))
    race = dict(project.files)
    first = project.start()
    stage = until(lambda: project.compiling("Plot.Slow"), while_=lambda: first.poll() is None)
    if not case.known("the project's build compiles Plot.Slow", stage is not None):
        project.ended(first)
        return
    changed = version(2, slow="-- 1\n", edited="-- 1\n")
    dep.put(of_dep(changed))
    other = dep.build()
    case.ends_well("the build of dep, while that of the project compiles Plot.Slow", other)
    case.known("it ended while Plot.Slow still compiled", stage.exists() and first.poll() is None)
    case.known(f"it compiled {changes}", changes in other.ran, other)
    done = project.ended(first)
    case.say(f"the project's build in which {changes} changed: {done}")
    for line in done.said(6):
        case.say(f"   it says: {line[:300]}")
    if many:
        compiled = {f"Plot.I{n}" in done.ran for n in range(1, many + 1)}
        case.check(f"the {many} modules decided at once got the same decision in it", len(compiled) == 1, done)
    # What that build left, against builds from nothing of the sources that it had at its start and at its end
    left = whole(project.tree)
    for name, files in (("at its start", race), ("at its end", changed)):
        _, theirs, _ = case.nothing.of(files)
        case.say(f"what it left against a build from nothing of the sources {name}: {short(differ(left, theirs)) or 'the same'} differ")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    project.files = changed
    if back:
        project.put(race)
        dep.files = of_dep(race)
    again = project.build()
    case.ends_well("the project's next build", again)
    case.same(project, "after it")
    case.sees(project)
    case.quiet(project, "then")
    project.put(before)
    case.ends_well("the project with the sources from before the race", project.build())
    case.same(project, "then")
    case.sees_other(project, "Plot.Late", version(2))


def native_files(case, one, b, control=False):
    """The object file and the library of Dep.T in the directory of `dep`, which have to hold the text of version b alone. The
    control puts the text of another version into each, which has to be found."""
    root = one.tree if one.name == "dep" else one.tree / "dep"
    for what, name in NATIVE.items():
        found = sorted(root.glob(name))
        if not case.known(f"{one.name} has the {what} of Dep.T", len(found) == 1, short(map(str, found))):
            continue
        alone = [f"native-version-{b}".encode()]
        case.check(f"the {what} of Dep.T in {one.name} holds version {b} alone", versions_in(found[0]) == alone, versions_in(found[0]))
        if control:
            was = found[0].read_bytes()
            found[0].write_bytes(was + b"native-version-0")
            try:
                case.known(f"the control: the text of another version in the {what} of {one.name} is found", versions_in(found[0]) != alone)
            finally:
                found[0].write_bytes(was)


def native_shared(case, at):
    """`dep` has native code, and its object file and its library say its version. The project's build of version 2 is stopped
    right after its object file or its library came to its place, while a build with `dep` as its root and the same store makes
    those of version 3 there; then the sources of `dep` are those of version 2 again, as the stopped build read them, and it goes
    on. After that each builds again, and the project once with each version: its native files have to hold that version
    alone. On a build service the stop is where the note of the file that the service has comes to its place."""
    if not case.known("`test/reads/halt.c` is built", (case.options.work / "halt.so").exists()):
        return
    project = Checkout(case, "project", case.dir / "store")
    project.put(with_native(b=1))
    dep = Checkout(case, "dep", case.dir / "store", root=project.tree / "dep")
    dep.files = of_dep(project.files)
    for each in (project, dep):
        done = each.build()
        if not case.known(f"the {each.name} is built before the race", done.code == 0, done.text[-600:]):
            return
    project.put(with_native(b=2))
    mark, go = case.dir / "mark", case.dir / "mark.go"
    place = f"*/dep/{NATIVE[at]}" + (".there" if case.options.service.get("LAKE_REMOTE_EXEC") else "")
    halt = {"LD_PRELOAD": str(case.options.work / "halt.so"), "HALT_MARK": str(mark), "HALT_CALL": "name"}
    halt |= {"HALT_PATH": place, "HALT_DOES": "wait-after"}
    first = project.start(more_env=halt)
    if not case.known(f"the project's build stopped right after its {at} came to its place", until(mark.exists, while_=lambda: first.poll() is None)):
        go.touch()
        project.ended(first)
        return
    dep.put(of_dep(with_native(b=3)))
    second = dep.start()
    if waits(dep, second):
        case.say("the build of dep waits for the lock that the stopped build holds; that one goes on first")
        go.touch()
        done, other = project.ended(first), dep.ended(second)
        dep.put(of_dep(with_native(b=2)))
        case.ends_well("the build of dep", other)
    else:
        other = dep.ended(second)
        case.ends_well("the build of dep, while that of the project is stopped", other)
        case.known("it compiled Dep.T", "Dep.T" in other.ran, other)
        dep.put(of_dep(with_native(b=2)))
        go.touch()
        done = project.ended(first)
    case.say(f"the project's build that was stopped: {done}")
    for line in done.said(6):
        case.say(f"   it says: {line[:300]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    case.ends_well("the project's next build", project.build())
    case.same(project, "after it")
    native_files(case, project, 2)
    case.sees(project)
    case.quiet(project, "then")
    case.ends_well("the next build of dep", dep.build())
    case.same(dep, "after it")
    native_files(case, dep, 2)
    for b in (3, 1, 2):
        project.put(with_native(b=b))
        case.ends_well(f"the project with version {b}", project.build())
        case.same(project, "then")
        native_files(case, project, b, control=b == 2)
    case.sees_other(project, "Plot.Use", with_native(b=3))


def versions_in(file):
    """The versions that a native file or an `.olean` of Dep.T says, or None where it is not there."""
    return sorted(set(re.findall(rb"native-version-[0-9]+", file.read_bytes()))) if file.exists() else None


def no_other(case, tree, when, b):
    """Where a note of the build service lies beside the library or the `.olean` of Dep.T, no file of another version than b
    lies there: a reader would take it."""
    for what, file in (("library", tree / "dep" / NATIVE["library"]), ("module", tree / "dep/.lake/build/lib/lean/Dep/T.olean")):
        note = file.with_name(file.name + ".there") if what == "library" else file.with_suffix(".there")
        found = versions_in(file)
        case.say(f"{when}, the {what} holds {found}, and its note is {note.read_text().split() if note.exists() else None}")
        if note.exists():
            case.check(f"{when}, no {what} of another version lies beside its note", found in (None, [f"native-version-{b}".encode()]), found)


def service_and_here(case, at):
    """The project builds on a build service, and `dep` in it builds here, without it, with one store. The project's build of
    version 2 took its file of Dep.T away, its library (`at` is "library") or its `.olean` ("module", only where the service
    keeps the files of the modules), and is stopped right before its note of it comes to its place (`test/reads/halt.c`).
    Then `dep` builds version 3 here, which puts its own file there and takes a note that lies there away, and its sources are
    those of version 2 again. Then the stopped build goes on and puts its note there. Then each builds again, and `dep` once
    with version 3, after which the project puts its result of version 2 back. Before a build with `--files` no file of another
    version may lie beside a note, and after it each has to hold its version."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    if not case.known("`test/reads/halt.c` is built", (case.options.work / "halt.so").exists()):
        return
    if at == "module" and not case.known("the build service keeps the files of the modules", case.options.lazy):
        return
    project = Checkout(case, "project", case.dir / "store")
    project.put(with_native(b=1))
    dep = Checkout(case, "dep", case.dir / "store", root=project.tree / "dep", here=True)
    dep.files = of_dep(project.files)
    for each in (project, dep):
        done = each.build()
        if not case.known(f"the {each.name} is built before the race", done.code == 0, done.text[-600:]):
            return
    file = project.tree / "dep" / (NATIVE["library"] if at == "library" else ".lake/build/lib/lean/Dep/T.olean")
    note = file.with_name(file.name + ".there") if at == "library" else file.with_suffix(".there")
    project.put(with_native(b=2))
    mark, go = case.dir / "mark", case.dir / "mark.go"
    halt = {"LD_PRELOAD": str(case.options.work / "halt.so"), "HALT_MARK": str(mark), "HALT_CALL": "name"}
    halt |= {"HALT_PATH": f"*/{note.relative_to(project.tree)}", "HALT_DOES": "wait-before"}
    first = project.start(more_env=halt)
    if not case.known(f"the project's build stopped right before the note of its {at} came to its place", until(mark.exists, while_=lambda: first.poll() is None)):
        go.touch()
        project.ended(first)
        return
    case.say(f"while it is stopped, the {at} holds {versions_in(file)}")
    dep.put(of_dep(with_native(b=3)))
    second = dep.start()
    if waits(dep, second):
        case.say("the build of dep waits for the lock that the stopped build holds; that one goes on first")
        go.touch()
        done, other = project.ended(first), dep.ended(second)
        dep.put(of_dep(with_native(b=2)))
        case.ends_well("the build of dep here", other)
    else:
        other = dep.ended(second)
        case.ends_well("the build of dep here, while that of the project is stopped", other)
        case.known("it compiled Dep.T", "Dep.T" in other.ran, other)
        case.known(f"it put the {at} of version 3 in its place, and took the note away", versions_in(file) == [b"native-version-3"] and not note.exists(), versions_in(file))
        dep.put(of_dep(with_native(b=2)))
        go.touch()
        done = project.ended(first)
    case.say(f"the project's build that was stopped: {done}")
    for line in done.said(6) + [line for line in done.text.splitlines() if line.startswith("failed")]:
        case.say(f"   it says: {line[:400]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    no_other(case, project.tree, "after it", 2)
    case.ends_well("the project's next build of version 2", project.build())
    no_other(case, project.tree, "after it, before a build with --files", 2)
    case.same(project, "after it")
    native_files(case, project, 2)
    case.sees(project)
    case.quiet(project, "then")
    case.ends_well("the next build of dep here", dep.build())
    case.same(dep, "after it")
    native_files(case, dep, 2)
    case.quiet(dep, "then")
    # Then dep has version 3 here, and the project puts back what it had of version 2
    dep.put(of_dep(with_native(b=3)))
    case.ends_well("a build of dep here with version 3", dep.build())
    case.same(dep, "after it")
    native_files(case, dep, 3, control=True)
    dep.put(of_dep(with_native(b=2)))
    again = project.build()
    case.ends_well("the project's build after that", again)
    case.say(f"it put back {short(again.restored)}")
    no_other(case, project.tree, "after it, before a build with --files", 2)
    case.same(project, "then")
    native_files(case, project, 2)


def files_of(tree, module="Plot/A"):
    """The files of a module in the build directory of a tree, with their bytes."""
    build = tree / ".lake/build"
    return {str(file.relative_to(tree)): file.read_bytes() for under in ("lib/lean", "ir") for file in (build / under).glob(f"{module}.*")}


def stale_note(case, kill):
    """On a build service (else UNKNOWN). Plot.A of version 2 is built with LAKE_REMOTE_EXEC_LAZY=1, so that its note says that
    its `.olean` stayed there, and then version 3 with LAKE_REMOTE_EXEC_LAZY=0, so that its files are here and it has no note.
    Without `kill` a copy of the note of version 2 is put beside these files. With `kill` a build of version 2 puts its result
    back and is killed: "before" right before the first file of Plot.A gets its name, "after" right after that
    (`test/reads/halt.c`). Then Plot.Say changes, and the next build of version 3 compiles it, on the service: Plot.Say has to say
    version 3, and a build with `--files` after it brings nothing of version 2. So does a third checkout that takes all from the
    store. With `kill`, no file of version 2 may lie among those of Plot.A after the next build."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    if kill and not case.known("`test/reads/halt.c` is built", (case.options.work / "halt.so").exists()):
        return
    one = Checkout(case, "one", case.dir / "store")
    olean = one.tree / ".lake/build/lib/lean/Plot/A.olean"
    note = olean.with_suffix(".there")
    one.put(plot(a=2))
    done = one.build(more_env={"LAKE_REMOTE_EXEC_LAZY": "1"})
    if not case.known("version 2 is built, and its files stay on the service", done.code == 0 and note.exists(), done.text[-600:]):
        return
    saved, theirs = note.read_bytes(), files_of(one.tree)
    one.put(plot(a=3))
    done = one.build(more_env={"LAKE_REMOTE_EXEC_LAZY": "0"})
    if not case.known("version 3 is built, and its files come here", done.code == 0 and olean.exists() and not note.exists(), done.text[-600:]):
        return
    ours, own = olean.read_bytes(), files_of(one.tree)
    if kill:
        one.put(plot(a=2))
        mark = case.dir / "mark"
        halt = {"LD_PRELOAD": str(case.options.work / "halt.so"), "HALT_MARK": str(mark), "HALT_CALL": "name", "HALT_COUNT": "1"}
        halt |= {"HALT_PATH": "*/.lake/build/*/Plot/A.*", "HALT_DOES": f"kill-{kill}", "LAKE_REMOTE_EXEC_LAZY": "1"}
        done = one.ended(one.start(more_env=halt))
        case.say(f"the build of version 2 that puts its result back: {done}")
        for line in done.text.splitlines()[-6:]:
            case.say(f"   it says: {line[:300]}")
        at = mark.read_text().strip() if mark.exists() else None
        if not case.known(f"it was killed {kill} a file of Plot.A got its name", at is not None and done.code == -signal.SIGKILL, f"at {at}; {done}"):
            return
        now = files_of(one.tree)
        case.say(
            f"it was killed at {at}; then of version 2: {short(name for name, data in now.items() if theirs.get(name) == data != own.get(name))}; of version 3: {short(name for name, data in now.items() if own.get(name) == data)}"
        )
    else:
        note.write_bytes(saved)
        is_note, is_ours = note.exists() and note.read_bytes() == saved, olean.exists() and olean.read_bytes() == ours
        if not case.known("the note of version 2 lies beside the `.olean` of version 3", is_note and is_ours, f"the note: {is_note}, the .olean: {is_ours}"):
            return
    one.put(plot(a=3, say="-- changed\n"))
    done = one.build()
    case.ends_well("the build of version 3 with another Plot.Say", done)
    case.say(f"it compiled {short(done.ran)} and put back {short(done.restored)}")
    if kill:
        now = files_of(one.tree)
        other = [name for name, data in now.items() if name in theirs and theirs[name] == data != own.get(name) or name not in own]
        case.check("after it, no file of version 2 lies among those of Plot.A", not other, short(other))
    else:
        # Nothing reads such a note: the result of Plot.A that the build keeps has none, and the next result that comes back clears
        # the old files of the module before its own come.
        case.say(f"after it, the note of version 2 {'still lies' if note.exists() else 'does not lie'} beside the files of Plot.A; nothing reads it")
    case.same(one, "after it")
    brought = one.build(more=("--files",))
    case.ends_well("then a build with `--files`", brought)
    case.check("after it, the `.olean` of Plot.A is that of version 3", olean.exists() and olean.read_bytes() == ours)
    case.sees(one)
    case.quiet(one, "then")
    three = Checkout(case, "three", one.store)
    three.put(one.files)
    case.ends_well("a third checkout with the same sources and the store", three.build())
    case.same(three, "after it")
    case.sees_other(one, "Plot.Say", plot(a=2, say="-- changed\n"))


def note_taken(case):
    """On a build service (else UNKNOWN), with the debug build for the stops. `dep` lies in the project's directory. Dep.B of
    version 2 is built with LAKE_REMOTE_EXEC_LAZY=1, so that its `.olean` stays there, and version 3 with LAKE_REMOTE_EXEC_LAZY=0,
    so that its files are here. The build of `dep` (A), of version 3 with LAKE_REMOTE_EXEC_LAZY=0, keeps Dep.B and is stopped
    right before it tells the plug-in so. Then the project's build (B), of version 2 with LAKE_REMOTE_EXEC_LAZY=1 and another
    Plot.Edited, puts Dep.B back with its note, and is stopped at the same place. A goes on until it looked at the notes beside
    what it kept, and B goes on and compiles the modules that import Dep.B on the service. B has to end well, or name what
    failed. Then each builds again and has to hold what a build from nothing of its sources leaves, and so has a third checkout
    that takes all from the store."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    project = Checkout(case, "project", case.dir / "store")
    dep = Checkout(case, "dep", case.dir / "store", root=project.tree / "dep")
    olean = project.tree / "dep/.lake/build/lib/lean/Dep/B.olean"
    note = olean.with_suffix(".there")
    project.put(with_dep(b=2))
    done = project.build(more_env={"LAKE_REMOTE_EXEC_LAZY": "1"})
    if not case.known("version 2 is built, and the files of Dep.B stay on the service", done.code == 0 and note.exists(), done.text[-600:]):
        return
    project.put(with_dep(b=3))
    dep.files = of_dep(project.files)
    for each in (project, dep):
        done = each.build(more_env={"LAKE_REMOTE_EXEC_LAZY": "0"})
        if not case.known(f"the {each.name} of version 3 is built, and its files come here", done.code == 0 and olean.exists() and not note.exists(), done.text[-600:]):
            return
    ours = olean.read_bytes()
    dep.arm("ended without a run")
    dep.arm("notes are looked at")
    project.arm("ended without a run")
    first, second = dep.start(held=True, more_env={"LAKE_REMOTE_EXEC_LAZY": "0"}), None

    def go_on():
        for each, place in ((dep, "ended without a run"), (dep, "notes are looked at"), (project, "ended without a run")):
            each.let_go(place)
        return [each.ended(process) for each, process in ((dep, first), (project, second)) if process]

    if not case.known("the build of dep stopped before it told what it kept", until(lambda: dep.reached("ended without a run"), while_=lambda: first.poll() is None)):
        go_on()
        return
    project.put(with_dep(b=2, edited="-- 2\n"))
    second = project.start(held=True, more_env={"LAKE_REMOTE_EXEC_LAZY": "1"})
    stopped = until(lambda: project.reached("ended without a run"), while_=lambda: second.poll() is None)
    if not case.known("the project's build stopped after it put Dep.B back with its note", stopped and note.exists()):
        go_on()
        return
    case.say(f"then the .olean of version 3 lies beside the note: {olean.exists() and olean.read_bytes() == ours}")
    dep.let_go("ended without a run")
    case.known("the build of dep went on until it looked at the notes", until(lambda: dep.reached("notes are looked at"), while_=lambda: first.poll() is None))
    case.say(f"then the note of Dep.B is there: {note.exists()}, and the .olean of version 3: {olean.exists() and olean.read_bytes() == ours}")
    project.let_go("ended without a run")
    done = project.ended(second)
    case.say(f"the project's build: {done}")
    for line in done.said(6) + [line for line in done.text.splitlines() if line.startswith("failed")]:
        case.say(f"   it says: {line[:400]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    if done.code == 0:
        # Its files can stay on the service, and the build that brings them would run beside the stopped one: the messages alone
        _, theirs, _ = case.nothing.of(project.files)
        other = [name for name in differ(whole(project.tree), theirs) if "messages of " in name]
        case.check("after it, the project has the messages of a build from nothing of its sources", not other, short(other))
    dep.let_go("notes are looked at")
    other = dep.ended(first)
    case.say(f"the build of dep: {other}")
    case.check("the build of dep ends well, or names what failed", other.code == 0 or other.failed, other.text[-600:])
    dep.files = of_dep(project.files)
    case.ends_well("the project's next build", project.build())
    case.same(project, "after it")
    case.sees(project)
    case.quiet(project, "then")
    case.ends_well("the next build of dep", dep.build())
    case.same(dep, "after it")
    case.quiet(dep, "then")
    three = Checkout(case, "three", project.store)
    three.put(project.files)
    case.ends_well("a third checkout with the same sources and the store", three.build())
    case.same(three, "after it")
    case.sees_other(project, "Plot.Late", with_dep(b=3, edited="-- 2\n"))


def note_late(case):
    """On a build service (else UNKNOWN), with the debug build for the stops. `dep` lies in the project's directory, and the
    project is built with version 3 of Dep.B. Then the build of `dep` (B) compiles version 2 of Dep.B on the service, with
    LAKE_REMOTE_EXEC_LAZY=1, and is stopped right before its note comes to its place, after its other files. Dep.B is version 3
    again and Plot.Edited changes: the project's build (A) puts Dep.B back from the store, and is stopped before it compiles
    Plot.Edited, which imports Dep.B. Then B goes on and ends, so that its note lies beside what A put back, and then A goes
    on. A may not keep Plot.Edited with what version 2 gives it: each next build, and a third checkout that takes all from the
    store, has to hold what a build from nothing of its sources leaves."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    project = Checkout(case, "project", case.dir / "store")
    dep = Checkout(case, "dep", case.dir / "store", root=project.tree / "dep")
    note = project.tree / "dep/.lake/build/lib/lean/Dep/B.there"
    project.put(with_dep(b=3))
    done = project.build()
    if not case.known("version 3 is built", done.code == 0, done.text[-600:]):
        return
    project.put(with_dep(b=2))
    dep.files = of_dep(project.files)
    dep.arm("a note goes to its place")
    second, first = dep.start(held=True, more_env={"LAKE_REMOTE_EXEC_LAZY": "1"}), None

    def go_on():
        dep.let_go("a note goes to its place")
        project.let_go("a compile is started")
        for each, process in ((dep, second), (project, first)):
            if process:
                each.ended(process)

    stopped = until(lambda: dep.reached("a note goes to its place"), while_=lambda: second.poll() is None)
    if not case.known("the build of dep stopped right before the note of version 2 came to its place", stopped):
        go_on()
        return
    project.put(with_dep(b=3, edited="-- 2\n"))
    dep.files = of_dep(project.files)
    project.arm("a compile is started")
    first = project.start(held=True)
    is_waiting = waits(project, first, "a compile is started")
    if is_waiting:
        case.say("the project's build waits for the lock that the build of dep holds; that one goes on first")
        go_on()
    elif not case.known("the project's build stopped before it compiled", until(lambda: project.reached("a compile is started"), while_=lambda: first.poll() is None)):
        go_on()
        return
    else:
        before = note.read_bytes() if note.exists() else None
        case.say(f"then a note of Dep.B lies there: {before is not None}")
        dep.let_go("a note goes to its place")
    other = dep.ended(second)
    case.say(f"the build of dep: {other}")
    for line in other.said(6):
        case.say(f"   it says: {line[:300]}")
    case.check("the build of dep ends well, or names what failed", other.code == 0 or other.failed, other.text[-600:])
    if not is_waiting:
        case.known("the note of version 2 lies there now", note.exists() and note.read_bytes() != before)
    project.let_go("a compile is started")
    done = project.ended(first)
    case.say(f"the project's build: {done}")
    for line in done.said(6):
        case.say(f"   it says: {line[:400]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    if not is_waiting:
        case.known("it compiled Plot.Edited", "Plot.Edited" in done.ran, done)
    case.ends_well("the project's next build", project.build())
    case.same(project, "after it")
    case.sees(project)
    case.quiet(project, "then")
    case.ends_well("the next build of dep", dep.build())
    case.same(dep, "after it")
    case.quiet(dep, "then")
    three = Checkout(case, "three", project.store)
    three.put(project.files)
    case.ends_well("a third checkout with the same sources and the store", three.build())
    case.same(three, "after it")
    case.sees_other(project, "Plot.Edited", with_dep(b=2, edited="-- 2\n"))


def back_kept(case):
    """On a build service that keeps files there (LAKE_REMOTE_EXEC_LAZY=1, else UNKNOWN). Version 1 of Plot.A is built, then
    version 2, then version 1 again with another Plot.Say: Plot.A comes back from the store with its note, and Plot.Say, which
    imports it, compiles in the same build. The note that the store put back is no file that somebody else wrote, so the next
    build compiles nothing."""
    if not case.known("the build service keeps the files of the modules", case.options.lazy):
        return
    one = Checkout(case, "one", case.dir / "store")
    note = one.tree / ".lake/build/lib/lean/Plot/A.there"
    for a in (1, 2):
        one.put(plot(a=a))
        done = one.build()
        if not case.known(f"version {a} is built, and the files of Plot.A stay there", done.code == 0 and note.exists(), done.text[-600:]):
            return
    one.put(plot(a=1, say="-- changed\n"))
    done = one.build()
    case.ends_well("the build of version 1 with another Plot.Say", done)
    case.known("it put Plot.A back with its note and compiled Plot.Say", "Plot.A" in done.restored and "Plot.Say" in done.ran and note.exists(), done)
    case.quiet(one, "after it")
    case.same(one, "then")


def handed_state(case, before=False, member=False):
    """Two checkouts with one store, whose library needs `notes.txt` and `dir`, which Plot.Look reads while it compiles, after
    Plot.Wait. In one, `notes.txt` changes, or `dir/new.txt` comes (`member`): while Plot.Look compiles, after it read them, or
    while Plot.Wait compiles, after the build began and before they are read (`before`). The other has other bytes there and
    builds at the same time. A third checkout with the bytes that the first has at its end builds last. The build service takes
    no directory that a library needs: there the library needs `notes.txt` alone, and `member` is UNKNOWN."""
    dirs = not case.options.service.get("LAKE_REMOTE_EXEC")
    if member and not case.known("the modules compile here: the build service takes no directory that a library needs", dirs):
        return
    made = based(case, ["one", "two"], with_notes("one", dirs=dirs))
    if not made:
        return
    one, two = made
    one.put(with_notes("two", slow="-- 1\n", dirs=dirs))
    two.put(with_notes("three", new="bb" if member else None, slow="-- 1\n", dirs=dirs))
    first, second = one.start(), two.start()
    module = "Plot.Wait" if before else "Plot.Look"
    stage = until(lambda: one.compiling(module), while_=lambda: first.poll() is None)
    if not case.known(f"the first build compiles {module}", stage is not None):
        one.ended(first)
        two.ended(second)
        return
    # Plot.Look reads the files first, and then waits
    time.sleep(3)
    case.known(f"{module} still compiled when the file changed", stage.exists())
    if member:
        (one.tree / "dir/new.txt").write_text("aaaa")
        one.files, read = with_notes("two", new="aaaa", slow="-- 1\n", dirs=dirs), "two aaaa"
    else:
        (one.tree / "notes.txt").write_text("four")
        one.files, read = with_notes("four", slow="-- 1\n", dirs=dirs), "four none" if before else "two none"
    for each, process in ((one, first), (two, second)):
        done = each.ended(process)
        case.say(f"the build of {each.name}: {done}")
        for line in done.said(4):
            case.say(f"   it says: {line[:300]}")
        case.check(f"the build of {each.name} ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    said = whole(one.tree).get("messages of Plot/Look")
    case.known(f"the compile of Plot.Look in one read `{read}`", read in str(said), said)
    for each in made:
        case.ends_well(f"the next build of {each.name}", each.build())
        case.same(each, "after it")
    case.sees(one)
    for each in made:
        case.quiet(each, "then")
    three = Checkout(case, "three", one.store)
    three.put(one.files)
    case.ends_well("a third checkout with the sources that one has at its end, and the store", three.build())
    case.same(three, "after it")
    case.sees_other(three, "Plot.Look", two.files)


def bring_at_once(case):
    """Two checkouts with one store, whose files the build service keeps (LAKE_REMOTE_EXEC_LAZY=1), bring them at the same
    time with `--files`; the stand-in of the service makes each download last 3 s. Both have to end with the files of a build
    from nothing, and so does a third checkout that brings them after them."""
    if not case.known("the files stay on the build service (LAKE_REMOTE_EXEC_LAZY=1)", case.options.lazy):
        return
    made = based(case, ["one", "two"], plot(a=3, say="-- brought\n"))
    if not made:
        return
    say = [each.tree / ".lake/build/lib/lean/Plot/Say" for each in made]
    case.known("Plot.Say is on the service alone before", all(file.with_suffix(".there").exists() and not file.with_suffix(".olean").exists() for file in say))
    started = [(each, each.start(more=("--files",), more_env={"FAKE_MATERIALIZE_MS": "3000"}), time.monotonic()) for each in made]
    ends = {}
    until(lambda: ends.update({each.name: time.monotonic() for each, process, _ in started if process.poll() is not None and each.name not in ends}) or len(ends) == 2)
    for each, process, began in started:
        done = each.ended(process)
        case.say(f"{each.name} brought its files in {ends.get(each.name, time.monotonic()) - began:.1f} s")
        case.ends_well(f"the build of {each.name} with --files", done)
    case.known("the two brought their files at the same time", len(ends) == 2 and min(ends.values()) > max(began for *_, began in started) + 0.5, ends)
    for each in made:
        _, theirs, _ = case.nothing.of(each.files)
        other = differ(whole(each.tree), theirs)
        case.check(f"{each.name} holds what a build from nothing of its sources leaves", not other, short(other))
    case.sees(made[0])
    for each in made:
        case.quiet(each, "then")
    three = Checkout(case, "three", made[0].store)
    three.put(made[0].files)
    case.ends_well("a third checkout with the same sources and the store", three.build())
    case.same(three, "after it")


def many_checkouts(case, count=20):
    """So many checkouts with one store, each with another value of Plot.a, build at once: each adds records of the same modules
    to the store at the same time. Then each has to hold what a build from nothing of its sources leaves, and so has a new
    checkout of each version, which finds what it needs in the store."""
    made = [Checkout(case, f"c{n}", case.dir / "store") for n in range(1, count + 1)]
    for n, each in enumerate(made, 1):
        each.put(plot(a=n))
    with concurrent.futures.ThreadPoolExecutor(8) as pool:
        list(pool.map(case.nothing.of, [each.files for each in made]))
    started = [(each, each.start()) for each in made]
    most = until(lambda: sum(bool(each.compiling("Plot.Slow")) for each in made) > count // 2, while_=lambda: all(process.poll() is None for _, process in started))
    case.known(f"more than {count // 2} of them compile Plot.Slow at the same time", bool(most))
    for each, process in started:
        case.ends_well(f"the build of {each.name}", each.ended(process))
    for each in made:
        case.same(each, "after all")
    case.sees(made[0])
    compiled = 0
    for n in range(1, count + 1):
        new = Checkout(case, f"new-{n}", case.dir / "store")
        new.put(plot(a=n))
        done = new.build()
        compiled += len(done.ran)
        case.ends_well(f"a new checkout of version {n}", done)
        case.same(new, "after it")
    case.say(f"the new checkouts compiled {compiled} modules in all")


def late_files(case):
    """A late download. On a build service (else UNKNOWN), with the debug build for the stops. `dep` has native code and lies in the
    project's directory. The project's build of version 2 leaves the files of Dep.T on the service (LAKE_REMOTE_EXEC_LAZY=1). Then a
    build of it with --files takes what the notes say and is stopped right before it asks for the files. Meanwhile `dep`, with
    another store, makes version 3 on the service, with its own notes. Then the stopped build brings its files. No file of version 2
    may lie beside a note of version 3, after that and after the next build of `dep`."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    lazy = {"LAKE_REMOTE_EXEC_LAZY": "1"}
    project = Checkout(case, "project", case.dir / "store")
    dep = Checkout(case, "dep", case.dir / "store-dep", root=project.tree / "dep")
    olean = project.tree / "dep/.lake/build/lib/lean/Dep/T.olean"
    project.put(with_native(b=2))
    done = project.build(more_env=lazy)
    if not case.known("version 2 is built, and the files of Dep.T stay on the service", done.code == 0 and olean.with_suffix(".there").exists() and not olean.exists(), done.text[-600:]):
        return
    project.arm("files are brought")
    # One thread for each file that it brings, so that each takes what the notes say before any goes on
    first = project.start(held=True, more=("--files", "--jobs", "64"), more_env=lazy)
    if not case.known("the build with --files stopped before it asked for the files", until(lambda: project.reached("files are brought"), while_=lambda: first.poll() is None)):
        project.let_go("files are brought")
        project.ended(first)
        return
    dep.put(of_dep(with_native(b=3)))
    second = dep.start(more_env=lazy)
    if waits(dep, second):
        case.say("the build of dep waits for the locks that the build with --files holds; that one goes on first")
        project.let_go("files are brought")
        done, other = project.ended(first), dep.ended(second)
        case.ends_well("the build of dep with version 3", other)
    else:
        other = dep.ended(second)
        case.ends_well("the build of dep with version 3, while the other one is stopped", other)
        case.known("it compiled Dep.T", "Dep.T" in other.ran, other)
        project.let_go("files are brought")
        done = project.ended(first)
    case.say(f"the build with --files: {done}")
    for line in done.said(6) + [line for line in done.text.splitlines() if line.startswith("failed")]:
        case.say(f"   it says: {line[:400]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    no_other(case, project.tree, "after it", 3)
    case.ends_well("the next build of dep", dep.build(more_env=lazy))
    no_other(case, project.tree, "after that", 3)


def native_killed(case):
    """A native file beside the note of another version, after a kill. On a build service (else UNKNOWN). `dep` has native code and lies
    in the project's directory. The project's build of version 2 on the service leaves a note beside the place of the library of
    Dep.T (LAKE_REMOTE_EXEC_LAZY=1). Then `dep` builds version 3 here, with another store, and is killed right after its library came
    to its place (`test/reads/halt.c`). Then the project builds version 2 again: no library of another version may lie beside its
    note."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    if not case.known("`test/reads/halt.c` is built", (case.options.work / "halt.so").exists()):
        return
    lazy = {"LAKE_REMOTE_EXEC_LAZY": "1"}
    # Its builds keep the files on the service in each run, so the comparison brings them (`Checkout.outputs`)
    project = Checkout(case, "project", case.dir / "store", lazy=True)
    dep = Checkout(case, "dep", case.dir / "store-dep", root=project.tree / "dep", here=True)
    library = project.tree / "dep" / NATIVE["library"]
    note = library.with_name(library.name + ".there")
    project.put(with_native(b=2))
    done = project.build(more_env=lazy)
    if not case.known("version 2 is built, and a note lies beside the place of its library", done.code == 0 and note.exists(), done.text[-600:]):
        return
    dep.put(of_dep(with_native(b=3)))
    mark = case.dir / "mark"
    halt = {"LD_PRELOAD": str(case.options.work / "halt.so"), "HALT_MARK": str(mark), "HALT_CALL": "name"}
    halt |= {"HALT_PATH": f"*/{NATIVE['library']}", "HALT_DOES": "kill-after"}
    killed = dep.ended(dep.start(more_env=halt))
    case.say(f"the build of dep here with version 3: {killed}")
    if not case.known("it was killed right after its library came to its place", mark.exists() and killed.code == -signal.SIGKILL, killed):
        return
    case.say(f"then the library holds {versions_in(library)}, and its note is there: {note.exists()}")
    dep.put(of_dep(with_native(b=2)))
    case.ends_well("the project's next build of version 2", project.build(more_env=lazy))
    no_other(case, project.tree, "after it", 2)
    case.ends_well("the build after that", project.build(more_env=lazy))
    no_other(case, project.tree, "after that", 2)
    case.same(project, "then")
    native_files(case, project, 2)


def taken_note(case):
    """A build with --taken. On a build service (else UNKNOWN). Plot.A of version 2 is built with LAKE_REMOTE_EXEC_LAZY=1, so that its
    note says that its `.olean` stayed there. Then a build with --taken takes the files of version 3 from a checkout that built them
    here. After it no note may lie beside them, and the `.olean` is that of version 3."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    one = Checkout(case, "one", case.dir / "store")
    other = Checkout(case, "other", case.dir / "store-other", here=True)
    olean = one.tree / ".lake/build/lib/lean/Plot/A.olean"
    note = olean.with_suffix(".there")
    one.put(plot(a=2))
    done = one.build(more_env={"LAKE_REMOTE_EXEC_LAZY": "1"})
    if not case.known("version 2 is built, and its files stay on the service", done.code == 0 and note.exists(), done.text[-600:]):
        return
    other.put(plot(a=3))
    done = other.build()
    if not case.known("the other checkout built version 3 here", done.code == 0, done.text[-600:]):
        return
    one.put(plot(a=3))
    taken = one.build(more=("--taken", str(other.tree)))
    case.ends_well("the build that takes the files of version 3", taken)
    case.known("it took Plot.A", "Plot.A" in taken.ran, taken)
    case.check("after it, no note lies beside the files of Plot.A", not note.exists())
    theirs = other.tree / olean.relative_to(one.tree)
    case.check("the `.olean` of Plot.A is that of version 3", olean.exists() and olean.read_bytes() == theirs.read_bytes())


def side_by_side(case, rounds=20, mixed=None):
    """Two builds of two versions of one dependency side by side, `rounds` times. `dep` lies in the project's directory, and the two
    have one store, which holds both versions of Dep.B. In each round the project's build starts with one version of Dep.B and
    another Plot.Slow and Plot.Edited. While it compiles Plot.Slow, the sources of `dep` become the other version, the build of
    `dep` puts that back, and the sources are those that the project's build read again, as in `native-shared`. On a build service
    `dep` has the files here (LAKE_REMOTE_EXEC_LAZY=0), and the project as the run says. With `mixed` (on a build service, else
    UNKNOWN) one of them builds here and the other on the service with LAKE_REMOTE_EXEC_LAZY=1: the project here with "here", `dep`
    here with "there". Both have to end well in each round, or fail only for a module whose source changed after its header was
    read, which the case does; after the project's next build, which puts its own version back, it has to hold what a build from
    nothing of its sources leaves."""
    service = bool(case.options.service.get("LAKE_REMOTE_EXEC"))
    if mixed and not case.known("the project builds on a build service", service):
        return
    mode = (lambda lazy: {"LAKE_REMOTE_EXEC_LAZY": lazy}) if service else (lambda lazy: {})
    # The comparison brings the files of the service where the project keeps them there (`Checkout.outputs`)
    ours, theirs = (mode("1" if case.options.lazy else "0"), mode("0")) if not mixed else ({}, {})
    here = {"project": mixed == "here", "dep": mixed == "there"}
    lazy = {name: True if mixed and not here[name] else None for name in here}
    project = Checkout(case, "project", case.dir / "store", here=here["project"], lazy=lazy["project"])
    dep = Checkout(case, "dep", case.dir / "store", root=project.tree / "dep", here=here["dep"], lazy=lazy["dep"])
    for b in (2, 3):
        project.put(with_dep(b=b))
        dep.files = of_dep(project.files)
        for each, env in ((project, ours), (dep, theirs)):
            done = each.build(more_env=env)
            if not case.known(f"the {each.name} of version {b} is built before the rounds", done.code == 0, done.text[-600:]):
                return
    bad, wrong, changed, apart = [], [], [], 0
    for n in range(rounds):
        a, b = (2, 3) if n % 2 == 0 else (3, 2)
        project.put(with_dep(b=a, slow=f"-- {n}\n", edited=f"-- {n}\n"))
        first = project.start(more_env=ours)
        stage = until(lambda: project.compiling("Plot.Slow"), while_=lambda first=first: first.poll() is None)
        dep.put(of_dep(with_dep(b=b)))
        other = dep.build(more_env=theirs)
        dep.put(of_dep(with_dep(b=a)))
        alone = first.poll() is not None
        done = project.ended(first)
        apart += stage is None or alone
        case.say(f"round {n + 1}: the project with version {a}: {done}; dep with version {b}: {other}; side by side: {not (stage is None or alone)}")
        for who, one in (("the project", done), ("dep", other)):
            if one.code != 0:
                failed = [line for line in one.text.splitlines() if line.startswith("failed")]
                # The case changes the sources of dep while the project builds. Where the project decides again then, a module
                # can read another text than its header had: a build that names that, and nothing else, did right.
                if failed and all(SOURCE_CHANGED in line for line in failed):
                    changed.append(f"round {n + 1}, {who}: {' | '.join(failed)[:300]}")
                    continue
                bad.append(f"round {n + 1}, {who}: {' | '.join(failed or one.text.splitlines()[-2:])[:300]}")
        again = project.build(more_env=ours)
        if again.code != 0:
            bad.append(f"round {n + 1}, the project's next build: {again}")
        elif not case.same(project, f"round {n + 1}, after the project's next build"):
            wrong.append(n + 1)
    for line in bad[:6]:
        case.say(f"   {line}")
    for line in changed:
        case.say(f"   a source changed while it compiled, and it says so: {line}")
    case.known("in each round the build of dep ran while the project's compiled Plot.Slow", apart == 0, f"{apart} rounds not")
    case.check(f"in each of {rounds} rounds both builds end well", not bad, f"{len(bad)} failed")
    case.say(f"rounds in which the project did not hold its own version: {wrong}")
    case.quiet(project, "then")


def note_adopted(case):
    """A note comes between the put-back and the look that holds it as this run's own. On a build service (else UNKNOWN), with the
    debug build for the stops. `dep` lies in the project's directory and has another store. The project's build of version 3 has
    the files of Dep.B here (LAKE_REMOTE_EXEC_LAZY=0). Then `dep` compiles version 2 with LAKE_REMOTE_EXEC_LAZY=1 and is stopped
    right before its note comes to its place. Dep.B is version 3 again and Plot.Edited changes: the project's build puts Dep.B back
    and is stopped right after that. Then the build of `dep` puts its note there and is killed right after it
    (`test/reads/halt.c`), and the project's build goes on. Then each next build, and a third checkout that takes all from the
    store, have to hold what a build from nothing of its sources leaves."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    if not case.known("`test/reads/halt.c` is built", (case.options.work / "halt.so").exists()):
        return
    eager, lazy = {"LAKE_REMOTE_EXEC_LAZY": "0"}, {"LAKE_REMOTE_EXEC_LAZY": "1"}
    project = Checkout(case, "project", case.dir / "store")
    dep = Checkout(case, "dep", case.dir / "store-dep", root=project.tree / "dep")
    note = project.tree / "dep/.lake/build/lib/lean/Dep/B.there"
    project.put(with_dep(b=3))
    done = project.build(more_env=eager)
    if not case.known("version 3 is built, with the files of Dep.B here", done.code == 0 and not note.exists(), done.text[-600:]):
        return
    project.put(with_dep(b=2))
    dep.files = of_dep(project.files)
    mark = case.dir / "mark"
    halt = {"LD_PRELOAD": str(case.options.work / "halt.so"), "HALT_MARK": str(mark), "HALT_CALL": "name"}
    halt |= {"HALT_PATH": f"*/{note.relative_to(project.tree)}", "HALT_DOES": "kill-after"}
    dep.arm("a note goes to its place")
    second, first = dep.start(held=True, more_env=lazy | halt), None

    def go_on():
        dep.let_go("a note goes to its place")
        project.let_go("a result came back")
        for each, process in ((dep, second), (project, first)):
            if process:
                each.ended(process)

    if not case.known("the build of dep stopped right before its note came to its place", until(lambda: dep.reached("a note goes to its place"), while_=lambda: second.poll() is None)):
        go_on()
        return
    project.put(with_dep(b=3, edited="-- 2\n"))
    dep.files = of_dep(project.files)
    project.arm("a result came back")
    first = project.start(held=True, more_env=eager)
    if waits(project, first, "a result came back"):
        case.say("the project's build waits for the lock that the build of dep holds; that one goes on first")
        go_on()
        done = project.ended(first)
        case.say(f"the project's build: {done}")
        case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
        adopted_end(case, project, with_dep(b=2, edited="-- 2\n"), eager)
        return
    if not case.known("the project's build stopped right after it put Dep.B back", until(lambda: project.reached("a result came back"), while_=lambda: first.poll() is None)):
        go_on()
        return
    dep.let_go("a note goes to its place")
    killed = dep.ended(second)
    case.say(f"the build of dep: {killed}")
    if not case.known("it was killed right after its note came to its place", mark.exists() and killed.code == -signal.SIGKILL and note.exists(), killed):
        go_on()
        return
    project.let_go("a result came back")
    done = project.ended(first)
    case.say(f"the project's build: {done}")
    for line in done.said(6) + [line for line in done.text.splitlines() if line.startswith("failed")]:
        case.say(f"   it says: {line[:400]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    case.known("it compiled Plot.Edited", "Plot.Edited" in done.ran, done)
    adopted_end(case, project, with_dep(b=2, edited="-- 2\n"), eager)


def adopted_end(case, project, other, env):
    """What each next build, and a third checkout with the store, have to hold, with the control of the other version."""
    case.ends_well("the project's next build", project.build(more_env=env))
    case.same(project, "after it")
    case.sees(project)
    case.quiet(project, "then")
    three = Checkout(case, "three", project.store)
    three.put(project.files)
    case.ends_well("a third checkout with the same sources and the store", three.build(more_env=env))
    case.same(three, "after it")
    case.sees_other(project, "Plot.Edited", other)


def olean_adopted(case):
    """The same with an `.olean`, which a build here writes. `dep` lies in the project's directory and has another store; it builds
    here. The project's build of version 3 has the files of Dep.B here (on a build service with LAKE_REMOTE_EXEC_LAZY=0). Then `dep`
    compiles version 2 and is stopped right before its `.olean` comes to its place, after the old files went (`test/reads/halt.c`).
    Dep.B is version 3 again and Plot.Edited changes: the project's build puts Dep.B back and is stopped right after that, with the
    debug build. Then the build of `dep` puts its `.olean` there and is killed right after it, and the project's build goes on.
    Then each next build, and a third checkout with the store, have to hold what a build from nothing of its sources leaves."""
    if not case.known("`test/reads/halt.c` is built", (case.options.work / "halt.so").exists()):
        return
    eager = {"LAKE_REMOTE_EXEC_LAZY": "0"} if case.options.service.get("LAKE_REMOTE_EXEC") else {}
    project = Checkout(case, "project", case.dir / "store")
    dep = Checkout(case, "dep", case.dir / "store-dep", root=project.tree / "dep", here=True)
    olean = project.tree / "dep/.lake/build/lib/lean/Dep/B.olean"
    project.put(with_dep(b=3))
    done = project.build(more_env=eager)
    if not case.known("version 3 is built, with the files of Dep.B here", done.code == 0 and olean.exists(), done.text[-600:]):
        return
    ours = olean.read_bytes()
    project.put(with_dep(b=2))
    dep.files = of_dep(project.files)
    mark, go = case.dir / "mark", case.dir / "mark.go"
    halt = {"LD_PRELOAD": str(case.options.work / "halt.so"), "HALT_MARK": str(mark), "HALT_CALL": "name"}
    halt |= {"HALT_PATH": f"*/{olean.relative_to(project.tree)}", "HALT_DOES": "wait-before"}
    dep.arm("one file is in place")
    second, first = dep.start(held=True, more_env=halt), None

    def go_on():
        go.touch()
        dep.let_go("one file is in place")
        project.let_go("a result came back")
        for each, process in ((dep, second), (project, first)):
            if process:
                each.ended(process)

    if not case.known("the build of dep stopped right before its `.olean` came to its place", until(mark.exists, while_=lambda: second.poll() is None)):
        go_on()
        return
    project.put(with_dep(b=3, edited="-- 2\n"))
    dep.files = of_dep(project.files)
    project.arm("a result came back")
    first = project.start(held=True, more_env=eager)
    if waits(project, first, "a result came back"):
        case.say("the project's build waits for the lock that the build of dep holds; that one goes on first")
        go_on()
        done = project.ended(first)
        case.say(f"the project's build: {done}")
        case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
        adopted_end(case, project, with_dep(b=2, edited="-- 2\n"), eager)
        return
    if not case.known("the project's build stopped right after it put Dep.B back", until(lambda: project.reached("a result came back"), while_=lambda: first.poll() is None)):
        go_on()
        return
    case.say(f"then the `.olean` of version 3 is back: {olean.exists() and olean.read_bytes() == ours}")
    go.touch()
    if not case.known("the build of dep put its `.olean` in place", until(lambda: dep.reached("one file is in place"), while_=lambda: second.poll() is None)):
        go_on()
        return
    killed = dep.ended(second, kill=True)
    case.say(f"the build of dep, killed: {killed}; the `.olean` is of version 3: {olean.exists() and olean.read_bytes() == ours}")
    project.let_go("a result came back")
    done = project.ended(first)
    case.say(f"the project's build: {done}")
    for line in done.said(6) + [line for line in done.text.splitlines() if line.startswith("failed")]:
        case.say(f"   it says: {line[:400]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    case.known("it compiled Plot.Edited", "Plot.Edited" in done.ran, done)
    adopted_end(case, project, with_dep(b=2, edited="-- 2\n"), eager)


def note_gone(case):
    """A note that goes between the read of the digests and the look at it. On a build service (else UNKNOWN), with the debug build for
    the stops. Plot.A of version 2 is built with LAKE_REMOTE_EXEC_LAZY=1, and its note is kept aside; then version 3 with
    LAKE_REMOTE_EXEC_LAZY=0, so that its files are here. Plot.Say changes: the build keeps Plot.A and is stopped right before it
    compiles Plot.Say. Then the note of version 2 lies beside the files of Plot.A, as a build that was killed leaves it; the build goes
    on until it took the digests of Plot.A, and is stopped there. Then the note goes, as another build takes it away (here the case
    does that), and the build goes on. Plot.Say has to say version 3, then and in a third checkout that takes all from the store."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    eager = {"LAKE_REMOTE_EXEC_LAZY": "0"}
    one = Checkout(case, "one", case.dir / "store")
    olean = one.tree / ".lake/build/lib/lean/Plot/A.olean"
    note = olean.with_suffix(".there")
    one.put(plot(a=2))
    done = one.build(more_env={"LAKE_REMOTE_EXEC_LAZY": "1"})
    if not case.known("version 2 is built, and its files stay on the service", done.code == 0 and note.exists(), done.text[-600:]):
        return
    saved = note.read_bytes()
    one.put(plot(a=3))
    done = one.build(more_env=eager)
    if not case.known("version 3 is built, and its files come here", done.code == 0 and olean.exists() and not note.exists(), done.text[-600:]):
        return
    one.put(plot(a=3, say="-- changed\n"))
    one.arm("a compile is started")
    one.arm("digests are taken")
    first = one.start(held=True, more_env=eager)

    def go_on():
        one.let_go("a compile is started")
        one.let_go("digests are taken")
        return one.ended(first)

    if not case.known("the build stopped before it compiled", until(lambda: one.reached("a compile is started"), while_=lambda: first.poll() is None)):
        go_on()
        return
    note.write_bytes(saved)
    one.let_go("a compile is started")
    if not case.known("the build took the digests of Plot.A", until(lambda: one.reached("digests are taken"), while_=lambda: first.poll() is None)):
        go_on()
        return
    note.unlink(missing_ok=True)
    done = go_on()
    case.say(f"the build: {done}")
    for line in done.said(6) + [line for line in done.text.splitlines() if line.startswith("failed")]:
        case.say(f"   it says: {line[:400]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    case.known("it compiled Plot.Say, and not Plot.A", "Plot.Say" in done.ran and "Plot.A" not in done.ran, done)
    case.ends_well("the next build", one.build(more_env=eager))
    case.same(one, "after it")
    case.sees(one)
    case.quiet(one, "then")
    three = Checkout(case, "three", one.store)
    three.put(one.files)
    case.ends_well("a third checkout with the same sources and the store", three.build(more_env=eager))
    case.same(three, "after it")
    case.sees_other(one, "Plot.Say", plot(a=2, say="-- changed\n"))


def upload_changed(case):
    """A file that the service gets from here, whose bytes change after its digest was taken. On a build service (else UNKNOWN), with
    the debug build for the stops and --blobs. Plot.A, with a value that no other case has, is built with LAKE_REMOTE_EXEC_LAZY=0, so
    that its files are here; then the service loses its `.olean`. Plot.Say changes: its compile finds the `.olean` of Plot.A missing
    there and names the file here, and is stopped right after that. Then the file gets other bytes of the same size. The service may
    not keep these bytes under the digest of the others, and Plot.Say has to say that value."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    if not case.known("the files of the build service are given (--blobs)", case.options.blobs is not None):
        return
    eager = {"LAKE_REMOTE_EXEC_LAZY": "0"}
    one = Checkout(case, "one", case.dir / "store")
    olean = one.tree / ".lake/build/lib/lean/Plot/A.olean"
    value = 1000 + secrets.randbelow(10**9)
    one.put(plot(a=value))
    done = one.build(more_env=eager)
    if not case.known("Plot.A is built, and its files are here", done.code == 0 and olean.exists(), done.text[-600:]):
        return
    ours = olean.read_bytes()
    digest = hashlib.sha256(ours).hexdigest()
    lost = [file for file in case.options.blobs.rglob(f"*{digest}*") if file.is_file()]
    for file in lost:
        file.unlink()
    if not case.known("the service lost the `.olean` of Plot.A", bool(lost)):
        return
    one.put(plot(a=value, say="-- changed\n"))
    one.arm("files are listed")
    first = one.start(held=True, more_env=eager)
    listed = until(lambda: one.reached("files are listed"), while_=lambda: first.poll() is None)
    if listed:
        # Other bytes of the same size: the same digest names them by their size alone
        olean.write_bytes(bytes(byte ^ 0xFF for byte in ours[:64]) + ours[64:])
    one.let_go("files are listed")
    done = one.ended(first)
    olean.write_bytes(ours)
    case.say(f"the build: {done}")
    for line in done.said(6) + [line for line in done.text.splitlines() if line.startswith("failed")]:
        case.say(f"   it says: {line[:400]}")
    if not case.known("the compile named the `.olean` of Plot.A by its path, and was stopped there", listed):
        return
    kept = [file for file in case.options.blobs.rglob(f"*{digest}*") if file.is_file()]
    other = [str(file) for file in kept if hashlib.sha256(file.read_bytes()).hexdigest() != digest]
    case.say(f"then the service has {len(kept)} files by that digest")
    case.check("the service keeps no other bytes under the digest of the `.olean`", not other, other)
    planted = case.options.blobs / f"control-{digest}"
    planted.write_bytes(b"other bytes")
    try:
        found = [file for file in case.options.blobs.rglob(f"*{digest}*") if file.is_file() and hashlib.sha256(file.read_bytes()).hexdigest() != digest]
        case.known("the control: other bytes under that digest are found", planted in found)
    finally:
        planted.unlink()
    case.check("the build ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    case.ends_well("the next build", one.build(more_env=eager))
    case.same(one, "after it")


def kept_import_held(case):
    """An import that a build kept, whose `.olean` another build replaces and whose lock it holds while the first build compiles
    the importers here, as Lake's publication of a module does; here the case does that. The project of version 2 keeps Dep.B and
    is stopped before its first compile. Then the `.olean` of version 3 comes to its place under the lock of Dep.B, and the
    project goes on with 2 jobs, so that its 12 importers of Dep.B start one after the other. The case frees the lock once the
    build ended, or after WAITS seconds. No importer may compile with the `.olean` of version 3: each file and message has to be
    what a build from nothing of version 2 leaves, after that build and after the next one."""
    project = Checkout(case, "project", case.dir / "store", here=True)
    olean = project.tree / "dep/.lake/build/lib/lean/Dep/B.olean"
    lock = project.tree / "dep/.lake/build/stage/Dep.B.lock"
    project.put(with_importers(b=3))
    done = project.build()
    if not case.known("version 3 is built", done.code == 0 and olean.exists(), done.text[-600:]):
        return
    theirs = olean.read_bytes()
    project.put(with_importers(b=2))
    done = project.build()
    if not case.known("version 2 is built, with another `.olean` of Dep.B", done.code == 0 and olean.read_bytes() != theirs, done.text[-600:]):
        return
    project.put(with_importers(b=2, edited="-- 2\n"))
    project.arm("a compile is started")
    first = project.start(held=True, more=("--jobs", "2"))
    lock.parent.mkdir(parents=True, exist_ok=True)
    with lock.open("a") as holder:
        if not case.known("the project's build kept Dep.B and stopped before its first compile", until(lambda: project.reached("a compile is started"), while_=lambda: first.poll() is None)):
            project.let_go("a compile is started")
            project.ended(first)
            return
        fcntl.flock(holder, fcntl.LOCK_EX)
        other = olean.with_name(olean.name + ".other")
        other.write_bytes(theirs)
        other.replace(olean)
        project.let_go("a compile is started")
        waited = not until(lambda: first.poll() is not None, seconds=WAITS)
        case.say(f"the project's build waited for the lock of Dep.B: {waited}")
        fcntl.flock(holder, fcntl.LOCK_UN)
    done = project.ended(first)
    case.say(f"the project's build: {done}")
    for line in done.said(6) + [line for line in done.text.splitlines() if line.startswith("failed")]:
        case.say(f"   it says: {line[:400]}")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    case.same(project, "after it")
    case.ends_well("the project's next build", project.build())
    case.same(project, "after that")
    case.sees(project)


def import_gone(case):
    """An import goes right before a compile here reads it. On a build service (else UNKNOWN), with the debug build for the stops.
    `dep` lies in the project's directory and has the same store. The project builds here, and `dep` on the service with
    LAKE_REMOTE_EXEC_LAZY=1, where its result of Dep.B keeps the `.olean` there. Dep.B changes. The build of `dep` compiles it and
    is stopped right before its files go to their places. Then the project's build compiles Dep.B here and is stopped right before
    `lean` starts for a module that imports it. The build of `dep` goes on, which takes the `.olean` of Dep.B away here, and then
    the project's build. Where the project's build waits for the build of `dep` instead, that goes on after 20 seconds. Both have
    to end well, and after the project's next build it has to hold what a build from nothing of its sources leaves."""
    if not case.known("the project builds on a build service", bool(case.options.service.get("LAKE_REMOTE_EXEC"))):
        return
    project = Checkout(case, "project", case.dir / "store", here=True)
    dep = Checkout(case, "dep", case.dir / "store", root=project.tree / "dep", lazy=True)
    olean = project.tree / "dep/.lake/build/lib/lean/Dep/B.olean"
    project.put(with_dep(b=2))
    dep.files = of_dep(project.files)
    for each in (project, dep):
        done = each.build()
        if not case.known(f"the {each.name} is built before the race", done.code == 0, done.text[-600:]):
            return
    project.put(with_dep(b=3, edited="-- gone\n"))
    dep.files = of_dep(project.files)
    dep.arm("files are staged")
    second = dep.start(held=True)
    if not case.known("the build of dep compiles Dep.B", until(lambda: dep.reached("files are staged"), while_=lambda: second.poll() is None)):
        dep.let_go("files are staged")
        case.say(f"the build of dep: {dep.ended(second)}")
        return
    # The first `lean` of the project's build is that of Dep.B, and the next one that of a module that imports it
    project.arm("lean starts")
    first = project.start(held=True)
    own = until(lambda: project.reached("lean starts"), seconds=20, while_=lambda: first.poll() is None)
    stopped = None
    if own:
        # The hold looks each millisecond, and the `lean` of Dep.B runs longer than this
        project.let_go("lean starts")
        time.sleep(0.03)
        project.arm("lean starts")
        stopped = until(lambda: project.reached("lean starts"), seconds=30, while_=lambda: first.poll() is None)
    dep.let_go("files are staged")
    # Under Lake's locks dep can wait for the lock of the project's Dep.B, until the project's engine lets it go
    is_waiting = bool(stopped) and waits(dep, second)
    if is_waiting:
        case.say("the build of dep waits for the lock that the project's build holds; that one goes on first")
        project.let_go("lean starts")
    other = dep.ended(second)
    is_gone = bool(stopped) and not is_waiting and not olean.exists()
    project.let_go("lean starts")
    done = project.ended(first)
    case.say(f"the build of dep: {other}")
    case.say(f"the project's build: {done}")
    for line in done.said(6):
        case.say(f"   it says: {line[:300]}")
    if not own:
        case.say("the project's build waited for the build of dep")
    elif is_waiting:
        pass
    elif not case.known(
        "the project's build was stopped right before `lean` starts for an importer, and the `.olean` of Dep.B went meanwhile", is_gone, f"stopped: {bool(stopped)}, the .olean: {olean.exists()}"
    ):
        return
    case.ends_well("the build of dep", other)
    case.check("the project's build ends well", done.code == 0, done.text[-600:])
    case.ends_well("the project's next build", project.build())
    case.same(project, "after it")
    case.sees(project)


CASES = {
    "same-checkout": same_checkout,
    "two-checkouts": two_checkouts,
    "killed-compiling": lambda case: killed(case, "compiling"),
    "killed-placing": lambda case: killed(case, "placing"),
    "killed-ran": lambda case: killed(case, "ran"),
    "two-versions": lambda case: two_versions(case, kill=False),
    "two-versions-killed": lambda case: two_versions(case, kill=True),
    "shared-dependency": lambda case: shared_dependency(case, back=False),
    "shared-dependency-back": lambda case: shared_dependency(case, back=True),
    "two-versions-modules": lambda case: two_versions(case, kill=False, sources=plot_modules),
    "two-versions-modules-killed": lambda case: two_versions(case, kill=True, sources=plot_modules),
    "shared-dependency-modules": lambda case: shared_dependency(case, back=False, sources=with_dep_modules, changes="Dep.K"),
    "shared-dependency-many": lambda case: shared_dependency(case, back=False, sources=with_dep_modules, changes="Dep.K", many=12),
    "native-shared": lambda case: native_shared(case, "object"),
    "native-shared-library": lambda case: native_shared(case, "library"),
    "service-and-here": lambda case: service_and_here(case, "library"),
    "service-and-here-module": lambda case: service_and_here(case, "module"),
    "stale-note": lambda case: stale_note(case, kill=False),
    "stale-note-cleared": lambda case: stale_note(case, kill="before"),
    "stale-note-half": lambda case: stale_note(case, kill="after"),
    "note-taken": note_taken,
    "note-late": note_late,
    "back-kept": back_kept,
    "handed-state": handed_state,
    "handed-state-before": lambda case: handed_state(case, before=True),
    "handed-state-member": lambda case: handed_state(case, before=True, member=True),
    "bring-at-once": bring_at_once,
    "many-checkouts": many_checkouts,
    "late-files": late_files,
    "native-killed": native_killed,
    "taken-note": taken_note,
    "side-by-side": side_by_side,
    "side-by-side-here": lambda case: side_by_side(case, mixed="here"),
    "side-by-side-there": lambda case: side_by_side(case, mixed="there"),
    "note-adopted": note_adopted,
    "olean-adopted": olean_adopted,
    "note-gone": note_gone,
    "upload-changed": upload_changed,
    "import-gone": import_gone,
    "kept-import-held": kept_import_held,
}


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", type=pathlib.Path, required=True)
    parser.add_argument("--toolchain", type=pathlib.Path, required=True)
    parser.add_argument("--program", required=True)
    parser.add_argument("--holds", help="a leanplug with debug assertions, for the cases that stop it")
    parser.add_argument("--with", action="append", default=[], dest="more", metavar="NAME=VALUE")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=4)
    parser.add_argument("--blobs", type=lambda path: pathlib.Path(path).resolve(), help="the directory in which the build service keeps its files")
    parser.add_argument("cases", nargs="*", default=list(CASES))
    options = parser.parse_args()
    if unknown := [case for case in options.cases if case not in CASES]:
        parser.error(f"no such case: {', '.join(unknown)}")
    options.work, options.toolchain = options.work.resolve(), options.toolchain.resolve()
    options.holds = options.holds or options.program
    options.service = dict(pair.split("=", 1) for pair in options.more)
    options.lazy = options.service.get("LAKE_REMOTE_EXEC_LAZY") == "1" and bool(options.service.get("LAKE_REMOTE_EXEC"))
    shutil.rmtree(options.work, ignore_errors=True)
    options.work.mkdir(parents=True)
    if any(name.startswith(("native-shared", "service-and-here", "stale-note-cleared", "stale-note-half", "native-killed", "note-adopted", "olean-adopted")) for name in options.cases):
        subprocess.run(["cc", "-O1", "-shared", "-fPIC", "-o", options.work / "halt.so", HERE / "test/reads/halt.c"], check=True)
    nothing = Nothing(options)
    where = "on the build service" + (" with the files left there" if options.lazy else "") if options.service.get("LAKE_REMOTE_EXEC") else "here"
    print(f"the modules compile {where}", flush=True)
    printing = threading.Lock()

    def run(name):
        case = Case(options, name, nothing)
        began = time.monotonic()
        try:
            CASES[name](case)
        except Exception as error:  # noqa: BLE001 -- a case that broke says so, and the others go on
            case.known("the case ran to its end", False, repr(error))
        with printing:
            print(f"== {name} ({time.monotonic() - began:.0f} s)")
            print("\n".join(case.lines), flush=True)
        return case

    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        cases = list(pool.map(run, options.cases))
    print("== summary")
    for case in cases:
        if case.fails or case.unknown:
            print(f"{'FAIL' if case.fails else 'UNKNOWN'} {case.name}: {'; '.join(case.fails + case.unknown)}")
    failed, unknown = sum(bool(case.fails) for case in cases), sum(bool(case.unknown) and not case.fails for case in cases)
    print(f"{len(cases)} cases, {failed} failed, {unknown} unknown")
    return 1 if failed else 2 if unknown else 0


if __name__ == "__main__":
    sys.exit(main())
