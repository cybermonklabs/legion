#!/usr/bin/env python3
"""Two builds at once: in one checkout, in two checkouts with one store, with one of them killed, with two versions of one
module, and with a dependency by path that another build writes. Each build is held against `lake build` from nothing of
the sources that it had.

    at_once.py --work DIR --toolchain DIR --program COMMAND [--holds COMMAND] [--with NAME=VALUE]... [--jobs N] [--lanes N]
        [CASE...]

COMMAND is `leanplug`, with variables before it where it needs some. `lakeside` is beside it, where LAKESIDE says, or where
`build.sh` puts it, and so is `farside`. `--holds` is a `leanplug` built with debug assertions, which stops at a place that
LEANPLUG_HOLDS names (`src/hold.rs`): the cases that need such a stop run with it, and say UNKNOWN where it never stops.
`--with` gives each build of the plug-in another variable: with those of `LAKE_REMOTE_EXEC...` the modules compile on a build
service, and where LAKE_REMOTE_EXEC_LAZY is 1 each build that is held against a build from nothing is one with `--files`. The
cases:

    same-checkout        a second build in the same checkout while the first compiles Plot.Slow
    two-checkouts        two checkouts with one store and the same sources build at once; a third one takes all from the store
    killed-compiling     the same, and one of the two is killed while its `lean` compiles Plot.Slow
    killed-placing       the same, killed once the first file of Plot.Slow is in its place and the others are not (a stop)
    killed-ran           the same, killed once Plot.Slow's files are in place and before the engine took its end (a stop)
    two-versions         two checkouts with one store compile Plot.Say against two versions of Plot.A: its `.olean` is the
                         same in both, and its message is not. The first is stopped after the compile, before the engine
                         took its end, while the second builds to its end. Then each takes the other's sources
    two-versions-killed  the same, and the first is killed where it was stopped
    shared-dependency    a package `dep` inside the project, which another build (with `dep` as its root) compiles anew
                         while the project's build compiles Plot.Slow: Dep.B gets another value. Then the project builds
                         again, and once more
    shared-dependency-back  the same, and the source of Dep.B is as before when the project builds again

In each case every build has to end well, or say why, and each checkout has to hold, after its last build, every file and
message that `lake build` from nothing of its sources leaves; where nothing changed after that, a build compiles nothing. A
checkout that nobody built again after a case's race is held against a build from nothing of the sources that it had then.
The files of a checkout are compared once more with a byte put into one of them: that has to be found, else the case can not
see anything and is UNKNOWN. A case that could not make its situation, such as a kill that came after the compile had ended,
is UNKNOWN too. Ends with 1 where something failed, 2 where something could not be told, and 0 where all is well.
"""

import argparse
import concurrent.futures
import hashlib
import os
import pathlib
import re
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
LAKEFILE = 'name = "plot"\ndefaultTargets = ["Plot"]\n\n[[lean_lib]]\nname = "Plot"\n'
WITH_DEP = 'name = "plot"\ndefaultTargets = ["Plot"]\n\n[[require]]\nname = "dep"\npath = "dep"\n\n[[lean_lib]]\nname = "Plot"\n'
# Only Dep.B, so that the build of `dep` makes no module that the project's does not make
DEP = 'name = "dep"\ndefaultTargets = ["Dep"]\n\n[[lean_lib]]\nname = "Dep"\nroots = ["Dep.B"]\n'
# a line of the engine about a module: what became of it and its name
UNIT = re.compile(r"^(kept|restored|ran|failed|no run)\s+(\S+?)(?::\s| \(|:?$)", re.M)


def plot(a=1, say="", slow=""):
    """The sources of the project: Plot.Say has a message that gives the value of Plot.a, and its `.olean` does not hold it."""
    return {
        "lakefile.toml": LAKEFILE,
        "Plot.lean": "import Plot.Top\n",
        "Plot/A.lean": f"def Plot.a : Nat := {a}\n",
        "Plot/Say.lean": "import Plot.A\n\n#eval Plot.a\n\ndef Plot.say : Nat := 7\n" + say,
        "Plot/Slow.lean": f"import Plot.A\nimport Lean.Elab.Command\n\nrun_cmd IO.sleep {SLEEP}\n\ndef Plot.slow : Nat := Plot.a + 1\n" + slow,
        "Plot/Top.lean": "import Plot.Slow\nimport Plot.Say\n\n#eval Plot.slow + Plot.say\n\ndef Plot.top : Nat := Plot.slow + Plot.say\n",
    }


def with_dep(b=1, slow="", edited=""):
    """A project that requires the package `dep` in its directory. Plot.Late and Plot.Edited are decided after Plot.Slow, and
    say the value of Dep.b; the source of Plot.Edited changes with each race, and that of Plot.Late does not. Plot.Slow imports
    Dep.B, so that Dep.B is decided before Plot.Slow compiles."""
    return {
        "lakefile.toml": WITH_DEP,
        "Plot.lean": "import Plot.Late\nimport Plot.Edited\n",
        "Plot/Slow.lean": f"import Dep.B\nimport Lean.Elab.Command\n\nrun_cmd IO.sleep {SLEEP}\n\ndef Plot.slow : Nat := 1\n" + slow,
        "Plot/Late.lean": "import Plot.Slow\nimport Dep.B\n\n#eval Dep.b\n\ndef Plot.late : Nat := Dep.b + Plot.slow\n",
        "Plot/Edited.lean": "import Plot.Slow\nimport Dep.B\n\n#eval Dep.b + 1\n\ndef Plot.edited : Nat := Dep.b\n" + edited,
        "dep/lakefile.toml": DEP,
        "dep/Dep/B.lean": f"def Dep.b : Nat := {b}\n",
    }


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


class Build:
    """What one build of the plug-in came to."""

    def __init__(self, code, text):
        self.code, self.text = code, text
        lines = [(found[1], found[2]) for found in UNIT.finditer(text) if ":" not in found[2]]
        self.ran = sorted(name for what, name in lines if what in ("ran", "failed"))
        self.restored = sorted(name for what, name in lines if what == "restored")
        self.failed = sorted(name for what, name in lines if what == "failed")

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
    """A project in a directory of its own, which the plug-in builds with a store that other checkouts can have too."""

    def __init__(self, case, name, store, root=None):
        self.case, self.name = case, name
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
        env = self.case.env | dict(word.split("=", 1) for word in words[:count]) | options.service
        env |= {"HOME": str(self.case.dir / "home"), "LEANPLUG_HOLDS": str(self.holds)}
        command = [*words[count:], "run", "--store", str(self.store), "--root", str(self.tree), "--jobs", str(options.jobs), *more]
        return command, env

    def build(self, held=False, more=()):
        command, env = self.command(held, more)
        done = within(command, LIMIT, cwd=self.tree, env=env, stderr=subprocess.STDOUT)
        return Build(done.returncode, done.stdout or "")

    def start(self, held=False):
        command, env = self.command(held)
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
        if self.case.options.lazy:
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


def two_versions(case, kill):
    """Two checkouts with one store compile Plot.Say against two versions of Plot.A. The first is stopped once its compile of
    Plot.Say ended and its files are in their places, before the engine took that end, while the second builds to its end;
    then the first goes on, or is killed and builds again. At last each takes the sources of the other."""
    made = based(case, ["one", "two"], plot(a=1))
    if not made:
        return
    one, two = made
    one.put(plot(a=1, say="-- again\n"))
    two.put(plot(a=2, say="-- again\n"))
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
    olean = one.tree / ".lake/build" / say
    case.known("the compile that ended is that of Plot.Say", olean.exists() and not one.compiling("Plot.Say") and olean.stat().st_mtime >= started - 1)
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


def shared_dependency(case, back):
    """The project's package `dep` lies in its directory, and a build with `dep` as its root compiles Dep.B anew with another
    value while the project's build compiles Plot.Slow, after it decided Dep.B. Then the project builds again, with the
    source of Dep.B as the other build left it, or as it was before."""
    project = Checkout(case, "project", case.dir / "store")
    project.put(with_dep(b=1))
    dep = Checkout(case, "dep", case.dir / "store-dep", root=project.tree / "dep")
    dep.files = {path.removeprefix("dep/"): text for path, text in project.files.items() if path.startswith("dep/")}
    for each in (project, dep):
        done = each.build()
        if not case.known(f"the {each.name} is built before the race", done.code == 0, done.text[-600:]):
            return
    before = dict(project.files)
    project.put(with_dep(b=1, slow="-- 1\n", edited="-- 1\n"))
    race = dict(project.files)
    first = project.start()
    stage = until(lambda: project.compiling("Plot.Slow"), while_=lambda: first.poll() is None)
    if not case.known("the project's build compiles Plot.Slow", stage is not None):
        project.ended(first)
        return
    changed = with_dep(b=2, slow="-- 1\n", edited="-- 1\n")
    dep.put({"Dep/B.lean": changed["dep/Dep/B.lean"]})
    other = dep.build()
    case.ends_well("the build of dep, while that of the project compiles Plot.Slow", other)
    case.known("it ended while Plot.Slow still compiled", stage.exists() and first.poll() is None)
    case.known("it compiled Dep.B", "Dep.B" in other.ran, other)
    done = project.ended(first)
    case.say(f"the project's build in which Dep.B changed: {done}")
    for line in done.said(6):
        case.say(f"   it says: {line[:300]}")
    # What that build left, against builds from nothing of the sources that it had at its start and at its end
    left = whole(project.tree)
    for name, files in (("at its start", race), ("at its end", changed)):
        _, theirs, _ = case.nothing.of(files)
        case.say(f"what it left against a build from nothing of the sources {name}: {short(differ(left, theirs)) or 'the same'} differ")
    case.check("it ends well, or names what failed", done.code == 0 or done.failed, done.text[-600:])
    project.files = changed
    if back:
        project.put(race)
        dep.files = {"Dep/B.lean": race["dep/Dep/B.lean"]}
    again = project.build()
    case.ends_well("the project's next build", again)
    case.same(project, "after it")
    case.sees(project)
    case.quiet(project, "then")
    project.put(before)
    case.ends_well("the project with the sources from before the race", project.build())
    case.same(project, "then")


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
