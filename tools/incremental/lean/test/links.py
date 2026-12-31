#!/usr/bin/env python3
"""A symbolic link below `.lake`, made by a person: what the plug-in writes, moves and deletes through it, and whether a file
of the person's changes. A person's link that leads to a directory has to go on working: the outputs go where it leads, the
next run keeps all, and a module that is gone takes its own outputs with it there. A link at the path of one file leads to a
file that no result of ours had: nothing may be written over it or deleted through it, and where the plug-in does not write
there, one line names the link and where it leads.

    links.py --work DIR --toolchain DIR --program LEANPLUG [--control NAME=COMMAND]... [--jobs N] [--lanes N] [CASE...]

LEANPLUG has `lakeside` beside it. The cases:

    build-dir           `.lake/build` leads to a directory elsewhere, from before the first build
    build-dir-later     the same, once a build ran: `.lake/build` is moved there and a link is put in its place. The native
                        steps run once more, each because its record has a directory at `.lake/build` and a link is there now
    lib-dir             `.lake/build/lib/lean/Garden` leads to a directory of the person's, which holds files of the person's
    gone-not-ours       the same once a build ran; the person writes other bytes into C.olean there, and Garden.C goes
    gone-looked         `lib/lean/Garden` leads to a directory of the person's, and Garden.C goes while Garden.B still imports
                        it and compile-time code of Garden.Look looks for it: both have to end as in a build from nothing, and
                        Garden.Look may not be kept
    gone-looked-plain   the same without the link
    output-link         the outputs of Garden.A (`.olean`, `.c`, its native files) are links to files of the person's, and
                        Garden.A compiles
    setup-link          `ir/Garden/A.setup.json` is a link to a file of the person's, and the outputs of Garden.A are put back
    setup-link-compile  the same link, and Garden.A compiles
    stamps-link         `.lake/build/leanplug/runtime.stamps` is a link to a file of the person's
    stages-link         `.lake/build/leanplug`, where the compiles write first, leads to a directory of the person's
    stages-elsewhere    the same, on another file system (`/dev/shm`): each file of a compile is copied beside its place and
                        renamed there
    cache-link          `cache` in the store, where the plug-in keeps what saves time, leads to a directory of the person's
    gone-plain          no link, and Garden.C goes: what the cases of a module that goes compare with
    control-intact      no link: the person's bytes are in A.olean, and Garden.A compiles. The check of the person's files has
                        to find that file changed, else it can not see a change: the case fails where it does not

Each run has to end well, and each case checks that the run did what reaches the link (it compiled, put back or took away
there): else nothing could be seen, and the case is UNKNOWN. Outputs are compared with a build from nothing of the same sources
at the same path, without any link. What became of a person's link at the path of one file is said, and judged only where
the plug-in did not write there. A control is a program with a planted fault, which has to fail each case that `MUST_FAIL`
names for it: with `LINKS_CONTROL=copies` each output is copied over its path in place of a rename, and with
`LINKS_CONTROL=through` the setup file of a module that is put back is written where a link at its path leads.

A case of `OPEN` is one that the engine does not meet yet: it is said in one line, and passes while it fails and can not be told
in just the ways that `OPEN` names; in any other way, a repair too, it fails, and its entry has to change. Ends with 1 where
something failed, 2 where something could not be told, and 0 where all is well.
"""

import argparse
import concurrent.futures
import os
import pathlib
import shutil
import sys
import threading
import time

from midrun import Lane, Toolchain, differ, short, write_again
from run_edits import messages
from run_native import COMPARED, UNIT

LAKEFILE = 'name = "plot"\ndefaultTargets = ["Garden"]\n\n[[lean_lib]]\nname = "Garden"\nprecompileModules = true\n'
PLOT = {
    "lakefile.toml": LAKEFILE,
    "Garden.lean": "import Garden.A\nimport Garden.B\nimport Garden.C\n",
    "Garden/A.lean": "def Garden.a : Nat := 1\n",
    "Garden/B.lean": "import Garden.A\n\ndef Garden.b : Nat := Garden.a + 1\n",
    "Garden/C.lean": "def Garden.c : Nat := 3\n",
}
# A module that looks for Garden.C, which goes, from compile-time code, as `importModules` does (`losses.py`,
# `import-by-hand-gone`). The native code is left out: it changes nothing of what the module finds.
LOOKS = PLOT | {
    "lakefile.toml": LAKEFILE.replace("precompileModules = true\n", ""),
    "Garden.lean": "import Garden.A\nimport Garden.B\nimport Garden.C\nimport Garden.Look\n",
    "Garden/B.lean": "import Garden.A\nimport Garden.C\n\ndef Garden.b : Nat := Garden.a + Garden.c\n",
    "Garden/Look.lean": """import Lean.Elab.Command
open Lean Elab Command
run_cmd do
  try
    discard <| importModules #[{ module := `Garden.C }] {}
    logInfo "Garden.C is there"
  catch _ => logInfo "Garden.C is gone"
""",
}
LIB = pathlib.Path("lib/lean/Garden")
# Why each native step runs once `.lake/build`, a directory before, is a link: what its record has there.
LINK_NOW = '{"link":".lake/build"} was directory, and is link'
CASES = {
    "build-dir": ".lake/build leads elsewhere, from before the first build",
    "build-dir-later": ".lake/build is moved elsewhere after a build, and a link takes its place",
    "lib-dir": "lib/lean/Garden leads to a directory of the person's",
    "gone-not-ours": "C.olean at the end of a link to a directory has the person's bytes, and Garden.C goes",
    "gone-looked": "Garden.C goes below a link to a directory, and Garden.B and Garden.Look still look for it",
    "gone-looked-plain": "Garden.C goes, and Garden.B and Garden.Look still look for it",
    "output-link": "the outputs of Garden.A are links to files of the person's, and Garden.A compiles",
    "setup-link": "A.setup.json is a link to a file of the person's, and the outputs of Garden.A are put back",
    "setup-link-compile": "A.setup.json is a link to a file of the person's, and Garden.A compiles",
    "stamps-link": "leanplug/runtime.stamps is a link to a file of the person's",
    "stages-link": ".lake/build/leanplug leads to a directory of the person's",
    "stages-elsewhere": ".lake/build/leanplug leads to a directory of the person's on another file system",
    "cache-link": "cache in the store leads to a directory of the person's",
    "gone-plain": "no link, and Garden.C goes",
    "control-intact": "no link: the person's bytes in A.olean, and Garden.A compiles; the check has to see it",
}
# The cases whose links lead to a directory: such a link has to stay.
OF_DIRECTORIES = {
    "build-dir", "build-dir-later", "lib-dir", "gone-not-ours", "gone-looked", "stages-link", "stages-elsewhere", "cache-link",
}
MUST_FAIL = {"copies": ["output-link", "setup-link-compile"], "through": ["setup-link"]}
# The cases that the engine does not meet yet, each with why, and the checks that fail and those that can not be told now. Where a
# module left the project, all that lies below a link on the way to its outputs stays (`engine/src/left.rs`, `on_the_way`): a
# person's link that was there before the run has to lead on, and what lies there goes where its content and a record of that
# module say that it is the module's own; all else stays, with one line that names the link and where it leads.
OPEN = {
    "lib-dir": (
        "the outputs of a module that left the project stay below a person's link to a directory",
        {"the outputs of Garden.C went with it", "after Garden.C went: the outputs are those of a build from nothing"},
        set(),
    ),
    "gone-not-ours": (
        "a person's own file below a link to a directory, where a module that left the project had an output, stays without a line",
        {"a line names the person's C.olean, which stays, and where the link leads"},
        {"the other outputs of Garden.C went"},
    ),
    "gone-looked": (
        "what a module that left the project had below a person's link to a directory stays, and another one finds it there",
        {"Garden.Look says that Garden.C is gone, as from nothing"},
        set(),
    ),
}


class Person:
    """The files and links of a person, as they were made."""

    def __init__(self):
        self.files, self.links = {}, {}

    def file(self, path, content):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(content)
        self.files[path] = content

    def link(self, at, to):
        at.parent.mkdir(parents=True, exist_ok=True)
        os.symlink(to, at)
        self.links[at] = str(to)

    def changed(self):
        """Each file of the person's that is not as it was made, and each link of the person's that is not there any more as it
        was made."""
        files, links = [], []
        for path, content in self.files.items():
            try:
                now = path.read_bytes() if not path.is_symlink() else None
            except OSError:
                now = None
            if now != content:
                files.append(f"{path}: {'gone' if now is None else f'{len(now)} other bytes'}")
        for at, to in self.links.items():
            now = os.readlink(at) if at.is_symlink() else None
            if now != to:
                links.append(f"{at}: {'no link any more' if now is None else f'leads to {now}'}")
        return files, links

    def own(self):
        return {os.path.realpath(path) for path in self.files}


def is_output(name):
    return any(name.endswith(f".{end}") for end in COMPARED)


def outputs_of(tree, person):
    """The outputs as `midrun.outputs` has them, also where a link leads, without the person's files."""
    root, found = tree / ".lake/build", {}
    theirs = person.own()
    for place in ("lib", "ir"):
        for dir, _, names in os.walk(root / place, followlinks=True):
            for name in names:
                file = pathlib.Path(dir) / name
                if is_output(name) and file.is_file() and os.path.realpath(file) not in theirs:
                    found[str(file.relative_to(root))] = file.read_bytes()
    return found | {f"messages of {name}": log for name, log in messages(tree).items()}


def made(lane):
    shutil.rmtree(lane.dir, ignore_errors=True)
    lane.first.mkdir(parents=True)
    for path, text in (LOOKS if lane.case.startswith("gone-looked") else PLOT).items():
        (lane.tree / path).parent.mkdir(parents=True, exist_ok=True)
        (lane.tree / path).write_text(text)


def run(lane, what):
    """A build that has to end well. Gives the units that ran, and the lines that say something else."""
    code, ran, said, text = lane.build()
    lane.last = text
    lane.say(f"{what}: ended with {code}; ran {short(ran)}" + (f"; it says: {' | '.join(said)[:600]}" if said else ""))
    lane.known(f"{what} ends well", code == 0, text[-800:])
    return ran, said


def as_from_nothing(lane, person, what, besides=()):
    """`besides`: paths that are not compared, each said where it differs."""
    ours, theirs = outputs_of(lane.tree, person), lane.from_nothing()
    lane.known(f"{what}: the build from nothing has outputs", any(name.endswith(".olean") for name in theirs))
    different = differ(ours, theirs)
    for name in besides:
        if name in different:
            lane.say(f"{what}: {name} differs from a build from nothing, and is not compared")
    different = [name for name in different if name not in besides]
    lane.check(f"{what}: the outputs are those of a build from nothing", not different, short(different))


def keeps_all(lane, what):
    ran, _ = run(lane, what)
    why = [line.strip()[:300] for line in lane.last.splitlines() if line.lstrip().startswith(("ran ", "failed "))]
    lane.check(f"{what}: keeps all", not ran, f"{short(ran)}; {' | '.join(why)[:1500]}")


def ends_of(text):
    """How each unit ended by the lines of a run (`kept`, `restored`, `ran`, `failed`, `no run`), with the line of each."""
    found = {}
    for line in text.splitlines():
        unit = UNIT.match(line.strip())
        if unit:
            found[unit[2]] = (unit[1], line.strip())
    return found


def end(ends, unit):
    return ends.get(unit, ("not named",))[0]


def edit_a(lane, person, compare=True):
    write_again(lane.tree / "Garden/A.lean", b"def Garden.a : Nat := 2\n")
    ran, said = run(lane, "the run after an edit of Garden.A")
    lane.known("Garden.A compiled in the run after its edit", "Garden.A" in ran, short(ran))
    if compare:
        as_from_nothing(lane, person, "after the edit")
        keeps_all(lane, "the run after it")
    return said


def outputs_of_c(at, person):
    return sorted(path.name for path in at.glob("C.*") if is_output(path.name) and os.path.realpath(path) not in person.own())


def c_goes(lane, person, at):
    """Garden.C leaves the project. `at` is where its outputs are, at the end of the link."""
    had = outputs_of_c(at, person)
    lane.known("the outputs of Garden.C are there before it goes", any(name.endswith(".olean") for name in had), had)
    write_again(lane.tree / "Garden.lean", b"import Garden.A\nimport Garden.B\n")
    (lane.tree / "Garden/C.lean").unlink()
    _, said = run(lane, "the run after Garden.C went")
    left = outputs_of_c(at, person)
    lane.check("the outputs of Garden.C went with it", not left, left)
    # The setup file of a module that went stays, without any link too (`gone-plain`). No build reads it, and a compile or a
    # putting back of the module writes it anew. It is said, not compared.
    as_from_nothing(lane, person, "after Garden.C went", besides=("ir/Garden/C.setup.json",))
    return said


def build_dir(lane, person, later):
    big = lane.dir / "big"
    person.file(big / "mine.txt", b"a person's file beside the build directory\n")
    if not later:
        person.file(big / "build/mine.txt", b"a person's file in the build directory\n")
        person.link(lane.tree / ".lake/build", big / "build")
    first, _ = run(lane, "the first build")
    if later:
        keeps_all(lane, "the second build")
        (lane.tree / ".lake/build").rename(big / "build")
        person.file(big / "build/mine.txt", b"a person's file in the build directory\n")
        person.link(lane.tree / ".lake/build", big / "build")
        # What the record of a native step asked on its way to its files has another answer now: a directory there became a
        # link. So each native step runs once more; the records of the modules ask nothing of it.
        native = sorted(unit for unit in first if ":" in unit)
        lane.known("the first build ran native steps", bool(native), short(first))
        ran, _ = run(lane, "the build once the link is there")
        ends = ends_of(lane.last)
        unsaid = [unit for unit in ran if LINK_NOW not in ends.get(unit, ("", ""))[1]]
        lane.check(
            "the build once the link is there runs each native step and nothing else, as .lake/build is a link now",
            ran == native and not unsaid,
            f"ran {short(ran)}, the native steps {short(native)}; without that reason: {short(unsaid)}",
        )
        keeps_all(lane, "the build after it")
    lane.known("the outputs are at the end of the link", (big / "build" / LIB / "A.olean").is_file())
    as_from_nothing(lane, person, "after the first build")
    edit_a(lane, person)
    c_goes(lane, person, big / "build" / LIB)


def look_said(tree):
    """What Garden.Look said of Garden.C: `there` or `gone`, or nothing where it said neither or both."""
    log = tree / ".lake/build" / LIB / "Look.log.json"
    text = log.read_text() if log.is_file() else ""
    found = [word for word in ("there", "gone") if f"Garden.C is {word}" in text]
    return found[0] if len(found) == 1 else None


def end_from_nothing(lane):
    """How a build from nothing of the sources that are there now ends at the same path, where it may fail: its code, how each
    unit ended, and what Garden.Look said."""
    lane.refs += 1
    aside, ref = lane.dir / "tree.aside", lane.dir / f"ref-{lane.refs}"
    lane.tree.rename(aside)
    try:
        shutil.copytree(aside, lane.tree, ignore=shutil.ignore_patterns(".lake"))
        code, _, _, text = lane.build(lane.tree, ref / "store", ref / "cache")
        return code, ends_of(text), look_said(lane.tree)
    finally:
        shutil.rmtree(lane.tree, ignore_errors=True)
        shutil.rmtree(ref, ignore_errors=True)
        aside.rename(lane.tree)


def gone_looked(lane, person, linked):
    """Garden.C goes, and with the link its files stay where the link leads, where Lean looks for imports. Garden.B still imports
    it, and Garden.Look looks for it from compile-time code: each has to end as from nothing, not be kept without a word."""
    if linked:
        keep = lane.dir / "keep/Garden"
        person.file(keep / "notes.txt", b"a person's notes\n")
        person.link(lane.tree / ".lake/build" / LIB, keep)
    run(lane, "the first build")
    lane.known("Garden.Look finds Garden.C in the first build", look_said(lane.tree) == "there", look_said(lane.tree))
    # Garden.Look may run while Garden.C compiles, and then its record is not complete, so it runs once more; only a record that is
    # complete can be kept, and that is the question here.
    for turn in ("the second build", "the third build"):
        ran, _ = run(lane, turn)
        if not ran:
            break
    lane.known("a build keeps all before Garden.C goes, so that each record is complete", not ran, short(ran))
    write_again(lane.tree / "Garden.lean", b"import Garden.A\nimport Garden.B\nimport Garden.Look\n")
    (lane.tree / "Garden/C.lean").unlink()
    code, _, said, text = lane.build()
    ours, look = ends_of(text), look_said(lane.tree)
    left = sorted(path.name for path in (lane.tree / ".lake/build" / LIB).glob("C.*"))
    lane.say(
        f"the run after Garden.C went: ended with {code}; Garden.B {end(ours, 'Garden.B')}, Garden.Look {end(ours, 'Garden.Look')}; "
        f"Garden.Look says that Garden.C is {look}; left of Garden.C: {left or 'nothing'}"
        + (f"; it says: {' | '.join(said)[:900]}" if said else "")
    )
    for unit in ("Garden.B", "Garden.Look"):
        if unit in ours:
            lane.say(f"   {ours[unit][1][:400]}")
    their_code, theirs, their_look = end_from_nothing(lane)
    lane.say(
        f"from nothing: ended with {their_code}; Garden.B {end(theirs, 'Garden.B')}, Garden.Look {end(theirs, 'Garden.Look')}; "
        f"Garden.Look says that Garden.C is {their_look}"
    )
    lane.known("from nothing, Garden.Look says that Garden.C is gone", their_look == "gone", their_look)
    lane.known("from nothing, Garden.B fails", end(theirs, "Garden.B") in ("failed", "no run"), end(theirs, "Garden.B"))
    lane.check("Garden.B fails, as from nothing", end(ours, "Garden.B") in ("failed", "no run"), end(ours, "Garden.B"))
    # Garden.Look may not be kept while what it looked for lies elsewhere than from nothing: nobody would hear of it then.
    look_end, look_line = ours.get("Garden.Look", ("not named", ""))
    lane.check("Garden.Look runs, and its line names the C.olean that it looked for", look_end == "ran" and "C.olean" in look_line, look_line or look_end)
    lane.check("Garden.Look says that Garden.C is gone, as from nothing", look == "gone", f"{look}; Garden.Look {end(ours, 'Garden.Look')}")
    lane.check("the run ends as from nothing", (code == 0) == (their_code == 0), f"{code} here, {their_code} from nothing")


def lib_dir(lane, person):
    keep = lane.dir / "keep/Garden"
    person.file(keep / "notes.txt", b"a person's notes\n")
    person.file(keep / "D.olean", b"a person's file that no module of the project has\n")
    person.link(lane.tree / ".lake/build" / LIB, keep)
    run(lane, "the first build")
    lane.known("the outputs are at the end of the link", (keep / "A.olean").is_file())
    as_from_nothing(lane, person, "after the first build")
    edit_a(lane, person)
    c_goes(lane, person, keep)


def gone_not_ours(lane, person):
    run(lane, "the first build")
    keep = lane.dir / "keep/Garden"
    keep.parent.mkdir(parents=True)
    (lane.tree / ".lake/build" / LIB).rename(keep)
    person.link(lane.tree / ".lake/build" / LIB, keep)
    keeps_all(lane, "the build once the link is there")
    person.file(keep / "C.olean", b"the person's own C.olean\n")
    write_again(lane.tree / "Garden.lean", b"import Garden.A\nimport Garden.B\n")
    (lane.tree / "Garden/C.lean").unlink()
    _, said = run(lane, "the run after Garden.C went")
    lane.known("the other outputs of Garden.C went", not (keep / "C.ilean").exists(), sorted(os.listdir(keep)))
    lane.check(
        "a line names the person's C.olean, which stays, and where the link leads",
        any("C.olean" in line and str(keep) in line for line in said),
        said,
    )


def output_link(lane, person):
    run(lane, "the first build")
    keep = lane.dir / "keep"
    own = [path for path in (lane.tree / ".lake/build").rglob("*") if path.name.startswith("A.") and path.is_file()]
    picked = [path for path in own if path.name.endswith((".olean", ".c", ".so", ".export"))]
    suffixes = {path.suffix for path in picked}
    lane.known("Garden.A has an .olean, a .c and a native file", {".olean", ".c"} <= suffixes and len(suffixes) >= 3, short([str(path) for path in own], 20))
    for number, path in enumerate(picked):
        person.file(keep / f"{number}-{path.name}", f"the person's own {path.name}\n".encode())
        path.unlink()
        person.link(path, keep / f"{number}-{path.name}")
    lane.say(f"links at: {short([str(path.relative_to(lane.tree)) for path in picked], 10)}")
    edit_a(lane, person)


def setup_link(lane, person, compiles):
    run(lane, "the first build")
    setup = lane.tree / ".lake/build/ir/Garden/A.setup.json"
    lane.known("Garden.A has a setup file", setup.is_file())
    setup.unlink()
    person.file(lane.dir / "keep/mine.json", b'{"the person": "own text"}\n')
    person.link(setup, lane.dir / "keep/mine.json")
    if compiles:
        return edit_a(lane, person)
    (lane.tree / ".lake/build" / LIB / "A.olean").unlink()
    ran, said = run(lane, "the run in which the outputs of Garden.A are put back")
    restored = (lane.tree / ".lake/build" / LIB / "A.olean").is_file() and "Garden.A" not in ran
    lane.known("the outputs of Garden.A were put back, not compiled", restored, short(ran))
    return said


def stamps_link(lane, person):
    stamps = lane.tree / ".lake/build/leanplug/runtime.stamps"
    person.file(lane.dir / "keep/stamps.txt", b"the person's own text\n")
    person.link(stamps, lane.dir / "keep/stamps.txt")
    _, said = run(lane, "the first build")
    lane.say(f"leanplug/ holds: {short(sorted(os.listdir(stamps.parent)), 20)}")
    return said


def stages_link(lane, person):
    keep = lane.dir / "keep/lp"
    person.file(keep / "notes.txt", b"a person's notes\n")
    person.link(lane.tree / ".lake/build/leanplug", keep)
    run(lane, "the first build")
    as_from_nothing(lane, person, "after the first build")
    edit_a(lane, person)
    left = sorted(name for name in os.listdir(keep) if name not in ("notes.txt", "runtime.stamps"))
    lane.check("no directory of a compile is left where the link leads", not left, left)


def stages_elsewhere(lane, person):
    """`/dev/shm` is another file system: the files of a compile can not be renamed into the build directory from there."""
    keep = lane.elsewhere / "lp"
    person.file(keep / "notes.txt", b"a person's notes\n")
    lane.known("the directory is on another file system", os.stat(keep).st_dev != os.stat(lane.dir).st_dev)
    person.link(lane.tree / ".lake/build/leanplug", keep)
    run(lane, "the first build")
    as_from_nothing(lane, person, "after the first build")
    edit_a(lane, person)
    left = sorted(name for name in os.listdir(keep) if name not in ("notes.txt", "runtime.stamps"))
    lane.check("no directory of a compile is left where the link leads", not left, left)


def cache_link(lane, person):
    """`leanplug` is given no `--cache`, so its cache is `cache` in the store."""
    keep = lane.dir / "keep/cache"
    person.file(keep / "notes.txt", b"a person's notes\n")
    (lane.dir / "store").mkdir(parents=True, exist_ok=True)
    person.link(lane.dir / "store/cache", keep)
    run(lane, "the first build")
    lane.known("the plug-in keeps files where the link leads", len(os.listdir(keep)) > 1, sorted(os.listdir(keep)))
    keeps_all(lane, "the second build")
    edit_a(lane, person)


def gone_plain(lane, person):
    run(lane, "the first build")
    c_goes(lane, person, lane.tree / ".lake/build" / LIB)


def control_intact(lane, person):
    run(lane, "the first build")
    person.file(lane.tree / ".lake/build" / LIB / "A.olean", b"the person's own bytes\n")
    edit_a(lane, person, compare=False)


def scene(lane):
    made(lane)
    person = Person()
    ways = {
        "build-dir": lambda: build_dir(lane, person, False),
        "build-dir-later": lambda: build_dir(lane, person, True),
        "lib-dir": lambda: lib_dir(lane, person),
        "gone-not-ours": lambda: gone_not_ours(lane, person),
        "gone-looked": lambda: gone_looked(lane, person, True),
        "gone-looked-plain": lambda: gone_looked(lane, person, False),
        "output-link": lambda: output_link(lane, person),
        "setup-link": lambda: setup_link(lane, person, False),
        "setup-link-compile": lambda: setup_link(lane, person, True),
        "stamps-link": lambda: stamps_link(lane, person),
        "stages-link": lambda: stages_link(lane, person),
        "stages-elsewhere": lambda: stages_elsewhere(lane, person),
        "cache-link": lambda: cache_link(lane, person),
        "gone-plain": lambda: gone_plain(lane, person),
        "control-intact": lambda: control_intact(lane, person),
    }
    # A directory on another file system, for the case that needs one; it goes at the end.
    lane.elsewhere = pathlib.Path("/dev/shm") / f"links-{os.getpid()}-{lane.name().replace(' ', '-')}"
    try:
        # The lines of the run in which a link at one file is met, from the cases that give them.
        said = ways[lane.case]()
        scene_end(lane, person, said)
    finally:
        shutil.rmtree(lane.elsewhere, ignore_errors=True)


def scene_end(lane, person, said):
    """What became of the person's files and links."""
    files, links = person.changed()
    if lane.case == "control-intact":
        lane.check("the check finds the person's A.olean changed", bool(files), "it finds nothing")
        return
    lane.check("the person's files are as they were", not files, "; ".join(files))
    if lane.case in OF_DIRECTORIES:
        lane.check("the person's links are as they were", not links, "; ".join(links))
        return
    lane.say(f"the person's links: {'; '.join(links) or 'all as they were'}")
    # Where a link at the path of one file is still there, the plug-in did not write that file: one line has to say why, with
    # the link and where it leads.
    kept = {at.name: str(to) for at, to in person.links.items() if at.is_symlink() and os.readlink(at) == to}
    if said is not None and kept:
        named = {name: to for name, to in kept.items() if any(name in line and to in line for line in said)}
        lane.check("a line names each link that it did not write through, and where it leads", named == kept, f"links {kept}, lines {said}")


def judge_open(lane):
    """A case of `OPEN` passes while it fails and can not be told in just the ways that `OPEN` names, and fails otherwise."""
    if lane.case not in OPEN or lane.who != "ours":
        return
    why, fails, unknown = OPEN[lane.case]
    if set(lane.fails) == fails and set(lane.unknown) == unknown:
        lane.lines = [f"open {line.split(' ', 1)[1].lstrip()}" if line.startswith(("FAIL ", "UNKNOWN ")) else line for line in lane.lines]
        lane.fails, lane.unknown, lane.open = [], [], why
    else:
        seen = f"it fails {sorted(lane.fails)}, and can not tell {sorted(lane.unknown)}"
        lane.check(f"the open case fails and can not be told just as `OPEN` says ({why})", False, seen)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", type=pathlib.Path, required=True)
    parser.add_argument("--toolchain", type=pathlib.Path, required=True)
    parser.add_argument("--program", required=True)
    parser.add_argument("--control", action="append", default=[], help="NAME=COMMAND: a program with the fault NAME")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--lanes", type=int, default=8)
    parser.add_argument("cases", nargs="*", default=list(CASES))
    options = parser.parse_args()
    options.work = options.work.resolve()
    unknown = [case for case in options.cases if case not in CASES]
    if unknown:
        parser.error(f"no such case: {', '.join(unknown)}")
    controls = dict(text.split("=", 1) for text in options.control)
    for name in controls:
        if name not in MUST_FAIL:
            parser.error(f"no case knows the control {name}")
    shutil.rmtree(options.work, ignore_errors=True)
    options.work.mkdir(parents=True)
    toolchain = Toolchain(options.toolchain.resolve(), options.work)
    lanes = [Lane(options, case, "once", "ours", options.program, toolchain) for case in options.cases]
    for name, command in controls.items():
        lanes += [Lane(options, case, "once", name, command, toolchain) for case in MUST_FAIL[name] if case in options.cases]
    printing = threading.Lock()

    def whole(lane):
        began = time.monotonic()
        try:
            scene(lane)
        except Exception as error:  # noqa: BLE001 -- a lane that broke says so, and the others go on
            lane.known("the case ran to its end", False, repr(error))
        judge_open(lane)
        with printing:
            print(f"== {lane.name()}: {CASES[lane.case]} ({time.monotonic() - began:.0f} s)")
            print("\n".join(lane.lines), flush=True)

    with concurrent.futures.ThreadPoolExecutor(options.lanes) as pool:
        list(pool.map(whole, lanes))
    print("== summary")
    failed, unknown = 0, 0
    for lane in lanes:
        if lane.who in MUST_FAIL:
            if lane.unknown:
                print(f"UNKNOWN control {lane.name()}: {'; '.join(lane.unknown)}")
                unknown += 1
            elif lane.fails:
                print(f"ok   control {lane.name()} fails, as it has to: {'; '.join(lane.fails)}")
            else:
                print(f"FAIL control {lane.name()} does not fail: this case can not see the fault")
                failed += 1
            continue
        if getattr(lane, "open", None):
            print(f"open {lane.name()}: {lane.open}")
            continue
        failed += bool(lane.fails)
        unknown += bool(lane.unknown)
        if lane.fails or lane.unknown:
            print(f"{'FAIL' if lane.fails else 'UNKNOWN'} {lane.name()}: {'; '.join(lane.fails + lane.unknown)}")
        else:
            print(f"ok   {lane.name()}")
    print(f"{len(lanes)} lanes, {failed} failed, {unknown} unknown")
    return 1 if failed else 2 if unknown else 0


if __name__ == "__main__":
    sys.exit(main())
