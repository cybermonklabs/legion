#!/usr/bin/env python3
"""Changes of what a build rests on beside the text of the project's modules, each held against a build from nothing.

    surroundings.py --work DIR --toolchain DIR --program NAME=COMMAND [--control NAME=COMMAND] [--faults COMMAND] [--lake lake]
        [--copy-toolchain] [CASE...]

These are files that a compile looks for, the environment, the libraries and packages of the lakefile, files of the build
directory that somebody else changed, a build that is killed, sources that change while they compile, and where a compile runs out
of heartbeats. `run_edits.py` has the other edits of sources, and `toolchain.py` what happens to files of the toolchain. With
`--copy-toolchain` one case more lets the toolchain and the sources change in turn, in a copy of the toolchain, about 4 GB.

After each change every program builds once more. A program is right when

- each module that it says it has is, in every file and message, what a build from nothing gives now,
- it has no module that a build from nothing does not give,
- and it has all that one gives, and ends well where that one does, or says why not. Where that is the case's `says`, it is a
  project of which `leanplug` does not build all, and that is listed by itself.

A case can also name modules that must compile in each build, since nobody can tell whether what they read is the same, and
modules that must be kept after a change. Access rights do not bind root, so the cases about them are not judged when it runs this:
they say UNKNOWN, and the run does not count as good.

COMMAND of `--faults` is the program that `faults.py` made. Each case that names faults is done with each of them too, and has to
find it: a case that no fault makes fail shows nothing where it passes.
"""

import argparse
import concurrent.futures
import dataclasses
import json
import os
import pathlib
import queue
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time

import faults
import rights
import toolchain
from run_edits import LAKE, LIMIT, Lane, Program, built, by_module, named

TOML = 'name = "garden"\ndefaultTargets = ["Garden"]\n'
LIB = '\n[[lean_lib]]\nname = "Garden"\n'
NOTES = '[[input_file]]\nname = "paper"\npath = "notes.txt"\n'
A, B = "def Garden.a : Nat := 1\n", "import Garden.A\n\ndef Garden.b : Nat := Garden.a + 1\n\ntheorem Garden.b_eq : Garden.b = Garden.a + 1 := rfl\n"
WITH = "import Lean.Elab.Command\n\nrun_cmd do\n  "
SAY = 'Lean.logInfo m!"{{{}}}"\n'.format
MANY = "import {}\n".format


def files(**more):
    """The sources of a small project: `Garden`, which imports `Garden.B`, which imports `Garden.A`, and what a case adds."""
    given = {name.replace("__", "/"): text for name, text in more.items()}
    looks = [name[: -len(".lean")].replace("/", ".") for name in given if name.startswith("Garden/") and name not in ("Garden/A.lean", "Garden/B.lean")]
    return {"lakefile.toml": TOML + LIB, "Garden.lean": "import Garden.B\n" + "".join(map(MANY, looks)), "Garden/A.lean": A, "Garden/B.lean": B} | given


def look(act):
    return {"Garden/Look.lean": WITH + act}


def write(path, text):
    def step(one):
        file = one.tree / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_bytes(text if isinstance(text, bytes) else text.encode())

    return step


def writes(files):
    return [write(path, text) for path, text in files.items()]


def remove(path):
    return lambda one: (one.tree / path).unlink(missing_ok=True)


def link(path, to):
    def step(one):
        (one.tree / path).unlink(missing_ok=True)
        (one.tree / path).symlink_to(to)

    return step


def hard_link(there, new):
    """Another name of the file that is there, where that name is not there yet."""

    def step(one):
        if (one.tree / there).exists() and not (one.tree / new).exists():
            (one.tree / new).parent.mkdir(parents=True, exist_ok=True)
            os.link(one.tree / there, one.tree / new)

    return step


def also(*steps):
    return lambda one: [step(one) for step in steps]


def compiled(path, text):
    """Puts the `.olean` of this source there, which no package has."""

    def step(one):
        write(path, "")(one)
        with tempfile.TemporaryDirectory() as there:
            source = pathlib.Path(there) / "Seed.lean"
            source.write_text(text)
            subprocess.run([one.builds.toolchain / "bin/lean", "-o", one.tree / path, source], check=True, cwd=there, stdout=subprocess.DEVNULL)

    return step


def setting(name, value):
    return lambda one: one.set.__setitem__(name, value)


def mode(path, bits):
    return lambda one: (one.tree / path).chmod(bits)


def elsewhere(*steps):
    """Goes on in a copy of the checkout, which has the same store, and does these steps in the checkout that it had."""

    def step(one):
        copy = one.dir / "elsewhere"
        shutil.copytree(one.tree, copy, symlinks=True, ignore=shutil.ignore_patterns(".lake"))
        for each in steps:
            each(one)
        one.tree = copy

    return step


def rights_bind(where):
    """Whether a file that nobody may read can not be read here. Root reads it."""
    with tempfile.NamedTemporaryFile(dir=where) as file:
        os.chmod(file.name, 0)
        try:
            open(file.name).close()
        except PermissionError:
            return True
        return False


def nothing(one):
    pass


def forget(one):
    """Takes away all that builds left beside the sources."""
    for place in (one.tree / ".lake", one.store, one.cache):
        shutil.rmtree(place, ignore_errors=True)


def same_time(path, old, new):
    """Another text of the same size, with the times that the file had."""

    def step(one):
        file = one.tree / path
        stamp, text = file.stat(), file.read_text()
        assert old in text and len(old) == len(new)
        file.write_text(text.replace(old, new))
        os.utime(file, ns=(stamp.st_atime_ns, stamp.st_mtime_ns))

    return step


def in_build(change, *parts, module="Garden/A"):
    """Changes files of a module that a build made. A build from nothing has none that somebody changed."""

    def step(one):
        if one.name == "nothing":
            return
        build = one.tree / ".lake/build"
        found = [file for part in parts for file in build.glob(f"*/**/{module}{part}") if file.relative_to(build).parts[0] in ("lib", "ir")]
        assert found, f"no file {module} with {parts}"
        for file in found:
            # a program can have left it as an earlier change made it
            if not os.access(file, os.R_OK):
                file.chmod(0o644)
            whole = file.read_bytes()
            file.unlink()
            if change == "half":
                file.write_bytes(whole[: len(whole) // 2])
            elif change == "other":
                file.write_bytes(whole[:-1] + bytes([whole[-1] ^ 1]))
            elif change in RIGHTS:
                file.write_bytes(whole)
                file.chmod(RIGHTS[change])

    return step


# what `in_build` leaves of the rights to a file whose content stays
RIGHTS = {"shut": 0o000, "read-only": 0o444}


def build_directory(bits, module="Garden/A"):
    """Changes the rights to the directories that hold the files of a module that a build made."""

    def step(one):
        if one.name != "nothing":
            for file in list((one.tree / ".lake/build").glob(f"*/**/{module}.*")):
                file.parent.chmod(bits)

    return step


def begin(one):
    """Starts the program, for a case that does something while it runs."""
    fields = {"root": one.tree, "store": one.store, "cache": one.cache, "jobs": one.jobs}
    env = one.builds.env | {"LAKE_CACHE_DIR": str(one.cache)} | one.set
    return subprocess.Popen([*one.builds.wrap, *(word.format(**fields) for word in one.words)], cwd=one.tree, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def stages(one, module):
    """The directories in which `leanplug` compiles this module. One that was killed leaves them."""
    return set((one.tree / ".lake/build").glob(f"*/{module}.*"))


def wait_for(one, module, before, seconds=60):
    """Until the compile of this module has begun."""
    until = time.monotonic() + seconds
    while time.monotonic() < until:
        if stages(one, module) - before:
            time.sleep(1)
            return
        time.sleep(0.02)
    raise RuntimeError(f"{module} did not begin to compile")


def during(module, *steps, kill=False, after=0):
    """Builds, and does these steps, or kills the program, while this module compiles, so many seconds later. Then what a compile
    left is gone too."""

    def step(one):
        if one.name == "nothing":
            for each in steps:
                each(one)
            return
        before = stages(one, module)
        running = begin(one)
        try:
            wait_for(one, module, before)
            time.sleep(after)
            if kill:
                running.send_signal(signal.SIGKILL)
            for each in steps:
                each(one)
        finally:
            running.wait()

    return step


def twice(one):
    if one.name != "nothing":
        for running in [begin(one), begin(one)]:
            running.wait()


# what holds nothing of a record
BODIES = {".c", ".ilean", "messages"}


@dataclasses.dataclass
class Case:
    """`changes` are pairs of what is done and how; `says` is why `leanplug` does not build all of it, `never` what compiles each
    time, `kept` what must not compile after a change, by its name, and `packages` are the directories of others whose modules are
    compared too. After the changes `unrecorded` Lake writes no records, so there only `BODIES` are compared. `rights` says that the
    case is about access rights, `found_by` names the faults of `faults.py` with which it has to go wrong, and `needs` the programs
    without which Lake can't build it: then nothing is built from nothing either, and the case is not judged. `because` names, by a
    change, modules that have to compile after it, each with a part of the reason that `leanplug` has to give, or none. `waits` names, by
    a change, modules that ran in the build after it before something else that they read changed: they do not start again in that
    build, and `leanplug` has to say that the next one starts them. Of no other module it may say that something changed after it had
    run. `meanwhile` names, by a change, the lines that `leanplug` has to say in the build after it of what changed while a module
    compiled, as pairs of the module and the path. In each other build it says none, but of the modules in `unordered`: nothing orders
    them and another one that writes what they read. `unchanged` are paths at which nothing changes, and no line may say that it did.
    A build that takes more than `limit` seconds has gone wrong."""

    what: str
    files: dict
    changes: list
    outside: dict = dataclasses.field(default_factory=dict)
    first: list = dataclasses.field(default_factory=list)
    says: str | None = None
    never: tuple = ()
    kept: dict = dataclasses.field(default_factory=dict)
    lake: bool = True
    packages: tuple = ()
    unrecorded: tuple = ()
    rights: bool = False
    found_by: tuple = ()
    needs: tuple = ()
    because: dict = dataclasses.field(default_factory=dict)
    waits: dict = dataclasses.field(default_factory=dict)
    limit: int = LIMIT
    meanwhile: dict = dataclasses.field(default_factory=dict)
    unordered: tuple = ()
    unchanged: tuple = ()


OPENED = 'let h ← IO.FS.Handle.mk "{}" .read\n  discard <| h.{}\n'.format
# what no question stands for: who holds a lock, what a process finds under its own name, what a device gives, what a program did,
# and where a file went
UNASKED = {
    "Gate": OPENED("notes.txt", "tryLock"),
    "Self": 'discard <| IO.FS.readFile "/proc/self/cwd/notes.txt"\n',
    "Twice": 'discard <| IO.FS.readFile "//proc/self/cwd/notes.txt"\n',
    "Beside": 'discard <| IO.FS.readFile "/dev/fd/../cwd/notes.txt"\n',
    "Dice": OPENED("/dev/urandom", "read 4"),
    "Helper": 'discard <| IO.Process.output {cmd := (← IO.appPath).toString, args := #["--version"]}\n',
    "Mover": 'let d ← IO.FS.createTempDir\n  IO.FS.writeFile (d / "a") ""\n  IO.FS.rename (d / "a") (d / "b")\n  IO.FS.removeDirAll d\n',
    "Path": 'discard <| IO.getEnv "PATH"\n',
}
# A module whose compile runs out of heartbeats and goes on, and one that names the same of `Garden.B` and does not. Where a limit is
# reached can hang on anything below a module, and no record says what of the imports counted until then. So the first has to compile
# after an edit below it that changes only a proof, though a build from nothing gives it the same files, and the second is kept.
TIRED = """import Lean.Elab.Command
import Garden.B

open Lean Elab Command

run_cmd liftCoreM do
  let small : Core.Context → Core.Context := fun context => { context with maxHeartbeats := 1 }
  let gaveUp ← tryCatchRuntimeEx (withReader small (Core.checkMaxHeartbeats "Garden") *> pure false) fun _ => pure true
  logInfo m!"it ran out of heartbeats: {gaveUp}, and b is {Garden.b}"
"""
PLAIN = "import Garden.B\n\ndef Garden.plain : Nat := Garden.b + 1\n"
# what a compile is given beside its source, as far as it is the same in each directory
GIVEN = """for name in ["LEAN_PATH", "LEAN_SRC_PATH", "LEAN_SYSROOT", "LEAN", "LEAN_AR", "LEAN_CC", "LEAN_GITHASH", "LAKE", "LAKE_HOME", "LEAN_NUM_THREADS"] do
    Lean.logInfo m!"{name}: {(← IO.getEnv name).isSome}"
  Lean.logInfo m!"in {(← IO.currentDir).fileName}, and there is to read: {(← (← IO.getStdin).getLine).length}"
"""
SLOW = "import Garden.A\nimport Lean.Elab.Command\n\nrun_cmd IO.sleep 4000\n\ndef Garden.slow : Nat := Garden.a + 1\n#eval Garden.slow\n"
TOOLS = {"lakefile.toml": 'name = "tools"\n\n[[lean_lib]]\nname = "Tools"\n', "Tools.lean": "def hammer : Nat := 1\n"}
# a package and the project that have a module each with the same first name
SHARED = {"lakefile.toml": 'name = "tools"\n\n[[lean_lib]]\nname = "Tools"\nroots = ["Tools.Hammer"]\n', "Tools/Hammer.lean": "def hammer : Nat := 1\n"}
TOOLED = TOML + '\n[[require]]\nname = "tools"\npath = "tools"\n'
MORE = '\n[[lean_lib]]\nname = "Tools"\nroots = ["Tools.More"]\n'
SHARES = "import Tools.Hammer\n\ndef Garden.a : Nat := hammer\n"
HAMMER = "import Tools\n\ndef Garden.a : Nat := hammer\n#eval Garden.a\n"
# A package whose build directory is a link to that of the project, so that one directory is a place of each package, and the module
# `Spade` that goes from the project to the package. Its `.ilean` is the same in both, and its other files are not.
LINKED = 'name = "tools"\nbuildDir = "blink"\n\n[[lean_lib]]\nname = "Tools"\n'
SPADE = "def spade : Nat := 3\n"
OF_SPADE = '\n[[lean_lib]]\nname = "Spade"\n'
SPADED = files() | {"lakefile.toml": TOOLED + LIB + OF_SPADE, "Garden.lean": "import Garden.B\nimport Spade\n", "Spade.lean": SPADE, "tools/lakefile.toml": LINKED, "tools/Tools.lean": TOOLS["Tools.lean"]}


def spade_moves(to_tools):
    """`Spade` goes to the package, or back to the project."""
    there, here = ("tools/Spade.lean", "Spade.lean") if to_tools else ("Spade.lean", "tools/Spade.lean")
    return also(write("lakefile.toml", TOOLED + LIB + ("" if to_tools else OF_SPADE)), write("tools/lakefile.toml", LINKED + (OF_SPADE if to_tools else "")), remove(here), write(there, SPADE))


# Compile-time code that looks for a module in one directory after another. An earlier one counts, also when it has only a directory of
# the first part of the name.
SEARCH = 'let path : Lean.SearchPath := ["first", "second"]\n  ' + SAY('(← path.findModuleWithExt "olean" `Seed).getD "nowhere"')
LOAD = """try
    let env ← Lean.importModules #[{{ module := `{0} }}] {{}}
    Lean.logInfo m!"there: {{env.contains `one}} {{env.contains `two}} {{env.contains `hammer}}"
  catch _ => Lean.logInfo "it is gone"
""".format
EARLIER = 'let path : Lean.SearchPath := ["first", "second"]\n  Lean.searchPathRef.modify (path ++ ·)\n  '
LAKEFILE = 'import Lake\nopen Lake DSL\n\npackage garden where\n  version := v!"0.1.0"\n\n@[default_target]\nlean_lib Garden\n'
# what a module gets when it tries this, also where that is an error
TRY = 'match ← ({}).toBaseIO with\n  | .ok _ => Lean.logInfo "well"\n  | .error e => Lean.logInfo m!"{{toString e}}"\n'.format
OPEN = 'discard <| IO.FS.Handle.mk "{}" .{}\n'.format
LATER = "\nrun_cmd IO.sleep 12000\n"
THREE = ("Garden.A", "Garden.B", "Garden.Look")
LOOKED = {"nothing changes": THREE}


def look_meanwhile(what, act, step, **more):
    """A case in which this happens after a module looked at something, and before its compile ends."""
    text = WITH + act + LATER
    again = lambda one: (write("Garden/Look.lean", text + "-- again\n")(one), during("Garden.Look", step, after=4)(one))
    there = {"seeds/bean": "", "seeds/deep/pea": "", "notes.txt": "one\n"}
    return Case(what, files(**{"Garden/Look.lean": text}) | there, [("it happens", again)], lake=False, **more)


def forms(has_right, others=False):
    return lambda one: rights.make(one.tree, has_right, others)


KEPT = ("Garden.A", "Garden.B", *(f"Garden.{name}" for name, form in rights.FORMS.items() if form.is_kept))
KEPT_WITHOUT = ("Garden.A", "Garden.B", *(f"Garden.{name}" for name, form in rights.FORMS.items() if form.is_kept_without))
two_changes = lambda path, first, second: [(f"{path} is another one", write(path, second)), ("and as it was", write(path, first))]
# Compile-time code of one module writes into a directory of the project and writes the mark `done` last; compile-time code of
# another module waits for that mark and then counts what is there. Nothing but the mark orders the two, and it orders them
# whichever compiles first, so a build from nothing has one result. No output of the writing module stands for these files: its
# plug-in names them as what it wrote (`Ran::touched`), and the engine then decides the module that lists them again at its end.
# The mark is written once and never again, so that a build in which nothing changed leaves the directory as it was: else the
# listing module compiles in each build, whatever the engine does, and the case shows nothing.
WRITES = """import Lean.Elab.Command

run_cmd do
  IO.FS.createDirAll "shared"
  IO.FS.writeFile "shared/one" "one"
{}  unless (← System.FilePath.pathExists "shared/done") do
    IO.FS.writeFile "shared/done" "done"
""".format
# The same for the rights to a file alone: one module sets them, once for each turn that its source names, and the other says whether
# it can open the file to write.
SHUTS = """import Lean.Elab.Command

run_cmd do
  unless (← System.FilePath.pathExists "shared/turn-{1}") do
    IO.FS.createDirAll "shared"
    unless (← System.FilePath.pathExists "shared/one") do
      IO.FS.writeFile "shared/one" "one"
    IO.setAccessRights "shared/one" {{ user := {{ read := true, write := {0} }} }}
    IO.FS.writeFile "shared/turn-{1}" ""
    unless (← System.FilePath.pathExists "shared/done") do
      IO.FS.writeFile "shared/done" "done"
""".format
WAITS = """import Lean.Elab.Command
open Lean Elab Command

run_cmd do
  let dir : System.FilePath := "shared"
  let mut there := false
  for _ in [0:600] do
    if there then
      break
    there ← (dir / "done").pathExists
    if !there then
      IO.sleep 100
  unless there do
    throwError "the mark of the other module never came"
"""
OPENS = WAITS + """  match ← (discard <| IO.FS.Handle.mk (dir / "one") .readWrite).toBaseIO with
  | .ok _ => logInfo "well"
  | .error e => logInfo m!"{toString e}"
"""
LISTS = WAITS + """  logInfo m!"{(← dir.readDir).size}"
"""
# Each way to put an empty file at a path so that Lean's record of the compile does not hold it, as `put`. No module then says who
# wrote it, so nothing has the engine decide a module again that listed that directory before. Of the rename the
# record has where the file came from, `aside`, and not where it went. A file that is there already stays as it is, so that the next
# compile of that module writes nothing.
BY_RENAME = """def put (path : System.FilePath) : IO Unit := do
  unless ← path.pathExists do
    IO.FS.writeFile "aside" ""
    IO.FS.rename "aside" path
"""
BY_PROGRAM = """def put (path : System.FilePath) : IO Unit := do
  unless ← path.pathExists do
    discard <| IO.Process.run {cmd := "touch", args := #[path.toString]}
"""
# `0100` is `O_CREAT`
BY_NATIVE_CODE = """@[extern c inline "({ extern int open(const char *, int, ...); extern int close(int); close(open(lean_string_cstr(#1), 0100, 0644)); })"]
opaque make (path : @& String) : UInt32

@[noinline] def put (path : String) : IO Unit :=
  unless make path == 0 do
    throw <| IO.userError s!"nothing could be put at {path}"
"""


# What can be done once only. All but `Loud` catch their error, and say it. No question stands for what they do, so each of them
# compiles in every build, and `fill` makes `box` as that compile wants to find it: a second compile in the same build does not.
ONCE = {
    "Garden/Move.lean": WITH + TRY('IO.FS.rename "box/old" "box/new"'),
    "Garden/Remove.lean": WITH + TRY('IO.FS.removeFile "box/gone"'),
    "Garden/New.lean": WITH + TRY('IO.FS.Handle.mk "box/alone" .writeNew'),
    "Garden/Folder.lean": WITH + TRY('IO.FS.createDir "box/folder"'),
    "Garden/Loud.lean": WITH + 'IO.FS.rename "box/loud" "box/louder"\n',
}
COUNTS = WITH + SAY('(← System.FilePath.readDir "shared").size')
# Each does something once and says nothing of it, so that what it says is the same however often it compiles in a build. The record of
# the first holds all that it did. No record of a compile that renames is used.
MARKS = '  unless ← System.FilePath.pathExists "box/mark" do\n    IO.FS.writeFile "box/mark" ""\n'
MOVES = '  discard <| (IO.FS.rename "box/old" "box/new").toBaseIO\n'
WAITS = "nothing starts twice in one run for that: the next run starts it"
AFTER = " changed after it had run, and nothing starts twice"
MEANWHILE = " changed while it ran: the next run starts it"
APART = "UNKNOWN: the two did not compile at the same time"
RAN_TWICE = "it ran twice in this run, and the second time what it wrote the first time was there"
SECOND = "; it had run in this run already, and this was its second start"
# This reads an output of `Late`, which imports it and so always compiles after it, and says whether that is the one of an older source
# of `Late`. A build from nothing finds no such file, so it says no. After an edit of both, a build finds the older file, and only a
# second compile in that build, once the new one is there, says no as well.
PEEKS = (
    WITH
    + """let there := match ← (IO.FS.readFile ".lake/build/lib/lean/Garden/Late.ilean").toBaseIO with
    | .ok text => text
    | .error _ => ""
  Lean.logInfo m!"an older one: {{decide ((there.splitOn "{}").length > 1)}}"
"""
).format
# Whether some process of this user has the file at this path open.
IS_OPEN = """def isOpen (path : System.FilePath) : IO Bool := do
  let there ← IO.FS.realPath path
  for process in ← System.FilePath.readDir "/proc" do
    if let .ok all ← (System.FilePath.readDir (process.path / "fd")).toBaseIO then
      for one in all do
        if let .ok led ← (IO.FS.realPath one.path).toBaseIO then
          if led == there then
            return true
  return false
"""


def late(name, *peeks):
    return "".join(f"import Garden.{one}\n" for one in peeks) + f"\ndef Garden.{name} : Nat := 1\n"


def peeks(what, steps, acts, **settings):
    """A case in which each module of `acts` reads an output of a later module, and then does this."""
    looks_for = lambda older: {f"Garden/{name}.lean": PEEKS(older) + act for name, act in acts.items()}
    both = also(fill, write("Garden/Late.lean", late("late_two", *acts)), *(write(name, text) for name, text in looks_for("late_one").items()))
    return Case(what, files(**{"Garden/Late.lean": late("late_one", *acts)}, **looks_for("late_none")), steps(both), first=[fill], lake=False, **{"found_by": ("files",)} | settings)


def changes_meanwhile(what, look, was, change, place, because, faults=("during",), named=None, reader=None, text="new", is_of_ours=False, first=(), **more):
    """A case in which compile-time code of `Reader` looks at something, opens `box/now` and does not end for 10 s, and that of
    `Writer`, once somebody has `box/now` open, renames a file to `place`, which no record tells. So that changes while `Reader`
    compiles, whichever of the two is faster. `Reader` writes nothing and looks once only, so that its record holds all that it did,
    and nothing but that change can have it compile again. Both do so only where `box/now` is there, and only as long as `look`
    gives what it gave at first. That build has to say so of the path `named`, or of `place`, and of nothing else, and no other build
    says it. `reader` is another source of `Reader`, and `text` what `Writer` puts there. With `is_of_ours` nothing changes while all is
    built from nothing."""
    begins = f"run_cmd do\n  let look : IO String := {look}\n  let first ← look\n"
    is_first = f'  if first == "{was}" && (← System.FilePath.pathExists "box/now") then\n'
    reader = reader or f'import Lean.Elab.Command\n\n{begins}  Lean.logInfo first\n{is_first}    let hand ← IO.FS.Handle.mk "box/now" .read\n    IO.sleep 10000\n    discard <| hand.getLine\n'
    writer = f"""import Lean.Elab.Command

{IS_OPEN}
{begins}{is_first}    let mut is_so := false
    for _ in [0:600] do
      if is_so then
        break
      is_so ← isOpen "box/now"
      if !is_so then
        IO.sleep 100
    unless is_so do
      throwError "nobody opened it"
    IO.FS.writeFile "aside" {json.dumps(text)}
    IO.FS.rename "aside" "{place}"
"""
    return Case(
        what,
        files(**{"Garden/Reader.lean": reader, "Garden/Writer.lean": writer}) | more,
        [
            # Here `Reader` says what it saw first, in a build from nothing too.
            ("it changes meanwhile", lambda one: None if is_of_ours and one.name == "nothing" else write("box/now", "")(one)),
            ("nothing changes after it", lambda one: change(one) if one.name == "nothing" else None),
            ("nor now", nothing),
        ],
        because={"nothing changes after it": {"Garden.Reader": because}},
        kept={"nor now": ("Garden.A", "Garden.B", "Garden.Reader", "Garden.Writer")},
        meanwhile={"it changes meanwhile": (("Garden.Reader", named or place),)},
        first=list(first),
        # as in `written-beside`
        lake=False,
        found_by=(*faults, "meanwhile"),
    )


# How two modules that compile at the same time name one file: the name that `Writer` uses, the one that `Reader` uses, and what makes the
# second one of the first.
NAMES = {
    "one-name": ("one/note", "one/note", nothing),
    "hard-link": ("one/note", "two/note", hard_link("one/note", "two/note")),
    "linked-directory": ("one/note", "two/note", link("two", "one")),
}
LOOKS = """private def look : IO String := do
  match ← (IO.FS.readFile "{}").toBaseIO with
  | .ok text => return text
  | .error _ => return "nothing"
""".format
# `Writer` waits for the moment in which `Reader` has `box/now` open.
MEETS = f"""let mut is_so := false
    for _ in [0:600] do
      if is_so then
        break
      is_so ← isOpen "box/now"
      if !is_so then
        IO.sleep 100
    unless is_so do
      throwError "{APART}"
    """


def at_once(name):
    """The two names of the file, what makes the second one, and the sources of `Reader` and `Writer` that do this. Each has a function
    `look` for the file by its own name."""
    first, second, both = NAMES[name]
    reader = lambda act: f"import Lean.Elab.Command\n\n{LOOKS(second)}\nrun_cmd do\n{act}"
    writer = lambda act: f"import Lean.Elab.Command\n\n{IS_OPEN}\n{LOOKS(first)}\nrun_cmd do\n{act}"
    return first, second, both, reader, writer


def places(name):
    """The directories of the two names, each with a file that nobody asks for."""
    return {"one/other": ""} | ({"two/other": ""} if name == "hard-link" else {})


def sees_once(name, what, was):
    """`Reader` looks at the file once and compiles for 8 s more, and in that time `Writer` changes it. Both do so only once, so that the
    next record of each says nothing of anything else. Later `Writer` changes the file again, in a build in which `Reader` was kept until
    then. At the end all that is in the first build of all: no earlier record says there what the file was before `Reader` began, so only
    the time of the change shows it."""
    first, second, both, reader, writer = at_once(name)
    links = f'\n    IO.FS.hardLink "{first}" "{second}"' if name == "hard-link" and was == "nothing" else ""
    is_now = f'if (← look) == "{was}" && (← System.FilePath.pathExists "box/now") then\n    '
    now = lambda text: lambda one: also(write(first, text), both)(one) if one.name == "nothing" else None
    again = f'  unless (← look) == "newer" do\n    IO.FS.writeFile "{first}" "newer"\n'
    sources = {
        "Garden/Reader.lean": reader(f'  let was ← look\n  Lean.logInfo was\n  {is_now.replace("(← look)", "was")}let hand ← IO.FS.Handle.mk "box/now" .read\n    IO.sleep 8000\n    discard <| hand.getLine\n'),
        "Garden/Writer.lean": writer(f'  {is_now}{MEETS}IO.FS.writeFile "{first}" "new"{links}\n'),
    }
    every = ("Garden.A", "Garden.B", "Garden.Reader", "Garden.Writer")
    as_it_was = also(remove(first), remove(second)) if was == "nothing" else also(write(first, was), both)
    return Case(
        f"{what}, {SPELLED[name]}",
        files(**sources) | places(name) | ({} if was == "nothing" else {first: was}),
        [
            ("they compile at the same time", write("box/now", "")),
            ("nothing changes after it", now("new")),
            ("nor now", nothing),
            ("the file changes again", also(write("Garden/Writer.lean", writer(again)), now("newer"))),
            ("nothing changes after that", nothing),
            ("nor then", nothing),
            ("they do so in the first build of all", also(as_it_was, write("Garden/Writer.lean", sources["Garden/Writer.lean"]), forget)),
            ("nothing changes after the first build", now("new")),
        ],
        first=[both],
        because=dict.fromkeys(("nothing changes after it", "the file changes again", "nothing changes after the first build"), {"Garden.Reader": ""}),
        kept={"nor now": every, "nothing changes after that": ("Garden.A", "Garden.B", "Garden.Reader"), "nor then": every},
        meanwhile=dict.fromkeys(("they compile at the same time", "they do so in the first build of all"), (("Garden.Reader", second),)),
        # as in `written-beside`
        lake=False,
        found_by=("late", "meanwhile") if was == "nothing" else ("during", "meanwhile") if name == "one-name" else ("during", "by-name", "meanwhile"),
    )


def meets(name, what, reads, act, acts_later, is_there=False, found_by=()):
    """`Reader` and `Writer` do their part in each build, and in each at the same time: `reads` is what `Reader` does around the moment in
    which it has `box/now` open, and `act` what `Writer` does then, and `acts_later` in the last two builds. Nobody can tell for either of
    them whether the next compile finds the same."""
    first, second, both, reader, writer = at_once(name)
    does = lambda act: writer(f'  if ← System.FilePath.pathExists "box/now" then\n    {MEETS}{act}\n')
    back = also(both, hard_link(second, first)) if name == "hard-link" else both
    return Case(
        f"{what}, {SPELLED[name]}",
        files(**{"Garden/Reader.lean": reader('  if ← System.FilePath.pathExists "box/now" then\n    ' + reads), "Garden/Writer.lean": does(act)}) | places(name) | ({first: "old"} if is_there else {}),
        [
            ("they compile at the same time", also(back, write("box/now", ""))),
            ("they do it again", back),
            ("the other one does something else", also(back, write("Garden/Writer.lean", does(acts_later)))),
            ("they do that again", back),
        ],
        first=[both],
        never=("Garden.Reader", "Garden.Writer"),
        # as in `written-beside`
        lake=False,
        found_by=found_by,
    )


SPELLED = {"one-name": "both by one name", "hard-link": "one of them by a hard link", "linked-directory": "one of them by a link of the directory"}
HOLDS = 'let hand ← IO.FS.Handle.mk "box/now" .read\n    IO.sleep 5000\n    '
ENDS = "\n    discard <| hand.getLine\n"


def writes_first(name):
    first, second, _ = NAMES[name]
    says = f'let now ← look\n    if now == "mine" then\n      throwError "{APART}"\n    Lean.logInfo now'
    act = lambda text: f'IO.FS.writeFile "{first}" "{text}"'
    return meets(
        name,
        "a module writes a file, another one writes over it, and the first one reads it again",
        f'IO.FS.writeFile "{second}" "mine"\n    {HOLDS}{says}{ENDS}',
        act("theirs"),
        act("another one of theirs"),
        is_there=True,
        found_by=("own-writes",),
    )


def loses(name):
    first, second, _ = NAMES[name]
    # Where another name of the file is gone, its own one is still there.
    is_apart = f'now == "mine" && (← System.FilePath.pathExists "{first}")' if name == "hard-link" else 'now == "mine"'
    return meets(
        name,
        "a module makes a file, another one removes it, and the first one looks for it",
        f'IO.FS.writeFile "{second}" "mine"\n    {HOLDS}let now ← look\n    if {is_apart} then\n      throwError "{APART}"\n    Lean.logInfo now{ENDS}',
        f'IO.FS.removeFile "{first}"',
        f'IO.FS.writeFile "{first}" "theirs"',
        is_there=name == "hard-link",
        found_by=("own-writes",),
    )


def finds(name):
    first, second, _ = NAMES[name]
    is_hard = name == "hard-link"
    makes = lambda text: f'IO.FS.writeFile "{first}" "{text}"' + (f'\n    IO.FS.hardLink "{first}" "{second}"' if is_hard else "")
    takes = f'\n    IO.sleep 7500\n    IO.FS.removeFile "{first}"' + (f'\n    IO.FS.removeFile "{second}"' if is_hard else "") + f'\n    unless ← isOpen "box/now" do\n      throwError "{APART}"'
    return meets(
        name,
        "a module finds no file, another one makes it, the first one finds it, and the other one takes it away again",
        f'let was ← look\n    {HOLDS}let now ← look\n    if now == was then\n      throwError "{APART}"\n    Lean.logInfo m!"{{was}}, then {{now}}"\n    IO.sleep 6000{ENDS}',
        makes("new") + takes,
        makes("another") + takes,
        found_by=("late",),
    )


def puts_twice(text):
    """A module that puts another file at `note`, which `Kept` read, and one beside `shared/closed`, which `Shut` could not open."""
    return f"""import Lean.Elab.Command
import Garden.Kept
import Garden.Shut

run_cmd do
  for path in ["note", "shared/two"] do
    IO.FS.writeFile "aside" "{text}"
    IO.FS.rename "aside" path
"""


# A module that compiles for 10 s with `box/now` open, where that is there, and its next source.
WAITS_OPEN = """import Lean.Elab.Command

run_cmd do
  if ← System.FilePath.pathExists "box/now" then
    let hand ← IO.FS.Handle.mk "box/now" .read
    IO.sleep 10000
    discard <| hand.getLine
"""
ANOTHER = 'import Lean.Elab.Command\n\nrun_cmd Lean.logInfo "another"\n'


def fill(one):
    shutil.rmtree(one.tree / "box", ignore_errors=True)
    for name in ("old", "gone", "loud"):
        write(f"box/{name}", "")(one)


def gives_unsaid(lists, act="pure ()"):
    """`Give`, which does this once these modules have listed `shared`."""
    return "".join(f"import Garden.{name}\n" for name in lists) + f"import Lean.Elab.Command\n\n{BY_RENAME}\nrun_cmd do\n  {act}\n"


def below(more):
    """Two modules that list `shared`, and `Give`, which imports both and puts a file there."""
    give = gives_unsaid(["List", "More"], 'put "shared/two"')
    return {"Garden/List.lean": COUNTS + more, "Garden/More.lean": "import Garden.List\n" + COUNTS + more, "Garden/Give.lean": give + more}


def is_there(one):
    """A build from nothing finds the file there that `Give` makes. One that lists the directory before that says the same then as a
    build that begins where the file is there already."""
    if one.name == "nothing":
        write("shared/two", "")(one)


# `Early` declares `twice` where a file is there. `Late` has that name too, and `Both` imports the two and uses nothing of them.
DECLARES_WHERE = """import Lean.Elab.Command
open Lean Elab Command

run_cmd do
  if ← System.FilePath.pathExists "{}" then
    elabCommand (← `(def $(mkIdent `twice) : Nat := 1))
""".format
BOTH = "import Garden.Early\nimport Garden.Late\n\ndef Garden.both : Nat := 1\n"


def late_and_give(number, act):
    """`Late` with another record for each number, so that what is below `Both` is asked before `Give` compiles, which imports `Both`
    and does this."""
    give = f"import Lean.Elab.Command\nimport Garden.Both\n\n{BY_RENAME}\nrun_cmd do\n  {act}\n"
    return {"Garden/Late.lean": f"def twice : Nat := 2\ndef thrice : Nat := {number}\n", "Garden/Give.lean": give}


def the_file_comes(number):
    # a build from nothing finds it there
    is_there = lambda one: write("shared/two", "")(one) if one.name == "nothing" else None
    return also(is_there, *writes(late_and_give(number, 'put "shared/two"')))


def unsaid(what, head, more=None, is_said_before=False, **settings):
    """A case in which compile-time code of `List` lists a directory, and that of `Give`, which imports it, then puts a file there by
    the `put` that `head` gives: once after an edit, and once in the first build of all, where no module has a record yet. The import
    makes the order certain: `List` is always decided on the listing from before. After the edit `List` was kept until then, so it
    compiles in that build, and what is right is what a build from nothing gives once the file is there. In the first build of all it
    has compiled already. Then it does not start again: it says what it says in a build from nothing in which `Give` makes the file,
    and the next build compiles it. With `is_said_before`, `List` imports a module that writes another file there with
    `IO.FS.writeFile`, which its record holds: that one says that it wrote in the directory, and it can not speak for what comes after
    the listing. Its file is an answer of `List` that is another one, so there `List` has compiled already after the edit too. It
    writes only where the file is missing, as `put` does: a module that writes a file in each compile is never kept.

    A module that found a file missing and then made it finds it there in the next build, which compiles it once more."""
    runs = lambda imports, act: f"import Lean.Elab.Command\n{imports}\nrun_cmd do\n  {act}\n"
    gives = lambda act: runs("import Garden.List\n" + head, act)
    lists = runs("import Garden.Say\n" if is_said_before else "", SAY('(← System.FilePath.readDir "shared").size').strip())
    says = {"Garden/Say.lean": runs("", "pure ()")} if is_said_before else {}
    all_of = files(**{"Garden/Give.lean": gives("pure ()"), "Garden/List.lean": lists}, **says) | {"shared/one": ""} | (more or {})
    every = tuple(path[: -len(".lean")].replace("/", ".") for path in all_of if path.endswith(".lean"))
    come = ("shared/two", "shared/said") if is_said_before else ("shared/two",)
    edits = [write("Garden/Give.lean", gives('put "shared/two"'))]
    if is_said_before:
        edits.append(write("Garden/Say.lean", runs("", 'unless ← System.FilePath.pathExists "shared/said" do\n    IO.FS.writeFile "shared/said" ""')))
    are_there = lambda one: [write(path, "")(one) for path in come] if one.name == "nothing" else None
    others = tuple(name for name in every if name not in ("Garden.List", "Garden.Give", "Garden.Say"))
    # The builds in which `List` had compiled before the file came, and the ones after them, which compile it for that.
    waits, late = ["the first build of all writes it"], ["nothing changes after that"]
    if is_said_before:
        waits.append("one more entry is written")
        late.append("nothing changes after it")
    return Case(
        what,
        all_of,
        [
            ("nothing changes", nothing),
            ("one more entry is written", also(*edits) if is_said_before else also(are_there, *edits)),
            ("nothing changes after it", are_there),
            ("nor now", nothing),
            ("the first build of all writes it", also(*map(remove, come), forget)),
            ("nothing changes after that", are_there),
            ("nor then", nothing),
        ],
        waits=dict.fromkeys(waits, ("Garden.List",)),
        because=dict.fromkeys(late, {"Garden.List": ""}),
        kept=dict.fromkeys(("nothing changes", "nor now", "nor then"), every)
        | {"nothing changes after it": (*others, "Garden.List")}
        | dict.fromkeys(late, others),
        # as in `written-beside`
        lake=False,
        found_by=("unlooked",),
        **settings,
    )


HEADER = "module\n\n"
# two modules that declare one name or not, and a third that imports both through others, so that only a file without the header sees it
ONE_NAME = {
    "Garden/P.lean": HEADER + "public def Garden.d : Nat := 1\n",
    "Garden/Q.lean": HEADER + "public def Garden.e : Nat := 2\n",
    "Garden/M.lean": HEADER + "import Garden.P\n\npublic def Garden.m : Nat := 1\n",
    "Garden/N.lean": HEADER + "import Garden.Q\n\npublic def Garden.n : Nat := 1\n",
    "Garden/Look.lean": "import Garden.M\nimport Garden.N\n\ntheorem Garden.look : Garden.m = Garden.m := rfl\n",
    "Garden.lean": "import Garden.Look\nimport Garden.B\n",
}
QUIET = "Garden.A", "Garden.B", "Garden.Look"


def header_goes():
    """`Look` gets the header, then two modules below it declare one name, and then the header goes."""
    plain = ONE_NAME["Garden/Look.lean"]
    return Case(
        "a module loses the header, and two below it have come to declare one name meanwhile",
        files() | ONE_NAME,
        [
            ("it gets the header", write("Garden/Look.lean", HEADER + plain)),
            ("the two declare one name", write("Garden/Q.lean", HEADER + "public def Garden.d : Nat := 2\n")),
            ("nothing changes", nothing),
            ("it loses the header", write("Garden/Look.lean", plain)),
            ("nothing changes then", nothing),
            ("it gets it again", write("Garden/Look.lean", HEADER + plain)),
            ("the two do not any more", write("Garden/Q.lean", ONE_NAME["Garden/Q.lean"])),
            ("nothing changes after that", nothing),
            ("it loses it again", write("Garden/Look.lean", plain)),
            ("nothing changes at the end", nothing),
        ],
        kept=dict.fromkeys(("nothing changes after that", "nothing changes at the end"), QUIET),
        found_by=("state",),
    )


def strict_or_not():
    """Of two functions that read a clock and do not report it, Lake holds that they are no matter but for a strict importer."""
    module = lambda tick: f"def Garden.k : Nat := 1\n\ndef Garden.tick : BaseIO Nat := {tick}\n"
    plain = "import Garden.K\n\ntheorem Garden.look : Garden.k = 1 := rfl\n"
    strict = plain.replace("theorem", "set_option usage.strict true in\ntheorem")
    return Case(
        "a module is strict and then is not, over one that reads a clock",
        files(**{"Garden/K.lean": module("IO.monoNanosNowUnobserved"), "Garden/Look.lean": plain}),
        [
            ("nothing changes", nothing),
            ("it is strict", write("Garden/Look.lean", strict)),
            ("nothing changes then", nothing),
            ("it is not", write("Garden/Look.lean", plain)),
            ("nothing changes after that", nothing),
            ("nothing changes at the end", nothing),
        ],
        kept=dict.fromkeys(("nothing changes", "it is not", "nothing changes after that", "nothing changes at the end"), (*QUIET, "Garden.K")),
    )


CASES = {
    "header-goes": header_goes(),
    "strict-or-not": strict_or_not(),
    "file-absent": Case(
        "a module looks for a file that is not there",
        files(**{"Garden/Look.lean": WITH + SAY('← System.FilePath.pathExists "nowhere.txt"')}),
        [("the file comes", write("nowhere.txt", "here\n")), ("and goes", remove("nowhere.txt"))],
    ),
    "file-read": Case("a module reads a file", files(**look(SAY('← IO.FS.readFile "notes.txt"'))) | {"notes.txt": "one\n"}, two_changes("notes.txt", "one\n", "two\n")),
    "file-gone": Case(
        "a module reads a file, which goes",
        files(**look(SAY('← IO.FS.readFile "notes.txt"'))) | {"notes.txt": "one\n"},
        [("it goes", remove("notes.txt")), ("and comes", write("notes.txt", "one\n"))],
    ),
    "search": Case(
        "a module searches directories for a file, and an earlier one gets it",
        files(**look(SEARCH)) | {"second/Seed.olean": "two\n"},
        [
            ("the first one has it", write("first/Seed.olean", "one\n")),
            ("and no longer", remove("first/Seed.olean")),
            ("the first one has a directory of that name", write("first/Seed/leaf", "")),
            ("and no longer", also(remove("first/Seed/leaf"), lambda one: (one.tree / "first/Seed").rmdir())),
            ("no one has it", remove("second/Seed.olean")),
        ],
    ),
    "search-load": Case(
        "a module loads another one that it finds in one of two directories",
        files(**look(EARLIER + LOAD("Seed"))),
        [
            ("the first one has it", compiled("first/Seed.olean", "def one : Nat := 1\n")),
            ("and no longer", remove("first/Seed.olean")),
            ("the second one has another one", compiled("second/Seed.olean", "def one : Nat := 1\ndef two : Nat := 2\n")),
            ("no one has it", remove("second/Seed.olean")),
        ],
        first=[compiled("second/Seed.olean", "def two : Nat := 2\n")],
    ),
    "search-packages": Case(
        "a module loads one of a package by itself, and the project gets a module with the same first name",
        files()
        | {"lakefile.toml": TOOLED + LIB, "Garden/A.lean": SHARES, "Garden/B.lean": "import Garden.A\n" + WITH + LOAD("Tools.Hammer")}
        | {f"tools/{path}": text for path, text in SHARED.items()},
        [
            ("the project has one", also(write("lakefile.toml", TOOLED + LIB + MORE), write("Tools/More.lean", "def more : Nat := 1\n"), write("Garden/A.lean", "import Tools.More\n" + SHARES))),
            ("and no longer", also(write("lakefile.toml", TOOLED + LIB), remove("Tools/More.lean"), write("Garden/A.lean", SHARES))),
        ],
        packages=("tools",),
    ),
    "rights-of-a-file": Case(
        "a module opens a file to read and to write",
        files(**look(OPEN("notes.txt", "readWrite"))) | {"notes.txt": "one\n"},
        [("nothing changes", nothing), ("nobody may write it", mode("notes.txt", 0o444)), ("and its owner may", mode("notes.txt", 0o644))],
        kept=LOOKED,
        rights=True,
        found_by=("rights", "denied"),
    ),
    "rights-lost": Case(
        "modules read a file and run a script, and lose the right to",
        files(
            **{
                "Garden/Read.lean": WITH + SAY('← IO.FS.readFile "notes.txt"'),
                "Garden/Try.lean": WITH + TRY('IO.FS.readFile "notes.txt"'),
                "Garden/Run.lean": WITH + SAY('(← IO.Process.output {cmd := "./say.sh"}).stdout'),
                "Garden/Start.lean": WITH + TRY('IO.Process.output {cmd := "./say.sh"}'),
            }
        )
        | {"notes.txt": "one\n", "say.sh": "#!/bin/sh\necho one\n"},
        [
            ("nothing changes", nothing),
            ("nobody may read the file", mode("notes.txt", 0o000)),
            ("and its owner may", mode("notes.txt", 0o644)),
            ("nobody may run the script", mode("say.sh", 0o644)),
            ("and its owner may again", mode("say.sh", 0o755)),
        ],
        first=[mode("say.sh", 0o755)],
        never=("Garden.Run", "Garden.Start"),
        kept={"nothing changes": ("Garden.A", "Garden.B", "Garden.Read", "Garden.Try")},
        rights=True,
        found_by=("programs", "denied"),
    ),
    "forms-taken": Case(
        "modules use a right in each way that Lean has, and lose it",
        files(**rights.sources()),
        [("nothing changes", forms(True)), ("the rights are gone", forms(False)), ("and are as they were", forms(True))],
        first=[forms(True)],
        kept={"nothing changes": KEPT},
        rights=True,
        found_by=("rights", "denied", "programs", "files"),
    ),
    "forms-given": Case(
        "modules lack a right in each way that Lean has, and get it",
        files(**rights.sources()),
        [("nothing changes", forms(False)), ("the rights come", forms(True)), ("and go", forms(False))],
        first=[forms(False)],
        kept={"nothing changes": KEPT_WITHOUT},
        rights=True,
        found_by=("rights", "denied", "programs", "files"),
    ),
    "forms-of-others": Case(
        "modules use a right in each way that Lean has, and everybody else loses theirs",
        files(**rights.sources()),
        [("nobody else may do a thing", forms(True, others=True))],
        first=[forms(True)],
        kept={"nobody else may do a thing": KEPT},
        rights=True,
    ),
    "source-shut": Case(
        "nobody may read a source for a while",
        files(),
        [
            ("nobody may read it", mode("Garden/A.lean", 0o000)),
            ("and its owner may", mode("Garden/A.lean", 0o644)),
            ("nobody may search its directory", mode("Garden", 0o600)),
            ("and its owner may again", mode("Garden", 0o755)),
        ],
        rights=True,
    ),
    "rights-of-a-directory": Case(
        "a module opens a directory",
        files(**look(OPEN("seeds", "read"))) | {"seeds/bean": ""},
        [("nothing changes", nothing), ("nobody may read it", mode("seeds", 0o111)), ("and its owner may", mode("seeds", 0o755))],
        kept=LOOKED,
        rights=True,
        found_by=("rights", "denied"),
    ),
    "read-only": Case(
        "a module reads a file that nobody may write",
        files(**look(SAY('← IO.FS.readFile "notes.txt"'))) | {"notes.txt": "one\n"},
        [("nothing changes", nothing), ("its owner may write it", mode("notes.txt", 0o644)), ("it has another text", write("notes.txt", "two\n"))],
        first=[mode("notes.txt", 0o444)],
        kept=LOOKED,
        rights=True,
        found_by=("denied", "files"),
    ),
    "which-error": Case(
        "modules look for what is not there, and say which error they get",
        files(
            **{
                "Garden/Read.lean": WITH + TRY('IO.FS.readFile "item/child"'),
                "Garden/Kind.lean": WITH + TRY('System.FilePath.existsKind "item/child"'),
                "Garden/List.lean": WITH + TRY('System.FilePath.readDir "item/child"'),
            }
        ),
        [
            ("nothing changes", nothing),
            ("a file is where the directory was missing", write("item", "one\n")),
            ("nothing changes there", nothing),
            ("that file goes, and an empty directory comes", also(remove("item"), write("item/other", ""))),
            ("nobody may search the directory", mode("item", 0o600)),
            ("and its owner may", mode("item", 0o755)),
        ],
        kept=dict.fromkeys(("nothing changes", "nothing changes there"), ("Garden.Read", "Garden.Kind", "Garden.List")),
        rights=True,
        found_by=("denied",),
    ),
    "error-of-a-load": Case(
        "compile-time code loads a library below a directory that is missing, and a file comes where the directory was",
        files(**{"Garden/Look.lean": WITH + TRY('Lean.loadDynlib "item/libx.so"')}),
        [
            ("nothing changes", nothing),
            ("a file is where the directory was missing", write("item", "one\n")),
            ("nothing changes there", nothing),
            ("that file goes", remove("item")),
        ],
        kept=dict.fromkeys(("nothing changes", "nothing changes there"), THREE),
    ),
    "another-checkout": Case(
        "a module finds a whole path in a file, and reads there, and then the project is in another directory",
        files(
            **{
                "Garden/Look.lean": WITH + SAY('← IO.FS.readFile (← IO.FS.readFile "address").trimAscii.toString'),
                "Garden/Bits.lean": "import Std.Tactic.BVDecide\n\ntheorem Garden.bits (x y : BitVec 8) : x + y = y + x := by bv_decide\n",
            }
        )
        | {"address": "{tree}/value\n", "value": "one\n"},
        [("nothing changes", nothing), ("the project is elsewhere, and what was read changes", elsewhere(write("value", "two\n")))],
        kept={"nothing changes": (*THREE, "Garden.Bits"), "the project is elsewhere, and what was read changes": ("Garden.A", "Garden.B", "Garden.Bits")},
    ),
    "directory": Case(
        "a module counts the files of a directory",
        files(**look(SAY('(← System.FilePath.readDir "seeds").size'))) | {"seeds/bean": ""},
        [("one more comes", write("seeds/pea", "")), ("one gets another text", write("seeds/pea", "green\n")), ("one goes", remove("seeds/bean"))],
    ),
    "written-beside": Case(
        "compile-time code writes in a directory that compile-time code of another module lists",
        files(**{"Garden/Give.lean": WRITES(""), "Garden/List.lean": LISTS}),
        [("nothing changes", nothing), ("one more entry is written", write("Garden/Give.lean", WRITES('  IO.FS.writeFile "shared/two" "two"\n')))],
        unordered=("Garden.List",),
        # Lake keeps `Garden.List` on the listing from before: it compares what a module read before anything of this build ran.
        lake=False,
    ),
    "written-beside-by-a-link": Case(
        "compile-time code writes in a directory that compile-time code of another module lists by a link",
        files(**{"Garden/Give.lean": WRITES(""), "Garden/List.lean": LISTS.replace('"shared"', '"other"')}) | {"shared/kept": ""},
        [("nothing changes", nothing), ("one more entry is written", write("Garden/Give.lean", WRITES('  IO.FS.writeFile "shared/two" "two"\n')))],
        first=[link("other", "shared")],
        unordered=("Garden.List",),
        # as in `written-beside`
        lake=False,
        found_by=("listings",),
    ),
    "written-by-rename": unsaid("compile-time code renames a file into a directory that compile-time code of another module lists", "\n" + BY_RENAME),
    "written-by-program": unsaid("a program that compile-time code starts writes in a directory that compile-time code of another module lists", "\n" + BY_PROGRAM),
    "written-by-native-code": unsaid(
        "native code that a compile loads writes in a directory that compile-time code of another module lists",
        "import Put\n",
        {"Put.lean": BY_NATIVE_CODE, "lakefile.toml": TOML + '\n[[lean_lib]]\nname = "Put"\nprecompileModules = true\n' + LIB},
        needs=("cc", "ld.lld"),
    ),
    "written-after-a-said-write": unsaid(
        "compile-time code renames a file into a directory in which another module says that it wrote, after a third one has listed it",
        "\n" + BY_RENAME,
        is_said_before=True,
    ),
    "declared-in-between": Case(
        "a file comes that nobody says, and with it a module declares a name that another one has, after a module that imports both was decided",
        files(**{"Garden/Early.lean": DECLARES_WHERE("shared/two"), "Garden/Both.lean": BOTH, **late_and_give(1, "pure ()")}) | {"shared/one": ""},
        [
            ("nothing changes", nothing),
            ("the file comes", the_file_comes(2)),
            ("nothing changes after it", nothing),
            ("it goes", also(remove("shared/two"), write("Garden/Both.lean", BOTH + "#eval Garden.both\n"), *writes(late_and_give(3, "pure ()")))),
            # now the files that `Early` had with it come back
            ("it comes again", the_file_comes(4)),
            ("the other one has another name", write("Garden/Late.lean", "def thrice : Nat := 5\n")),
            ("the file goes, and it has that name", also(remove("shared/two"), *writes(late_and_give(6, "pure ()")))),
            # The module that imports both has compiled already when the file comes, and well.
            ("it comes in a build in which that module has an edit", also(write("Garden/Both.lean", BOTH + "#eval Garden.both + 1\n"), the_file_comes(7))),
            ("nothing changes after that", nothing),
        ],
        kept={"nothing changes": ("Garden.A", "Garden.B", "Garden.Both", "Garden.Early", "Garden.Give", "Garden.Late")},
        # as in `written-beside`
        lake=False,
        found_by=("settled", "answered"),
    ),
    "acts-once": Case(
        "compile-time code moves, removes and makes files, each once, and a file comes that nobody says into a directory that another module lists",
        files(**{"Garden/List.lean": COUNTS, "Garden/Give.lean": gives_unsaid(["List"])}, **ONCE) | {"shared/one": ""},
        [("they do it again", fill), ("they do it again, and the file comes", also(fill, is_there, write("Garden/Give.lean", gives_unsaid(["List"], 'put "shared/two"')))), ("they do it once more", fill)],
        first=[fill],
        kept=dict.fromkeys(("they do it again", "they do it once more"), ("Garden.A", "Garden.B", "Garden.List")),
        # as in `written-beside`
        lake=False,
        found_by=("unlooked", "all-again"),
    ),
    "lists-and-acts-once": Case(
        "compile-time code lists a directory and then writes or moves a file once, and after it a file comes there that nobody says",
        files(**{"Garden/Marks.lean": COUNTS + MARKS, "Garden/Moves.lean": COUNTS + MOVES, "Garden/Give.lean": gives_unsaid(["Marks", "Moves"])}) | {"shared/one": ""},
        [
            ("nothing changes", nothing),
            ("nor now", nothing),
            # A build from nothing lists before the file comes, too.
            ("they do it again, and the file comes", also(fill, write("Garden/Give.lean", gives_unsaid(["Marks", "Moves"], 'put "shared/two"')))),
            ("nothing changes after it", is_there),
            ("nor then", nothing),
        ],
        first=[fill],
        waits={"they do it again, and the file comes": ("Garden.Marks", "Garden.Moves")},
        because={"nothing changes after it": {"Garden.Marks": "", "Garden.Moves": ""}},
        kept=dict.fromkeys(("nor now", "nor then"), ("Garden.A", "Garden.B", "Garden.Give", "Garden.Marks")),
        # as in `written-beside`
        lake=False,
        found_by=("unlooked",),
    ),
    # Each needs what the other does: `Give` imports both, and writes where they look. So they do not fit each other before a second build,
    # and each build has to end.
    "lists-where-its-importer-writes": Case(
        "compile-time code lists a directory, and a module that imports it puts a file there that nobody says",
        files(**below("")) | {"shared/one": ""},
        [
            ("nothing changes", is_there),
            ("nor now", nothing),
            ("the file is gone", also(remove("shared/two"), is_there)),
            ("nothing changes after it", is_there),
            ("all three change", also(is_there, *writes(below("-- again\n")))),
        ],
        waits={"before a change": ("Garden.List", "Garden.More")},
        # Where the file is gone, what they said before it was there comes back, and what they said of it does so after `Give`.
        kept=dict.fromkeys(("nor now", "the file is gone"), ("Garden.A", "Garden.B", "Garden.List", "Garden.More")),
        # as in `written-beside`
        lake=False,
        found_by=("all-again",),
        limit=120,
    ),
    "reads-a-later-output": peeks(
        "compile-time code reads an output of a module that compiles after it, which it does not import, and then writes or moves a file once",
        lambda both: [
            ("nothing changes", nothing),
            ("nor now", nothing),
            ("both change", both),
            ("nothing changes after it", nothing),
            ("nor then", nothing),
        ],
        {"Peek": "", "Marks": MARKS, "Moves": MOVES},
        # An output starts all three a second time, and what the first compile of a module left beside its outputs was there then.
        because=dict.fromkeys(("nothing changes", "nothing changes after it"), {"Garden.Marks": RAN_TWICE, "Garden.Moves": "no question stands for `rename`"}),
        kept=dict.fromkeys(("nothing changes", "nothing changes after it"), ("Garden.A", "Garden.B", "Garden.Peek", "Garden.Late"))
        | dict.fromkeys(("nor now", "nor then"), ("Garden.A", "Garden.B", "Garden.Peek", "Garden.Late", "Garden.Marks")),
        found_by=("files", "leftover"),
    ),
    # Here the second compile fails, where a build from nothing has only one. That is known, and `leanplug` has to say it.
    "reads-a-later-output-and-fails": peeks(
        "compile-time code reads an output of a module that compiles after it, and moves a file, which can be done once and then fails",
        lambda both: [("it does it again", fill), ("both change", both), ("it does it once more", fill)],
        {"Peek": '  IO.FS.rename "box/old" "box/new"\n'},
        says=SECOND,
    ),
    "read-while-renamed": changes_meanwhile(
        "a file changes, and nobody says so, while a module still compiles that has read it",
        'IO.FS.readFile "note"',
        "old",
        write("note", "new"),
        "note",
        '/note changed after the compile read it',
        note="old",
    ),
    "listed-while-renamed": changes_meanwhile(
        "a file comes into a directory, and nobody says so, while a module still compiles that has listed it",
        'return toString (← System.FilePath.readDir "shared").size',
        "1",
        write("shared/two", "new"),
        "shared/two",
        'shared"} changed while it ran',
        named="shared",
        **{"shared/one": ""},
    ),
    "missed-while-renamed": changes_meanwhile(
        "a file comes, and nobody says so, while a module still compiles that has not found it",
        'return toString (← System.FilePath.pathExists "late")',
        "false",
        write("late", "new"),
        "late",
        "",
        # Lean's record says that nothing was there, so only what does not ask for it before the end misses the change.
        faults=("late",),
    ),
    "read-while-renamed-by-a-link": changes_meanwhile(
        "a file changes under another name than the one by which a module has read it that still compiles, and nobody says so",
        'IO.FS.readFile "two/note"',
        "old",
        write("one/note", "new"),
        "one/note",
        'two/note changed after the compile read it',
        named="two/note",
        first=[link("two", "one")],
        **{"one/note": "old"},
    ),
    "listed-while-renamed-by-a-link": changes_meanwhile(
        "a file comes into a directory under another name than the one by which a module has listed it that still compiles, and nobody says so",
        'return toString (← System.FilePath.readDir "two").size',
        "1",
        write("one/note", "new"),
        "one/note",
        'two"} changed while it ran',
        named="two",
        first=[link("two", "one")],
        **{"one/other": ""},
    ),
    "missed-while-renamed-by-a-link": changes_meanwhile(
        "a file comes under another name than the one by which a module has not found it that still compiles, and nobody says so",
        'return toString (← System.FilePath.pathExists "two/late")',
        "false",
        write("one/late", "new"),
        "one/late",
        "",
        # as in `missed-while-renamed`
        faults=("late",),
        named="two/late",
        first=[link("two", "one")],
        **{"one/other": ""},
    ),
    **{f"reads-at-once-{name}": sees_once(name, "a file changes while a module still compiles that has read it", "old") for name in NAMES},
    **{f"misses-at-once-{name}": sees_once(name, "a file comes while a module still compiles that has not found it", "nothing") for name in NAMES},
    **{f"writes-at-once-{name}": writes_first(name) for name in NAMES},
    **{f"loses-at-once-{name}": loses(name) for name in NAMES},
    **{f"finds-at-once-{name}": finds(name) for name in NAMES},
    "source-while-renamed": changes_meanwhile(
        "the source of a module changes while it compiles",
        'return toString ((← IO.FS.readFile "Garden/Reader.lean").splitOn "another").length',
        "1",
        write("Garden/Reader.lean", ANOTHER),
        "Garden/Reader.lean",
        "its source changed while it compiled",
        faults=(),
        reader=WAITS_OPEN,
        text=ANOTHER,
        # Lake's build fails where a source changes while it compiles.
        is_of_ours=True,
    ),
    "read-and-renamed-itself": Case(
        "a module puts another file where it had read one, and does not say so",
        files(
            **{
                "note": "old",
                "Garden/Itself.lean": WITH
                + 'let was ← IO.FS.readFile "note"\n  Lean.logInfo was\n  if was == "old" then\n    IO.FS.writeFile "aside" "new"\n    IO.FS.rename "aside" "note"\n',
            }
        ),
        # The first build does it. It is no news that the next one starts the module: a build from nothing does it once too.
        [("nothing changes", lambda one: write("note", "new")(one) if one.name == "nothing" else None), ("nor now", nothing)],
        kept={"nor now": ("Garden.A", "Garden.B", "Garden.Itself")},
        lake=False,
        found_by=("own-doing",),
    ),
    # Lean writes down that nothing was there for each file that did not open. Nobody can tell why, so `Shut` compiles in every build. In
    # each of these builds all is decided once more, as `Give` puts another `note` where `Kept` had looked.
    "not-opened-and-decided-twice": Case(
        "a module can not open what is at two paths, in a build that decides all once more for another reason",
        files(
            **{
                "note": "one",
                "shut/in": "",
                "shared/closed": "",
                "Garden/Shut.lean": WITH + TRY('IO.FS.readFile "shut/none"') + "  " + TRY('IO.FS.Handle.mk "shared/closed" .readWrite'),
                "Garden/Kept.lean": WITH + SAY('← IO.FS.readFile "note"'),
                "Garden/Give.lean": puts_twice("two"),
            }
        ),
        [
            ("nothing changes", lambda one: write("note", "two")(one) if one.name == "nothing" else None),
            ("another text is put there", also(write("Garden/Give.lean", puts_twice("three")), lambda one: write("note", "three")(one) if one.name == "nothing" else None)),
            ("nothing changes after it", nothing),
        ],
        first=[mode("shut", 0), mode("shared/closed", 0o444)],
        waits={"before a change": ("Garden.Kept",)},
        unchanged=("shut/none", "shared/closed"),
        kept={"nothing changes after it": ("Garden.A", "Garden.B", "Garden.Kept")},
        # as in `written-beside`
        lake=False,
        rights=True,
        found_by=("not-opened",),
    ),
    # The same, and a module fails in each of these builds. Nothing that it read changes, so there is nothing to say of it.
    "fails-and-decided-twice": Case(
        "a module fails in a build that decides all once more for another reason",
        files(
            **{
                "note": "one",
                "shut/in": "",
                "shared/closed": "",
                "Garden/Fails.lean": "import Garden.A\n\n#eval Garden.nowhere\n",
                "Garden/Kept.lean": WITH + SAY('← IO.FS.readFile "note"'),
                "Garden/Shut.lean": "",
                "Garden/Give.lean": puts_twice("two"),
            }
        ),
        [
            ("nothing changes", lambda one: write("note", "two")(one) if one.name == "nothing" else None),
            ("another text is put there", also(write("Garden/Give.lean", puts_twice("three")), lambda one: write("note", "three")(one) if one.name == "nothing" else None)),
            ("nothing changes after it", nothing),
        ],
        # as in `written-beside`
        waits={"before a change": ("Garden.Kept",)},
        lake=False,
        found_by=("failed-saw",),
    ),
    "rights-beside": Case(
        "compile-time code changes nothing but the rights to a file that compile-time code of another module opens",
        files(**{"Garden/Give.lean": SHUTS("true", 1), "Garden/Open.lean": OPENS}),
        [
            # In the first build the file comes while `Open` waits for it. Here nobody touches it, so the record of `Open` is whole.
            ("nothing changes", nothing),
            ("nobody may write it", write("Garden/Give.lean", SHUTS("false", 2))),
            ("nothing changes after it", nothing),
        ],
        # So `Open` is kept until `Give` has set the rights, and only they can have it compile then. Lean writes down that nothing was
        # there for `Open` then, so it starts at once in each later build, and a third change of the rights would come beside it.
        because={"nobody may write it": {"Garden.Open": '"opens","shared/one"'}},
        unordered=("Garden.Open",),
        # Lake keeps `Garden.Open`: it compares what a module read before anything of this build ran, and never the rights.
        lake=False,
        rights=True,
        found_by=("rights-beside",),
    ),
    "outside": Case(
        "a module reads a file above the project",
        files(**look(SAY('← IO.FS.readFile "../outside/note.txt"'))),
        two_changes("../outside/note.txt", "one\n", "two\n"),
        outside={"note.txt": "one\n"},
    ),
    "link": Case(
        "a module reads a file by a link, and `..` after it leads elsewhere than it seems to",
        files(**look(SAY('← IO.FS.readFile "turn/../note.txt"'))) | {"note.txt": "wrong\n"},
        [
            *two_changes("../outside/note.txt", "one\n", "two\n"),
            ("the file where it seems to lead changes", write("note.txt", "nobody\n")),
            ("the link leads elsewhere", link("turn", "../outside/other/deep")),
        ],
        outside={"note.txt": "one\n", "deep/x": "", "other/note.txt": "three\n", "other/deep/x": ""},
        first=[link("turn", "../outside/deep")],
    ),
    "around": Case(
        "a module reads a file by a way that goes through the toolchain and out of it",
        files(**look(SAY('← IO.FS.readFile "{toolchain}/lib/lean/{up}/../outside/note.txt"'))),
        two_changes("../outside/note.txt", "one\n", "two\n"),
        outside={"note.txt": "one\n"},
    ),
    "source-link": Case(
        "a source is a link, and leads elsewhere",
        files(),
        [("it leads elsewhere", link("Garden/A.lean", "../../outside/two.lean")), ("what it leads to changes", write("../outside/two.lean", "def Garden.a : Nat := 3\n"))],
        outside={"one.lean": A, "two.lean": "def Garden.a : Nat := 2\n"},
        first=[link("Garden/A.lean", "../../outside/one.lean")],
    ),
    "variable": Case(
        "a module reads a variable of the environment",
        files(**look(SAY('(← IO.getEnv "GARDEN_WORD").getD "none"'))),
        [("it is set", setting("GARDEN_WORD", "one")), ("it is another one", setting("GARDEN_WORD", "two"))],
    ),
    "given": Case("a module says what it is given beside its source", files(**look(GIVEN)), [("nothing changes", nothing)]),
    "variable-declared": Case(
        "a module reads a variable that Lake is told to pass on",
        files(**look(SAY('(← IO.getEnv "GARDEN_WORD").getD "none"'))),
        [("it is another one", setting("GARDEN_WORD", "two")), ("and as it was", setting("GARDEN_WORD", "one"))],
        first=[setting("GARDEN_WORD", "one"), setting("LAKE_LEAN_ENV", "GARDEN_WORD")],
    ),
    "unasked": Case(
        "modules that read what no question stands for",
        files(**{f"Garden/{name}.lean": WITH + act for name, act in UNASKED.items()}) | {"notes.txt": "one\n"},
        [("nothing changes", nothing), ("nor now", nothing)],
        never=tuple(f"Garden.{name}" for name in UNASKED),
    ),
    "heartbeats": Case(
        "a module runs out of heartbeats and goes on, and a proof below it changes",
        files(**{"Garden/Tired.lean": TIRED, "Garden/Plain.lean": PLAIN}),
        [("another proof below", write("Garden/B.lean", B.replace(":= rfl\n", ":= Eq.refl _\n"))), ("nothing changes", nothing)],
        because={"another proof below": {"Garden.Tired": ""}},
        kept={"another proof below": ("Garden.A", "Garden.Plain"), "nothing changes": ("Garden", "Garden.A", "Garden.B", "Garden.Plain", "Garden.Tired")},
        found_by=("heartbeats",),
    ),
    "same-time": Case(
        "a source of the same size and times",
        files(),
        [("another definition", same_time("Garden/A.lean", ":= 1", ":= 2")), ("and one more", same_time("Garden/A.lean", ":= 2", ":= 3"))],
    ),
    "no-text": Case("a source is no text for a while", files(), [("it is none", write("Garden/A.lean", b"\xff" + A.encode())), ("and as it was", write("Garden/A.lean", A))]),
    "half-source": Case(
        "a source is half written for a while",
        files(),
        [("half of an import", write("Garden/B.lean", "import Gard")), ("half of a definition", write("Garden/B.lean", B[: len(B) // 2])), ("whole", write("Garden/B.lean", B))],
    ),
    "library-file": Case(
        "a library that needs a file",
        files() | {"lakefile.toml": TOML + LIB + 'needs = ["paper"]\n\n' + NOTES, "notes.txt": "one\n"},
        [("it has another text", write("notes.txt", "two\n")), ("it goes", remove("notes.txt")), ("and comes", write("notes.txt", "two\n"))],
    ),
    "library-library": Case(
        "a library that needs another one",
        files() | {"lakefile.toml": TOML + LIB + 'needs = ["Other"]\n\n[[lean_lib]]\nname = "Other"\n', "Other.lean": "def other : Nat := 1\n"},
        two_changes("Other.lean", "def other : Nat := 1\n", "def other : Nat := 2\n"),
        says="its library needs targets that `lake build` builds first",
    ),
    "package-beside": Case(
        "a package above the project",
        files() | {"lakefile.toml": TOML + '\n[[require]]\nname = "tools"\npath = "../outside/tools"\n' + LIB, "Garden/A.lean": HAMMER},
        two_changes("../outside/tools/Tools.lean", TOOLS["Tools.lean"], "def hammer : Nat := 2\n"),
        outside={f"tools/{path}": text for path, text in TOOLS.items()},
        says="the engine keeps only files below the project",
    ),
    "package-files-beside": Case(
        "a package that puts its C code above the project",
        files()
        | {"lakefile.toml": TOML + '\n[[require]]\nname = "tools"\npath = "tools"\n' + LIB, "Garden/A.lean": HAMMER}
        | {"tools/lakefile.toml": TOOLS["lakefile.toml"].replace("\n\n", '\nirDir = "../../outside/ir"\n\n', 1), "tools/Tools.lean": TOOLS["Tools.lean"]},
        two_changes("tools/Tools.lean", TOOLS["Tools.lean"], "def hammer : Nat := 2\n"),
        says="is no path below the project",
    ),
    "package-inside": Case(
        "a package in a directory of the project",
        files() | {"lakefile.toml": TOML + '\n[[require]]\nname = "tools"\npath = "tools"\n' + LIB, "Garden/A.lean": HAMMER} | {f"tools/{path}": text for path, text in TOOLS.items()},
        [
            *two_changes("tools/Tools.lean", TOOLS["Tools.lean"], "def hammer : Nat := 2\n"),
            ("its settings change", write("tools/lakefile.toml", TOOLS["lakefile.toml"].replace("\n\n", "\nleanOptions = {pp.explicit = true}\n\n", 1))),
        ],
        packages=("tools",),
    ),
    "two-packages": Case(
        "a module that two packages have",
        files() | {"lakefile.toml": TOML + LIB, "shed/lakefile.toml": 'name = "shed"\n\n[[lean_lib]]\nname = "Shed"\nroots = ["Garden.A"]\n', "shed/Garden/A.lean": "def Garden.a : Nat := 5\n"},
        [
            ("the other package comes along", also(write("lakefile.toml", TOML + '\n[[require]]\nname = "shed"\npath = "shed"\n' + LIB), remove("lake-manifest.json"))),
            ("its module changes", write("shed/Garden/A.lean", "def Garden.a : Nat := 6\n")),
            ("it goes", write("lakefile.toml", TOML + LIB)),
        ],
    ),
    "package-by-a-link": Case(
        "a module goes to a package whose build directory is a link to that of the project, and its .olean is taken away",
        SPADED,
        [("it goes to the package", spade_moves(True)), (".olean of Spade", in_build("gone", ".olean", module="Spade")), ("nothing changes", nothing)],
        first=[link("tools/blink", "../.lake/build")],
        packages=("tools",),
        lake=False,
    ),
    "package-by-a-link-and-back": Case(
        "a module goes to a package whose build directory is a link to that of the project, and back",
        SPADED,
        [("it goes to the package", spade_moves(True)), ("and back", spade_moves(False)), ("nothing changes", nothing), ("it goes again", spade_moves(True)), ("nor now", nothing)],
        first=[link("tools/blink", "../.lake/build")],
        packages=("tools",),
    ),
    "two-libraries": Case(
        "two libraries that have a module, with other settings",
        files() | {"lakefile.toml": TOML + LIB + 'globs = ["Garden", "Garden.+"]\n\n[[lean_lib]]\nname = "Strict"\nroots = ["Garden.A"]\nleanOptions = {maxRecDepth = 1000}\n'},
        two_changes("Garden/A.lean", A, "def Garden.a : Nat := 2\n"),
        says="depends on the names of the modules that import it",
    ),
    "two-libraries-alike": Case(
        "two libraries that have a module, with the same settings",
        files() | {"lakefile.toml": TOML + LIB + 'globs = ["Garden", "Garden.+"]\n\n[[lean_lib]]\nname = "Strict"\nroots = ["Garden.A"]\n'},
        two_changes("Garden/A.lean", A, "def Garden.a : Nat := 2\n"),
    ),
    "glob": Case(
        "a library that has all modules of a directory",
        files() | {"lakefile.toml": TOML + LIB + 'globs = ["Garden", "Garden.+"]\n'},
        [
            ("one more comes", write("Garden/More.lean", "import Garden.A\ndef Garden.more : Nat := Garden.a\n")),
            ("another one uses it", write("Garden/Last.lean", "import Garden.More\ndef Garden.last : Nat := Garden.more\n")),
            ("the first one goes, and the other one stays", remove("Garden/More.lean")),
            ("both are gone", remove("Garden/Last.lean")),
        ],
    ),
    "program-imported": Case(
        "a module imports the root of a program",
        files() | {"lakefile.toml": TOML + LIB + '\n[[lean_exe]]\nname = "tool"\nroot = "Tool"\n', "Tool.lean": "def main : IO Unit := pure ()\n"},
        [("it imports it", write("Garden/A.lean", "import Tool\n" + A)), ("and no longer", write("Garden/A.lean", A))],
    ),
    "program": Case(
        "the project builds a program",
        files()
        | {
            "lakefile.toml": 'name = "garden"\ndefaultTargets = ["tool"]\n' + LIB + '\n[[lean_exe]]\nname = "tool"\nroot = "Tool"\n',
            "Tool.lean": "import Garden.B\n\ndef main : IO Unit := IO.println Garden.b\n",
        },
        two_changes("Garden/A.lean", A, "def Garden.a : Nat := 2\n"),
        says="and this program does not",
    ),
    "target-gone": Case(
        "the project builds something that is not there, for a while",
        files(),
        [("it names it", write("lakefile.toml", TOML.replace('["Garden"]', '["Garden", "nobody"]') + LIB)), ("and no longer", write("lakefile.toml", TOML + LIB))],
    ),
    "targets": Case(
        "the project builds something else",
        files() | {"lakefile.toml": TOML.replace('["Garden"]', '["Small"]') + LIB + '\n[[lean_lib]]\nname = "Small"\nroots = ["Garden.A"]\n'},
        [
            ("a definition changes", write("Garden/A.lean", "def Garden.a : Nat := 2\n")),
            ("all is built", write("lakefile.toml", TOML + LIB + '\n[[lean_lib]]\nname = "Small"\nroots = ["Garden.A"]\n')),
        ],
    ),
    "imports-in-a-circle": Case(
        "two modules import each other for a while, and one imports itself",
        files(),
        [
            ("each other", write("Garden/A.lean", "import Garden.B\n" + A)),
            ("itself", write("Garden/A.lean", "import Garden.A\n" + A)),
            ("and no longer", write("Garden/A.lean", A)),
        ],
    ),
    "line-ends": Case(
        "the lines of a source end in another way",
        files() | {"Garden/A.lean": A + '/-- one\ntwo -/\ndef Garden.text : String := "one\ntwo"\n#print Garden.text\n'},
        [
            ("as on Windows", write("Garden/A.lean", (A + '/-- one\ntwo -/\ndef Garden.text : String := "one\ntwo"\n#print Garden.text\n').replace("\n", "\r\n"))),
            ("no last one", write("Garden/A.lean", A.rstrip())),
        ],
    ),
    "target-module": Case(
        "the project builds one module, and then another one",
        files() | {"lakefile.toml": TOML.replace('["Garden"]', '["Garden.A"]') + LIB},
        [
            ("a definition changes", write("Garden/A.lean", "def Garden.a : Nat := 2\n")),
            ("the module above it", write("lakefile.toml", TOML.replace('["Garden"]', '["Garden.B"]') + LIB)),
        ],
    ),
    "lakefile-in-lean": Case(
        "the project's own file is one in Lean",
        {name: text for name, text in files(**{"Garden/Look.lean": "import Garden.B\n#print Garden.b_eq\n"}).items() if name != "lakefile.toml"} | {"lakefile.lean": LAKEFILE},
        [
            ("a definition changes", write("Garden/A.lean", "def Garden.a : Nat := 2\n")),
            ("an option", write("lakefile.lean", LAKEFILE.replace("where\n", "where\n  leanOptions := #[⟨`pp.explicit, true⟩]\n", 1))),
            ("something that no build sees", write("lakefile.lean", LAKEFILE + "\nscript nothing do return 0\n")),
            ("an error", write("lakefile.lean", LAKEFILE + "\nlean_lib\n")),
            ("and none", write("lakefile.lean", LAKEFILE)),
        ],
    ),
    "options-of-all": Case(
        "the settings of all libraries change",
        files(**{"Garden/Look.lean": "import Garden.B\n#print Garden.b_eq\n"}),
        [
            ("an option", write("lakefile.toml", TOML + "leanOptions = {pp.explicit = true}\n" + LIB)),
            ("how the C code is made", write("lakefile.toml", TOML + 'buildType = "debug"\n' + LIB)),
            ("none again", write("lakefile.toml", TOML + LIB)),
        ],
    ),
    "options": Case(
        "the settings of a library change",
        files(**{"Garden/Look.lean": "import Garden.B\n#print Garden.b_eq\n"}),
        [
            ("an option", write("lakefile.toml", TOML + LIB + "leanOptions = {pp.explicit = true}\n")),
            ("an argument", write("lakefile.toml", TOML + LIB + 'moreLeanArgs = ["-Dpp.all=true"]\n')),
            ("none again", write("lakefile.toml", TOML + LIB)),
        ],
    ),
    # Lake says of these that they do not count, so a module keeps the messages that it had with others
    "options-weak": Case(
        "the settings of a library that Lake calls weak change",
        files(**{"Garden/Look.lean": "import Garden.B\ndef Garden.look : Nat := 1\n"}),
        [("an option", write("lakefile.toml", TOML + LIB + 'weakLeanArgs = ["-Dpp.explicit=true"]\n')), ("none again", write("lakefile.toml", TOML + LIB))],
    ),
    "source-directory": Case(
        "the sources are looked for in another directory",
        files() | {"src/Garden.lean": "import Garden.B\n", "src/Garden/A.lean": "def Garden.a : Nat := 7\n", "src/Garden/B.lean": B},
        [("another directory", write("lakefile.toml", TOML + LIB + 'srcDir = "src"\n')), ("the old one", write("lakefile.toml", TOML + LIB))],
    ),
    "opened": Case(
        "a module can read what Lean stores, past all records",
        files(
            **{
                "Garden/A.lean": "module\n\npublic def Garden.a : Nat := 1\ndef hidden : Nat := 1\n",
                "Garden/Open.lean": "module\n\nimport all Lean.Environment\nimport all Garden.A\n\npublic def Garden.open : Nat := 1\n",
            }
        ),
        [("what it imports changes", write("Garden/A.lean", "module\n\npublic def Garden.a : Nat := 1\ndef hidden : Nat := 2\n"))],
    ),
    "build-files-half": Case(
        "files of the build directory are half written",
        files(),
        [(f"{part} of Garden.A", in_build("half", part)) for part in (".olean", ".ilean", ".qcontrib", ".c")]
        + [("and a definition changes with it", lambda one: (in_build("half", ".qcontrib")(one), write("Garden/A.lean", "def Garden.a : Nat := 2\n")(one)))],
        lake=False,
    ),
    "build-files-other": Case(
        "files of the build directory have another byte",
        files(),
        [(f"{part} of Garden.A", in_build("other", part)) for part in (".olean", ".ilean", ".qcontrib", ".c")]
        + [("and a definition changes with it", lambda one: (in_build("other", ".olean")(one), write("Garden/A.lean", "def Garden.a : Nat := 2\n")(one)))],
        lake=False,
    ),
    "build-files-gone": Case(
        "files of the build directory are gone",
        files(),
        [(f"{part} of Garden.A", in_build("gone", part)) for part in (".olean", ".ilean", ".qcontrib", ".c")] + [("all of Garden.A", in_build("gone", ".olean", ".ilean", ".qcontrib", ".c"))],
        lake=False,
    ),
    "build-files-shut": Case(
        "nobody may read files of the build directory",
        files(),
        [
            (".olean of Garden.A", in_build("shut", ".olean")),
            ("nothing changes", nothing),
            (".olean of Garden.A, and its importer changes", also(in_build("shut", ".olean"), write("Garden/B.lean", B + "-- again\n"))),
            ("nothing changes then", nothing),
            (".ilean of Garden.A", in_build("shut", ".ilean")),
            (".c of Garden.A", in_build("shut", ".c")),
        ],
        kept=dict.fromkeys(("nothing changes", "nothing changes then"), ("Garden", "Garden.A", "Garden.B")),
        rights=True,
        found_by=("unread",),
    ),
    "build-files-read-only": Case(
        "nobody may write files of the build directory",
        files(),
        [
            ("files of Garden.A", in_build("read-only", ".olean", ".ilean", ".c")),
            ("and a definition changes", write("Garden/A.lean", "def Garden.a : Nat := 2\n")),
            ("again, and at once a definition changes", also(in_build("read-only", ".olean", ".ilean", ".c"), write("Garden/A.lean", "def Garden.a : Nat := 3\n"))),
        ],
        rights=True,
    ),
    # Lake fails too, and leaves the older files
    "build-directory-read-only": Case(
        "nobody may put a file in the build directory",
        files(),
        [
            ("nothing else changes", build_directory(0o555)),
            ("a definition changes", write("Garden/A.lean", "def Garden.a : Nat := 2\n")),
            ("and its owner may", build_directory(0o755)),
        ],
        says="Permission denied",
        kept={"nothing else changes": ("Garden", "Garden.A", "Garden.B")},
        lake=False,
        rights=True,
    ),
    "killed": Case(
        "the program is killed while a module compiles",
        files(**{"Garden/Slow.lean": SLOW}),
        [
            ("a definition changes, and it is killed", lambda one: (write("Garden/A.lean", "def Garden.a : Nat := 2\n")(one), during("Garden.Slow", kill=True)(one))),
            (
                "another one, and it is killed twice",
                lambda one: (write("Garden/A.lean", "def Garden.a : Nat := 3\n")(one), during("Garden.Slow", kill=True)(one), during("Garden.Slow", kill=True)(one)),
            ),
        ],
        lake=False,
    ),
    "twice-at-once": Case(
        "the program runs twice at once in one directory",
        files(**{"Garden/Slow.lean": SLOW}),
        [("a definition changes", lambda one: (write("Garden/A.lean", "def Garden.a : Nat := 2\n")(one), twice(one))), ("nothing changes", twice)],
        lake=False,
    ),
    "changed-meanwhile": Case(
        "a source changes while it compiles",
        files(**{"Garden/Slow.lean": SLOW}),
        [
            ("its own", lambda one: (write("Garden/Slow.lean", SLOW + "-- one\n")(one), during("Garden.Slow", write("Garden/Slow.lean", SLOW.replace("+ 1", "+ 2")))(one))),
            ("that of its import", lambda one: (write("Garden/Slow.lean", SLOW + "-- two\n")(one), during("Garden.Slow", write("Garden/A.lean", "def Garden.a : Nat := 2\n"))(one))),
            (
                "that of its import, and as it was before it ends",
                lambda one: (write("Garden/Slow.lean", SLOW + "-- three\n")(one), during("Garden.Slow", write("Garden/A.lean", A), write("Garden/A.lean", "def Garden.a : Nat := 2\n"))(one)),
            ),
        ],
        lake=False,
    ),
    "read-meanwhile": Case(
        "a file changes after a compile read it, and before that ended",
        files(**{"Garden/Look.lean": WITH + SAY('← IO.FS.readFile "notes.txt"') + "\nrun_cmd IO.sleep 4000\n"}) | {"notes.txt": "one\n"},
        [("it changes", lambda one: (write("notes.txt", "two\n")(one), during("Garden.Look", write("notes.txt", "three\n"))(one)))],
        lake=False,
    ),
    "shut-meanwhile": look_meanwhile("nobody may read a directory any more, after a module opened it", OPEN("seeds", "read"), mode("seeds", 0o111), rights=True, found_by=("before", "late")),
    "hidden-meanwhile": look_meanwhile(
        "nobody may search a directory any more, after a module found a file in it",
        SAY('← System.FilePath.pathExists "seeds/bean"'),
        mode("seeds", 0o000),
        rights=True,
        found_by=("during", "late"),
    ),
    "read-below-meanwhile": look_meanwhile(
        "nobody may search a directory any more, after a module read a file in it",
        SAY('← IO.FS.readFile "seeds/bean"'),
        mode("seeds", 0o000),
        rights=True,
        found_by=("late",),
    ),
    "listed-meanwhile": look_meanwhile(
        "nobody may list a directory any more, after a module listed it",
        SAY('(← System.FilePath.readDir "seeds").size'),
        mode("seeds", 0o333),
        rights=True,
        found_by=("during", "late"),
    ),
    "added-and-shut-meanwhile": look_meanwhile(
        "nobody may read a directory any more, and then it gets another entry, after a module opened it",
        OPEN("seeds", "read"),
        lambda one: (mode("seeds", 0o333)(one), time.sleep(0.05), write("seeds/pea", "")(one)),
        rights=True,
        found_by=("before", "late"),
    ),
    "hidden-above-meanwhile": look_meanwhile(
        "nobody may search a directory further up any more, after a module read a file below it",
        SAY('← IO.FS.readFile "seeds/deep/pea"'),
        mode("seeds", 0o000),
        rights=True,
        found_by=("late",),
    ),
    "unhidden-above-meanwhile": look_meanwhile(
        "a directory further up may be searched, after a module looked for a file below it",
        TRY('IO.FS.readFile "seeds/deep/pea"'),
        mode("seeds", 0o755),
        first=[mode("seeds", 0o600)],
        rights=True,
        found_by=("late",),
    ),
    "unlocked-meanwhile": look_meanwhile(
        "a file may be read, after a module tried to",
        TRY('IO.FS.readFile "notes.txt"'),
        mode("notes.txt", 0o644),
        first=[mode("notes.txt", 0o000)],
        rights=True,
        found_by=("late",),
    ),
    "unlocked-for-writing-meanwhile": look_meanwhile(
        "a file may be written, after a module tried to open it to read and to write",
        TRY('IO.FS.Handle.mk "notes.txt" .readWrite'),
        mode("notes.txt", 0o644),
        first=[mode("notes.txt", 0o444)],
        rights=True,
        found_by=("late",),
    ),
    "unlocked-directory-meanwhile": look_meanwhile(
        "a directory may be read, after a module tried to open it",
        TRY('IO.FS.Handle.mk "seeds" .read'),
        mode("seeds", 0o755),
        first=[mode("seeds", 0o111)],
        rights=True,
        found_by=("late",),
    ),
    "unlocked-and-added-meanwhile": look_meanwhile(
        "a directory may be read, and then it gets another entry, after a module tried to open it",
        TRY('IO.FS.Handle.mk "seeds" .read'),
        lambda one: (mode("seeds", 0o755)(one), time.sleep(0.05), write("seeds/pea", "")(one)),
        first=[mode("seeds", 0o111)],
        rights=True,
        found_by=("late",),
    ),
    "rights-meanwhile": look_meanwhile(
        "nobody may write a file any more, after a module opened it to read and to write, and its text stays as it was",
        OPEN("notes.txt", "readWrite"),
        mode("notes.txt", 0o444),
        rights=True,
        found_by=("during", "late"),
    ),
    "error-meanwhile": look_meanwhile(
        "a file comes where a directory was missing, after a module looked below it",
        TRY('IO.FS.readFile "item/child"'),
        write("item", "one\n"),
    ),
    "opened-meanwhile": look_meanwhile(
        "a directory may be searched, after a module looked for something in it",
        TRY('IO.FS.readFile "seeds/pea"'),
        mode("seeds", 0o755),
        first=[mode("seeds", 0o600)],
        rights=True,
        found_by=("late",),
    ),
}


def toolchain_case(root):
    """The case that changes a file of this copy of the toolchain, and leaves it as it was. It runs alone."""
    library = root / "lib/lean/libleanshared.so"
    whole = library.read_bytes()

    def put(data):
        # a new file, as whoever installs a toolchain makes it: the old one may be in use
        def step(one):
            new = library.with_name(library.name + ".new")
            new.write_bytes(data)
            shutil.copymode(library, new)
            new.replace(library)

        return step

    other, first = put(whole.replace(toolchain.SAYS, toolchain.SAYS_ELSE)), put(whole)
    a = lambda number: write("Garden/A.lean", f"def Garden.a : Nat := {number}\n")
    return Case(
        "another Lean comes and goes, and the sources change with it and without it",
        files(**{"Garden/Warning.lean": toolchain.PLOT["Garden/B.lean"] + "\n#eval Garden.a\n"}),
        [
            ("another Lean, and another definition", also(other, a(2))),
            ("the first definition", also(other, a(1))),
            ("the first Lean, and another definition", also(first, a(2))),
            ("another Lean", also(other, a(2))),
            ("the first Lean, and the first definition", also(first, a(1))),
        ],
        lake=False,
        unrecorded=("another Lean, and another definition", "the first definition", "another Lean"),
    )


class World:
    """The programs of one lane, and the build from nothing."""

    def __init__(self, options, number):
        self.rights_bind = rights_bind(options.work)
        self.faults = options.of_faults
        lane = Lane(options, number)
        self.programs, self.nothing = lane.programs, lane.nothing

    def begin(self, one: Program, case):
        # of the case before: another checkout, and directories that may not be read, which nothing could remove
        one.tree = one.dir / "tree"
        if one.tree.exists():
            subprocess.run(["chmod", "-R", "u+rwX", one.tree], check=True)
        shutil.rmtree(one.dir / "elsewhere", ignore_errors=True)
        one.clear()
        one.limit = case.limit
        outside = one.tree.parent / "outside"
        shutil.rmtree(outside, ignore_errors=True)
        toolchain = str(one.builds.toolchain)
        # up from its `lib/lean` to the root, and down to the project
        up = "/".join([".."] * (toolchain.count("/") + 2)) + str(one.tree)
        places = {"{toolchain}": toolchain, "{up}": up, "{tree}": str(one.tree)}
        for path, text in case.files.items():
            for name, place in places.items():
                text = text.replace(name, place) if isinstance(text, str) else text
            write(path, text)(one)
        for path, text in case.outside.items():
            write(f"../outside/{path}", text)(one)
        for step in case.first:
            step(one)

    def fresh(self, case, count):
        """What a build from nothing gives after so many of the changes."""
        self.nothing.set = {}
        self.begin(self.nothing, case)
        for _, change in case.changes[:count]:
            change(self.nothing)
        forget(self.nothing)
        return self.build(self.nothing, case)

    def build(self, one, case):
        """One build, with what it left for the modules of the packages."""
        done = one.build()
        for package in case.packages:
            tree = one.tree / package
            done.parts |= by_module(tree, {"built": built(tree), "errors": None})
        return done

    def run(self, name, case):
        if case.rights and not self.rights_bind:
            return [(name, program.name, "all of it", "NOT JUDGED", "UNKNOWN: access rights do not bind this user", {}) for program in self.programs]
        if missing := [tool for tool in case.needs if not shutil.which(tool, path=self.nothing.builds.env["PATH"])]:
            return [(name, program.name, "all of it", "NOT JUDGED", f"UNKNOWN: there is no program {missing}, without which Lake can't build it", {}) for program in self.programs]
        rows = []
        fresh = [self.fresh(case, count) for count in range(len(case.changes) + 1)]
        for program in self.programs:
            if program.name in LAKE and not case.lake or program.name in self.faults and program.name not in case.found_by:
                continue
            usual = dict(program.set)
            self.begin(program, case)
            for count, right in enumerate(fresh):
                what = "before a change" if not count else case.changes[count - 1][0]
                try:
                    if count:
                        case.changes[count - 1][1](program)
                    only = BODIES if what in case.unrecorded else None
                    rows.append((name, program.name, what, *self.judge(case, self.build(program, case), right, bool(count), only, case.kept.get(what, ()), case.because.get(what, {}), case.waits.get(what, ()), case.meanwhile.get(what, ()))))
                except RuntimeError as why:
                    rows.append((name, program.name, what, "NOT JUDGED", str(why), {}))
            program.set = usual
        return rows

    def judge(self, case, ours, right, is_later, only, keeps, because, waits, meanwhile):
        """What a build came to, a reason, and what ran."""
        gives, says = right.given(), f": {complaint(ours.said)}"
        if ours.exit < 0:
            return "WRONG", f"it ended by the signal {-ours.exit}{says}", ours.ran
        # Where only one of the two compiled, the other one was kept, and that is judged below.
        if APART in right.said or APART in ours.said and "Garden.Reader" in ours.ran:
            return "NOT JUDGED", APART, ours.ran
        # Lake does not say what it has, and leaves the older files of what failed
        has = ours.has if ours.has is not None else ours.given() & gives if ours.exit and right.exit else ours.given()
        told = bool(case.says) and case.says in ours.said
        if right.exit and not ours.exit and not told:
            return "WRONG", f"it ends well, and the one from nothing does not: {complaint(right.said)}", ours.ran
        parts_of = lambda build, module: {part: is_ for part, is_ in build.parts.get(module, {}).items() if not only or part in only}
        wrong = {}
        for module in sorted(has):
            a, b = parts_of(ours, module), parts_of(right, module)
            if a != b:
                wrong[module] = sorted(part for part in a.keys() | b.keys() if a.get(part) != b.get(part))
        if wrong:
            return "WRONG", f"{ {module: (parts, 'compiled' if module in ours.ran else 'KEPT') for module, parts in wrong.items()} }", ours.ran
        if is_later and (kept := [module for module in case.never if module not in ours.ran]) and ours.has is not None:
            return "WRONG", f"kept, and nobody can tell what they read: {kept}", ours.ran
        if ours.has is not None and (other := {module: ours.ran.get(module, "KEPT") for module, reason in because.items() if module not in ours.ran or reason not in ours.ran[module]}):
            return "WRONG", f"these have to compile, and for the reason of the case: {other}", ours.ran
        lines = [line for line in ours.said.splitlines() if WAITS in line]
        if ours.has is not None and (untold := [module for module in waits if not any(f"{module}: " in line for line in lines)]):
            return "WRONG", f"it does not say that the next build starts these: {untold}", ours.ran
        may_come = tuple(f"{module}: " for module in case.unordered)
        after = [line for line in lines if AFTER in line and not line.startswith((*may_come, *(f"{module}: " for module in waits)))]
        if ours.has is not None and after:
            return "WRONG", f"it says that something changed after a module had run, where nothing did: {after}", ours.ran
        if untrue := [line for line in ours.said.splitlines() if any(f"{path} changed " in line for path in case.unchanged)]:
            return "WRONG", f"it says that something changed where nothing did: {untrue}", ours.ran
        while_it_ran = sorted(line for line in ours.said.splitlines() if line.endswith(MEANWHILE) and not line.startswith(may_come))
        if ours.has is not None and while_it_ran != sorted(f"{module}: {path}{MEANWHILE}" for module, path in meanwhile):
            return "WRONG", f"what it says of changes while a module compiled is not {list(meanwhile)}: {while_it_ran}", ours.ran
        if ours.has is not None and (again := sorted(set(keeps) & ours.ran.keys())):
            return "MORE", f"it compiled what it had to keep: {again}", ours.ran
        if has != gives or bool(ours.exit) != bool(right.exit):
            if told and has <= gives:
                return "not built", case.says, ours.ran
            return "LESS" if has <= gives else "WRONG", f"it has not {sorted(gives - has)}, and ends with {ours.exit}, the one from nothing with {right.exit}{says}", ours.ran
        return "equal" if not right.exit else "fails too", "" if not right.exit else says[2:], ours.ran


def complaint(said):
    lines = [line for line in said.splitlines() if line.startswith(("error", "failed", "leanplug: ", "no run"))]
    return " | ".join(lines)[:500] or said[-300:]


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("work", "toolchain"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--lake", nargs="+", choices=[*LAKE, "none"], default=["lake"])
    for name in ("program", "control"):
        parser.add_argument(f"--{name}", type=named, action="append", default=[], metavar="NAME=COMMAND")
    parser.add_argument("--faults", metavar="COMMAND", help="the program of faults.py, for the cases that name a fault")
    parser.add_argument("--copy-toolchain", action="store_true")
    parser.add_argument("--wrap", default="")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=1)
    parser.add_argument("cases", nargs="*", metavar="CASE")
    options = parser.parse_args()
    if unknown := set(options.cases) - CASES.keys():
        sys.exit(f"there is no case {sorted(unknown)}")
    options.of_faults = {fault for name in options.cases or CASES for fault in CASES[name].found_by} if options.faults else set()
    if unknown := options.of_faults - faults.names().keys():
        sys.exit(f"there is no fault {sorted(unknown)}")
    if unnamed := faults.OF_SURROUNDINGS - {fault for case in CASES.values() for fault in case.found_by}:
        sys.exit(f"no case names the fault {sorted(unnamed)}, so nothing shows that a case finds it")
    controls = dict(options.control) | {name: f"LEANPLUG_FAULT={name} {options.faults}" for name in sorted(options.of_faults)}
    options.programs = {name: [*LAKE[name], "lake", "build", "-v"] for name in options.lake if name != "none"} | dict(options.program) | controls
    work = pathlib.Path(options.work).resolve()
    if work.exists():
        # a run before can have left directories in which nobody may do a thing
        subprocess.run(["chmod", "-R", "u+rwX", work], check=True)
        shutil.rmtree(work)
    work.mkdir(parents=True)
    lanes = queue.SimpleQueue()
    for number in range(options.lanes):
        lanes.put(World(options, number))
    rows, lock = [], threading.Lock()

    def run(name):
        case, world = CASES[name], lanes.get()
        try:
            found = world.run(name, case)
        finally:
            lanes.put(world)
        with lock:
            rows.extend(found)
            print(f"{name} ({case.what})", flush=True)
            for _, program, what, came, why, ran in found:
                print(f"    {program}, {what}: {came}{', ' + why if why else ''}; compiled {sorted(ran)}"[:1100], flush=True)

    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        for done in [pool.submit(run, name) for name in options.cases or CASES]:
            done.result()
    if options.copy_toolchain:
        options.toolchain = str(shutil.copytree(options.toolchain, work / "toolchain", symlinks=True))
        CASES["toolchain"] = toolchain_case(work / "toolchain")
        lanes = queue.SimpleQueue()
        lanes.put(World(options, options.lanes))
        run("toolchain")
    good = bool(rows)
    for program in options.programs:
        mine = [row for row in rows if row[1] == program]
        of = lambda came, mine=mine: [(name, what) for name, _, what, one, _, _ in mine if one == came]
        print(
            f"{program}: {len(mine)} builds, equal {len(of('equal'))}, fails as from nothing {len(of('fails too'))}, WRONG {of('WRONG')}, compiled too much {of('MORE')}, not judged {of('NOT JUDGED')}, has less {of('LESS')}, not built, as it says {of('not built')}"
            + ("; a control" if program in controls else "")
        )
        good &= bool(of("WRONG")) if program in controls else not (of("WRONG") or of("MORE") or of("NOT JUDGED") or of("LESS")) and bool(mine)
    for name in options.cases or CASES:
        for fault in CASES[name].found_by if options.faults else ():
            if not any((case, program, came) == (name, fault, "WRONG") for case, program, _, came, _, _ in rows):
                print(f"{name}: THE FAULT {fault} IS NOT FOUND")
                good = False
    return 0 if good else 1


if __name__ == "__main__":
    sys.exit(main())
