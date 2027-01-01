#!/usr/bin/env python3
"""The store of the plug-in is damaged, a build is killed or finds the disk full, or files come back with old times or from another
place. What the next build leaves is held against a build from nothing.

    damage.py --work DIR --toolchain DIR --program COMMAND [--jobs N] [--lanes N] [CASE[:WAY]...]

COMMAND is the program with its settings before it, as `LAKESIDE=FILE leanplug`. The project has modules that import each other, one
of which only the messages tell apart from its other versions, one that reads a file, two with the `module` header, and a library with
native code. Each case comes in several ways, each in a directory of its own:

- `object`: a file of the store that holds one output has another byte with its old size and times, is cut, is empty, is gone, or has
  the bytes of another module's. The build directory is gone, so that all comes from the store. That module alone compiles, and its file
  in the store is right again. The control: with no damage nothing compiles.
- `keys`: the same with the file that says what a compile used of its imports. An import changes in something that the module does not
  use: it compiles, and with no damage it is kept. Then the import changes in something that it uses.
- `record`: the same with the file of the store that says what a module's compile read and made; also with the build directory in its
  place, with the records of another version of the module beside it or alone, and with all records gone.
- `state`: each other file that the store or the build directory keeps for the next build is cut, full of zeros, empty, gone, or has
  another byte: alone, and together with an edit that no module or some other module uses. Only a build that goes back to an older
  text writes which newer records it refused by the lists of now (`refused`), so such a build comes before each damage of that file.
  Its other bytes are a false note: that records which hold by these lists do not. That may cost time, and nothing else.
- `planted`: a damaged file is under the name of an object before the first build writes it.
- `full`: the disk is full at a write into the store or into the build directory, before the write or half way through it.
- `kill`: the program and all that it started get SIGKILL in the middle of a write into the store, before or after a file of the store
  or an output gets its name, while a compile runs, while an output is copied from another file system (`/dev/shm`), and while outputs
  are put back. The next build removes what it left of its work in the build directory.
- `behind`: an output is changed after its compile put it in its place and before the store takes it.
- `output`: an output of the build directory is gone, cut, another module's, or another version's, or it has other bytes with its old size
  and times, written in place or moved there. A module that imports it changes too, so that its compile would read the wrong file.
- `source`: a source gets other bytes with its old size and time of change between two builds, or during its compile. Another
  checkout with the text from before shares the store, and may not get what the other text makes.
- `older`: old files of an earlier build lie beside newer ones: the native files, the whole build directory, the store, the sources.
- `copy`: `cp -a` of the whole checkout, to its own path and to another one.
- `second`: a second checkout takes a module from the store whose compile read a file; then the file changes, and the module has to
  compile, and to fail as in a build from nothing where it fails there. The file is in the project, and the second checkout at the path
  of the first, or it is outside, and the checkout at a path of its own.
- `late`: the program is killed while its C compiler runs. Where that goes on, it waits until a build of another source has ended.

In each: the build that is stopped or finds a full disk ends by that, or names what failed; no file of the store has a name that is not
that of its bytes; the next build ends well, and leaves every file and every message of a `lake build` from nothing; and one more
build compiles nothing. A damage that was never reached says nothing, and its case is UNKNOWN. `reads/halt.c` stops the program.
Exit status: 1 where something failed, 2 where something could not be told, and 0 where all is well.
"""

import argparse
import concurrent.futures
import fnmatch
import hashlib
import io
import json
import os
import pathlib
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time

from midrun import Lane, Toolchain, differ, outputs, short
from run_native import sleeps

HERE = pathlib.Path(__file__).resolve().parent
LIMIT = 600
PROJECT = {
    "lakefile.toml": 'name = "yard"\ndefaultTargets = ["Yard"]\n\n[[lean_lib]]\nname = "Yard"\n\n[[lean_lib]]\nname = "Tool"\nprecompileModules = true\n',
    "data.txt": "good\n",
    "Yard.lean": "import Yard.C\nimport Yard.M\nimport Yard.Says\nimport Yard.Reads\n",
    "Yard/A.lean": "def a : Nat := 1\ntheorem a_pos : 0 < a := by decide\n",
    "Yard/B.lean": "import Yard.A\ndef b : Nat := a + 1\ntheorem b_pos : 0 < b := by decide\n",
    "Yard/C.lean": "import Yard.B\nimport Tool\n#eval tool b\ndef c : Nat := b + 1\ntheorem open_ : c = c := by sorry\n",
    # no declaration, so its messages alone tell what it was compiled against
    "Yard/Says.lean": "import Yard.A\n#eval a\n",
    "Yard/N.lean": "module\npublic def n : Nat := 3\n",
    "Yard/M.lean": "module\npublic import Yard.N\npublic def m : Nat := n + 1\n",
    "Yard/Reads.lean": """import Lean.Elab.Command
open Lean Elab Command
run_cmd do
  let text ← IO.FS.readFile "data.txt"
  if text.trimAscii.toString == "bad" then throwError "the data is bad"
  logInfo text
""",
    "Tool.lean": "import Tool.D\ndef tool (n : Nat) : Nat := give n + 1\n",
    "Tool/D.lean": "def give (n : Nat) : Nat := n + 1\n",
}
# The sources of another version: each number is another one, and no size changes
NUMBERS = {"Yard/A.lean": "a : Nat := {}", "Yard/B.lean": "a + {}", "Tool/D.lean": "n + {}"}
MODULES = ["Tool", "Tool.D", "Yard", *(f"Yard.{name}" for name in ("A", "B", "C", "M", "N", "Reads", "Says"))]
UNITS = sorted([*MODULES, "Tool.D:c.o", "Tool.D:dynlib", "Tool:c.o", "Tool:shared"])
# An edit of `Yard.A` that no other module uses
MORE = "def more : Nat := {}\n"
# The parts of a result: the unit that makes each, and where it is below the build directory
PARTS = {
    "olean": ("Yard.B", "lib/lean/Yard/B.olean"),
    "qcontrib": ("Yard.B", "lib/lean/Yard/B.qcontrib"),
    "ilean": ("Yard.B", "lib/lean/Yard/B.ilean"),
    "c": ("Yard.B", "ir/Yard/B.c"),
    "messages": ("Yard.Says", "lib/lean/Yard/Says.log.json"),
    "object": ("Tool.D:c.o", "ir/Tool/D.c.o.export"),
    "library": ("Tool.D:dynlib", "lib/lean/yard_Tool_D.so"),
}
# The same part of another module
OTHERS = {
    "olean": "lib/lean/Yard/A.olean",
    "qcontrib": "lib/lean/Yard/A.qcontrib",
    "ilean": "lib/lean/Yard/A.ilean",
    "c": "ir/Yard/A.c",
    "messages": "lib/lean/Yard/Reads.log.json",
    "object": "ir/Tool.c.o.export",
    "library": "lib/libyard_Tool.so",
}
# What the store and the build directory keep beside results
STATE = {
    "stamps": "store/stamps",
    "views": "store/views/*",
    "layers": "store/layers/*",
    "keeps": "store/keeps-*",
    "differs": "store/differs-*",
    "last-time": "store/last-time",
    "key": "store/key",
    "headers": "store/cache/headers-*",
    "modules": "store/cache/lakeside/toolchain-*",
    "toolchain": "store/cache/toolchain/*",
    "runtime": "tree/.lake/build/leanplug/runtime.stamps",
}
DAMAGES = ("cut", "zeros", "empty", "other", "gone")
UNUSED = ", with an edit that no other module uses"
EDITS = ("", UNUSED, ", with an edit that some use")
# Where the program is stopped: what the build has to do, the call, the path, and what the bytes of a write begin with
STOPS = {
    "object": ("edit", "write", "*/store/scratch/*", "olean"),
    "keys": ("edit", "write", "*/store/scratch/*", "keys "),
    "record": ("edit", "write", "*/store/scratch/*", "incremental records"),
    "stamps": ("edit", "write", "*/store/scratch/*", "incremental stamps"),
    "object-name": ("edit", "name", "*/store/objects/*", None),
    "record-name": ("edit", "name", "*/store/records/*", None),
    "views-name": ("edit", "name", "*/store/views/*", None),
    "compile": ("edit", "write", "*/.lake/build/leanplug/Yard.B.*/reads.stamps", None),
    "messages": ("edit", "write", "*/.lake/build/leanplug/Yard.B.*/*log.json", None),
    "first-place": ("edit", "name", "*/lib/lean/Yard/B.olean", None),
    "last-place": ("edit", "name", "*/lib/lean/Yard/B.log.json", None),
    "native-place": ("edit", "name", "*/ir/Tool/D.c.o.export", None),
    "library-place": ("edit", "name", "*/lib/lean/yard_Tool_D.so", None),
    "copy-place": ("elsewhere", "name", "*/lib/lean/Yard/B.olean", None),
    "back": ("restore", "write", "*/lib/lean/Yard/*", "olean"),
    "back-place": ("restore", "name", "*/lib/lean/Yard/B.olean", None),
    "over": ("exchange", "write", "*/.lake/build/*", "olean"),
    "over-place": ("exchange", "name", "*/lib/lean/Yard/B.olean", None),
}
FULL = [f"{where}-{how}" for where in ("object", "keys", "record", "stamps", "messages", "back", "over") for how in ("full", "full-half")]
KILLS = [f"{where}-kill-half" for where in ("object", "keys", "record", "stamps", "back", "over")]
KILLS += ["compile-kill-after", *(f"{where}-kill-{when}" for where in STOPS if STOPS[where][1] == "name" for when in ("before", "after"))]

# Where a build that is killed there always leaves a directory of a compile or a file of a native step
LEAVE = ("compile-kill-after", "native-place-kill-before", "library-place-kill-before", "copy-place-kill-before")
# Which call it is, where it is not the first: a rename from another file system fails, and the file is copied and renamed then
COUNTS = {"object-name": 3, "copy-place": 2}


def sources(version=1, more=0):
    """The sources of a version of the project, with something in `Yard.A` that nobody uses."""
    files = PROJECT | {file: PROJECT[file].replace(text.format(1), text.format(version)) for file, text in NUMBERS.items()}
    return files | ({"Yard/A.lean": files["Yard/A.lean"] + MORE.format(more)} if more else {})


def write(tree, files):
    """Writes those of these files that have another text in the tree."""
    for name, text in files.items():
        file = tree / name
        file.parent.mkdir(parents=True, exist_ok=True)
        if not file.exists() or file.read_text() != text:
            file.write_text(text)


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def flipped(data):
    """The same number of other bytes: another message, or another byte in the middle."""
    if data.startswith(b"[{"):
        return re.sub(rb'(\d)("})', lambda found: b"%d%s" % (9 - int(found[1]), found[2]), data, count=1)
    middle = len(data) // 2
    return data[:middle] + bytes([data[middle] ^ 1]) + data[middle + 1 :]


def damaged(data, how, another=None):
    """The bytes that a damage makes of these, or None where the file goes."""
    if how == "other":
        return flipped(data)
    return {"cut": data[: len(data) // 2], "empty": b"", "zeros": bytes(len(data)), "gone": None}.get(how, another)


def put(file, data, moves=False):
    """Gives a file these bytes and the times that it had: written in place, or in another file that is moved there."""
    times = file.stat()
    if data is None:
        file.unlink()
        return
    to = file.with_name(f"{file.name}.moved") if moves else file
    to.write_bytes(data)
    shutil.copymode(file, to)
    os.utime(to, ns=(times.st_atime_ns, times.st_mtime_ns))
    if moves:
        to.replace(file)


def read_notes(file):
    """What comes before the notes of `keeps-*` or `refused-*`, and the note of each record, as `engine/src/file.rs` writes them."""
    first, _, body = file.read_bytes().partition(b"\n")
    form, _, digest = first.rpartition(b" ")
    if digest.decode() != sha256(body):
        raise ValueError(f"{file.name} does not have the digest of its bytes")
    rest = io.BytesIO(body)

    def number():
        value = shift = 0
        while (byte := rest.read(1)[0]) > 127:
            value |= (byte & 127) << shift
            shift += 7
        return value | byte << shift

    number(), rest.read(number()), rest.read(number()), number()
    start, notes, name = body[: rest.tell()], {}, ""
    for _ in range(number()):
        name = name[: number()] + rest.read(number()).decode()
        notes[name] = rest.read(32)
        if form.startswith(b"incremental refused"):
            has = rest.read(1)
            notes[name] += has + rest.read(32 * has[0])
    if rest.read():
        raise ValueError(f"{file.name} has more than its notes")
    return (form, start), notes


def written(before, notes):
    """The other way of [`read_notes`]."""

    def number(value):
        return bytes([value & 127 | 128]) + number(value >> 7) if value > 127 else bytes([value])

    form, start = before
    body = start + number(len(notes)) + b"".join(b"\0" + number(len(name)) + name.encode() + notes[name] for name in sorted(notes))
    return form + b" " + sha256(body).encode() + b"\n" + body


class Nothing:
    """What `lake build` leaves from nothing, once for each text of the sources and of a file outside (`also`)."""

    def __init__(self, options, toolchain):
        self.options, self.toolchain, self.lock, self.done = options, toolchain, threading.Lock(), {}

    def of(self, files, also=""):
        with self.lock:
            held = self.done.setdefault((also, *sorted(files.items())), [threading.Lock(), f"{len(self.done)}", None])
        with held[0]:
            if held[2] is None:
                lane = Lane(self.options, "nothing", held[1], "lake", "lake", self.toolchain)
                write(lane.tree, files)
                code, _, _, text = lane.build()
                held[2] = code, outputs(lane.tree), text
        return held[2]


class Yard(Lane):
    """One case in one way: the project, its store, and what is done to them."""

    def __init__(self, options, case, way, toolchain, nothing):
        super().__init__(options, case, way, "ours", options.program, toolchain)
        self.store, self.nothing, self.files, self.names = self.dir / "store", nothing, sources(), []
        self.units, self.also, self.elsewhere = UNITS, "", None

    def command(self, tree, store, cache):
        command, env = super().command(tree, store, cache)
        return command + self.names, env

    def set_sources(self, files):
        self.files = files
        write(self.tree, files)

    def base(self):
        """The project built from nothing, with a record of its own for each module that a case damages."""
        self.first.mkdir(parents=True, exist_ok=True)
        self.set_sources(self.files)
        ran = []
        for self.names in (["Yard.A"], ["Yard.B"], []):
            code, more, _, text = self.build()
            ran += more
            if not self.known("the project is built from nothing", code == 0, text[-600:]):
                return False
        self.known("each unit ran in it, so that a run of one shows", sorted(ran) == self.units, ran)
        return self.same("the project from nothing")

    def same(self, what, tree=None, files=None):
        """Whether the files and messages are those of a build from nothing."""
        code, nothing, text = self.nothing.of(files or self.files, self.also)
        if not self.known("`lake build` from nothing ends well", code == 0, text[-600:]):
            return False
        left = differ(outputs(tree or self.tree), nothing)
        return self.check(f"{what} leaves the files and messages of a build from nothing", not left, short(left))

    def after(self, what="the next build", runs=None, tree=None, files=None):
        """The next build against a build from nothing, and then one more, which compiles nothing."""
        code, ran, said, text = self.build(tree)
        self.say(f"{what}: ended with {code}; ran {short(ran, 14)}")
        for line in said[:4]:
            self.say(f"   it says: {line[:300]}")
        self.check(f"{what} ends well", code == 0, text[-900:])
        self.same(what, tree, files)
        if runs is not None:
            self.check(f"{what} compiles {short(sorted(runs), 14)}", ran == sorted(runs), short(ran, 14))
        code, again, _, more = self.build(tree)
        self.check("one more build ends well and compiles nothing", (code, again) == (0, []), (code, again, more[-900:]))
        self.same("one more build", tree, files)
        return ran, text

    def from_store(self, what="without the build directory all comes from the store"):
        """The same once the build directory is gone: what the store has now is right, and nothing compiles."""
        shutil.rmtree(self.tree / ".lake")
        return self.after(what, runs=[])

    def rotten(self):
        """The files of the store whose name is not that of their bytes."""
        found = [f"objects/{file.name}" for file in (self.store / "objects").iterdir() if sha256(file.read_bytes()) != file.name]
        for kind in ("records", "views"):
            for file in (self.store / kind).iterdir():
                first, _, body = file.read_bytes().partition(b"\n")
                if file.name.encode() not in first or sha256(body) != file.name:
                    found.append(f"{kind}/{file.name}")
        return found

    def whole(self, when):
        """No file of the store has a name that is not that of its bytes."""
        found = self.rotten()
        return self.check(f"{when} each file of the store has the name of its bytes", not found, short(found))

    def left_over(self):
        """What a build that was stopped left of its work in the build directory and in the store, which no build reads."""
        build = self.tree / ".lake/build"
        found = {*(build / "leanplug").glob("*.*.*/"), *build.rglob("*.tmp.*"), *build.rglob("*.new"), *(self.store / "scratch").glob("*")}
        return sorted(str(file.relative_to(self.dir)) for file in found)

    def record_of(self, unit):
        """The one file of the store with this module's record. Those that a case damages were built alone ([`Yard.base`])."""
        name = f"{unit.replace('.', '/')}.olean".encode()
        found = [file for file in (self.store / "records").iterdir() if name in file.read_bytes()]
        return found[0] if self.known(f"one file of the store has the record of {unit}", len(found) == 1, [file.name for file in found]) else None

    def keys_of(self, unit):
        """The files of the store with what the compiles of this module used."""
        name, objects = f"{unit.replace('.', '/')}.olean".encode(), self.store / "objects"
        texts = [text for text in (file.read_bytes() for file in (self.store / "records").iterdir()) if name in text]
        named = {objects / digest.decode() for text in texts for digest in re.findall(rb"[0-9a-f]{64}", text)}
        return [file for file in named if file.is_file() and file.read_bytes().startswith(b"keys ")]

    def halted(self, call, path, does, begins=None, count=1, meanwhile=None):
        """A build that `reads/halt.c` stops there. `meanwhile` is done while it waits."""
        mark, go, log = self.dir / "mark", self.dir / "mark.go", self.dir / "halted.log"
        for file in (mark, go):
            file.unlink(missing_ok=True)
        old = self.set
        self.set = old | {"LD_PRELOAD": str(self.nothing.options.work / "halt.so"), "HALT_MARK": str(mark), "HALT_CALL": call}
        self.set |= {"HALT_PATH": path, "HALT_DOES": does, "HALT_COUNT": str(count)} | ({"HALT_BEGINS": begins} if begins else {})
        build = self.start(log)
        self.set = old
        try:
            if meanwhile:
                end = time.monotonic() + LIMIT
                while build.poll() is None and not mark.exists() and time.monotonic() < end:
                    time.sleep(0.01)
                if mark.exists():
                    meanwhile()
                go.touch()
            build.wait(LIMIT)
        finally:
            if build.poll() is None:
                os.killpg(build.pid, signal.SIGKILL)
                build.wait()
        text = log.read_text()
        reached = self.known("the build came to the call at which it is stopped", mark.exists(), (build.returncode, text[-600:]))
        where = mark.read_text().replace(str(self.dir), "") if reached else "nowhere"
        self.say(f"the build that is stopped ({does} at {where}): ended with {build.returncode}; ran {short(self.ends(text)[0], 14)}")
        for line in self.ends(text)[1][:4]:
            self.say(f"   it says: {line[:300]}")
        return reached, build.returncode, text


def object_case(yard):
    if yard.way == "control":
        shared = [str(file) for file in (yard.tree / ".lake/build").rglob("*") if file.is_file() and file.stat().st_nlink > 1]
        yard.check("no output is another name of a file of the store, through which a write would reach it", not shared, short(shared))
        yard.from_store("with no damage, without the build directory, all comes from the store")
        return
    part, how = yard.way.split("-")
    build, objects = yard.tree / ".lake/build", yard.store / "objects"
    file, another = (objects / sha256((build / name).read_bytes()) for name in (PARTS[part][1], OTHERS[part]))
    right = file.read_bytes()
    is_known = sha256(right) == file.name and sha256(another.read_bytes()) == another.name and file != another
    if not yard.known("the store has both files with the bytes of their names", is_known):
        return
    put(file, damaged(right, how, another.read_bytes()))
    yard.known("the file of the store is damaged", yard.rotten() == [f"objects/{file.name}"] or how == "gone")
    shutil.rmtree(yard.tree / ".lake")
    yard.after(runs=[PARTS[part][0]])
    yard.check("that compile put the right file into the store", file.exists() and file.read_bytes() == right)
    yard.whole("after that")
    yard.from_store()


def keys_case(yard):
    def damage(files):
        for file in files:
            put(file, damaged(file.read_bytes(), yard.way, another))
        rotten = yard.rotten()
        yard.known("the keys are damaged", yard.way == "gone" or sorted(rotten) == sorted(f"objects/{file.name}" for file in files), rotten)

    files, others = yard.keys_of("Yard.B"), yard.keys_of("Yard.A")
    if not yard.known("the record of each names one file of keys", len(files) == len(others) == 1 and files != others, (files, others)):
        return
    another = others[0].read_bytes()
    if yard.way != "control":
        damage(files)
    yard.set_sources(sources(1, more=1))
    ran, _ = yard.after("after an edit that Yard.B does not use the next build")
    yard.known("the edited module compiled", "Yard.A" in ran, ran)
    if yard.way == "control":
        yard.check("Yard.B, which does not use the edit, is kept", "Yard.B" not in ran, ran)
    else:
        yard.check("nobody knows what Yard.B used, so it compiles", "Yard.B" in ran, ran)
        yard.whole("after that")
        damage(yard.keys_of("Yard.B"))
    yard.set_sources(sources(2, more=1))
    ran, _ = yard.after("after an edit that Yard.B uses the next build")
    yard.check("Yard.B, which uses the edit, compiles", "Yard.B" in ran, ran)
    yard.from_store()


def record_case(yard):
    how, _, where = yard.way.partition("-")
    record, another = yard.record_of("Yard.B"), yard.record_of("Yard.A")
    if not record or not another:
        return
    right = record.read_bytes()
    runs = ["Yard.B"]
    if how == "version":
        # a store in which Yard.B alone has another text
        other = Yard(yard.nothing.options, "record", f"{yard.way}-other", yard.toolchain, yard.nothing)
        other.files = PROJECT | {"Yard/B.lean": sources(3)["Yard/B.lean"]}
        if not yard.known("the other version is built", other.base(), other.lines[-3:]):
            return
        foreign = other.record_of("Yard.B")
        if where == "alone":
            record.unlink()
        else:
            runs = []
        for file in [foreign, *(other.store / "views").iterdir(), *(other.store / "objects").iterdir()]:
            to = yard.store / file.relative_to(other.store)
            if not to.exists():
                shutil.copy2(file, to)
        yard.known("the record of the other version is another one, and whole", foreign.name != record.name and not yard.rotten(), yard.rotten())
    elif how == "all":
        for file in (yard.store / "records").iterdir():
            file.unlink()
        runs = UNITS
    else:
        put(record, damaged(right, how, another.read_bytes()))
        yard.known("the record is damaged", how == "gone" or yard.rotten() == [f"records/{record.name}"], yard.rotten())
    if where != "there":
        shutil.rmtree(yard.tree / ".lake")
    yard.after(runs=runs)
    yard.from_store()


def of_list(text, how):
    """Damages a list of digests where it hurts: it ends in the middle of the digest of one file, or one digit there is another."""
    middle = [found.start() for found in re.finditer(rb"[0-9a-f]{64}$", text, re.M)][-3] + 32
    if how == "cut":
        return text[:middle]
    return text[:middle] + (b"1" if text[middle : middle + 1] == b"0" else b"0") + text[middle + 1 :]


def state_case(yard):
    """Each damage in turn, without an edit, with one that no other module uses, and with one that some use."""
    if yard.way == "refused":
        return refused_state(yard)
    pattern = str(yard.dir / STATE[yard.way])
    version, more, bad = 1, 1, {}
    yard.set_sources(sources(version, more))
    code, _, _, text = yard.build()
    yard.known("an edit is built, so that each file is there", code == 0, text[-600:])
    for how in DAMAGES:
        for edit in EDITS:
            # One that was gone and that no build had to write is gone still.
            what, count = f"{how}{edit}: the next build", sum(data is None and not file.exists() for file, data in bad.items())
            for file in yard.dir.rglob("*"):
                if not (fnmatch.fnmatch(str(file), pattern) and file.is_file()):
                    continue
                was = file.read_bytes()
                if how != "gone" and was in (b"", bad.get(file)):
                    # A build that had nothing to write there leaves the damage of before.
                    count += was == bad.get(file)
                    continue
                bad[file] = of_list(was, how) if yard.way == "toolchain" and how in ("cut", "other") else damaged(was, how)
                put(file, bad[file])
                count += bad[file] != was
            if not yard.known(f"{what}: {STATE[yard.way]} is there and gets damaged", count > 0):
                continue
            # No build had such a text before, so each has to write these files anew.
            more += "no other" in edit
            version += "some" in edit
            yard.set_sources(sources(version, more))
            ran, _ = yard.after(what)
            if not edit:
                # Lists that a record names are a part of it, so their units may run. All else only saves time.
                allowed = UNITS if yard.way == "views" else []
                yard.check(f"{what} compiles nothing for that", set(ran) <= set(allowed), short(ran, 14))
            said = yard.ends(yard.build()[3])[1]
            told = [line for line in said if "not used" in line or "damaged" in line]
            yard.check(f"{how}: the build after it finds a good file", not told, told)
    yard.set_sources(sources(1, 1))
    yard.after("with the first text again the next build")
    if yard.way != "views":
        # A list of what an earlier build saw stays damaged until a build needs it.
        yard.whole("at the end")


def refused_state(yard):
    """`state` for the file that says which newer records the lists of now refused."""
    decisions, records = yard.dir / "decisions", yard.store / "records"
    yard.names = ["--decisions", str(decisions)]
    old, fresh = sources(1, 1), 1

    def build(what, files):
        yard.set_sources(files)
        code, ran, _, text = yard.build()
        yard.known(f"{what} ends well", code == 0, text[-600:])
        return ran

    def notes_of(kind):
        for file in yard.store.glob(f"{kind}-*"):
            try:
                return file, *read_notes(file)
            except (ValueError, IndexError) as error:
                yard.say(f"{file.name}: {error}")
        return None, None, {}

    def taken(how):
        """The records that the last build took (`from`) or made (`record`), each with its unit and its time. Where a later record stated
        that of the run anew and the result held by it (`holds_by`), the time is that of the later one: the file has no other."""
        rows = [json.loads(line) for line in decisions.read_text().splitlines()[1:]]
        return {row[how]["record"]: (row["unit"], row.get("holds_by", row[how])["at_ms"]) for row in rows if how in row}

    def undamaged(files):
        """What the next build does with the file as it is, in a copy at the same path: what it compiles, by which lists the records
        hold that did not hold by the ones of their runs, and which records it takes."""
        aside = yard.dir.with_name(f"{yard.dir.name}.aside")
        yard.dir.rename(aside)
        try:
            shutil.copytree(aside, yard.dir, symlinks=True)
            return build("the next build without the damage", files), notes_of("keeps")[2], taken("from")
        finally:
            shutil.rmtree(yard.dir)
            aside.rename(yard.dir)

    build("the older text", old)
    for how, edit, twice in [*((how, edit, False) for how in DAMAGES for edit in EDITS), ("other", UNUSED, True)]:
        name = f"{how}{edit}{', where an older record holds too' if twice else ''}"
        what, fresh = f"{name}: the next build", fresh + 2
        if twice:
            # Each unit runs once more with the same text, and then has the records of before too.
            aside = yard.dir / "records"
            records.rename(aside)
            shutil.rmtree(yard.tree / ".lake")
            ran = build(f"{name}: the same text without a record", old)
            yard.known(f"{name}: each unit has one more record", ran == UNITS, ran)
            for file in aside.iterdir():
                file.rename(records / file.name)
            aside.rmdir()
        build(f"{name}: a text that no build had", sources(fresh))
        newer = {record: unit for record, (unit, _) in taken("record").items()}
        build(f"{name}: going back", old)
        file, start, notes = notes_of("refused")
        lists = {newer[record]: note[:32] for record, note in notes.items() if record in newer}
        if not yard.known(f"{what}: refused-* names records of the build before", lists):
            continue
        if edit:
            # No build had these either: one of what no other module uses, and one of what some use.
            old = old | {"Yard/A.lean": sources(1, fresh)["Yard/A.lean"]}
            old |= {} if edit == UNUSED else {"Tool/D.lean": sources(fresh + 1)["Tool/D.lean"]}
        keeps = notes_of("keeps")[2]
        ran, later, right = undamaged(old)
        false = {}
        if how == "other":
            # Each of these holds by the list that its note names, so a note that it does not is false.
            held = {record: view for record, view in later.items() if view != keeps.get(record)}
            held = held if edit else {record: lists[unit] for record, (unit, _) in right.items() if unit in lists}
            false = {record: view + (b"\1" + keeps[record] if record in keeps else b"\0") for record, view in held.items()}
            units = sorted(right[record][0] for record in false if record in right)
            yard.known(f"{what}: records that it takes have a false note", units)
            yard.say(f"{what}: false notes on records of {short(units, 14)}")
        put(file, written(start, notes | false) if false else damaged(file.read_bytes(), how))
        yard.set_sources(old)
        yard.after(what, runs=ran)
        notes = notes_of("refused")[2]
        yard.check(f"{name}: the build after it finds a good file", notes)
        if false and edit:
            # That build wrote the file again, with what it read there.
            yard.known(f"{what}: it read the false notes", false.items() <= notes.items())
        if twice:
            now = dict(taken("from").values())
            older = sorted(unit for record, (unit, at) in right.items() if record in false and now.get(unit, at) < at)
            yard.known(f"{what}: units with a false note are from an older record", older)
            yard.say(f"{what}: from an older record: {short(older, 14)}")
    yard.set_sources(sources())
    yard.after("with the first text again the next build", runs=[])
    yard.whole("at the end")


def planted_case(yard):
    part, how = yard.way.split("-")
    _, nothing, _ = yard.nothing.of(yard.files)
    right = nothing[PARTS[part][1]]
    shutil.rmtree(yard.store)
    shutil.rmtree(yard.tree / ".lake")
    file = yard.store / "objects" / sha256(right)
    file.parent.mkdir(parents=True)
    file.write_bytes(damaged(right, how))
    yard.after("the first build", runs=UNITS)
    yard.check("the right file is in the store", file.exists() and file.read_bytes() == right)
    yard.whole("after that")
    yard.from_store()


def scene_of(yard, scene):
    """What the build has to do that is stopped."""
    if scene == "edit":
        yard.set_sources(sources(2))
    elif scene == "restore":
        shutil.rmtree(yard.tree / ".lake")
    elif scene == "elsewhere":
        yard.set_sources(sources(2))
        yard.elsewhere = pathlib.Path(tempfile.mkdtemp(prefix="damage-", dir="/dev/shm"))
        stages = yard.tree / ".lake/build/leanplug"
        yard.known("compiles work on another file system", yard.elsewhere.stat().st_dev != stages.stat().st_dev)
        shutil.copytree(stages, yard.elsewhere, dirs_exist_ok=True)
        shutil.rmtree(stages)
        stages.symlink_to(yard.elsewhere)
    else:
        yard.set_sources(sources(2))
        code, _, _, text = yard.build()
        yard.known("the other version is built", code == 0, text[-600:])
        yard.set_sources(sources(1))


def full_case(yard):
    where, how = next((where, yard.way[len(where) + 1 :]) for where in sorted(STOPS, key=len, reverse=True) if yard.way.startswith(f"{where}-full"))
    scene, call, path, begins = STOPS[where]
    scene_of(yard, scene)
    reached, code, text = yard.halted(call, path, how, begins)
    if not reached:
        return
    is_named = code in (1, 2) and "No space left" in text
    yard.check("the build with a full disk ends well, or names what failed", code == 0 or is_named, (code, text[-900:]))
    yard.whole("after it")
    yard.after(runs=None if scene in ("edit", "elsewhere") else [])
    yard.from_store()


def kill_case(yard):
    where, how = yard.way.split("-kill-")
    scene, call, path, begins = STOPS[where]
    scene_of(yard, scene)
    reached, code, text = yard.halted(call, path, f"kill-{how}", begins, count=COUNTS.get(where, 1))
    if not reached:
        return
    yard.known("the build was killed", code == -signal.SIGKILL, (code, text[-600:]))
    yard.whole("after it")
    left = yard.left_over()
    yard.say(f"left over: {short(left)}")
    if yard.way in LEAVE:
        yard.known("the killed build left something in the build directory", any(name.startswith("tree/") for name in left), left)
    yard.after(runs=None if scene in ("edit", "elsewhere") else [])
    still = yard.left_over()
    yard.say(f"left over after the next builds: {short(still)}")
    in_build = [name for name in still if name.startswith("tree/")]
    yard.check("nothing of the killed build is left in the build directory", not in_build, short(in_build))
    yard.from_store()


def behind_case(yard):
    unit, name = PARTS[yard.way]
    file = yard.tree / ".lake/build" / name
    last = name if ":" in unit else f"lib/lean/{unit.replace('.', '/')}.log.json"
    yard.set_sources(sources(2))
    _, other, _ = yard.nothing.of(sources(3))
    changed = []

    def meanwhile():
        was = file.read_bytes()
        # The other version has the same `.ilean`.
        put(file, flipped(was) if yard.way in ("messages", "ilean") else other[name])
        changed.append(file.read_bytes() != was)

    reached, code, text = yard.halted("name", f"*/.lake/build/{last}", "wait-after", meanwhile=meanwhile)
    if not reached or not yard.known("the output was another version's then", changed == [True]):
        return
    yard.check("the build ends well, or says which unit failed", code == 0 or re.search("^failed", text, re.M), (code, text[-900:]))
    yard.whole("after it")
    yard.after()
    yard.from_store()


def output_case(yard):
    part, how = yard.way.split("-")
    _, name = PARTS[part]
    build = yard.tree / ".lake/build"
    file, right = build / name, (build / name).read_bytes()
    _, other, _ = yard.nothing.of(sources(3))
    another = flipped(right) if part == "messages" else other[name]
    if how == "foreign":
        another = (build / OTHERS[part]).read_bytes()
    data = flipped(right) if how in ("rest", "moved") else damaged(right, how, another)
    before = file.stat()
    put(file, data, moves=how == "moved")
    if how in ("rest", "moved"):
        now = file.stat()
        yard.known("its size and time of change are those from before", (now.st_size, now.st_mtime_ns) == (before.st_size, before.st_mtime_ns))
    yard.known("the output is not the right one", not file.exists() or file.read_bytes() != right)
    yard.set_sources(yard.files | {"Yard/C.lean": PROJECT["Yard/C.lean"].replace("b + 1", "b + 2")})
    ran, _ = yard.after()
    yard.known("the module that imports it compiled", "Yard.C" in ran, ran)
    yard.from_store()


def source_case(yard):
    name = "Yard/B.lean"
    file = yard.tree / name
    first, then = sources(2), sources(2) | {name: sources(3)[name]}
    yard.set_sources(first)

    def change():
        before = file.stat()
        put(file, then[name].encode())
        now = file.stat()
        yard.known("its size and time of change are those from before", (now.st_size, now.st_mtime_ns) == (before.st_size, before.st_mtime_ns))

    if yard.way == "between":
        code, _, _, text = yard.build()
        yard.known("the text from before is built", code == 0, text[-600:])
        change()
    else:
        call, path = ("write", "*/leanplug/Yard.B.*/reads.stamps") if yard.way == "before" else ("name", "*/lib/lean/Yard/B.log.json")
        reached, code, text = yard.halted(call, path, "wait-before", meanwhile=change)
        if not reached:
            return
        yard.check("the build says that the source changed", "Yard/B.lean" in text and "changed" in text, text[-900:])
    yard.files = then
    ran, _ = yard.after()
    if yard.way == "between":
        yard.check("the changed source compiles", "Yard.B" in ran, ran)
    two = yard.dir / "two"
    write(two, first)
    yard.after("a second checkout with the text from before", tree=two, files=first)


def older_case(yard):
    """Version 1 is built and copied with its times, then version 2. Some of the copy comes back."""
    old = yard.dir / "old"
    subprocess.run(["cp", "-a", yard.tree, old], check=True)
    subprocess.run(["cp", "-a", yard.store, yard.dir / "old-store"], check=True)
    yard.set_sources(sources(2))
    code, _, _, text = yard.build()
    yard.known("the newer version is built", code == 0, text[-600:])
    build, runs = yard.tree / ".lake/build", []
    if yard.way == "native":
        names = [PARTS["object"][1], PARTS["library"][1]]
    elif yard.way == "half":
        files = [file for file in (old / ".lake/build").rglob("*") if file.is_file() and re.search(r"/(A|B|Says)\.", str(file))]
        names = [str(file.relative_to(old / ".lake/build")) for file in files]
    else:
        names = []
    for name in names:
        before = (build / name).read_bytes()
        subprocess.run(["cp", "-a", "--remove-destination", old / ".lake/build" / name, build / name], check=True)
        yard.say(f"old {name}: {'other bytes' if (build / name).read_bytes() != before else 'the same bytes'}")
    if yard.way == "build":
        shutil.rmtree(yard.tree / ".lake")
        subprocess.run(["cp", "-a", old / ".lake", yard.tree / ".lake"], check=True)
    elif yard.way == "store":
        shutil.rmtree(yard.store)
        subprocess.run(["cp", "-a", yard.dir / "old-store", yard.store], check=True)
        runs = None
    elif yard.way == "sources":
        for name in NUMBERS:
            subprocess.run(["cp", "-a", "--remove-destination", old / name, yard.tree / name], check=True)
        yard.files = sources(1)
    _, nothing, _ = yard.nothing.of(yard.files)
    left = differ(outputs(yard.tree), nothing)
    yard.known("the build directory is not that of the sources", bool(left) or yard.way == "store")
    yard.after(runs=runs)
    yard.from_store()


def copy_case(yard):
    aside, runs = yard.dir / "aside", []
    tree = yard.tree
    if yard.way == "same-path":
        tree.rename(aside)
        subprocess.run(["cp", "-a", aside, tree], check=True)
    else:
        tree = yard.dir / "copy"
        subprocess.run(["cp", "-a", yard.tree, tree], check=True)
        if yard.way == "other-path-store":
            yard.store.rename(aside)
            subprocess.run(["cp", "-a", aside, yard.store], check=True)
        # Nobody knows whether its code had the path from the root or whole, so its result holds at that path alone.
        runs = ["Yard.Reads"]
    yard.after("the build in the copy", runs=runs, tree=tree)


def second_case(yard):
    if yard.way == "outside":
        file, module, two = yard.dir / "outside.txt", "Yard.Far", yard.dir / "two"
        reads = PROJECT["Yard/Reads.lean"].replace('"data.txt"', json.dumps(str(file)))
        yard.files = yard.files | {"Yard/Far.lean": reads, "Yard.lean": PROJECT["Yard.lean"] + f"import {module}\n"}
        yard.units = sorted([*UNITS, module])
    else:
        file, module, two = yard.tree / "data.txt", "Yard.Reads", yard.tree

    def say(data):
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(f"{data}\n")
        if yard.way == "outside":
            yard.also = data
        else:
            yard.files = yard.files | {"data.txt": f"{data}\n"}

    say("good")
    if not yard.base():
        return
    shutil.rmtree(yard.tree)
    write(two, yard.files)
    ran, _ = yard.after("the second checkout", tree=two)
    yard.known(f"{module}, whose compile read the file, comes from the store", module not in ran, ran)
    say("bad")
    lake, nothing, said = yard.nothing.of(yard.files, yard.also)
    yard.known("`lake build` from nothing fails then", lake == 1 and "the data is bad" in said, said[-600:])
    for again in ("", "once more "):
        code, ran, _, text = yard.build(two)
        is_right = code == 1 and module in ran and "the data is bad" in text
        yard.check(f"the module that reads it {again}compiles and fails with the same words", is_right, (code, ran, text[-900:]))
        kept = {name: data for name, data in outputs(two).items() if name in nothing}
        yard.check("all others are those of a build from nothing", not differ(kept, nothing), short(differ(kept, nothing)))
    for data, runs in (("good", False), ("new", True)):
        say(data)
        ran, _ = yard.after(f"the file says {data}: the next build", tree=two)
        yard.check(f"{module} {'compiles' if runs else 'comes from the store'} then", (module in ran) == runs, ran)


def compilers(tree, program):
    """The processes of this C compiler that work in the tree."""
    found = []
    for process in pathlib.Path("/proc").glob("[0-9]*"):
        try:
            if os.readlink(process / "exe") == str(program) and os.readlink(process / "cwd") == str(tree):
                found.append(int(process.name))
        except OSError:
            continue
    return found


def late_case(yard):
    program = yard.nothing.options.work / "cc-slow"
    yard.set["LEAN_CC"] = str(program)
    code, _, _, text = yard.build()
    yard.known("the project is built with the slow compiler", code == 0, text[-600:])
    yard.set_sources(sources(2))
    build = yard.start(yard.dir / "killed.log")
    old = []
    try:
        end = time.monotonic() + LIMIT
        while build.poll() is None and not sleeps(yard.tree, "3.01") and time.monotonic() < end:
            time.sleep(0.02)
        old = compilers(yard.tree, program)
        if not yard.known("the C compiler ran", bool(old), (yard.dir / "killed.log").read_text()[-600:]):
            return
        for process in old:
            os.kill(process, signal.SIGSTOP)
        build.kill()
        build.wait()
        time.sleep(0.5)
        old = [process for process in old if process in compilers(yard.tree, program)]
        yard.say(f"once the program is killed, {len(old)} of its C compilers are left{'' if old else ': none can end late'}")
        yard.set_sources(sources(3))
        yard.after("the next build, while the old compiler stands still")
    finally:
        for process in old:
            os.kill(process, signal.SIGCONT)
        if build.poll() is None:
            os.killpg(build.pid, signal.SIGKILL)
            build.wait()
    end = time.monotonic() + 60
    while old and compilers(yard.tree, program) and time.monotonic() < end:
        time.sleep(0.05)
    yard.known("the old compiler ended", not compilers(yard.tree, program))
    yard.same("the old compiler, once it ended,")
    yard.after("a build after that", runs=[])
    yard.from_store()


def control_case(yard):
    """The comparison finds another byte in a file of each kind, and the next build puts each right."""
    build = yard.tree / ".lake/build"
    _, nothing, _ = yard.nothing.of(yard.files)
    for _, name in PARTS.values():
        put(build / name, flipped((build / name).read_bytes()))
    left = differ(outputs(yard.tree), nothing)
    want = sorted([*(name for _, name in PARTS.values() if not name.endswith(".json")), "messages of Yard/Says"])
    yard.known("the comparison finds another byte in each kind of file, and another message", left == want, left)
    yard.after()


BYTES = ("other", "cut", "empty", "gone", "foreign")
# The other version has the same `.ilean`.
OUTPUTS = [f"{part}-{how}" for part in PARTS for how in ("gone", "cut", "foreign", "version", "rest", "moved") if (part, how) != ("ilean", "version")]
CASES = {
    "control": (control_case, ["bytes"]),
    "object": (object_case, ["control", *(f"{part}-{how}" for part in PARTS for how in BYTES)]),
    "keys": (keys_case, ["control", *BYTES]),
    "record": (record_case, [*(f"{how}{where}" for how in (*BYTES, "zeros") for where in ("", "-there")), "all", "version", "version-alone"]),
    "state": (state_case, [*STATE, "refused"]),
    "planted": (planted_case, [f"{part}-{how}" for part in ("olean", "object") for how in ("other", "cut", "empty")]),
    "full": (full_case, FULL),
    "kill": (kill_case, KILLS),
    "behind": (behind_case, list(PARTS)),
    "output": (output_case, OUTPUTS),
    "source": (source_case, ["between", "before", "after"]),
    "older": (older_case, ["native", "half", "build", "store", "sources"]),
    "copy": (copy_case, ["same-path", "other-path", "other-path-store"]),
    "second": (second_case, ["same-path", "outside"]),
    "late": (late_case, ["cc"]),
}


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", type=pathlib.Path, required=True)
    parser.add_argument("--toolchain", type=pathlib.Path, required=True)
    parser.add_argument("--program", required=True)
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=8)
    parser.add_argument("cases", nargs="*", default=list(CASES))
    options = parser.parse_args()
    options.work = options.work.resolve()
    ways = [(case, way) for case, (_, ways) in CASES.items() for way in ways if case in options.cases or f"{case}:{way}" in options.cases]
    if unknown := [name for name in options.cases if name not in CASES and tuple(name.split(":", 1)) not in ways]:
        parser.error(f"no such case: {', '.join(unknown)}")
    shutil.rmtree(options.work, ignore_errors=True)
    options.work.mkdir(parents=True)
    for program, more in (("halt", ["-shared", "-fPIC"]), ("cc-slow", [])):
        to = options.work / (f"{program}.so" if more else program)
        subprocess.run(["cc", "-O1", *more, "-o", to, HERE / f"reads/{program}.c"], check=True)
    given = copied = Toolchain(options.toolchain.resolve(), options.work)
    if ("state", "toolchain") in ways:
        # Each file of a copy has another stamp than Lean's list of the files says, so the plug-in keeps a list of its own.
        copied = Toolchain(options.work / "toolchain", options.work)
        shutil.copytree(given.root, copied.root, symlinks=True)
    nothing = Nothing(options, given)
    lanes = [Yard(options, case, way, copied if (case, way) == ("state", "toolchain") else given, nothing) for case, way in ways]
    printing = threading.Lock()

    def whole(lane):
        began = time.monotonic()
        try:
            # The project of `second` reads a file that has to be there before.
            if lane.case == "second" or lane.base():
                CASES[lane.case][0](lane)
        except Exception as error:  # noqa: BLE001 -- a lane that broke says so, and the others go on
            lane.known("the case ran to its end", False, repr(error))
        if lane.elsewhere:
            shutil.rmtree(lane.elsewhere)
        with printing:
            print(f"== {lane.case}:{lane.way} ({time.monotonic() - began:.0f} s)")
            print("\n".join(lane.lines), flush=True)
        if not lane.fails and not lane.unknown:
            shutil.rmtree(lane.dir, ignore_errors=True)

    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        list(pool.map(whole, lanes))
    print("== summary")
    for lane in lanes:
        if lane.fails or lane.unknown:
            print(f"{'FAIL' if lane.fails else 'UNKNOWN'} {lane.case}:{lane.way}: {'; '.join(lane.fails + lane.unknown)}")
    failed, unknown = sum(bool(lane.fails) for lane in lanes), sum(bool(lane.unknown) for lane in lanes)
    well = [lane.case for lane in lanes if not lane.fails and not lane.unknown]
    print("without a fault: " + ", ".join(f"{case} {well.count(case)}" for case in dict.fromkeys(lane.case for lane in lanes)))
    print(f"{len(lanes)} lanes, {failed} failed, {unknown} unknown")
    return 1 if failed else 2 if unknown or not lanes else 0


if __name__ == "__main__":
    sys.exit(main())
