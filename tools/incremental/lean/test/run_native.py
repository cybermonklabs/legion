#!/usr/bin/env python3
"""Builds the project in `native/`, whose library Lake compiles to native code, and those in `loads/`, with `leanplug run`
and with `lake build` at one path, from nothing and after each of a few changes, and holds every file of the one build
against that of the other.

    run_native.py --work DIR --toolchain DIR --bin DIR (--control PROGRAM | --build-control DIR) [--jobs N]

`--bin` holds `leanplug`, `lakeside`, and `commit`, the commit that they were built from. `lake` and both programs have to find
the C compiler and the linker that Lake uses, as `lake build` of the project does. The cases:

1. from nothing: every file is the same;
2. nothing changed: `leanplug` keeps every unit, native steps included, and neither runs nor restores one;
3. an edit of `sumTo` in `Fast.A`, which the compiles of importers run as native code: every file is the same, and the units
   that ran stand beside the jobs that Lake built;
4. a comment in `Fast.A`: its C file stays the same, so no native step runs, and no module compiles that Lake keeps;
5. an edit of `Use`, which loads the library and is not in it: only `Use` compiles;
6. native files taken out of the build directory: each is put back from the store, no unit runs, and all others are kept;
7. a flag of the C compiler for the library (`moreLeancArgs`), which changes what its code computes for `Use` and no Lean
   code: every file is the same, and the units that ran stand beside the jobs that Lake built;
8. the control: a `leanplug` whose module compiles do not say that they load the library. It makes each change of the cases
   in a tree of its own, and has to keep something wrongly after 3 or 7. After 3 it can not: Lean's own record of `Use` holds
   the `semantic` digest of the code that the compile ran, and that digest takes in each function that the code calls, in
   any module, so a change of the Lean code of the library reaches `Use` without the native code. `--build-control` makes
   it in DIR from the sources of the commit in `--bin`, without the line that says it; `--control` names one that is made.

From case 9 on, the projects of `loads/` change what native code the compile of a module `X` loads, while no Lean code
that `X` imports changes. Each project is built from nothing first (cases 9 and 12): every file is the same. Each change
starts from trees built from nothing, one by `leanplug` and one by Lake. After
it `X` has to compile again, and the tree is held against a build from nothing of the same sources at the same path: the
same modules fail, and each file and message of that build is the same. A file that only `leanplug`'s tree has is wrong
unless Lake's tree has it too: Lake leaves some files of an earlier build.
- `import`: `Ext` declares a function whose native code is `d_impl` of library `D`, and `X` runs it. The compile of `X`
  loads the native code of `D` only while `M`, which `X` imports, imports `D`. Without it `lean` ends: from nothing, `X`
  fails. Then `M` imports `D` again.
- `switch`: `X` runs a function of library `D` and gets 0 where the interpreter has no code for it, and 4 where the compile
  loads the native code of `D`. `D` gets `precompileModules`, then its library becomes a plain shared library (two roots)
  and a plug-in again (one root), then it loses `precompileModules`.

From case 17 on, the projects of `reads/` run native code that reads files which no argument of `lean` names: a file that
a library needs, a header or a library that an argument of the C compiler or of the linker names, a library that a loaded
one needs in turn, a C compiler that is a script, and a C compiler that is replaced while a step runs. Each project is
built from nothing, and then each change comes after the one before it, with the units that have to run and those that
have to be kept. After each change the tree is held against a build from nothing, as from case 9. `--only-reads` runs
these alone, which is how they are run with an older `leanplug`: each case that says a unit has to run then fails.

After them come an edit that is taken back, so that outputs are put back over those of the edit, a checkout whose build
directory was copied with hard links, so that no build in it may write into a file that is there, two directories that
share one store, as two checkouts of one person do, and case 46 of the engine's contract, a path that leaves the
project: a header or a library beside the project, which another checkout has as another file. Of the two directories,
`cc-pwd` has a C compiler, a script, that puts how long the path of its directory is into the object: there the step
runs in the second directory with the same files too. Each native step runs under the recorder, so the script's own
reads are in its record, and with nothing changed its steps are kept. In `turned` and `put-back`, the link on the way to a
header or the header itself is changed while the C compiler runs, and changed back before it ends: the object is of the other
header, so the next run makes it again. The same holds where the link by which the step starts its C compiler is turned to
another compiler, which does the compile, and turned back. The last case: no native step's tool listed a file as read that the
recorder did not see it read, in any run.

In cases 3, 4, 5 and 7 nothing takes a file away, so no unit may be restored there. The modules of `Fast/Deep/` and of
`Fast/Deep/More/`, some with the `module` header, make native steps that write into a directory and the one above it while
others run there.

The script empties the work directory first. All builds are at its `tree`: the tree of each program waits beside it while
another one builds. Each tree has a cache of its own, so no build takes outputs that Lake stored for another (its usage
store). The files compared are those of the build directory with an ending in `COMPARED`, and the messages of each module.
A case that compares no file, or no message where nothing failed, is unknown, and fails. The logs are in `logs` there. Exit status 0:
every case holds, and the control fails.
"""

import argparse
import collections
import hashlib
import os
import pathlib
import re
import shutil
import subprocess
import sys
import time

import run_edits

HERE = pathlib.Path(__file__).resolve().parent
PROJECT = HERE / "native"
COMPARED = ("olean", "olean.server", "olean.private", "ilean", "ir", "ir.sig", "c", "qcontrib", "setup.json", "c.o.export", "so")
# a line of `leanplug` about a unit: what became of it, and its name, which may hold a colon
UNIT = re.compile(r"(kept|restored|ran|failed|no run)\s+(\S+?)(?::\s| \(|:$)")
# a job that Lake ran, in `lake build -v`
BUILT = re.compile(r"\] Built (\S+)")
# a job of Lake that failed
FAILED = re.compile(r"^✖ \[\d+/\d+\](?: \(Optional\))? \w+ (\S+)", re.MULTILINE)
# the changes, each in one file, as the text that is there and the text that takes its place
SUM = ("Fast/A.lean", "    s := s + i % 7\n", "    s := s + i % 5\n")
COMMENT = ("Fast/A.lean", "namespace Fast\n", "namespace Fast\n\n-- A comment that moves all below it by two lines.\n")
USE = ("Use.lean", "def name : String := Fast.fastName 3\n", "def name : String := Fast.fastName 5\n")
# under it the C compiler takes `w == w` to be true, so `nan_seen%` of `Fast.B` gives 0 instead of 1
FLAG = ("lakefile.toml", "precompileModules = true\n", 'precompileModules = true\nmoreLeancArgs = ["-ffinite-math-only"]\n')
# the native files that case 6 takes away, in the build directory, by the unit that makes each
TAKEN = {"Fast.A:c.o": "ir/Fast/A.c.o.export", "Fast.B:dynlib": "lib/lean/native_Fast_B.so", "Fast:shared": "lib/libnative_Fast.so"}
# what `leanplug` says where a step's tool listed a file as read (`-MD`, `--dependency-file`) and the record lacks it
UNSEEN = "and the recorder did not see it read"
# the line of `plug.rs` that the control leaves out: a module compile asks for the native code that it loads
CONTROL_LINE = "        ran.asked.extend(loads.into_iter().map(Input::asked));\n"


def kind(name):
    return max((end for end in COMPARED if name.endswith(f".{end}")), key=len, default=None)


def build_files(tree):
    root = tree / ".lake/build"
    return {str(path.relative_to(root)): path for path in root.rglob("*") if path.is_file() and kind(path.name)}


def compare(lake_tree, our_tree, only_theirs=False):
    """How many files and messages of each kind were compared, and what differs. With `only_theirs`, after a build that
    failed, only what the other build has: the modules that failed there keep older outputs in ours."""
    theirs, ours = build_files(lake_tree), build_files(our_tree)
    if only_theirs:
        ours = {name: path for name, path in ours.items() if name in theirs}
    counts = collections.Counter(kind(name) for name in theirs)
    wrong = [f"{name} is not in ours" for name in sorted(theirs.keys() - ours.keys())]
    wrong += [f"{name} differs" for name in sorted(theirs.keys() & ours.keys()) if theirs[name].read_bytes() != ours[name].read_bytes()]
    wrong += [f"{name} is only in ours" for name in sorted(ours.keys() - theirs.keys())]
    their_log, our_log = run_edits.messages(lake_tree), run_edits.messages(our_tree)
    if only_theirs:
        our_log = {name: log for name, log in our_log.items() if name in their_log}
    counts["messages"] = sum(len(log) for log in their_log.values())
    wrong += [f"the messages of {name} differ" for name in sorted(their_log.keys() | our_log.keys()) if their_log.get(name) != our_log.get(name)]
    return counts, wrong


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.exists() else None


def loaders(tree):
    """The modules whose compiles load native code, as Lake's setups say."""
    found = set()
    for setup in (tree / ".lake/build/ir").rglob("*.setup.json"):
        text = setup.read_text()
        if re.search(r'"(plugins|dynlibs)":\s*\[\s*\{|"dynlibs":\s*\[\s*"', text):
            found.add(re.search(r'"name":\s*"([^"]+)"', text)[1])
    return found


def ran(ends):
    return sorted(unit for unit, end in ends.items() if end in ("ran", "failed", "no run"))


def native(units):
    return [unit for unit in units if ":" in unit]


def restored(ends):
    """The units whose outputs were put back from the store: right only where something took one away."""
    return sorted(unit for unit, end in ends.items() if end == "restored")


def not_kept(ends, said):
    """Each unit of which `leanplug` said anything but `kept`, with its line."""
    others = sorted(unit for unit, end in ends.items() if end != "kept")
    for unit in others:
        print(f"     {said.get(unit, unit)[:300]}")
    return others


class Builds:
    def __init__(self, options, control):
        self.work = pathlib.Path(options.work).resolve()
        self.tree, self.logs = self.work / "tree", self.work / "logs"
        self.bin, self.jobs, self.control = pathlib.Path(options.bin).resolve(), str(options.jobs), control
        # the last line of `leanplug` about each unit
        self.said = {}
        toolchain = pathlib.Path(options.toolchain).resolve()
        # the short list of `run_edits.settings`: a build of a trial gets no other variable of the session, so that
        # nothing of the session gets into its store
        self.env = run_edits.settings(
            HOME=str(self.work),
            PATH=f"{toolchain}/bin:/usr/local/bin:/usr/bin:/bin",
            LEAN_SYSROOT=str(toolchain),
            LAKE_ARTIFACT_CACHE="false",
            LAKESIDE=str(self.bin / "lakeside"),
        )
        # variables of one project's builds, beside those
        self.extra = {}
        # how often `leanplug` ran, and each line where a step's tool listed a file that the recorder did not see it read
        self.runs, self.unseen = 0, []

    def start(self):
        shutil.rmtree(self.work, ignore_errors=True)
        self.logs.mkdir(parents=True)
        for who in ("lake", "ours", "control"):
            shutil.copytree(PROJECT, self.work / who, symlinks=True, ignore=shutil.ignore_patterns(".lake"))

    def at(self, who, act):
        """Does `act` with the tree of `who` at the one path where all build."""
        (self.work / who).rename(self.tree)
        try:
            return act(self.tree)
        finally:
            self.tree.rename(self.work / who)

    def cache(self, who):
        """The cache of the tree of `who`: Lake keeps outputs there by what made them (its usage store), so no build may
        take another's. `LAKE_CACHE_DIR` says the same, because a value of it in the session would win over
        `XDG_CACHE_HOME` and let every tree share one cache."""
        return self.work / f"cache-{who}"

    def run(self, command, log, tree, who, check=True):
        """The output and how long it took. A command that fails ends the test where `check` says so."""
        began = time.monotonic()
        cache = self.cache(who)
        env = self.env | self.extra | {"XDG_CACHE_HOME": str(cache), "LAKE_CACHE_DIR": str(cache / "lake")}
        with log.open("w") as out:
            done = run_edits.within(command, cwd=tree, env=env, stdout=out, stderr=subprocess.STDOUT)
        took = time.monotonic() - began
        if done.returncode < 0 or check and done.returncode != 0:
            sys.exit(f"{command[0]} ended with {done.returncode}: see {log}")
        text = log.read_text()
        if pathlib.Path(command[0]).name == "leanplug":
            self.runs += 1
            self.unseen += [f"{log.name}: {line}" for line in text.splitlines() if UNSEEN in line]
        return text, took

    def begin(self, command, log, tree, who):
        """Starts a command there and gives the process, for a trial that kills it."""
        cache = self.cache(who)
        env = self.env | self.extra | {"XDG_CACHE_HOME": str(cache), "LAKE_CACHE_DIR": str(cache / "lake")}
        return subprocess.Popen(command, cwd=tree, env=env, stdout=log.open("w"), stderr=subprocess.STDOUT)

    def lake(self, case, who="lake", check=True):
        """The jobs that Lake built, how long it took, and the jobs that failed."""

        def act(tree):
            text, took = self.run(["lake", "build", "-v"], self.logs / f"{case}-{who}.log", tree, who, check)
            failed = sorted({found[1] for found in FAILED.finditer(text)})
            return sorted({found[1] for found in BUILT.finditer(text)}), took, failed

        built, took, failed = self.at(who, act)
        return (built, took, failed) if not check else (built, took)

    def leanplug(self, case, who="ours", check=True):
        """What became of each unit, as `leanplug` says, and how long it took."""
        program = self.control if who == "control" else self.bin / "leanplug"

        def act(tree):
            store = self.work / f"{who}-store"
            command = [str(program), "run", "--store", str(store), "--root", str(tree), "--jobs", self.jobs]
            text, took = self.run(command, self.logs / f"{case}-{who}.log", tree, who, check)
            self.said = {found[2]: found.string for found in map(UNIT.match, text.splitlines()) if found}
            return {found[2]: found[1] for found in map(UNIT.match, text.splitlines()) if found}, took

        return self.at(who, act)

    def edit(self, change, *whose):
        name, old, new = change
        for who in whose:
            path = self.work / who / name
            text = path.read_text()
            assert text.count(old) == 1, f"{path} does not hold {old!r} once"
            path.write_text(text.replace(old, new))

    def drop(self, *whose):
        """Removes the trees of `whose`, with their stores and caches."""
        for who in whose:
            for path in (self.work / who, self.work / f"{who}-store", self.cache(who)):
                shutil.rmtree(path, ignore_errors=True)

    def keep(self, who, name):
        """A copy of the tree of `who` as it is now, to compare with later."""
        shutil.copytree(self.work / who, self.work / name, symlinks=True)
        return self.work / name


class Cases:
    def __init__(self):
        self.verdicts = {}

    def files(self, case, lake_tree, our_tree, only_theirs=False, messages=True):
        """The comparison of the files: none wrong, or unknown where nothing was compared. `messages` says that there are
        messages to compare."""
        counts, wrong = compare(lake_tree, our_tree, only_theirs)
        files = sum(count for name, count in counts.items() if name != "messages")
        print(f"   compared {files} files and {counts['messages']} messages {dict(sorted(counts.items()))}, {len(wrong)} wrong")
        for one in wrong:
            print(f"     {one}")
        if files == 0 or (messages and counts["messages"] == 0):
            print(f"   UNKNOWN: no file or no message was compared in case {case}")
            return None
        return not wrong

    def say(self, case, title, holds):
        verdict = "unknown" if holds is None else "holds" if holds else "FAILS"
        self.verdicts[case] = verdict
        print(f"{case}. {title}: {verdict}", flush=True)


def lists(ends, built):
    units = ran(ends)
    print(f"   leanplug ran {len(units)}: {', '.join(units) or 'nothing'}")
    print(f"   Lake built {len(built)}: {', '.join(built) or 'nothing'}")
    only_ours, only_lake = sorted(set(units) - set(built)), sorted(set(built) - set(units))
    print(f"   only leanplug: {', '.join(only_ours) or 'none'}; only Lake: {', '.join(only_lake) or 'none'}")
    return units


# Projects whose changes change what native code a compile loads, each with the module that has to compile again after each
# change. Each change is held against a build from nothing of the sources as they are then.
LOADS = {
    "import": [
        ("M drops `import D`, so the compile of X does not load D", "X", ("M.lean", "import D\n", "-- no import of D\n")),
        ("M imports D again", "X", ("M.lean", "-- no import of D\n", "import D\n")),
    ],
    "switch": [
        ("D gets `precompileModules`", "X", ("lakefile.toml", 'name = "D"\n', 'name = "D"\nprecompileModules = true\n')),
        ("D has two roots, so its library is a plain shared library", "X", ("lakefile.toml", 'roots = ["D"]\n', 'roots = ["D", "D.More"]\n')),
        ("D has one root again, so its library is a plug-in", "X", ("lakefile.toml", 'roots = ["D", "D.More"]\n', 'roots = ["D"]\n')),
        ("D loses `precompileModules`", "X", ("lakefile.toml", 'name = "D"\nprecompileModules = true\n', 'name = "D"\n')),
    ],
}


def failed(ends):
    return sorted(unit for unit, end in ends.items() if end == "failed")


def modules(units):
    """The module compiles among units or jobs: Lake names the others `Module:facet` or `package/library:facet`."""
    return [unit for unit in units if ":" not in unit and "/" not in unit]


def against_nothing(builds, cases, case, ours, lake, ends):
    """Holds the tree of `ours` against a build from nothing of the same sources, at the same path and with a cache of its
    own: the same modules fail, and each file and message of that build is the same in it. A file that only ours has is
    wrong unless Lake's own tree `lake`, built the same way, has it too: a file that an earlier build left."""
    fresh = f"fresh-{case}"
    shutil.copytree(builds.work / ours, builds.work / fresh, symlinks=True, ignore=shutil.ignore_patterns(".lake"))
    _, _, their_failed = builds.lake(case, fresh, check=False)
    # a module that fails here, and one that does not run because something below it failed, both leave no output
    our_failed = sorted(unit for unit, end in ends.items() if end in ("failed", "no run"))
    print(f"   failed from nothing: {', '.join(their_failed) or 'none'}; in leanplug: {', '.join(our_failed) or 'none'}")
    for line in (builds.logs / f"{case}-{fresh}.log").read_text().splitlines():
        if "undefined symbol" in line or "native implementation" in line:
            print(f"     from nothing: {line.strip()[:200]}")
    tree, only = builds.work / fresh, bool(their_failed)
    _, lakes = compare(tree, builds.work / lake, only)
    print(f"   Lake's own tree: {len(lakes)} unlike the build from nothing")
    for one in lakes:
        print(f"     {one}")
    left = {one for one in lakes if one.endswith(" is only in ours")}
    counts, wrong = compare(tree, builds.work / ours, only)
    print(f"   compared {sum(n for name, n in counts.items() if name != 'messages')} files and {counts['messages']} messages "
          f"{dict(sorted(counts.items()))}, {len(wrong)} unlike")
    for one in wrong:
        also = " (so is Lake's own tree)" if one in left else ""
        print(f"     {one}{also}")
    builds.drop(fresh)
    compared = sum(n for name, n in counts.items() if name != "messages") > 0 and (their_failed or counts["messages"] > 0)
    if not compared:
        print(f"   UNKNOWN: no file or no message was compared in case {case}")
        return None
    return not [one for one in wrong if one not in left] and modules(their_failed) == modules(our_failed)


def loads(builds, cases, number):
    """The projects of `LOADS`: from nothing, and each change on its own, from a build from nothing of the sources before
    it. Each tree has a store and a cache of its own."""
    for project, steps in LOADS.items():
        source = f"source-{project}"
        shutil.copytree(HERE / "loads" / project, builds.work / source, symlinks=True, ignore=shutil.ignore_patterns(".lake"))
        ours, lake = f"ours-{number}", f"lake-{number}"
        for who in (ours, lake):
            shutil.copytree(builds.work / source, builds.work / who, symlinks=True)
        _, _, lake_failed = builds.lake(f"{number}", lake, check=False)
        ends, _ = builds.leanplug(f"{number}", ours, check=False)
        print(f"   Lake failed: {', '.join(lake_failed) or 'none'}; leanplug: {', '.join(failed(ends)) or 'none'}")
        same = cases.files(number, builds.work / lake, builds.work / ours, messages=not lake_failed)
        same = same and modules(lake_failed) == modules(failed(ends))
        cases.say(number, f"{project}: from nothing, every file is the same", same)
        builds.drop(ours, lake)
        number += 1
        for title, must, change in steps:
            ours, lake = f"ours-{number}", f"lake-{number}"
            for who in (ours, lake):
                shutil.copytree(builds.work / source, builds.work / who, symlinks=True)
            builds.lake(f"{number}-before", lake, check=False)
            builds.leanplug(f"{number}-before", ours, check=False)
            builds.edit(change, source, ours, lake)
            built, _, lake_failed = builds.lake(f"{number}", lake, check=False)
            ends, _ = builds.leanplug(f"{number}", ours, check=False)
            units = lists(ends, built)
            lake_ran = must in built or must in lake_failed
            print(f"   Lake failed: {', '.join(lake_failed) or 'none'}; Lake ran {must}: {'yes' if lake_ran else 'no'}")
            print(f"   {builds.said.get(must, f'nothing about {must}')[:300]}")
            again = must in units
            if not again:
                print(f"   {must} did not compile again")
            same = against_nothing(builds, cases, number, ours, lake, ends)
            holds = None if same is None else same and again
            cases.say(number, f"{project}: {title}: {must} compiles again, and all is as from nothing", holds)
            builds.drop(ours, lake)
            number += 1
    return number


# The number of the first case of `READS`, after those of `LOADS`.
FIRST_READ = 17

# Projects in `reads/` whose native code reads files that no argument of `lean` names, each with its variables and its
# changes, made one after the other. After each change the units of the first list have to run and those of the second
# have to be kept; where a text is given, the line of the first unit that runs holds it. Then the tree is held against a
# build from nothing of the same sources at the same path. `@OUTSIDE@` in a lakefile is a directory outside the project,
# and `@TREE@` in a variable the path where all build. A change is an edit (file, old, new), the new text of a file
# (file, text), a command in each tree ("sh", command) or once, in the sources, beside the directory `$OUTSIDE` ("once",
# command), or a list of changes.
SAME_BYTES = "cp {0} {0}.new && mv {0}.new {0}"
NUMBER_4 = 'sed "s/n + 3/n + 4/" native/foo.c > "$OUTSIDE/foo.c"'
READS = {
    "needs": ({}, [
        ("data.txt changes, which the code of D reads while X compiles", ["X"], ["Y"], ("data.txt", "2\n")),
        ("data.txt is written again with the same bytes", [], ["X", "Y"], ("sh", SAME_BYTES.format("data.txt"))),
    ]),
    "script": ({"LEAN_CC": "@TREE@/tool/cc-flags"}, [
        ("the C compiler, a script, takes other flags from tool/flags", ["D:c.o", "X"], [], ("tool/flags", "-DNUMBER=4\n")),
        # the recorder sees the script read tool/flags, so nothing that changed nothing runs
        ("nothing changed: the steps of D, and X that loads their code, are kept", [], ["D:c.o", "X"], None),
    ]),
    "include": ({}, [
        ("native/other.h changes, which no compile includes", [], ["D:c.o", "D:shared", "X"],
         ("native/other.h", "this file", "this file, which changed")),
        ("a function of native/shim.h, which -include names, changes", ["D:c.o", "X"], [],
         ("native/shim.h", "n + 3", "n + 4")),
    ]),
    "include-earlier": ({}, [
        ("shim.h appears in native/a, which the compiler searches before native/b", ["D:c.o", "X"], [],
         ("native/a/shim.h", "static inline unsigned shim_value(unsigned n) { return n + 4; }\n")),
    ]),
    "link-static": ({}, [
        ("native/libfoo.a is made again from the same code", [], ["D:shared", "X"], ("sh", "sh setup.sh")),
        ("native/libfoo.a is made from other code", ["D:shared", "X"], [],
         [("native/foo.c", "n + 3", "n + 4"), ("sh", "sh setup.sh")]),
    ]),
    "link-earlier": ({}, [
        ("libfoo.a appears in native/a, which the linker searches before native/b", ["D:shared", "X"], [],
         ("sh", 'mkdir -p native/a && sed "s/n + 3/n + 4/" native/foo.c > native/a/foo.c && '
                'cc -fPIC -c -o native/a/foo.o native/a/foo.c && ar rcsD native/a/libfoo.a native/a/foo.o')),
    ]),
    "version-script": ({}, [
        ("exports.map is written again with the same bytes", [], ["D:shared", "X"], ("sh", SAME_BYTES.format("exports.map"))),
        ("exports.map is no version script any more: the link of D fails, as from nothing", ["D:shared"], [],
         ("exports.map", "wrong\n")),
    ]),
    "needed": ({}, [
        ("nothing changed: X, which loads libfoo.so through the library of D, is kept", [], ["D:shared", "X"], None),
        ("libfoo.so outside the project is made again from the same code", [], ["X"],
         ("once", 'cc -shared -fPIC -o "$OUTSIDE/new.so" native/foo.c && mv "$OUTSIDE/new.so" "$OUTSIDE/libfoo.so"')),
        ("libfoo.so is made from other code, and the library of D stays the same", ["X"], [],
         ("once", f'{NUMBER_4} && cc -shared -fPIC -o "$OUTSIDE/new.so" "$OUTSIDE/foo.c" && '
                  'mv "$OUTSIDE/new.so" "$OUTSIDE/libfoo.so"')),
    ]),
    "needed-earlier": ({}, [
        ("nothing changed: X is kept", [], ["X"], None),
        ("libfoo.so appears in a, the first directory where the loader looks for it", ["X"], [],
         ("once", f'mkdir -p "$OUTSIDE/a" && {NUMBER_4} && cc -shared -fPIC -o "$OUTSIDE/a/libfoo.so" "$OUTSIDE/foo.c"')),
    ]),
    "replaced": ({"LEAN_CC": "@TREE@/tool/cc"}, [
        ("the C compiler is replaced while the compile of D runs", ["D:c.o"], [],
         [("D.lean", "def D.give", "def D.more : Nat := 1\n\ndef D.give"), ("sh", "touch tool/cc.swap")]),
        ("the C compiler is put back: the object of D is made by it again", ["D:c.o", "X"], [],
         ("sh", "rm -f tool/cc.swap && cp tool/cc.orig tool/cc.new && mv tool/cc.new tool/cc && "
                "cp tool/cc.next.orig tool/cc.next")),
    ]),
    # A file that no argument names and the tool's own list leaves out: the assembler takes it in (`.incbin`), a linker
    # script names a library that the linker searches for, or a thin archive names its member. `lake build` keeps each.
    "incbin": ({}, [
        ("native/data.bin changes, which the assembler takes in through .incbin of native/shim.h", ["D:c.o", "X"], [],
         ("native/data.bin", "4")),
        ("native/data.bin is written again with the same bytes", [], ["D:c.o", "X"],
         ("sh", SAME_BYTES.format("native/data.bin"))),
    ]),
    "script-search": ({}, [
        ("libbar.a appears in native/a, where the linker looks first for -lbar of the script native/b/libfoo.so",
         ["D:shared", "X"], [],
         ("sh", 'sed "s/n + 3/n + 4/" native/foo.c > native/a/foo.c && cc -fPIC -c -o native/a/foo.o native/a/foo.c && '
                'ar rcsD native/a/libbar.a native/a/foo.o')),
    ]),
    "thin": ({}, [
        ("native/foo.o, a member of the thin archive native/libfoo.a, is made from other code; the archive stays the same",
         ["D:shared", "X"], [],
         [("native/foo.c", "n + 3", "n + 4"),
          ("sh", "cc -fPIC -c -o native/foo.new.o native/foo.c && mv native/foo.new.o native/foo.o")]),
    ]),
}


def change_trees(builds, change, trees, outside):
    """Makes `change` in each of `trees`, the sources first."""
    env = builds.env | {"OUTSIDE": str(outside)}
    if change is None:
        return
    if isinstance(change, list):
        for one in change:
            change_trees(builds, one, trees, outside)
    elif change[0] in ("sh", "once"):
        for tree in trees if change[0] == "sh" else trees[:1]:
            subprocess.run(["sh", "-c", change[1]], cwd=builds.work / tree, env=env, check=True)
    elif len(change) == 3:
        builds.edit(change, *trees)
    else:
        for tree in trees:
            path = builds.work / tree / change[0]
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(change[1])


def reads(builds, cases, number):
    """The projects of `READS`: from nothing, and then each change after the one before it."""
    for project, (variables, steps) in READS.items():
        source, outside = f"source-{project}", builds.work / f"outside-{project}"
        shutil.rmtree(outside, ignore_errors=True)
        shutil.copytree(HERE / "reads" / project, builds.work / source, symlinks=True, ignore=shutil.ignore_patterns(".lake"))
        lakefile = builds.work / source / "lakefile.toml"
        lakefile.write_text(lakefile.read_text().replace("@OUTSIDE@", str(outside)))
        if (builds.work / source / "setup.sh").exists():
            change_trees(builds, ("once", "sh setup.sh"), [source], outside)
        builds.extra = {name: value.replace("@TREE@", str(builds.tree)) for name, value in variables.items()}
        ours, lake = f"ours-{number}", f"lake-{number}"
        for who in (ours, lake):
            shutil.copytree(builds.work / source, builds.work / who, symlinks=True)
        _, _, lake_failed = builds.lake(f"{number}", lake, check=False)
        ends, _ = builds.leanplug(f"{number}", ours, check=False)
        print(f"   Lake failed: {', '.join(lake_failed) or 'none'}; leanplug: {', '.join(failed(ends)) or 'none'}")
        same = cases.files(number, builds.work / lake, builds.work / ours, messages=not lake_failed)
        same = same and modules(lake_failed) == modules(failed(ends))
        cases.say(number, f"{project}: from nothing, every file is the same", same)
        number += 1
        for title, must_run, must_keep, change, *text in steps:
            change_trees(builds, change, [source, ours, lake], outside)
            built, _, lake_failed = builds.lake(f"{number}", lake, check=False)
            ends, _ = builds.leanplug(f"{number}", ours, check=False)
            units = lists(ends, built)
            for unit in must_run + must_keep:
                print(f"   {builds.said.get(unit, f'nothing about {unit}')[:400]}")
            runs = [unit for unit in must_run if unit not in units]
            kept = [unit for unit in must_keep if ends.get(unit) != "kept"]
            told = not text or (bool(must_run) and text[0] in builds.said.get(must_run[0], ""))
            for unit in runs:
                print(f"   {unit} did not run")
            for unit in kept:
                print(f"   {unit} was not kept")
            if not told:
                print(f"   the line of {must_run[0]} does not say {text[0]!r}")
            same = against_nothing(builds, cases, number, ours, lake, ends)
            holds = None if same is None else same and not runs and not kept and told
            cases.say(number, f"{project}: {title}", holds)
            number += 1
        builds.drop(ours, lake, source)
        shutil.rmtree(outside, ignore_errors=True)
        builds.extra = {}
    return number


def taken_back(builds, cases, number):
    """An edit that is taken back: the source goes A, B, A, so the outputs of A are put back out of the store, over
    those of B. All has to be as after a build from nothing of A, the setup file of each module that was put back
    among it: that file is of the source that compiled, and the one lying there is B's."""
    source, ours, lake = "source-taken-back", f"ours-{number}", f"lake-{number}"
    shutil.rmtree(builds.work / source, ignore_errors=True)
    shutil.copytree(HERE / "loads/import", builds.work / source, symlinks=True, ignore=shutil.ignore_patterns(".lake"))
    for who in (ours, lake):
        shutil.copytree(builds.work / source, builds.work / who, symlinks=True)
    away = ("M.lean", "import D\n", "-- no import of D\n")
    back = ("M.lean", "-- no import of D\n", "import D\n")
    for at, change in (("a", None), ("b", away), ("back", back)):
        if change is not None:
            builds.edit(change, source, ours, lake)
        builds.lake(f"{number}-{at}", lake, check=False)
        ends, _ = builds.leanplug(f"{number}-{at}", ours, check=False)
    put_back = restored(ends)
    print(f"   put back: {', '.join(put_back) or 'none'}; ran: {', '.join(ran(ends)) or 'nothing'}")
    for unit in put_back:
        print(f"   {builds.said.get(unit, unit)[:200]}")
    same = against_nothing(builds, cases, number, ours, lake, ends)
    if not put_back:
        print("   UNKNOWN: nothing was put back, so the case says nothing about a setup file that is put back")
    holds = None if same is None or not put_back else same
    cases.say(number, "import: an edit taken back, and all as from nothing, the setup file of what came back too", holds)
    builds.drop(ours, lake, source)
    return number + 1


M_SETUP = "ir/M.setup.json"


def copied_with_links(builds, cases, number):
    """A checkout whose build directory was copied with hard links (`cp -al`), so that both checkouts have the same files. No
    build in one of them may change a file of the other: neither a compile nor outputs that are put back. Each of the two
    writes another setup file of `M` than the one that is there."""
    ours, held = f"ours-{number}", []
    shutil.copytree(HERE / "loads/import", builds.work / ours, symlinks=True, ignore=shutil.ignore_patterns(".lake"))
    builds.leanplug(f"{number}-a", ours)
    build = builds.work / ours / ".lake/build"
    for (_, _, change), end in zip(LOADS["import"], ("ran", "restored"), strict=True):
        other = builds.work / f"other-{number}-{end}"
        shutil.copytree(build, other, symlinks=True, copy_function=os.link)
        before = {path: digest(path) for path in other.rglob("*") if path.is_file()}
        is_shared = os.path.samefile(build / M_SETUP, other / M_SETUP)
        builds.edit(change, ours)
        ends, _ = builds.leanplug(f"{number}-{end}", ours, check=False)
        changed = [str(path.relative_to(other)) for path, was in before.items() if digest(path) != was]
        print(f"   {builds.said.get('M', 'nothing about M')[:200]}")
        print(f"   {len(changed)} of {len(before)} files of the other checkout changed: {', '.join(changed) or 'none'}")
        if not is_shared or ends.get("M") != end or digest(build / M_SETUP) == before[other / M_SETUP]:
            print(f"   UNKNOWN: the setup file of M was not shared, or M did not come to `{end}` with another one")
            held.append(None)
        else:
            held.append(not changed)
        shutil.rmtree(other)
    holds = False if False in held else None if None in held else True
    cases.say(number, "import: a compile and outputs that are put back change no file of a checkout copied with hard links", holds)
    builds.drop(ours)
    return number + 1


# A C compiler that tells each compile of a `.c` file how long the path of the directory where it runs is: then the object
# holds where its checkout is, and no text of that place.
CC_PWD = """#!/bin/sh
for arg in "$@"; do
	case "$arg" in
	*.c) exec cc -DNUMBER=$(pwd | wc -c) "$@" ;;
	esac
done
exec cc "$@"
"""
# The projects of `reads/` whose native code reads a file that an argument of the library names: the change that makes
# that file another one in the second checkout (`change`), and the units that have to run there (`runs`). A project can
# lie in another directory of `reads/` (`of`), with an edit of its lakefile (`lakefile`), have variables for its builds
# (`env`, with `@WORK@` for the work directory) and files that lie there (`files`). Where a step's output holds where its
# checkout is (`bound`, and `why`), the units of `runs` have to run in the second checkout with the same files too.
CHECKOUTS = {
    "include": {"change": [("native/shim.h", "n + 3", "n + 4")], "runs": ["D:c.o", "X"]},
    "link-static": {"change": [("native/foo.c", "n + 3", "n + 4"), ("sh", "sh setup.sh")], "runs": ["D:shared", "X"]},
    "cc-pwd": {"of": "script", "env": {"LEAN_CC": "@WORK@/tool-cc-pwd/cc"}, "files": {"tool-cc-pwd/cc": CC_PWD},
               "runs": ["D:c.o", "X"], "bound": True,
               "why": "the C compiler, a script, puts how long the path of its directory is into the object"},
    # gcc writes the directory of the compile into the debug sections as it is, and the look at the output finds it
    "g": {"of": "include", "lakefile": ("lakefile.toml", "moreLeancArgs = [", 'moreLeancArgs = ["-g", '),
          "runs": ["D:c.o", "X"], "bound": True, "why": "-g puts the directory of the compile into the object"},
    # the same, in compressed sections, where no look at the output finds it: an argument that hides it binds the step
    "gz": {"of": "include", "lakefile": ("lakefile.toml", "moreLeancArgs = [", 'moreLeancArgs = ["-g", "-gz", '),
           "runs": ["D:c.o", "X"], "bound": True,
           "why": "-g -gz puts the directory of the compile into compressed sections of the object"},
}


def checkouts(builds, cases, number, cache=False):
    """Each project of `CHECKOUTS` in two directories that share one store, as two checkouts of one person do: one
    directory builds, and then another one with the same sources, once with the file that the tool reads as it was and
    once with another one. With the same file every unit is kept or put back; with another one the step and the module
    that loads its code run. Each tree is held against a build from nothing of its sources at its own path. `lake
    build` does the same beside it, with one cache for both directories, and the output says what it kept there.
    With `cache`, Lake's artifact cache is on and warm: `lake build` ran in the first directory with the cache that the
    second one gets, which is where `lake build` itself hands the second directory the first one's object and library.
    Only the directory with another file is held then, the one where Lake is wrong."""
    for project, how in CHECKOUTS.items():
        change, must_run, bound = how.get("change"), how["runs"], how.get("bound", False)
        if cache and bound:
            continue
        for differs in (True,) if cache else (False,) if bound else (False, True):
            for name, text in how.get("files", {}).items():
                (builds.work / name).parent.mkdir(parents=True, exist_ok=True)
                (builds.work / name).write_text(text)
                (builds.work / name).chmod(0o755)
            variables = {name: value.replace("@WORK@", str(builds.work)) for name, value in how.get("env", {}).items()}
            builds.extra = variables | ({"LAKE_ARTIFACT_CACHE": "true", "LAKE_RESTORE_ARTIFACTS": "true"} if cache else {})
            source, ours, lake = f"source-{project}", f"ours-{number}", f"lake-{number}"
            first = {who: f"first-{who}" for who in (ours, lake)}
            shutil.rmtree(builds.work / source, ignore_errors=True)
            shutil.copytree(HERE / "reads" / how.get("of", project), builds.work / source, symlinks=True,
                            ignore=shutil.ignore_patterns(".lake"))
            if "lakefile" in how:
                builds.edit(how["lakefile"], source)
            if (builds.work / source / "setup.sh").exists():
                change_trees(builds, ("once", "sh setup.sh"), [source], builds.work)
            for who in (ours, lake):
                shutil.copytree(builds.work / source, builds.work / first[who], symlinks=True)
            # the first directory of each program, with the store and the cache that the second one gets
            tree = builds.work / first[ours]
            command = [str(builds.bin / "leanplug"), "run", "--store", str(builds.work / f"{ours}-store"),
                       "--root", str(tree), "--jobs", builds.jobs]
            builds.run(command, builds.logs / f"{number}-first-ours.log", tree, ours, check=False)
            builds.run(["lake", "build", "-v"], builds.logs / f"{number}-first-lake.log",
                       builds.work / first[lake], lake, check=False)
            for who in (ours, lake):
                shutil.copytree(builds.work / source, builds.work / who, symlinks=True)
            if differs:
                change_trees(builds, change, [ours, lake], builds.work)
            built, _, lake_failed = builds.lake(f"{number}", lake, check=False)
            ends, _ = builds.leanplug(f"{number}", ours, check=False)
            units = lists(ends, built)
            back = restored(ends)
            print(f"   put back: {', '.join(back) or 'none'}; Lake failed: {', '.join(lake_failed) or 'none'}")
            for unit in must_run:
                print(f"   {builds.said.get(unit, f'nothing about {unit}')[:400]}")
            same = against_nothing(builds, cases, number, ours, lake, ends)
            if differs:
                runs = [unit for unit in must_run if unit not in units]
                for unit in runs:
                    print(f"   {unit} did not run in the second directory")
                holds = None if same is None else same and not runs
                title = "another directory and the same store, with another file for the tool to read"
                if cache:
                    title += ", and Lake's artifact cache on and warm"
            elif bound:
                runs = [unit for unit in must_run if unit not in units]
                for unit in runs:
                    print(f"   {unit} did not run in the second directory, though its output holds where its checkout is")
                if len(str(builds.work / first[ours])) == len(str(builds.tree)):
                    print("   UNKNOWN: the paths of both directories are of one length, so their objects are the same")
                    holds = None
                else:
                    holds = None if same is None else same and not runs
                title = f"another directory and the same store, with the same files, where {how['why']}: the step runs there"
            else:
                holds = None if same is None else same and not units
                title = "another directory and the same store, with the same files: every unit is kept or put back"
            cases.say(number, f"{project}: {title}", holds)
            number += 1
            builds.drop(ours, lake, source, *first.values())
            for name in how.get("files", {}):
                (builds.work / name).unlink(missing_ok=True)
    builds.extra = {}
    return number


# The projects of `reads/` that reach a file beside the project, outside its root, each by another way: an argument of
# the library names it, a header of the project includes it, a response file of the project names it, a directory of
# the project is a link to one beside it, a directory beside the project is searched before the project's own, and the
# lakefile names it by the whole path, once from the project's own directory and once in a place that both checkouts
# share. For each project: the directory of `reads/` where it lies, the files that lie beside a checkout, where `{n}`
# is the number that their code adds, the command that each checkout runs after they are written, the units that have
# to run in the second checkout where that file is another one there, where the lakefile names that directory by its
# whole path (`at`), whether the files lie in one directory that both checkouts share (`one`), whether they are planted
# beside the second checkout alone (`planted`, so the first has none at all), and whether the step runs in the second
# checkout even where the file is the same (`runs_anyway`, for a step that asks for the project's place).
SHIM = "static inline unsigned shim_value(unsigned n) {{ return n + {n}; }}\n"
FOO = "#include <stdint.h>\n\nuint32_t foo_next(uint32_t n) {{ return n + {n}; }}\n"
C_O = ["D:c.o", "X"]
SHARED = ["D:shared", "X"]
BESIDE = {
    "beside-include": {"files": {"shim.h": SHIM}, "runs": C_O},
    "beside-link": {"files": {"foo.c": FOO}, "after": "sh setup.sh", "runs": SHARED},
    "beside-header": {"files": {"shim.h": SHIM}, "runs": C_O},
    # the linker does not list the response file itself, so the record of such a step is never used and it runs anyway
    "beside-args": {"files": {"foo.c": FOO}, "after": "sh setup.sh", "runs": SHARED, "runs_anyway": True},
    "beside-system": {"files": {"sys/shim.h": SHIM}, "runs": C_O, "runs_anyway": True},
    "beside-first": {"files": {"first/shim.h": SHIM}, "runs": C_O, "planted": True},
    # a whole path that the lakefile makes from the project's own directory holds the place of the checkout once its
    # `..` is taken back, and the two checkouts then name two directories, so each keeps its own identity and runs
    "beside-whole": {"of": "beside-named", "files": {"shim.h": SHIM}, "runs": C_O, "at": "@BESIDE@",
                     "runs_anyway": True},
    "beside-elsewhere": {"of": "beside-named", "files": {"shim.h": SHIM}, "runs": C_O, "at": "@BESIDE@", "one": True},
    # a link below a directory of the search list, and not the directory itself. gcc 14.2.0 names the header it found
    # there by the name from the root (`native/sys/shim.h`) and not by its real path beside the project, so the
    # question is of this checkout and each answers it with its own file
    "beside-isystem": {"files": {"sys/shim.h": SHIM}, "runs": C_O},
    # the place of the project is in what the compile makes (how long `ROOT` is) and is no text of it, so a look for
    # that place in the output finds nothing. The identity of the step holds its arguments as they are, with
    # `-DROOT=<whole path>` among them, so the two checkouts have two identities and neither takes the other's object.
    # Both trials do the same here, since nothing lies beside this project.
    "place-in-code": {"files": {}, "runs": C_O, "at": "@TREE@", "whole": True, "runs_anyway": True},
}


def put_beside(where, files, number):
    """Writes the files that lie beside a checkout, with the number that their code adds."""
    for name, text in files.items():
        (where / name).parent.mkdir(parents=True, exist_ok=True)
        (where / name).write_text(text.format(n=number))
    return where


def beside(builds, cases, number):
    """Case 46 of the engine's contract, a path that leaves the project: each project of `BESIDE` in two checkouts that
    share one store, where the step reaches a file beside the project. An argument of the library names it
    (`-include ../shared/shim.h`, `../shared/libfoo.a`), a header of the project includes it, a response file of the
    project names it, a directory of the project is a link to one beside it, it lies in a directory beside the project
    that the compiler searches first, or the lakefile names it by its whole path. Each checkout has files of its own
    beside it, once the same in both and once another one. The second checkout builds at the path where all build, so
    its files lie beside that path, and the first one in a directory of its own with its own files beside it. What the
    second checkout leaves has to be what a build from nothing of its sources at its path leaves; where the file
    differs, the step that reads it and the module that loads its code have to run there, and where it is the same,
    neither runs: one store serves both checkouts. A record whose question names such a file by the whole path, and not
    from the root, is answered by the first checkout's file in the second."""
    for project, how in BESIDE.items():
        files, after, must_run = how["files"], how.get("after"), how["runs"]
        for differs in (False, True):
            source, ours, lake = f"source-{project}", f"ours-{number}", f"lake-{number}"
            shutil.rmtree(builds.work / source, ignore_errors=True)
            shutil.copytree(HERE / "reads" / how.get("of", project), builds.work / source, symlinks=True,
                            ignore=shutil.ignore_patterns(".lake"))
            # where the files lie: beside each checkout, or in one directory that both share
            one = builds.work / "elsewhere"
            shutil.rmtree(one, ignore_errors=True)

            def beside_of(tree, builds_at, how=how, one=one):
                where = one if how.get("one") else tree.parent / "shared"
                where.mkdir(parents=True, exist_ok=True)
                if mark := how.get("at"):
                    # a whole path that the lakefile makes from the directory where this checkout builds, as
                    # `{__dir__}/../shared` does, or one that is the same in both checkouts. It is made from the path
                    # where the build runs, because the C compiler walks each `..` over the directories that are there.
                    if how.get("whole"):
                        at = str(builds_at)
                    else:
                        at = str(where) if how.get("one") else f"{builds_at}/../{where.name}"
                    lakefile = tree / "lakefile.toml"
                    lakefile.write_text(lakefile.read_text().replace(mark, at))
                return where

            # the first checkout of each program: the project in a directory of its own, with its files beside it
            first = {who: f"first-{who}" for who in (ours, lake)}
            for who in (ours, lake):
                tree = builds.work / first[who] / "p"
                shutil.copytree(builds.work / source, tree, symlinks=True)
                where = beside_of(tree, tree)
                if not how.get("planted"):
                    put_beside(where, files, 3)
                if after:
                    subprocess.run(["sh", "-c", after], cwd=tree, env=builds.env, check=True)
            tree = builds.work / first[ours] / "p"
            command = [str(builds.bin / "leanplug"), "run", "--store", str(builds.work / f"{ours}-store"),
                       "--root", str(tree), "--jobs", builds.jobs]
            builds.run(command, builds.logs / f"{number}-first-ours.log", tree, ours, check=False)
            tree = builds.work / first[lake] / "p"
            builds.run(["lake", "build", "-v"], builds.logs / f"{number}-first-lake.log", tree, lake, check=False)
            # the second checkout of each program, at the path where all build: its files lie beside that path
            shutil.rmtree(builds.work / "shared", ignore_errors=True)
            for who in (ours, lake):
                tree = builds.work / who
                shutil.copytree(builds.work / source, tree, symlinks=True)
                # the second checkout builds at the one path where all build, so its whole path is made from there
                where = beside_of(tree, builds.tree)
                if differs or not how.get("planted"):
                    put_beside(where, files, 4 if differs else 3)
                if after:
                    subprocess.run(["sh", "-c", after], cwd=tree, env=builds.env, check=True)
            built, _, lake_failed = builds.lake(f"{number}", lake, check=False)
            ends, _ = builds.leanplug(f"{number}", ours, check=False)
            units = lists(ends, built)
            print(f"   put back: {', '.join(restored(ends)) or 'none'}; Lake failed: {', '.join(lake_failed) or 'none'}")
            for unit in must_run:
                print(f"   {builds.said.get(unit, f'nothing about {unit}')[:400]}")
            same = against_nothing(builds, cases, number, ours, lake, ends)
            if differs:
                wrong = [f"{unit} did not run in the second checkout" for unit in must_run if unit not in units]
            elif how.get("runs_anyway"):
                wrong = []
            else:
                wrong = [f"{unit} ran in the second checkout, where its file is the same" for unit in units]
            for line in wrong:
                print(f"   {line}")
            which = "another file beside it" if differs else "the same file beside it"
            holds = None if same is None else same and not wrong
            cases.say(number, f"{project}: a path that leaves the project (contract 46), another checkout and the same "
                              f"store, with {which}", holds)
            number += 1
            builds.drop(ours, lake, source, *first.values())
            shutil.rmtree(builds.work / "shared", ignore_errors=True)
            shutil.rmtree(one, ignore_errors=True)
    return number


# the output of a module of `Fast` that comes out of the store in a new checkout, and the setup file beside it that
# `lake build` writes with each compile of that module
BACK = pathlib.Path(".lake/build/lib/lean/Fast/A.olean")
BACK_SETUP = pathlib.Path(".lake/build/ir/Fast/A.setup.json")


def killed_setup(builds, cases, number):
    """A run that is killed after outputs were put back and before this program writes the setup files of the modules
    that came back. Two checkouts share one store: the second takes everything out of it, and one module of it is
    changed, so the run still has work to do while the outputs come back. The run is killed at the first output that
    is there. The next run keeps those modules, and the tree has then to be what a build from nothing of its sources
    leaves, the setup file of each module among it: `lake build` writes one with each compile, and an output out of
    the store brings none."""
    source, ours, lake = "source-killed", f"ours-{number}", f"lake-{number}"
    first = f"first-{ours}"
    shutil.rmtree(builds.work / source, ignore_errors=True)
    shutil.copytree(PROJECT, builds.work / source, symlinks=True, ignore=shutil.ignore_patterns(".lake"))
    for who in (first, ours, lake):
        shutil.rmtree(builds.work / who, ignore_errors=True)
        shutil.copytree(builds.work / source, builds.work / who, symlinks=True)
    store = builds.work / f"{ours}-store"
    def run_at(tree):
        return [str(builds.bin / "leanplug"), "run", "--store", str(store), "--root", str(tree), "--jobs", builds.jobs]

    tree = builds.work / first
    builds.run(run_at(tree), builds.logs / f"{number}-first.log", tree, ours, check=False)
    builds.edit(USE, ours, lake)

    def kill_it(tree):
        """Starts the second checkout and kills it as soon as the first output is back."""
        child = builds.begin(run_at(tree), builds.logs / f"{number}-killed.log", tree, ours)
        began = time.monotonic()
        while not (tree / BACK).exists() and child.poll() is None and time.monotonic() - began < 600:
            time.sleep(0.002)
        alive = child.poll() is None
        child.kill()
        child.wait()
        return alive, (tree / BACK).exists(), (tree / BACK_SETUP).exists()

    alive, back, setup = builds.at(ours, kill_it)
    print(f"   killed while it ran: {alive}; the output of Fast.A was back: {back}; its setup file was there: {setup}")
    if not (alive and back):
        print("   UNKNOWN: nothing came back before the run ended, so the kill is not between the two")
        cases.say(number, "a run killed after an output came back and before the setup files", None)
        builds.drop(ours, lake, source, first)
        return number + 1
    builds.lake(f"{number}", lake, check=False)
    ends, _ = builds.leanplug(f"{number}", ours, check=False)
    kept = sorted(unit for unit, end in ends.items() if end == "kept")
    print(f"   the run after the kill: {len(ran(ends))} ran, {len(kept)} kept, {len(restored(ends))} put back")
    same = against_nothing(builds, cases, number, ours, lake, ends)
    cases.say(number, "a run killed after an output came back and before the setup files of this program", same)
    builds.drop(ours, lake, source, first)
    return number + 1


def cross_checked(builds, cases, number):
    """The tool of each native step lists what it read, and `leanplug` says where the step's record lacks a file of that
    list. No run may say so. A test that ran `leanplug` not at all says nothing."""
    for line in builds.unseen[:20]:
        print(f"   {line[:400]}")
    holds = None if builds.runs == 0 else not builds.unseen
    title = f"in {builds.runs} runs of leanplug, no step's tool listed a file that the recorder did not see it read"
    cases.say(number, title, holds)
    return number + 1


def make_control(repo, rev, out):
    """Builds `leanplug` from the sources of `rev`, without the line that says what native code a module compile loads."""
    src = out / "src"
    shutil.rmtree(src, ignore_errors=True)
    src.mkdir(parents=True)
    top = subprocess.run(["git", "-C", str(repo), "rev-parse", "--show-toplevel"], capture_output=True, text=True, check=True)
    archive = subprocess.run(["git", "-C", top.stdout.strip(), "archive", rev, "tools/incremental"], capture_output=True, check=True)
    subprocess.run(["tar", "-x", "-C", str(src)], input=archive.stdout, check=True)
    plug = src / "tools/incremental/lean/src/plug.rs"
    text = plug.read_text()
    if text.count(CONTROL_LINE) != 1:
        sys.exit(f"the line that the control leaves out is not in {rev}:tools/incremental/lean/src/plug.rs once")
    plug.write_text(text.replace(CONTROL_LINE, ""))
    target = out / "target"
    env = os.environ | {"CARGO_TARGET_DIR": str(target)}
    command = ["cargo", "build", "-j2", "--release", "--bin", "leanplug"]
    subprocess.run(command, cwd=src / "tools/incremental/lean", env=env, check=True)
    return target / "release/leanplug"


MEANWHILE_OBJECT = pathlib.Path(".lake/build/ir/D.c.o.export")


def sleeps(tree, how_long):
    """Whether a process whose directory is `tree` sleeps for that long."""
    for process in pathlib.Path("/proc").glob("[0-9]*"):
        try:
            if (process / "cmdline").read_bytes() == f"sleep\0{how_long}\0".encode() and (process / "cwd").readlink() == tree:
                return True
        except OSError:
            continue
    return False


def meanwhile(builds, who, command, log, acts):
    """Runs `command` in the tree of `who`, and does the first of `acts` once the C compiler of `reads/cc-slow.c` waits before
    the compile of `D`, and the second once it waits after it. Gives how many were done, and how the command ended."""

    def act(tree):
        child = builds.begin([part.replace("@TREE@", str(tree)) for part in command], log, tree, who)
        done = 0
        for how_long, change in zip(("3.01", "3.02"), acts):
            while child.poll() is None and not sleeps(tree, how_long):
                time.sleep(0.05)
            if child.poll() is None:
                change(tree)
                done += 1
        return done, child.wait()

    return builds.at(who, act)


def turn(to):
    """The link `native/now` leads to that directory now. It is another link, in one step."""

    def act(tree):
        (tree / "native/next").symlink_to(to)
        (tree / "native/next").rename(tree / "native/now")

    return act


def turn_compiler(to):
    """The link `tool/cc`, by which the step starts its C compiler, leads to that program now. It is another link, in one step."""

    def act(tree):
        (tree / "tool/next").symlink_to(to)
        (tree / "tool/next").rename(tree / "tool/cc")

    return act


def write(old, new, keeps_time):
    """`native/shim.h` gets another content of the same size, and its old time of change again where `keeps_time` says so."""

    def act(tree):
        header = tree / "native/shim.h"
        text, there = header.read_text(), header.stat()
        assert text.count(old) == 1, f"{header} does not hold {old!r} once"
        header.write_text(text.replace(old, new))
        if keeps_time:
            os.utime(header, ns=(there.st_atime_ns, there.st_mtime_ns))

    return act


WRITTEN = [write("n + 3", "n + 4", False), write("n + 4", "n + 3", False)]
WRITTEN_WITH_TIME = [write("n + 3", "n + 4", True), write("n + 4", "n + 3", True)]
LOOK, SECOND, AGAIN = '-DLOOK="native/now/shim.h"', '-DSECOND=".lake/build/ir/second.h"', "-DAGAIN"
# By project: what somebody does while the C compiler runs and undoes before it ends, the directory in which `E`, which is made
# before `D`, has a header of its own, and what the compiler does with the header before all that (`reads/cc-slow.c`).
MEANWHILE = [
    ("turned", "the link on the way to a header is turned and turned back", [turn("two"), turn("one")], None, LOOK),
    ("put-back", "a header that a step before read is changed and changed back", WRITTEN, None, None),
    ("put-back", "the same, and its time of change is set back too", WRITTEN_WITH_TIME, None, None),
    ("put-back", "a header that no step before read is changed and changed back", WRITTEN, "other", None),
    ("put-back", "the same, and its time of change is set back too", WRITTEN_WITH_TIME, "other", None),
    ("put-back", "a header that the compiler gives a second name is changed and changed back", WRITTEN, None, SECOND),
    ("put-back", "the same, and its time of change is set back too", WRITTEN_WITH_TIME, None, SECOND),
    ("put-back", "the link by which the step starts its C compiler is turned to another compiler, which does the compile, and "
                 "turned back", [turn_compiler("two"), turn_compiler("one")], None, AGAIN),
]


def slow_compiler(builds, does):
    """The program of `reads/cc-slow.c`, at one path for all who build."""
    program = builds.work / "cc-slow"
    subprocess.run(["cc", "-O1", *([does] if does else []), "-o", program, HERE / "reads/cc-slow.c"], check=True)
    return str(program)


def turned_compilers(builds, tree):
    """Two C compilers of `reads/cc-slow.c` in `tool/` of `tree`: `one`, and `two`, which makes another object of the same code.
    The step starts its compiler by the link `tool/cc`, which leads to `one`, and the compile is done by the program that the
    link leads to then. Gives that link at the path where all build."""
    (tree / "tool").mkdir()
    for name, more in (("one", []), ("two", ['-DEXTRA="-fno-function-sections"'])):
        subprocess.run(["cc", "-O1", AGAIN, *more, "-o", tree / "tool" / name, HERE / "reads/cc-slow.c"], check=True)
    (tree / "tool/cc").symlink_to("one")
    return str(builds.tree / "tool/cc")


def changed_back(builds, cases, number):
    """Somebody who is no step changes what a compile reads while the C compiler runs, and changes it back before that ends:
    `MEANWHILE`. The compile reads the other content, and at the end all is as it was before. The object is of the other header,
    so the next run has to make it again, and the one after that keeps it."""
    for project, title, acts, other, does in MEANWHILE:
        source, ours, lake = f"source-{number}", f"ours-{number}", f"lake-{number}"
        shutil.copytree(HERE / "reads" / project, builds.work / source, symlinks=True, ignore=shutil.ignore_patterns(".lake"))
        if other:
            lakefile = builds.work / source / "lakefile.toml"
            lakefile.write_text(lakefile.read_text().replace('"-Inative"', f'"-Inative/{other}"', 1))
        # the C compiler: two in the tree behind a link that is turned, or one beside the trees for all
        lean_cc = turned_compilers(builds, builds.work / source) if does == AGAIN else slow_compiler(builds, does)
        for who in (ours, lake):
            shutil.copytree(builds.work / source, builds.work / who, symlinks=True)
        builds.extra = {"LEAN_CC": lean_cc}
        store = str(builds.work / f"{ours}-store")
        command = [str(builds.bin / "leanplug"), "run", "--store", store, "--root", "@TREE@", "--jobs", builds.jobs]
        done, ended = meanwhile(builds, ours, command, builds.logs / f"{number}-meanwhile.log", acts)
        builds.lake(f"{number}", lake)
        objects = [digest(builds.work / who / MEANWHILE_OBJECT) for who in (ours, lake)]
        saw_other = done == 2 and None not in objects and objects[0] != objects[1]
        print(f"   {done} of 2 changes made, the run ended with {ended}, the object is of the other header: {saw_other}")
        ends, _ = builds.leanplug(f"{number}", ours)
        print(f"   {builds.said.get('D:c.o', 'nothing about D:c.o')[:400]}")
        ran_again = ends.get("D:c.o") not in ("kept", None)
        same = against_nothing(builds, cases, number, ours, lake, ends)
        after, _ = builds.leanplug(f"{number}-after", ours)
        print(f"   {builds.said.get('D:c.o', 'nothing about D:c.o')[:400]}")
        holds = same and ran_again and after.get("D:c.o") == "kept" if saw_other and same is not None else None
        if not saw_other:
            print("   UNKNOWN: the object is not of the other header or compiler, so this shows nothing")
        cases.say(number, f"while the C compiler runs, {title}", holds)
        builds.drop(ours, lake, source)
        builds.extra = {}
        number += 1
    return number


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("work", "toolchain", "bin"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--control", help="a leanplug that has to keep something wrongly in case 3 or 7")
    parser.add_argument("--build-control", metavar="DIR", help="builds the control in this directory")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--only-reads", action="store_true", help=f"only the projects of reads/, from case {FIRST_READ}")
    options = parser.parse_args()
    if options.only_reads:
        builds, cases = Builds(options, None), Cases()
        builds.start()
        last = reads(builds, cases, FIRST_READ)
        last = taken_back(builds, cases, last)
        last = copied_with_links(builds, cases, last)
        last = checkouts(builds, cases, last)
        last = beside(builds, cases, last)
        last = checkouts(builds, cases, last, cache=True)
        last = changed_back(builds, cases, last)
        last = cross_checked(builds, cases, last)
        good = all(verdict == "holds" for verdict in cases.verdicts.values()) and len(cases.verdicts) == last - FIRST_READ
        print(f"all: {cases.verdicts}")
        return 0 if good else 1
    if bool(options.control) == bool(options.build_control):
        sys.exit("name a control with --control, or ask for one with --build-control")
    if options.build_control:
        rev = (pathlib.Path(options.bin) / "commit").read_text().strip()
        control = make_control(HERE, rev, pathlib.Path(options.build_control).resolve())
    else:
        control = pathlib.Path(options.control).resolve()
    builds, cases = Builds(options, control), Cases()
    builds.start()

    built, lake_took = builds.lake(1)
    lake_1 = builds.keep("lake", "lake-1")
    ends, took = builds.leanplug(1)
    print(f"   Lake took {lake_took:.0f} s, leanplug {took:.0f} s")
    lists(ends, built)
    cases.say(1, "from nothing, every file is the same", cases.files(1, builds.work / "lake", builds.work / "ours"))

    built, _ = builds.lake(2)
    ends, _ = builds.leanplug(2)
    lists(ends, built)
    others = not_kept(ends, builds.said)
    print(f"   leanplug said something of {len(ends)} units, and of {len(others)} not that it kept them")
    files = cases.files(2, builds.work / "lake", builds.work / "ours")
    cases.say(2, "nothing changed, leanplug keeps every unit", None if not ends else files and not others)

    builds.edit(SUM, "lake", "ours")
    built, lake_took = builds.lake(3)
    lake_3 = builds.keep("lake", "lake-3")
    ends, took = builds.leanplug(3)
    print(f"   Lake took {lake_took:.0f} s, leanplug {took:.0f} s")
    units = lists(ends, built)
    for module in ("Use", "Top"):
        print(f"   {builds.said.get(module, f'nothing about {module}')[:200]}")
    back = restored(ends)
    print(f"   restored, though nothing was taken away: {', '.join(back) or 'none'}")
    files = cases.files(3, builds.work / "lake", builds.work / "ours")
    cases.say(3, "an edit of sumTo in Fast.A, every file is the same", None if not units else files and not back)

    c_file = pathlib.Path(".lake/build/ir/Fast/A.c")
    before = {who: digest(builds.work / who / c_file) for who in ("lake", "ours")}
    builds.edit(COMMENT, "lake", "ours")
    built, _ = builds.lake(4)
    ends, _ = builds.leanplug(4)
    units = lists(ends, built)
    after = {who: digest(builds.work / who / c_file) for who in ("lake", "ours")}
    same_c = all(before[who] is not None and before[who] == after[who] for who in before)
    loading = sorted(loaders(builds.work / "lake") & set(units))
    beyond = sorted(set(units) - set(built))
    print(f"   the C file of Fast.A is the same in both trees: {same_c}")
    print(f"   native steps that ran: {', '.join(native(units)) or 'none'}")
    print(f"   modules that load native code and compiled: {', '.join(loading) or 'none'}; of these Lake kept: {', '.join(sorted(set(loading) - set(built))) or 'none'}")
    files = cases.files(4, builds.work / "lake", builds.work / "ours")
    seen = "Fast.A" in units
    if not seen:
        print("   UNKNOWN: Fast.A did not compile, so the comment was not seen")
    back = restored(ends)
    print(f"   restored, though nothing was taken away: {', '.join(back) or 'none'}")
    holds = files and same_c and not native(units) and not beyond and not back
    cases.say(4, "a comment in Fast.A, no native step runs, and nothing compiles that Lake keeps", holds if seen else None)

    builds.edit(USE, "lake", "ours")
    built, _ = builds.lake(5)
    ends, _ = builds.leanplug(5)
    units = lists(ends, built)
    back = restored(ends)
    print(f"   restored, though nothing was taken away: {', '.join(back) or 'none'}")
    files = cases.files(5, builds.work / "lake", builds.work / "ours")
    cases.say(5, "an edit of Use, only Use compiles", files and units == ["Use"] and not back)

    build = builds.work / "ours/.lake/build"
    taken = {unit: build / name for unit, name in TAKEN.items()}
    there = all(path.exists() for path in taken.values())
    for path in taken.values():
        path.unlink(missing_ok=True)
    ends, _ = builds.leanplug(6)
    units, back = ran(ends), restored(ends)
    print(f"   took away {len(taken)} files; leanplug restored {', '.join(back) or 'none'} and ran {', '.join(units) or 'nothing'}")
    others = [unit for unit in not_kept(ends, builds.said) if unit not in taken]
    files = cases.files(6, builds.work / "lake", builds.work / "ours")
    holds = files and not units and back == sorted(taken) and not others and all(path.exists() for path in taken.values())
    cases.say(6, "native files taken away are put back from the store, not made again", holds if there else None)

    use_olean = pathlib.Path(".lake/build/lib/lean/Use.olean")
    before = digest(builds.work / "lake" / use_olean)
    builds.edit(FLAG, "lake", "ours")
    built, _ = builds.lake(7)
    ends, _ = builds.leanplug(7)
    units = lists(ends, built)
    for module in ("Use", "Top"):
        print(f"   {builds.said.get(module, f'nothing about {module}')[:200]}")
    changed = before != digest(builds.work / "lake" / use_olean)
    print(f"   the flag changed what Use computes, in Lake's build: {changed}")
    back = restored(ends)
    print(f"   restored, though nothing was taken away: {', '.join(back) or 'none'}")
    files = cases.files(7, builds.work / "lake", builds.work / "ours")
    if not native(units):
        print("   UNKNOWN: no native step ran, so the flag was not seen")
    cases.say(7, "a flag of the C compiler for the library, every file is the same", files and not back if native(units) else None)

    print(f"   the control: {control}")
    builds.leanplug("8-nothing", "control")
    from_nothing = cases.files("8, from nothing", lake_1, builds.work / "control")
    caught = []
    for step, change, reference in (("3", SUM, lake_3), ("4", COMMENT, None), ("5", USE, None), ("7", FLAG, builds.work / "lake")):
        builds.edit(change, "control")
        ends, _ = builds.leanplug(f"8-{step}", "control")
        if reference is None:
            continue
        print(f"   as in {step}, the control ran {', '.join(ran(ends)) or 'nothing'}")
        for module in ("Use", "Top"):
            print(f"   {builds.said.get(module, f'nothing about {module}')[:200]}")
        counts, wrong = compare(reference, builds.work / "control")
        print(f"   as in {step}: {len(wrong)} wrong of {sum(counts.values())} compared")
        for one in wrong:
            print(f"     {one}")
        if sum(counts.values()) and wrong:
            caught.append(step)
    print(f"   the control kept something wrongly as in: {', '.join(caught) or 'none'}")
    title = "the control, which does not say that its compiles load the library, keeps something wrongly"
    cases.say(8, title, bool(caught) if from_nothing else None)

    last = loads(builds, cases, 9)
    assert last == FIRST_READ, f"the cases of reads/ begin at {last}"
    last = reads(builds, cases, last)
    last = taken_back(builds, cases, last)
    last = copied_with_links(builds, cases, last)
    last = checkouts(builds, cases, last)
    last = beside(builds, cases, last)
    last = checkouts(builds, cases, last, cache=True)
    last = killed_setup(builds, cases, last)
    last = changed_back(builds, cases, last)
    last = cross_checked(builds, cases, last)
    good = all(verdict == "holds" for verdict in cases.verdicts.values()) and len(cases.verdicts) == last - 1
    print(f"all: {cases.verdicts}")
    return 0 if good else 1


if __name__ == "__main__":
    sys.exit(main())
