#!/usr/bin/env python3
"""A small project with native code, where something changes while a build runs: after the first module ran in it or was kept,
while another module still compiles. What the run says at its end, what the next run does, and whether each end is that of a
build from nothing of what is there then, for the plug-in and for `lake build` beside it.

    midrun.py --work DIR --toolchain DIR --program COMMAND [--control NAME=COMMAND]... [--no-lake] [--jobs N] [--lanes N]
        [CASE...]

COMMAND is `leanplug`, with variables before it where it needs some (`LEANPLUG_FAULT=inputs /x/leanplug-faulty`). `lakeside` is
beside it, or where LAKESIDE says. The cases:

    toolchain-again   a file of the toolchain is written with the bytes that it had
    toolchain-other   `libleanshared.so` is another one from then on, in which Lean says another text in a message
    toolchain-back    the same until a module compiled with it, and then the first one is back, before the run ends
    options           `leanOptions` of the lakefile: the first module puts the option into a definition
    source            the source of the first module
    leanc-args        `moreLeancArgs` of the lakefile
    link-args         `moreLinkArgs` of the lakefile
    cc                another C compiler is first on PATH, which `lake` and the plug-in look for by its name
    lakefile-again    the lakefile is written with the bytes that it had
    manifest-made     no change during a build: a project without lake-manifest.json, which Lake writes while it loads
    in-the-way        no change during a build: a file lies where a module's outputs need a directory (only shown)

Each case but the last two comes twice: the first module ran in the run before the change (`ran`), or the run kept it (`kept`). The
toolchain cases write to a copy of the toolchain, about 4 GB, one after the other, while the others run beside them.

For COMMAND the end after the next run has to be that of a build from nothing, and the run after that keeps all. A case whose
change makes another end, where the end of the run in which it came is that of a build from nothing all the same, can not fail
here: it is UNKNOWN. Lake is shown beside it and not judged. Where the lakefile changed, the run in which it changed says so in
one line, and where it was written with the same bytes it says nothing of it; nor does a build of a project whose manifest Lake
wrote while it loaded, nor the run after it.

A control is a program with a planted fault (`faults.py`, or the feature `unseen` with LEANPLUG_UNSEEN=/pathfirst/), which has
to fail each case that `MUST_FAIL` names for it, or is only shown with the cases of `SHOWN`. Ends with 1 where something
failed, 2 where something could not be told, and 0 where all is well.
"""

import argparse
import concurrent.futures
import os
import pathlib
import re
import shutil
import subprocess
import sys
import threading
import time

from run_edits import messages, settings, within
from run_native import BUILT, COMPARED, UNIT

LIMIT = 600
# A message of Lean's own, in `libleanshared.so`, and the text that the other Lean has in its place (`toolchain.py`)
SAYS, SAYS_ELSE = b"declaration uses `", b"declaration USES `"
LAKEFILE = """name = "plot"
defaultTargets = ["Garden"]

[[lean_lib]]
name = "Garden"
precompileModules = true
moreLeancArgs = ["-O3"]
moreLinkArgs = ["-Wl,--hash-style=gnu"]
leanOptions = { maxRecDepth = 600 }
"""
# `Garden.A` is the first module. `Garden.Slow` compiles while something changes. `Garden.Wait` waits, so that `Garden.Late`
# begins to compile after that, and says a message of Lean as the Lean that compiles it has it.
PLOT = {
    "lakefile.toml": LAKEFILE,
    "Garden.lean": "import Garden.Slow\nimport Garden.Late\n",
    "Garden/A.lean": """import Lean

open Lean Elab Term

elab "depth%" : term => return mkNatLit (maxRecDepth.get (← getOptions))

elab "the_warning" : term => do
  let before := (← getThe Core.State).messages
  modifyThe Core.State fun s => {s with messages := {}}
  let value := mkApp2 (mkConst ``sorryAx [Level.zero]) (mkConst ``False) (mkConst ``Bool.true)
  warnIfUsesSorry (.thmDecl {name := `gap, levelParams := [], type := mkConst ``False, value})
  let said ← (← getThe Core.State).messages.toList.mapM fun m => m.data.toString
  modifyThe Core.State fun s => {s with messages := before}
  return mkStrLit (String.intercalate " " said)

def Garden.depth : Nat := depth%

def Garden.a : Nat := 1

def Garden.warning : String := the_warning

def Garden.sum (n : Nat) : UInt64 := Id.run do
  let mut s : UInt64 := 0
  for i in [0:n] do
    s := s + (i.toUInt64 * 2654435761) % 1000003
  return s
""",
    "Garden/Wait.lean": "import Garden.A\nimport Lean.Elab.Command\n\nrun_cmd IO.sleep 3000\n\ndef Garden.wait : Nat := Garden.a + 1\n",
    "Garden/Late.lean": "import Garden.Wait\n\ndef Garden.lateWarning : String := the_warning\n\ndef Garden.late : Nat := Garden.wait + Garden.a\n",
    "Garden/Slow.lean": """import Garden.A
import Lean.Elab.Command

run_cmd IO.sleep 10000

def Garden.slow : UInt64 := Garden.sum (Garden.depth + Garden.a)
""",
}
OF = pathlib.Path(".lake/build/lib/lean/Garden")
CASES = {
    "toolchain-again": "a file of the toolchain is written with the bytes that it had",
    "toolchain-other": "libleanshared.so is another one from then on",
    "toolchain-back": "libleanshared.so is another one until Garden.Late compiled with it, and then the first one again",
    "options": "leanOptions of the lakefile: maxRecDepth 700 for 600",
    "source": "the source of Garden.A: another value of Garden.a",
    "leanc-args": "moreLeancArgs of the lakefile: -O1 for -O3",
    "link-args": "moreLinkArgs of the lakefile: --hash-style=both for gnu",
    "cc": "a C compiler that adds -O1 comes first on PATH",
    "lakefile-again": "the lakefile is written with the bytes that it had",
}
WAYS = {"ran": "after Garden.A ran in the run", "kept": "after the run kept Garden.A"}
# The faults by the cases in which a build with each has to go wrong: the next run keeps an end that no build from nothing has
MUST_FAIL = {
    "toolchain": ["toolchain-back"],
    "other-toolchain": ["toolchain-other"],
    "inputs": ["options"],
    "native": ["leanc-args", "link-args"],
    "unseen": ["cc"],
    "lakefile-unsaid": ["options", "leanc-args", "link-args"],
    "lakefile-said": ["lakefile-again"],
    "lakefile-made": ["manifest-made"],
}
# and those that are only shown, with the cases in which they are
SHOWN = {"unlooked": ["source", "options"]}
OF_TOOLCHAIN = ("toolchain-again", "toolchain-other", "toolchain-back")
# The cases that write the lakefile, and whether the run has to say that it changed
OF_LAKEFILE = {"options": True, "leanc-args": True, "link-args": True, "lakefile-again": False}
# What a run says of the files that Lake loaded the project from, where one changed while the run had it loaded
LOADED = re.compile(r"^leanplug: (.+) changed while this run had it loaded; the next run loads it again$")
# The cases with a scene of their own, which come once
ONCE = {"manifest-made": "a project without lake-manifest.json is built from nothing, and once more", "in-the-way": "a file is in the way"}
# The C compiler of the case `cc`: the one of the machine, with -O1 after all other arguments. It is a program of its own, since
# the recorder takes a shell that runs a compiler for no C tool.
OTHER_CC = r"""#include <stdlib.h>
#include <unistd.h>

int main(int argc, char **argv) {
  char **args = calloc(argc + 2, sizeof *args);
  args[0] = "%s";
  for (int i = 1; i < argc; i++) args[i] = argv[i];
  args[argc] = "-O1";
  execv(args[0], args);
  return 127;
}
"""


def put(file, text):
    """Puts a file with this text in its place, in one step."""
    new = file.with_name(file.name + ".new")
    new.write_text(text)
    new.replace(file)


def edit(file, old, new):
    text = file.read_text()
    assert text.count(old) == 1, f"{file} does not hold {old!r} once"
    put(file, text.replace(old, new))


def write_again(file, content):
    """Writes a file with this content, and waits until its times differ from those that it had."""
    was = file.stat().st_ctime_ns
    file.write_bytes(content)
    while file.stat().st_ctime_ns == was:
        file.write_bytes(content)


class Toolchain:
    """The toolchain of the lanes, and what the toolchain cases do to it: only to a copy."""

    def __init__(self, root, aside):
        self.root, self.aside = root, aside / "libleanshared.so"
        self.library, self.core = root / "lib/lean/libleanshared.so", root / "lib/lean/Init/Core.olean"

    def swap(self):
        whole = self.library.read_bytes()
        assert SAYS in whole, f"{self.library} does not hold {SAYS!r}"
        self.library.rename(self.aside)
        self.library.write_bytes(whole.replace(SAYS, SAYS_ELSE))
        shutil.copymode(self.aside, self.library)

    def back(self):
        if self.aside.exists():
            self.aside.replace(self.library)


def compiling(tree, source="Garden/Slow.lean"):
    """The process of a `lean` that compiles that source of the tree, if one runs."""
    for entry in pathlib.Path("/proc").glob("[0-9]*"):
        try:
            words = [os.fsdecode(word) for word in (entry / "cmdline").read_bytes().split(b"\0") if word]
            if not words or pathlib.Path(words[0]).name != "lean" or not any(word.endswith(source) for word in words):
                continue
            where = os.readlink(entry / "cwd")
        except OSError:
            continue
        if where == str(tree) or where.startswith(f"{tree}/") or any(word.startswith(f"{tree}/") for word in words):
            return entry
    return None


def runs(process):
    """Whether the process still runs, as the `lean` that it was."""
    try:
        return pathlib.Path(os.fsdecode((process / "cmdline").read_bytes().split(b"\0")[0])).name == "lean"
    except OSError:
        return False


def outputs(tree):
    """Each output of the modules that importers load, the C code and the native code, by its path, and their messages."""
    root = tree / ".lake/build"
    found = {}
    for place in ("lib", "ir"):
        for file in (root / place).rglob("*") if (root / place).exists() else []:
            if file.is_file() and any(file.name.endswith(f".{end}") for end in COMPARED):
                found[str(file.relative_to(root))] = file.read_bytes()
    return found | {f"messages of {name}": log for name, log in messages(tree).items()}


def differ(ours, theirs):
    return sorted(name for name in ours.keys() | theirs.keys() if ours.get(name) != theirs.get(name))


def short(names, most=5):
    return ", ".join(names[:most]) + (f" and {len(names) - most} more" if len(names) > most else "") if names else "nothing"


class Lane:
    """One case in one way, for one program, in a directory of its own."""

    def __init__(self, options, case, way, who, command, toolchain):
        self.case, self.way, self.who, self.toolchain = case, way, who, toolchain
        self.dir = options.work / "lanes" / f"{case}-{way}-{who}"
        self.tree, self.first = self.dir / "tree", self.dir / "pathfirst"
        words = command.split()
        count = next(k for k, word in enumerate(words) if not re.match(r"\w+=", word))
        self.set, self.words = dict(word.split("=", 1) for word in words[:count]), words[count:]
        self.is_lake = who == "lake"
        self.jobs, self.lines, self.fails, self.unknown, self.red = str(options.jobs), [], [], [], False
        self.refs, self.before = 0, {}
        # A native action of Lake and of the plug-in gets the PATH of `nativeSpawnArgs`, `/usr/local/bin:/usr/bin:/bin`, unless
        # LAKE_CC_ENV names PATH: then it gets this one, on which the case `cc` puts another C compiler first.
        self.env = settings(
            "LAKESIDE",
            HOME=str(self.dir),
            PATH=f"{self.first}:{toolchain.root}/bin:/usr/local/bin:/usr/bin:/bin",
            LAKE_CC_ENV="PATH",
            LEAN_SYSROOT=str(toolchain.root),
            LAKE_ARTIFACT_CACHE="false",
        )

    def say(self, line):
        self.lines.append(f"   {line}")

    def check(self, what, holds, seen=""):
        self.lines.append(f"{'ok  ' if holds else 'FAIL'} {self.name()}: {what}" + ("" if holds else f": {seen}"))
        if not holds:
            self.fails.append(what)
        return holds

    def known(self, what, holds, seen=""):
        """A check of the case itself, without which nothing can be told."""
        if not holds:
            self.lines.append(f"UNKNOWN {self.name()}: {what}" + (f": {seen}" if seen else ""))
            self.unknown.append(what)
        return holds

    def name(self):
        return f"{self.case} {self.way} {self.who}"

    def command(self, tree, store, cache):
        env = self.env | self.set | {"XDG_CACHE_HOME": str(cache), "LAKE_CACHE_DIR": str(cache / "lake")}
        if self.is_lake:
            return ["lake", "build", "-v"], env
        return [*self.words, "run", "--store", str(store), "--root", str(tree), "--jobs", self.jobs], env

    def ends(self, text):
        """The units that ran, and the lines of the build that say something else than what became of a unit."""
        if self.is_lake:
            ran = sorted({found[1] for found in BUILT.finditer(text)})
            said = [line for line in text.splitlines() if re.match(r"\s*(⚠|✖|error|warning)", line)]
        else:
            found = [(UNIT.match(line), line) for line in text.splitlines()]
            ran = sorted(unit[2] for unit, _ in found if unit and unit[1] != "kept" and unit[1] != "restored")
            said = [line for unit, line in found if not unit and line.strip()]
        return ran, said

    def build(self, tree=None, store=None, cache=None):
        tree, store, cache = tree or self.tree, store or self.dir / "store", cache or self.dir / "cache"
        command, env = self.command(tree, store, cache)
        done = within(command, LIMIT, cwd=tree, env=env, stderr=subprocess.STDOUT)
        ran, said = self.ends(done.stdout or "")
        return done.returncode, ran, said, done.stdout or ""

    def start(self, log):
        command, env = self.command(self.tree, self.dir / "store", self.dir / "cache")
        return subprocess.Popen(command, cwd=self.tree, env=env, stdout=log.open("w"), stderr=subprocess.STDOUT, start_new_session=True)

    def from_nothing(self):
        """What a build from nothing of the sources that are there now leaves, at the same path, with a store and caches of its
        own."""
        self.refs += 1
        aside, ref = self.dir / "tree.aside", self.dir / f"ref-{self.refs}"
        self.tree.rename(aside)
        try:
            shutil.copytree(aside, self.tree, ignore=shutil.ignore_patterns(".lake"))
            code, _, _, text = self.build(self.tree, ref / "store", ref / "cache")
            self.known("a build from nothing ends well", code == 0, text[-600:])
            return outputs(self.tree)
        finally:
            shutil.rmtree(self.tree, ignore_errors=True)
            shutil.rmtree(ref, ignore_errors=True)
            aside.rename(self.tree)

    def base(self):
        """The project built from nothing, then the edits before the run, and what a build from nothing of those sources leaves:
        all this before anything writes to the toolchain. Each run of the case compiles Wait, Late and Slow; with `ran` A too."""
        shutil.rmtree(self.dir, ignore_errors=True)
        self.first.mkdir(parents=True)
        for path, text in PLOT.items():
            (self.tree / path).parent.mkdir(parents=True, exist_ok=True)
            (self.tree / path).write_text(text)
        code, _, _, text = self.build()
        if not self.known("the project is built from nothing", code == 0 and (self.tree / OF / "Slow.olean").exists(), text[-600:]):
            return False
        for name in ("Wait", "Late", "Slow"):
            (self.tree / f"Garden/{name}.lean").write_text((self.tree / f"Garden/{name}.lean").read_text() + "\n-- once more\n")
        if self.way == "ran":
            (self.tree / "Garden/A.lean").write_text((self.tree / "Garden/A.lean").read_text() + "\ndef Garden.extra : Nat := 2\n")
        self.before = self.from_nothing()
        return self.known("a build from nothing of what the run loads has native code", any(name.endswith(".so") for name in self.before))


def change_of(case, lane, toolchain, cc):
    """What is done while the build runs: the change, and what is done once Garden.Late compiled after it, if anything."""
    lakefile = lane.tree / "lakefile.toml"

    def compiler():
        new = lane.dir / "cc.new"
        shutil.copy2(cc, new)
        new.replace(lane.first / "cc")

    return {
        "toolchain-again": (lambda: write_again(toolchain.core, toolchain.core.read_bytes()), None),
        "toolchain-other": (toolchain.swap, None),
        "toolchain-back": (toolchain.swap, toolchain.back),
        "options": (lambda: edit(lakefile, "maxRecDepth = 600", "maxRecDepth = 700"), None),
        "source": (lambda: edit(lane.tree / "Garden/A.lean", "def Garden.a : Nat := 1", "def Garden.a : Nat := 3"), None),
        "leanc-args": (lambda: edit(lakefile, '["-O3"]', '["-O1"]'), None),
        "link-args": (lambda: edit(lakefile, "--hash-style=gnu", "--hash-style=both"), None),
        "cc": (compiler, None),
        "lakefile-again": (lambda: write_again(lakefile, lakefile.read_bytes()), None),
    }[case]


def scene(lane, toolchain, cc):
    """The case of the lane: a build in which the change comes, the next one, the one after that, and a build from nothing."""
    tree = lane.tree
    change, then = change_of(lane.case, lane, toolchain, cc)
    log = lane.dir / "during.log"
    began = time.time()
    build = lane.start(log)
    try:
        slow = None
        while build.poll() is None and not (slow := compiling(tree)) and time.time() - began < LIMIT:
            time.sleep(0.05)
        if not lane.known("Garden.Slow compiles in the build", slow is not None):
            build.wait(LIMIT)
            return
        time.sleep(1)
        first = (tree / OF / "A.olean").stat().st_mtime
        is_way = first >= began if lane.way == "ran" else first < began
        changed_at = time.time()
        change()
        lane.known(f"the change comes {WAYS[lane.way]}", is_way, f"its olean is of {first - began:.1f} s after the start")
        lane.known("and while Garden.Slow still compiles", runs(slow))
        if then:
            late = tree / OF / "Late.olean"
            while build.poll() is None and not (late.exists() and late.stat().st_mtime > changed_at):
                time.sleep(0.02)
            then()
            lane.known("Garden.Late compiled after the change, and the change is taken back while Garden.Slow compiles", runs(slow))
        build.wait(LIMIT)
    finally:
        if build.poll() is None:
            os.killpg(build.pid, 9)
            build.wait()
    took = time.time() - began
    text = log.read_text()
    ran, said = lane.ends(text)
    this = outputs(tree)
    if lane.case in ("toolchain-other", "toolchain-back"):
        lane.known("Garden.Late was compiled by the other Lean", SAYS_ELSE[:16] in (tree / OF / "Late.olean").read_bytes())
    lane.say(f"this run: ended with {build.returncode} after {took:.0f} s; ran {short(ran, 8)}")
    says = [line for line in said if re.search(r"changed|written|toolchain", line)]
    lane.say(f"this run says that something changed: {'yes' if says else 'no'}")
    for line in (says + [line for line in said if line not in says])[:6]:
        lane.say(f"   it says: {line[:300]}")
    code, next_ran, next_said, next_text = lane.build()
    after = outputs(tree)
    lane.say(f"the next run: ended with {code}; ran {short(next_ran, 8)}")
    for line in next_said[:4]:
        lane.say(f"   it says: {line[:300]}")
    third, third_ran, _, third_text = lane.build()
    last = outputs(tree)
    lane.say(f"the run after it: ended with {third}; ran {short(third_ran, 8)}")
    nothing = lane.from_nothing()
    if not lane.known("a build from nothing has native code", any(name.endswith(".so") for name in nothing)):
        return
    changes = differ(lane.before, nothing)
    at_end, at_next, at_last = differ(this, nothing), differ(after, nothing), differ(last, nothing)
    lane.say(f"compared: {len(nothing)} files and messages of a build from nothing; the change alone makes {short(changes)} differ")
    lane.say(f"the end of this run is that of a build from nothing: {'yes' if not at_end else 'no, ' + short(at_end) + ' differ'}")
    loaded = differ(this, lane.before)
    lane.say(f"the end of this run is that of a build from nothing of what it loaded: {'yes' if not loaded else 'no, ' + short(loaded) + ' differ'}")
    lane.say(f"the end of the next run is that of a build from nothing: {'yes' if not at_next else 'no, ' + short(at_next) + ' differ'}")
    # The case can fail where a build from nothing makes something else after the change, or where the run made something
    # with the other Lean, which is gone again by its end. A file that comes back with its bytes changes nothing.
    if lane.case in ("toolchain-again", "lakefile-again"):
        if not lane.is_lake:
            lane.check("the bytes are those that were there, so the end of this run is that of a build from nothing", not at_end, short(at_end))
    elif lane.case != "toolchain-back" and not lane.known("the change makes another build from nothing, so that the case can fail", bool(changes)):
        return
    if lane.is_lake:
        lane.say(f"Lake keeps a wrong end: {'yes, ' + short(at_last) + ' differ after the run after the next' if at_last else 'no'}")
        return
    lane.red = bool(at_next or at_last or third_ran)
    if lane.case in OF_LAKEFILE:
        named = loaded_said(said)
        is_right = named == ([["lakefile.toml"]] if OF_LAKEFILE[lane.case] else [])
        lane.red |= not is_right
        what = "says in one line that the lakefile changed, and that the next run loads it again" if OF_LAKEFILE[lane.case] else "says nothing of the lakefile"
        lane.check(f"this run {what}", is_right, [line for line in said if "had it loaded" in line])
    failed = [line for line in text.splitlines() if line.startswith("failed")]
    lane.check("this run ends well, or says which module failed", build.returncode == 0 or bool(failed), text[-600:])
    lane.check("the next runs end well", (code, third) == (0, 0), (code, third, (next_text + third_text)[-600:]))
    lane.check("the end of the next run is that of a build from nothing", not at_next, short(at_next))
    lane.check("and the run after it keeps all", not third_ran and not at_last, (third_ran, short(at_last)))


def loaded_said(said):
    """For each line of a run that says which files Lake loaded the project from changed: their names."""
    return [found[1].split(", ") for found in map(LOADED.match, said) if found]


def manifest_made(lane):
    """A project without lake-manifest.json, built from nothing and once more: Lake writes the manifest while it loads the project,
    which is no change during the run."""
    shutil.rmtree(lane.dir, ignore_errors=True)
    lane.first.mkdir(parents=True)
    for path, text in PLOT.items():
        (lane.tree / path).parent.mkdir(parents=True, exist_ok=True)
        (lane.tree / path).write_text(text)
    manifest = lane.tree / "lake-manifest.json"
    lane.known("there is no lake-manifest.json before the build", not manifest.exists())
    code, ran, said, text = lane.build()
    lane.say(f"the build from nothing: ended with {code}; ran {short(ran, 8)}; lake-manifest.json is there: {'yes' if manifest.exists() else 'no'}")
    for line in said[:4]:
        lane.say(f"   it says: {line[:300]}")
    if not lane.known("Lake wrote lake-manifest.json in it, so that the scene can fail", manifest.exists()):
        return
    again, again_ran, again_said, again_text = lane.build()
    lane.say(f"the next run: ended with {again}; ran {short(again_ran, 8)}")
    if lane.is_lake:
        return
    named = loaded_said(said) + loaded_said(again_said)
    lane.red = bool(named)
    lane.check("the build from nothing ends well", code == 0, text[-600:])
    lane.check("neither run says that a file Lake loaded the project from changed", not named, named)
    lane.check("the next run ends well and keeps all", again == 0 and not again_ran, (again, again_ran, again_text[-600:]))


def in_the_way(lane):
    """An old file where a module's outputs need a directory: `.lake/build/lib/lean/A` is a file, and the module `A.B` is wanted."""
    shutil.rmtree(lane.dir, ignore_errors=True)
    lane.first.mkdir(parents=True)
    files = {"lakefile.toml": 'name = "way"\ndefaultTargets = ["A"]\n\n[[lean_lib]]\nname = "A"\nroots = ["A.B"]\n', "A/B.lean": "def A.B.x : Nat := 1\n"}
    for path, text in files.items():
        (lane.tree / path).parent.mkdir(parents=True, exist_ok=True)
        (lane.tree / path).write_text(text)
    old = lane.tree / ".lake/build/lib/lean/A"
    old.parent.mkdir(parents=True)
    old.write_text("an old file\n")
    for run in ("the build", "the next one"):
        code, ran, said, text = lane.build()
        first = next((line.strip() for line in text.splitlines() if re.search(r"error|failed|[Nn]ot a directory|exists", line)), "nothing")
        olean = (lane.tree / ".lake/build/lib/lean/A/B.olean").is_file()
        lane.say(f"{run}: ended with {code}; ran {short(ran)}; A/B.olean is there: {'yes' if olean else 'no'}; the old file is still there: {'yes' if old.is_file() else 'no'}")
        lane.say(f"   it says first: {first[:300]}")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", type=pathlib.Path, required=True)
    parser.add_argument("--toolchain", type=pathlib.Path, required=True)
    parser.add_argument("--program", required=True)
    parser.add_argument("--control", action="append", default=[], help="NAME=COMMAND: a program with the fault NAME")
    parser.add_argument("--no-lake", action="store_true")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=8)
    parser.add_argument("cases", nargs="*", default=[*CASES, *ONCE])
    options = parser.parse_args()
    options.work = options.work.resolve()
    unknown = [case for case in options.cases if case not in CASES and case not in ONCE]
    if unknown:
        parser.error(f"no such case: {', '.join(unknown)}")
    controls = dict(text.split("=", 1) for text in options.control)
    for name in controls:
        if name not in MUST_FAIL and name not in SHOWN:
            parser.error(f"no case knows the control {name}")
    shutil.rmtree(options.work, ignore_errors=True)
    options.work.mkdir(parents=True)
    given = Toolchain(options.toolchain.resolve(), options.work)
    copy = None
    if any(case in OF_TOOLCHAIN for case in options.cases):
        print(f"copying the toolchain to {options.work / 'toolchain'}", flush=True)
        shutil.copytree(given.root, options.work / "toolchain", symlinks=True)
        copy = Toolchain(options.work / "toolchain", options.work)
    cc = shutil.which("cc", path="/usr/local/bin:/usr/bin:/bin")
    if cc:
        (options.work / "cc.c").write_text(OTHER_CC % cc)
        subprocess.run([cc, "-O1", "-o", options.work / "cc", options.work / "cc.c"], check=True)
        cc = options.work / "cc"
    programs = [("ours", options.program, options.cases)] + ([] if options.no_lake else [("lake", "lake", options.cases)])
    programs += [(name, command, [case for case in MUST_FAIL.get(name, SHOWN.get(name, [])) if case in options.cases]) for name, command in controls.items()]
    lanes = []
    for who, command, cases in programs:
        for case in cases:
            for way in (WAYS if case not in ONCE else ["once"]):
                lanes.append(Lane(options, case, way, who, command, copy if case in OF_TOOLCHAIN else given))
    printing = threading.Lock()

    def show(lane, took):
        with printing:
            print(f"== {lane.name()}: {CASES.get(lane.case) or ONCE[lane.case]}, {WAYS.get(lane.way, 'once')} ({took:.0f} s)")
            print("\n".join(lane.lines), flush=True)

    def whole(lane, prepared):
        began = time.monotonic()
        try:
            if lane.case == "in-the-way":
                in_the_way(lane)
            elif lane.case == "manifest-made":
                manifest_made(lane)
            elif prepared:
                scene(lane, lane.toolchain, cc)
        except Exception as error:  # noqa: BLE001 -- a lane that broke says so, and the others go on
            lane.known("the case ran to its end", False, repr(error))
        finally:
            if copy and lane.case in OF_TOOLCHAIN:
                copy.back()
        show(lane, time.monotonic() - began)

    def prepare(lane):
        try:
            return lane.case in ONCE or lane.base()
        except Exception as error:  # noqa: BLE001 -- as in `whole`
            return lane.known("the project is built from nothing", False, repr(error))

    if not cc:
        print("UNKNOWN: there is no C compiler `cc` on /usr/local/bin:/usr/bin:/bin")
        return 2
    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        # Each project is built from nothing first, all beside each other, before anything writes to the toolchain.
        prepared = dict(zip(lanes, pool.map(prepare, lanes), strict=True))
        sequential = [lane for lane in lanes if lane.case in OF_TOOLCHAIN]
        beside = [pool.submit(whole, lane, prepared[lane]) for lane in lanes if lane.case not in OF_TOOLCHAIN]
        for lane in sequential:
            whole(lane, prepared[lane])
        for done in beside:
            done.result()
    print("== summary")
    failed, unknown = 0, 0
    for lane in lanes:
        if lane.who in MUST_FAIL and lane.case != "in-the-way":
            if lane.unknown:
                print(f"UNKNOWN control {lane.name()}: {'; '.join(lane.unknown)}")
                unknown += 1
            elif lane.red:
                print(f"ok   control {lane.name()} fails, as it has to: {'; '.join(lane.fails) or 'something ran in the run after the next'}")
            else:
                print(f"FAIL control {lane.name()} does not fail: this case can not see the fault")
                failed += 1
            continue
        failed += bool(lane.fails)
        unknown += bool(lane.unknown)
        if lane.fails or lane.unknown:
            print(f"{'FAIL' if lane.fails else 'UNKNOWN'} {lane.name()}: {'; '.join(lane.fails + lane.unknown)}")
    print(f"{len(lanes)} lanes, {failed} failed, {unknown} unknown")
    return 1 if failed else 2 if unknown else 0


if __name__ == "__main__":
    sys.exit(main())
